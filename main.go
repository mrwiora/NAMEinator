package main

import (
	"bufio"
	"bytes"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cheggaaa/pb/v3"
	"github.com/miekg/dns"
)

var VERSION = "custom"
var appConfiguration AppConfig

type AppConfig struct {
	numberOfDomains int
	debug           bool
	contest         bool
	nameserver      []string
	nameserversFile string
	domainsFile     string
	timeout         time.Duration
}

// the default data files are embedded so the binary works from any directory
//
//go:embed datasrc
var datasrc embed.FS

// process flags
func processFlags() {
	var appConfig AppConfig
	flagNumberOfDomains := flag.Int("domains", 100, "number of domains to be tested")
	flagNameserver := flag.String("nameserver", "", "specify one or more nameservers (comma separated, e.g. 1.1.1.1,9.9.9.9 or 127.0.0.1:5353) instead of using defaults")
	flagNameserversFile := flag.String("nameservers-file", "", "path to a CSV file (ip,name,country) with nameservers to test (default: built-in list)")
	flagDomainsFile := flag.String("domains-file", "", "path to a text file with one domain per line (default: built-in list)")
	flagContest := flag.Bool("contest", true, "contest=true/false : enable or disable a contest against your locally configured DNS server")
	flagTimeout := flag.Duration("timeout", 2*time.Second, "time to wait for an answer; unanswered queries count with this time in the ranking")
	flagDebug := flag.Bool("debug", false, "debug=true/false : enable or disable debugging")
	flag.Parse()
	appConfig.numberOfDomains = *flagNumberOfDomains
	appConfig.debug = *flagDebug
	appConfig.contest = *flagContest
	appConfig.nameserver = parseNameservers(*flagNameserver, flag.Args())
	appConfig.nameserversFile = *flagNameserversFile
	appConfig.domainsFile = *flagDomainsFile
	appConfig.timeout = *flagTimeout
	appConfiguration = appConfig
}

// parseNameservers splits the -nameserver value on commas/whitespace; remaining
// positional arguments are accepted as well, e.g. "-nameserver 1.1.1.1 9.9.9.9"
func parseNameservers(value string, args []string) []string {
	return strings.FieldsFunc(strings.Join(append([]string{value}, args...), " "), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
}

// getOSdns returns the DNS server used by the operating system: from /etc/resolv.conf
// on unix like systems, otherwise from the output of nslookup
func getOSdns() (string, error) {
	if runtime.GOOS != "windows" {
		if config, err := dns.ClientConfigFromFile("/etc/resolv.conf"); err == nil && len(config.Servers) > 0 {
			if appConfiguration.debug {
				fmt.Printf("DEBUG: nameservers in /etc/resolv.conf: %v\n", config.Servers)
			}
			return config.Servers[0], nil
		}
	}
	out, err := exec.Command("nslookup", ".").Output()
	if appConfiguration.debug {
		fmt.Printf("DEBUG: nslookup output\n%s\n", out)
	}
	// newer versions of nslookup exit with status 1 for "nslookup ." - the output is still fine
	var exitErr *exec.ExitError
	if err != nil && !(errors.As(err, &exitErr) && len(out) > 0) {
		return "", fmt.Errorf("unable to run nslookup: %w", err)
	}
	return parseNslookupServer(out)
}

// parseNslookupServer extracts the server address from nslookup output:
//
//	Server:  router.local        (windows)    Server:   127.0.0.53     (unix)
//	Address:  192.168.1.1                     Address:  127.0.0.53#53
func parseNslookupServer(out []byte) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(out))
	seenServer := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "Server:"):
			seenServer = true
		case seenServer && strings.HasPrefix(line, "Address:"):
			value := strings.TrimSpace(strings.TrimPrefix(line, "Address:"))
			value, _, _ = strings.Cut(value, "#")
			if ip, err := netip.ParseAddr(value); err == nil {
				return ip.String(), nil
			}
			if addrPort, err := netip.ParseAddrPort(value); err == nil {
				return addrPort.Addr().String(), nil
			}
		}
	}
	return "", fmt.Errorf("no nameserver address found in nslookup output")
}

// prints welcome messages
func printWelcome() {
	fmt.Println("starting NAMEinator - version " + VERSION)
	fmt.Printf("understood the following configuration: %+v\n", appConfiguration)
	fmt.Println("-------------")
	fmt.Println("NOTE: as this is an alpha - we rely on feedback - please report bugs and feature requests to https://github.com/mrwiora/NAMEinator/issues and provide this output")
	fmt.Println("OS: " + runtime.GOOS + " ARCH: " + runtime.GOARCH)
	fmt.Println("-------------")
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%.1f", float64(d)/float64(time.Millisecond))
}

