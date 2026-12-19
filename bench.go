package main

import (
	"errors"
	"math/rand"
	"net"
	"net/netip"
	"sort"
	"time"

	"github.com/miekg/dns"
)

const (
	// EDNS0 buffer size recommended by the DNS flag day 2020
	ednsBufferSize = 1232
	// a domain is considered dead (and excluded for every nameserver) if it fails
	// on more than this share of the reachable nameservers
	deadDomainThreshold = 0.5
	// minimum number of reachable nameservers before domains are judged as dead
	deadDomainMinNameservers = 3
)

// names used for the DNSSEC validation check; variables so tests can replace them
var (
	// zone with deliberately broken signatures: a validating resolver must answer SERVFAIL
	dnssecBogusName = "dnssec-failed.org."
	// correctly signed zone: a validating resolver must set the AD flag
	dnssecSignedName = "isc.org."
)

// benchConfig controls a benchmark run
type benchConfig struct {
	timeout time.Duration
	// progress is called after every query (may be nil)
	progress func()
	// rand decides the order of the nameservers per domain (may be nil)
	rand *rand.Rand
}

type benchmark struct {
	cfg benchConfig
	udp *dns.Client
	tcp *dns.Client
}

func newBenchmark(cfg benchConfig) *benchmark {
	if cfg.timeout <= 0 {
		cfg.timeout = 2 * time.Second
	}
	if cfg.rand == nil {
		cfg.rand = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	return &benchmark{
		cfg: cfg,
		udp: &dns.Client{Net: "udp", Timeout: cfg.timeout, UDPSize: ednsBufferSize},
		tcp: &dns.Client{Net: "tcp", Timeout: cfg.timeout},
	}
}

// nameserverAddr turns "1.1.1.1", "2001:db8::1", "fe80::1%eth0", "127.0.0.1:5353" or
// "[::1]:5353" into a dialable host:port; port 53 is used if none is given
func nameserverAddr(ns string) string {
	if ip, err := netip.ParseAddr(ns); err == nil {
		return net.JoinHostPort(ip.String(), "53")
	}
	if _, _, err := net.SplitHostPort(ns); err == nil {
		return ns
	}
	return net.JoinHostPort(ns, "53")
}

// isIPv6Addr reports whether host:port has an IPv6 host
func isIPv6Addr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Is6() && !ip.Is4In6()
}

// ipv6Available reports whether this host has a route to the IPv6 internet;
// dialing UDP sends no packet, it only performs the route lookup
func ipv6Available() bool {
	conn, err := net.Dial("udp6", "[2001:4860:4860::8888]:53")
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// newQuery builds a query like a modern stub resolver: recursion desired, EDNS0 and
// the AD bit, which asks the resolver to report DNSSEC validation (RFC 6840 5.7)
// without the overhead of the DO bit (no signatures are transferred)
func newQuery(name string) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(name, dns.TypeA)
	m.RecursionDesired = true
	m.AuthenticatedData = true
	m.SetEdns0(ednsBufferSize, false)
	return m
}

// query sends one query and measures it; truncated UDP replies are retried over TCP
// and the time of both exchanges is counted, as a real stub resolver would wait for both
func (b *benchmark) query(addr, name string) queryResult {
	m := newQuery(name)
	in, rtt, err := b.udp.Exchange(m, addr)
	var r queryResult
	if err == nil && in.Truncated {
		r.truncated = true
		var tcpRTT time.Duration
		in, tcpRTT, err = b.tcp.Exchange(m, addr)
		rtt += tcpRTT
	}
	r.rtt = rtt
	if err != nil {
		r.outcome = classifyError(err)
		return r
	}
	r.rcode = in.Rcode
	r.authenticated = in.AuthenticatedData
	switch {
	case in.Rcode == dns.RcodeNameError:
		r.outcome = outcomeNXDomain
	case in.Rcode != dns.RcodeSuccess:
		r.outcome = outcomeRcodeError
	case len(in.Answer) == 0:
		r.outcome = outcomeNoData
	default:
		r.outcome = outcomeAnswer
	}
	return r
}

func classifyError(err error) outcome {
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return outcomeTimeout
		}
		return outcomeNetError
	}
	return outcomeMalformed
}

