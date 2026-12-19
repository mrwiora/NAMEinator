package main

import (
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// behaviour describes how the fake nameserver answers a query for one name.
type behaviour struct {
	delay    time.Duration // pause before the reply is sent
	rcode    int           // response code (dns.RcodeSuccess if zero)
	ad       bool          // set the AD (authenticated data) flag
	drop     bool          // never answer (client runs into its timeout)
	truncate bool          // answer UDP with TC=1 and no records, TCP answers fully
}

// fakeNameserver is a local DNS server (UDP and TCP on the same port) with
// scripted reply delays and answers, so measurements can be validated against
// known values.
type fakeNameserver struct {
	addr     string // host:port
	mu       sync.Mutex
	rules    map[string]behaviour // keyed by lower case FQDN
	fallback behaviour
	udp, tcp *dns.Server
	queries  atomic.Int64
}

func startFakeNameserver(t *testing.T, fallback behaviour) *fakeNameserver {
	t.Helper()
	f := &fakeNameserver{rules: make(map[string]behaviour), fallback: fallback}
	var lastErr error
	// UDP and TCP must share the port - retry in the unlikely case the TCP port is taken
	for attempt := 0; attempt < 10; attempt++ {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen udp: %v", err)
		}
		l, err := net.Listen("tcp", pc.LocalAddr().String())
		if err != nil {
			pc.Close()
			lastErr = err
			continue
		}
		f.addr = pc.LocalAddr().String()
		f.udp = &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(f.handle("udp"))}
		f.tcp = &dns.Server{Listener: l, Handler: dns.HandlerFunc(f.handle("tcp"))}
		for _, s := range []*dns.Server{f.udp, f.tcp} {
			started := make(chan struct{})
			s.NotifyStartedFunc = func() { close(started) }
			go func(s *dns.Server) { _ = s.ActivateAndServe() }(s)
			<-started
		}
		t.Cleanup(func() {
			_ = f.udp.Shutdown()
			_ = f.tcp.Shutdown()
		})
		return f
	}
	t.Fatalf("unable to bind udp+tcp on the same port: %v", lastErr)
	return nil
}

// set configures the behaviour for one name
func (f *fakeNameserver) set(name string, b behaviour) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules[strings.ToLower(dns.Fqdn(name))] = b
}

func (f *fakeNameserver) behaviourFor(name string) behaviour {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.rules[strings.ToLower(name)]; ok {
		return b
	}
	return f.fallback
}

func (f *fakeNameserver) handle(network string) func(dns.ResponseWriter, *dns.Msg) {
	return func(w dns.ResponseWriter, r *dns.Msg) {
		f.queries.Add(1)
		if len(r.Question) != 1 {
			return
		}
		q := r.Question[0]
		b := f.behaviourFor(q.Name)
		if b.drop {
			return
		}
		time.Sleep(b.delay)
		m := new(dns.Msg)
		m.SetRcode(r, b.rcode)
		m.RecursionAvailable = true
		m.AuthenticatedData = b.ad
		if opt := r.IsEdns0(); opt != nil {
			m.SetEdns0(opt.UDPSize(), opt.Do())
		}
		switch {
		case b.truncate && network == "udp":
			m.Truncated = true
		case b.rcode == dns.RcodeSuccess && q.Qtype == dns.TypeA:
			rr, _ := dns.NewRR(q.Name + " 300 IN A 192.0.2.1")
			m.Answer = append(m.Answer, rr)
		}
		_ = w.WriteMsg(m)
	}
}
