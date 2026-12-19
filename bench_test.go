package main

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// tolerance is the maximum overhead allowed on top of the scripted reply delay of the
// fake nameserver (local packet handling, scheduling, race detector on CI runners)
const tolerance = 40 * time.Millisecond

func newTestBenchmark(timeout time.Duration) *benchmark {
	return newBenchmark(benchConfig{timeout: timeout, rand: rand.New(rand.NewSource(1))})
}

func testNameserver(f *fakeNameserver, name string) *NInfo {
	ns := newNInfo(f.addr, name, "TEST")
	ns.addr = f.addr
	return ns
}

func domainList(n int) []string {
	var domains []string
	for i := 0; i < n; i++ {
		domains = append(domains, fmt.Sprintf("d%d.example.", i))
	}
	return domains
}

// The measured round trip time must reflect the reply delay of the nameserver:
// never below it and only slightly above it.
func TestMeasuredRTTMatchesReplyDelay(t *testing.T) {
	f := startFakeNameserver(t, behaviour{})
	b := newTestBenchmark(2 * time.Second)
	for _, delay := range []time.Duration{0, 10 * time.Millisecond, 50 * time.Millisecond, 150 * time.Millisecond} {
		name := fmt.Sprintf("delay-%d.example.", delay.Milliseconds())
		f.set(name, behaviour{delay: delay})
		var rtts []time.Duration
		for i := 0; i < 5; i++ {
			r := b.query(f.addr, name)
			if r.outcome != outcomeAnswer {
				t.Fatalf("%s: expected an answer, got outcome %v", name, r.outcome)
			}
			if r.rtt < delay {
				t.Errorf("%s: measured %v, shorter than the reply delay %v", name, r.rtt, delay)
			}
			rtts = append(rtts, r.rtt)
		}
		if median := summarize(rtts).median; median > delay+tolerance {
			t.Errorf("%s: median %v exceeds reply delay %v + tolerance %v", name, median, delay, tolerance)
		}
	}
}

// Statistics of a full run must match the scripted delays: 10 domains at 20ms and
// 10 at 60ms give a median of 20ms, a 95th percentile of 60ms and an average of 40ms.
func TestRunStatisticsMatchScriptedDelays(t *testing.T) {
	f := startFakeNameserver(t, behaviour{})
	domains := domainList(20)
	for i, d := range domains {
		delay := 20 * time.Millisecond
		if i >= 10 {
			delay = 60 * time.Millisecond
		}
		f.set(d, behaviour{delay: delay})
	}
	ns := testNameserver(f, "fake")
	b := newTestBenchmark(2 * time.Second)
	b.run([]*NInfo{ns}, domains)
	ranked := rank([]*NInfo{ns}, nil, b.cfg.timeout)
	s := ranked[0].stats

	if got := f.queries.Load(); got != 40 {
		t.Errorf("expected every domain to be queried twice (40 queries), got %d", got)
	}
	if s.queries != 20 || s.successes != 20 || s.first.n != 20 || s.cached.n != 20 {
		t.Fatalf("unexpected counters: %+v", s)
	}
	within := func(what string, got, want time.Duration) {
		t.Helper()
		if got < want || got > want+tolerance {
			t.Errorf("%s: got %v, want %v (+%v)", what, got, want, tolerance)
		}
	}
	within("min", s.first.min, 20*time.Millisecond)
	within("median", s.first.median, 20*time.Millisecond)
	within("avg", s.first.avg, 40*time.Millisecond)
	within("p95", s.first.p95, 60*time.Millisecond)
	within("max", s.first.max, 60*time.Millisecond)
	within("score", s.score, 20*time.Millisecond)
}