// prepare resolves the query addresses and marks nameservers that cannot be tested
func (b *benchmark) prepare(nameservers []*NInfo, haveIPv6 bool) {
	for _, ns := range nameservers {
		if ns.addr == "" {
			ns.addr = nameserverAddr(ns.IPAddr)
		}
		if !haveIPv6 && isIPv6Addr(ns.addr) {
			ns.skipped = "no IPv6 connectivity on this host"
		}
	}
}

// active returns the nameservers that are tested
func active(nameservers []*NInfo) []*NInfo {
	var result []*NInfo
	for _, ns := range nameservers {
		if ns.skipped == "" {
			result = append(result, ns)
		}
	}
	return result
}

// warmUp sends one unrecorded query to every nameserver, so the first measurement
// does not include one-time costs (ARP/NDP, NAT state, route lookups, Go runtime)
func (b *benchmark) warmUp(nameservers []*NInfo) {
	for _, ns := range active(nameservers) {
		b.query(ns.addr, ".")
	}
}

// checkDNSSEC finds out whether a nameserver validates DNSSEC: a validating resolver
// refuses the bogus name with SERVFAIL and authenticates the correctly signed name
func (b *benchmark) checkDNSSEC(ns *NInfo) dnssecValidation {
	bogus := b.query(ns.addr, dnssecBogusName)
	signed := b.query(ns.addr, dnssecSignedName)
	switch {
	case bogus.outcome == outcomeRcodeError && bogus.rcode == dns.RcodeServerFailure &&
		signed.outcome == outcomeAnswer && signed.authenticated:
		return dnssecValidating
	case bogus.outcome.success():
		return dnssecNotValidating
	default:
		return dnssecUnknown
	}
}

// run measures every domain against every active nameserver. For each domain the
// nameservers are queried in a new random order, so no nameserver systematically pays
// the cache miss for a resolver sharing its cache (e.g. 8.8.8.8 and 8.8.4.4).
// Each domain is queried twice: the first query is what a user experiences, the
// repeated query is answered from the cache and shows the network latency.
func (b *benchmark) run(nameservers []*NInfo, domains []string) {
	servers := active(nameservers)
	order := make([]*NInfo, len(servers))
	copy(order, servers)
	for _, domain := range domains {
		for pass := 0; pass < 2; pass++ {
			b.cfg.rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			for _, ns := range order {
				r := b.query(ns.addr, domain)
				if pass == 0 {
					ns.first[domain] = r
				} else {
					ns.cached[domain] = r
				}
				if b.cfg.progress != nil {
					b.cfg.progress()
				}
			}
		}
	}
}

// deadDomains returns the domains that fail on most of the reachable nameservers:
// these are broken domains (expired, lame delegation), not slow nameservers
func deadDomains(nameservers []*NInfo, domains []string) map[string]bool {
	var reachable []*NInfo
	for _, ns := range active(nameservers) {
		for _, r := range ns.first {
			if r.outcome.success() {
				reachable = append(reachable, ns)
				break
			}
		}
	}
	dead := make(map[string]bool)
	if len(reachable) < deadDomainMinNameservers {
		return dead
	}
	for _, domain := range domains {
		failed := 0
		for _, ns := range reachable {
			if r, ok := ns.first[domain]; ok && !r.outcome.success() {
				failed++
			}
		}
		if float64(failed) > deadDomainThreshold*float64(len(reachable)) {
			dead[domain] = true
		}
	}
	return dead
}

// rank evaluates all nameservers and returns the tested ones, best first:
// lowest score (median with failures counted as timeout), then success rate
func rank(nameservers []*NInfo, exclude map[string]bool, timeout time.Duration) []*NInfo {
	ranked := active(nameservers)
	for _, ns := range ranked {
		ns.evaluate(exclude, timeout)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i].stats, ranked[j].stats
		if (a.successes > 0) != (b.successes > 0) {
			return a.successes > 0
		}
		if a.score != b.score {
			return a.score < b.score
		}
		if a.successRate() != b.successRate() {
			return a.successRate() > b.successRate()
		}
		return a.first.avg < b.first.avg
	})
	return ranked
}