// printResults prints the ranking table and the notes on skipped nameservers and dead domains
func printResults(w io.Writer, nameservers []*NInfo, ranked []*NInfo, dead map[string]bool, timeout time.Duration) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, "finished - presenting results (times in ms, best first):")
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "#\tnameserver\tname\tscore\tmedian\tavg\tp95\tmin\tmax\tcached\tsuccess\tfailed\tDNSSEC AD\tvalidates\t")
	for i, ns := range ranked {
		s := ns.stats
		name := ns.Name
		if len(name) > 28 {
			name = name[:27] + "…"
		}
		ad := "-"
		if s.answers > 0 {
			ad = fmt.Sprintf("%d/%d (%.0f%%)", s.authenticated, s.answers, 100*float64(s.authenticated)/float64(s.answers))
		}
		if s.successes == 0 {
			fmt.Fprintf(tw, "%d\t%s\t%s\t-\t-\t-\t-\t-\t-\t-\t0%%\t%d\t%s\t%s\t\n", i+1, ns.IPAddr, name, s.failures(), ad, ns.dnssec)
			continue
		}
		cached := "-"
		if s.cached.n > 0 {
			cached = ms(s.cached.median)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%.1f%%\t%d\t%s\t%s\t\n",
			i+1, ns.IPAddr, name, ms(s.score), ms(s.first.median), ms(s.first.avg), ms(s.first.p95),
			ms(s.first.min), ms(s.first.max), cached, 100*s.successRate(), s.failures(), ad, ns.dnssec)
	}
	tw.Flush()

	fmt.Fprintln(w)
	fmt.Fprintf(w, "score:     median of all queries, a failed query counts as the timeout (%v) - used for the ranking\n", timeout)
	fmt.Fprintln(w, "median..max: response times of successful first queries of each domain (a mix of cache hits and misses)")
	fmt.Fprintln(w, "cached:    median of the immediately repeated queries, answered from the resolver cache - about the network latency")
	fmt.Fprintln(w, "DNSSEC AD: positive answers the resolver authenticated with DNSSEC (AD flag) - only signed domains can be authenticated")
	fmt.Fprintln(w, "validates: resolver rejects a deliberately broken signature and authenticates a valid one")

	var problems []string
	for _, ns := range ranked {
		s := ns.stats
		if s.failures() == 0 && s.truncated == 0 {
			continue
		}
		var parts []string
		for _, c := range []struct {
			n    int
			what string
		}{
			{s.timeouts, "timeouts"},
			{s.netErrors, "network errors (unreachable/refused)"},
			{s.rcodeErrors, "error responses (SERVFAIL/REFUSED/...)"},
			{s.malformed, "malformed replies"},
			{s.truncated, "truncated replies retried over TCP"},
		} {
			if c.n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", c.n, c.what))
			}
		}
		problems = append(problems, fmt.Sprintf("%s: %s", ns.IPAddr, strings.Join(parts, ", ")))
	}
	if len(problems) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "failures and truncations:")
		for _, p := range problems {
			fmt.Fprintln(w, "  "+p)
		}
	}
	for _, ns := range nameservers {
		if ns.skipped != "" {
			fmt.Fprintf(w, "\nskipped %s: %s", ns.IPAddr, ns.skipped)
		}
	}
	if len(dead) > 0 {
		names := make([]string, 0, len(dead))
		for name := range dead {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(w, "\n\n%d domains failed on most nameservers and were excluded for all of them (dead or broken domains): %s\n",
			len(dead), strings.Join(names, " "))
	}
	if appConfiguration.debug {
		for _, ns := range ranked {
			fmt.Fprintf(w, "DEBUG: %s %+v\n", ns.IPAddr, ns.stats)
		}
	}
}

// prints bye messages
func printBye() {
	fmt.Println("")
	fmt.Println("Au revoir!")
}

func prepareBenchmark() (*nameserverList, []string) {
	nsStore := newNameserverList()
	if appConfiguration.contest {
		// we need to know who we are testing
		localDNS, err := getOSdns()
		if err != nil {
			log.Printf("WARNING: unable to find the locally configured DNS server, skipping the contest: %v", err)
		} else {
			nsStore.add(localDNS, "local (system resolver)", "LOCAL")
		}
	}
	if err := prepareBenchmarkNameservers(nsStore); err != nil {
		log.Fatal(err)
	}
	domains, err := prepareBenchmarkDomains()
	if err != nil {
		log.Fatal(err)
	}
	return nsStore, domains
}

func main() {
	// process startup parameters and welcome
	processFlags()
	printWelcome()

	nsStore, domains := prepareBenchmark()
	nameservers := nsStore.list

	var bar *pb.ProgressBar
	b := newBenchmark(benchConfig{timeout: appConfiguration.timeout, progress: func() { bar.Increment() }})
	b.prepare(nameservers, ipv6Available())
	servers := active(nameservers)
	if len(servers) == 0 {
		log.Fatal("no nameserver can be tested")
	}

	fmt.Println("warming up and checking DNSSEC validation")
	b.warmUp(nameservers)
	for _, ns := range servers {
		ns.dnssec = b.checkDNSSEC(ns)
	}

	fmt.Printf("LETS GO - %d domains, each queried twice against %d nameservers\n", len(domains), len(servers))
	bar = pb.Full.Start(2 * len(servers) * len(domains))
	b.run(nameservers, domains)
	bar.Finish()

	dead := deadDomains(nameservers, domains)
	ranked := rank(nameservers, dead, b.cfg.timeout)
	printResults(os.Stdout, nameservers, ranked, dead, b.cfg.timeout)
	printBye()
}