// A nameserver that drops queries must not look fast: unanswered queries count with
// the timeout in the score, so a slower but reliable nameserver ranks first.
func TestFailuresCountInRanking(t *testing.T) {
	flaky := startFakeNameserver(t, behaviour{delay: 5 * time.Millisecond})
	reliable := startFakeNameserver(t, behaviour{delay: 40 * time.Millisecond})
	domains := domainList(5)
	for _, d := range domains[:3] { // 60% of the queries time out
		flaky.set(d, behaviour{drop: true})
	}
	nsFlaky, nsReliable := testNameserver(flaky, "flaky"), testNameserver(reliable, "reliable")
	timeout := 300 * time.Millisecond
	b := newTestBenchmark(timeout)

	start := time.Now()
	r := b.query(flaky.addr, domains[0])
	if elapsed := time.Since(start); r.outcome != outcomeTimeout || elapsed < timeout {
		t.Fatalf("expected a timeout after %v, got outcome %v after %v", timeout, r.outcome, elapsed)
	}

	b.run([]*NInfo{nsFlaky, nsReliable}, domains)
	ranked := rank([]*NInfo{nsFlaky, nsReliable}, nil, timeout)
	if ranked[0] != nsReliable {
		t.Fatalf("expected the reliable nameserver first, got %s (scores: flaky %v, reliable %v)",
			ranked[0].Name, nsFlaky.stats.score, nsReliable.stats.score)
	}
	s := nsFlaky.stats
	if s.timeouts != 3 || s.successes != 2 || s.score != timeout {
		t.Errorf("flaky: expected 3 timeouts, 2 successes and the timeout as score, got %+v", s)
	}
	// the timings themselves still only describe answered queries
	if s.first.max > 5*time.Millisecond+tolerance {
		t.Errorf("flaky: timeouts must not appear in the response times, max %v", s.first.max)
	}
}

// Error responses are failures, NXDOMAIN and NODATA are valid (negative) answers.
func TestResponseCodesAreClassified(t *testing.T) {
	f := startFakeNameserver(t, behaviour{})
	f.set("servfail.example.", behaviour{rcode: dns.RcodeServerFailure})
	f.set("refused.example.", behaviour{rcode: dns.RcodeRefused})
	f.set("nxdomain.example.", behaviour{rcode: dns.RcodeNameError})
	b := newTestBenchmark(time.Second)
	cases := map[string]outcome{
		"servfail.example.": outcomeRcodeError,
		"refused.example.":  outcomeRcodeError,
		"nxdomain.example.": outcomeNXDomain,
		"ok.example.":       outcomeAnswer,
		".":                 outcomeAnswer,
	}
	for name, want := range cases {
		if got := b.query(f.addr, name).outcome; got != want {
			t.Errorf("%s: got outcome %v, want %v", name, got, want)
		}
	}
	// nothing listens on this port: a refused/unreachable server is a failure as well
	closed := startFakeNameserver(t, behaviour{})
	addr := closed.addr
	_ = closed.udp.Shutdown()
	if got := b.query(addr, "ok.example.").outcome; got.success() {
		t.Errorf("query to a closed port must fail, got %v", got)
	}
}

// A truncated UDP reply is repeated over TCP and both exchanges are part of the time.
func TestTruncatedReplyIsRetriedOverTCP(t *testing.T) {
	f := startFakeNameserver(t, behaviour{})
	delay := 30 * time.Millisecond
	f.set("big.example.", behaviour{delay: delay, truncate: true})
	b := newTestBenchmark(time.Second)
	r := b.query(f.addr, "big.example.")
	if !r.truncated || r.outcome != outcomeAnswer {
		t.Fatalf("expected a truncated reply answered over TCP, got %+v", r)
	}
	if r.rtt < 2*delay || r.rtt > 2*delay+tolerance {
		t.Errorf("expected the time of both exchanges (%v), got %v", 2*delay, r.rtt)
	}
}

// Queries ask for DNSSEC validation (AD bit, EDNS0) and the AD flag of answers is counted.
func TestDNSSECAuthenticatedAnswersAreCounted(t *testing.T) {
	f := startFakeNameserver(t, behaviour{})
	domains := domainList(8)
	for _, d := range domains[:3] {
		f.set(d, behaviour{ad: true})
	}
	f.set(domains[7], behaviour{rcode: dns.RcodeNameError, ad: true}) // negative answers are not counted
	ns := testNameserver(f, "fake")
	b := newTestBenchmark(time.Second)
	b.run([]*NInfo{ns}, domains)
	rank([]*NInfo{ns}, nil, b.cfg.timeout)
	if s := ns.stats; s.authenticated != 3 || s.answers != 7 {
		t.Errorf("expected 3 of 7 answers authenticated, got %d of %d", s.authenticated, s.answers)
	}

	q := newQuery("example.")
	if !q.AuthenticatedData || q.IsEdns0() == nil || q.IsEdns0().UDPSize() != ednsBufferSize || q.IsEdns0().Do() {
		t.Errorf("query must set the AD bit and EDNS0 (%d bytes) without DO: %v", ednsBufferSize, q)
	}
}

