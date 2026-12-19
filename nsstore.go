package main

import (
	"sort"
	"time"
)

// outcome classifies a single query
type outcome int

const (
	outcomeAnswer     outcome = iota // NOERROR with at least one answer record
	outcomeNoData                    // NOERROR without answer records (NODATA)
	outcomeNXDomain                  // NXDOMAIN - a valid negative answer
	outcomeTimeout                   // no reply within the timeout
	outcomeNetError                  // network error, e.g. unreachable or connection refused
	outcomeRcodeError                // error response such as SERVFAIL or REFUSED
	outcomeMalformed                 // reply could not be parsed
)

// success reports whether the nameserver gave a usable answer (positive or negative)
func (o outcome) success() bool {
	return o == outcomeAnswer || o == outcomeNoData || o == outcomeNXDomain
}

// queryResult is the measurement of one query against one nameserver
type queryResult struct {
	rtt           time.Duration // round trip time, including the TCP retry after a truncated UDP reply
	outcome       outcome
	rcode         int
	authenticated bool // AD flag set: the resolver validated the answer with DNSSEC
	truncated     bool // UDP reply was truncated and the query was repeated over TCP
}

// dnssecValidation is the result of the DNSSEC validation check of a resolver
type dnssecValidation int

const (
	dnssecUnknown       dnssecValidation = iota // check not run or inconclusive
	dnssecValidating                            // rejects bogus signatures and authenticates valid ones
	dnssecNotValidating                         // returns answers for names with bogus signatures
)

func (v dnssecValidation) String() string {
	switch v {
	case dnssecValidating:
		return "yes"
	case dnssecNotValidating:
		return "no"
	default:
		return "unknown"
	}
}

// NInfo holds a nameserver and its measurements
type NInfo struct {
	IPAddr  string
	Name    string
	Country string
	addr    string // host:port used to send queries
	skipped string // reason why this nameserver was not tested, empty if tested

	// measurements per domain: first query and the immediately repeated (cached) query
	first  map[string]queryResult
	cached map[string]queryResult

	dnssec dnssecValidation
	stats  nsStats
}

// latencyStats summarizes the round trip times of successful queries
type latencyStats struct {
	n                          int
	avg, min, max, median, p95 time.Duration
}

// nsStats are the evaluated measurements of a nameserver
type nsStats struct {
	queries     int // first queries that were evaluated (dead domains excluded)
	successes   int
	timeouts    int
	netErrors   int
	rcodeErrors int
	malformed   int
	nxdomain    int
	nodata      int
	truncated   int
	// authenticated counts positive answers (NOERROR with records) with the AD flag
	authenticated int
	answers       int

	first  latencyStats // first query of a domain: what a user sees, mix of cache hits and misses
	cached latencyStats // repeated query: answered from the resolver cache, about the network latency
	// score ranks the nameservers: median of the first queries, every failed query counts as the timeout
	score time.Duration
}

func newNInfo(ip, name, country string) *NInfo {
	return &NInfo{
		IPAddr:  ip,
		Name:    name,
		Country: country,
		first:   make(map[string]queryResult),
		cached:  make(map[string]queryResult),
	}
}

func (s nsStats) successRate() float64 {
	if s.queries == 0 {
		return 0
	}
	return float64(s.successes) / float64(s.queries)
}

func (s nsStats) failures() int {
	return s.queries - s.successes
}

// summarize returns average, min, max, median and 95th percentile of the given values
func summarize(values []time.Duration) latencyStats {
	if len(values) == 0 {
		return latencyStats{}
	}
	sorted := make([]time.Duration, len(values))
	copy(sorted, values)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var total time.Duration
	for _, value := range sorted {
		total += value
	}
	return latencyStats{
		n:      len(sorted),
		avg:    total / time.Duration(len(sorted)),
		min:    sorted[0],
		max:    sorted[len(sorted)-1],
		median: percentile(sorted, 50),
		p95:    percentile(sorted, 95),
	}
}

// percentile returns the p-th percentile (nearest-rank method) of an ascending sorted slice
func percentile(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := (p*len(sorted) + 99) / 100 // ceil(p/100 * n)
	if rank < 1 {
		rank = 1
	}
	return sorted[rank-1]
}

// evaluate computes the statistics of a nameserver; domains in exclude are ignored,
// failed queries count with the timeout value in the score
func (ns *NInfo) evaluate(exclude map[string]bool, timeout time.Duration) {
	var s nsStats
	var firstRTT, cachedRTT, scored []time.Duration
	for domain, r := range ns.first {
		if exclude[domain] {
			continue
		}
		s.queries++
		if r.truncated {
			s.truncated++
		}
		switch r.outcome {
		case outcomeAnswer:
			s.answers++
			if r.authenticated {
				s.authenticated++
			}
		case outcomeNoData:
			s.nodata++
		case outcomeNXDomain:
			s.nxdomain++
		case outcomeTimeout:
			s.timeouts++
		case outcomeNetError:
			s.netErrors++
		case outcomeRcodeError:
			s.rcodeErrors++
		case outcomeMalformed:
			s.malformed++
		}
		if r.outcome.success() {
			s.successes++
			firstRTT = append(firstRTT, r.rtt)
			scored = append(scored, r.rtt)
		} else {
			scored = append(scored, timeout)
		}
		if c, ok := ns.cached[domain]; ok && c.outcome.success() {
			cachedRTT = append(cachedRTT, c.rtt)
		}
	}
	s.first = summarize(firstRTT)
	s.cached = summarize(cachedRTT)
	s.score = summarize(scored).median
	ns.stats = s
}