func TestDNSSECValidationCheck(t *testing.T) {
	b := newTestBenchmark(300 * time.Millisecond)
	cases := []struct {
		name          string
		bogus, signed behaviour
		want          dnssecValidation
	}{
		{"validating", behaviour{rcode: dns.RcodeServerFailure}, behaviour{ad: true}, dnssecValidating},
		{"not validating", behaviour{}, behaviour{}, dnssecNotValidating},
		// a forwarder passing the AD flag through without validating itself
		{"passes AD through", behaviour{ad: true}, behaviour{ad: true}, dnssecNotValidating},
		{"fails everything", behaviour{rcode: dns.RcodeServerFailure}, behaviour{rcode: dns.RcodeServerFailure}, dnssecUnknown},
		{"unreachable", behaviour{drop: true}, behaviour{drop: true}, dnssecUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := startFakeNameserver(t, behaviour{})
			f.set(dnssecBogusName, c.bogus)
			f.set(dnssecSignedName, c.signed)
			if got := b.checkDNSSEC(testNameserver(f, c.name)); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// Every domain is queried in a new random order, so each nameserver is asked first
// about equally often (no nameserver systematically pays the cache miss for another).
func TestQueryOrderIsBalanced(t *testing.T) {
	var mu sync.Mutex
	firstAsked := make(map[string]string) // domain -> nameserver that was asked first
	servers := make([]*NInfo, 3)
	for i := range servers {
		f := startFakeNameserver(t, behaviour{})
		servers[i] = testNameserver(f, fmt.Sprintf("ns%d", i))
	}
	domains := domainList(300)
	b := newTestBenchmark(time.Second)
	b.cfg.progress = func() {
		mu.Lock()
		defer mu.Unlock()
		for _, ns := range servers {
			for d := range ns.first {
				if _, ok := firstAsked[d]; !ok {
					firstAsked[d] = ns.Name
				}
			}
		}
	}
	b.run(servers, domains)
	counts := make(map[string]int)
	for _, name := range firstAsked {
		counts[name]++
	}
	for _, ns := range servers {
		// expected 100 each; allow a wide margin for randomness
		if counts[ns.Name] < 60 || counts[ns.Name] > 140 {
			t.Errorf("%s was asked first for %d of %d domains: %v", ns.Name, counts[ns.Name], len(domains), counts)
		}
	}
}

// A domain failing on most nameservers is broken, not the nameservers - it is excluded.
func TestDeadDomainsAreExcluded(t *testing.T) {
	domains := domainList(4)
	var servers []*NInfo
	for i := 0; i < 3; i++ {
		f := startFakeNameserver(t, behaviour{})
		f.set(domains[0], behaviour{rcode: dns.RcodeServerFailure})
		if i == 0 {
			f.set(domains[1], behaviour{rcode: dns.RcodeServerFailure}) // only this nameserver fails
		}
		servers = append(servers, testNameserver(f, fmt.Sprintf("ns%d", i)))
	}
	b := newTestBenchmark(time.Second)
	b.run(servers, domains)
	dead := deadDomains(servers, domains)
	if len(dead) != 1 || !dead[domains[0]] {
		t.Fatalf("expected only %s to be dead, got %v", domains[0], dead)
	}
	rank(servers, dead, b.cfg.timeout)
	if s := servers[0].stats; s.queries != 3 || s.rcodeErrors != 1 {
		t.Errorf("ns0: expected 3 evaluated queries with 1 error, got %+v", s)
	}
	if s := servers[1].stats; s.queries != 3 || s.failures() != 0 {
		t.Errorf("ns1: expected 3 evaluated queries without errors, got %+v", s)
	}
}

func TestIPv6NameserversSkippedWithoutConnectivity(t *testing.T) {
	v4, v6 := newNInfo("192.0.2.1", "", ""), newNInfo("2001:db8::1", "", "")
	b := newTestBenchmark(time.Second)
	b.prepare([]*NInfo{v4, v6}, false)
	if v4.skipped != "" || v6.skipped == "" {
		t.Fatalf("expected only the IPv6 nameserver to be skipped: v4 %q, v6 %q", v4.skipped, v6.skipped)
	}
}

func TestNameserverAddr(t *testing.T) {
	cases := map[string]string{
		"1.1.1.1":           "1.1.1.1:53",
		"2001:db8::1":       "[2001:db8::1]:53",
		"fe80::1%eth0":      "[fe80::1%eth0]:53",
		"127.0.0.1:5353":    "127.0.0.1:5353",
		"[::1]:5353":        "[::1]:5353",
		"dns.example":       "dns.example:53",
		"dns.example:10053": "dns.example:10053",
	}
	for in, want := range cases {
		if got := nameserverAddr(in); got != want {
			t.Errorf("nameserverAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseNslookupServer(t *testing.T) {
	cases := map[string]string{
		"Server:\t\t127.0.0.53\nAddress:\t127.0.0.53#53\n\nNon-authoritative answer:\n": "127.0.0.53",
		"Server:  UnKnown\r\nAddress:  192.168.1.1\r\n\r\n":                             "192.168.1.1",
		"Server:  fritz.box\nAddress:  fe80::1%eth0\n":                                  "fe80::1%eth0",
		"Server:  ns\nAddress:  2001:DB8::53\n":                                         "2001:db8::53",
	}
	for in, want := range cases {
		got, err := parseNslookupServer([]byte(in))
		if err != nil || got != want {
			t.Errorf("parseNslookupServer(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := parseNslookupServer([]byte("nslookup: command failed\n")); err == nil {
		t.Error("expected an error for output without a server address")
	}
}

func TestParseNameservers(t *testing.T) {
	got := parseNameservers("1.1.1.1, 9.9.9.9", []string{"8.8.8.8"})
	if strings.Join(got, " ") != "1.1.1.1 9.9.9.9 8.8.8.8" {
		t.Fatalf("got %v", got)
	}
	if got := parseNameservers("", nil); len(got) != 0 {
		t.Fatalf("expected no nameservers, got %v", got)
	}
}

func TestSummarize(t *testing.T) {
	var values []time.Duration
	for i := 20; i >= 1; i-- {
		values = append(values, time.Duration(i)*time.Millisecond)
	}
	s := summarize(values)
	if s.min != 1*time.Millisecond || s.max != 20*time.Millisecond || s.median != 10*time.Millisecond ||
		s.p95 != 19*time.Millisecond || s.avg != 10500*time.Microsecond || s.n != 20 {
		t.Errorf("unexpected statistics: %+v", s)
	}
	if s := summarize(nil); s != (latencyStats{}) {
		t.Errorf("expected zero statistics, got %+v", s)
	}
}

func TestPrintResults(t *testing.T) {
	f := startFakeNameserver(t, behaviour{ad: true})
	ns := testNameserver(f, "fake")
	dead := newNInfo("2001:db8::1", "v6", "")
	dead.skipped = "no IPv6 connectivity on this host"
	b := newTestBenchmark(time.Second)
	b.run([]*NInfo{ns}, domainList(3))
	ns.dnssec = dnssecValidating
	ranked := rank([]*NInfo{ns, dead}, nil, b.cfg.timeout)
	var out strings.Builder
	printResults(&out, []*NInfo{ns, dead}, ranked, map[string]bool{"x.example.": true}, b.cfg.timeout)
	for _, want := range []string{f.addr, "3/3 (100%)", "yes", "100.0%", "skipped 2001:db8::1", "1 domains failed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output misses %q:\n%s", want, out.String())
		}
	}
}
