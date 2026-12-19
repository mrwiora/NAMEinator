package main

import (
	"bufio"
	"encoding/csv"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strings"

	"github.com/miekg/dns"
)

const (
	defaultNameserversFile = "datasrc/nameserver-globals.csv"
	defaultDomainsFile     = "datasrc/alexa-top-2000-domains.txt"
)

// openDataFile opens a user supplied file from disk or, if no path is given, the embedded default
func openDataFile(path string, embeddedPath string) (io.ReadCloser, error) {
	if path != "" {
		fmt.Println("trying to load " + path)
		return os.Open(path)
	}
	fmt.Println("trying to load built-in " + embeddedPath)
	return datasrc.Open(embeddedPath)
}

// nameserverList is an ordered list of nameservers without duplicates
type nameserverList struct {
	list  []*NInfo
	index map[string]*NInfo
}

func newNameserverList() *nameserverList {
	return &nameserverList{index: make(map[string]*NInfo)}
}

// add appends a nameserver; a duplicate only updates name and country
func (l *nameserverList) add(ip, name, country string) {
	if ns, found := l.index[ip]; found {
		ns.Name, ns.Country = name, country
		return
	}
	ns := newNInfo(ip, name, country)
	l.index[ip] = ns
	l.list = append(l.list, ns)
}

func prepareBenchmarkNameservers(nsStore *nameserverList) error {
	if len(appConfiguration.nameserver) > 0 {
		for _, nameserver := range appConfiguration.nameserver {
			nsStore.add(nameserver, "givenByParameter", "")
		}
		return nil
	}
	// read global nameservers from given file
	file, err := openDataFile(appConfiguration.nameserversFile, defaultNameserversFile)
	if err != nil {
		return fmt.Errorf("unable to open nameserver list: %w", err)
	}
	defer file.Close()
	return readNameservers(nsStore, file)
}

func prepareBenchmarkDomains() ([]string, error) {
	// read domains from given file
	file, err := openDataFile(appConfiguration.domainsFile, defaultDomainsFile)
	if err != nil {
		return nil, fmt.Errorf("unable to open domain list: %w", err)
	}
	defer file.Close()
	allDomains, err := readDomains(file)
	if err != nil {
		return nil, fmt.Errorf("unable to read domain list: %w", err)
	}
	if len(allDomains) == 0 {
		return nil, fmt.Errorf("domain list is empty")
	}
	// pick a random selection of domains, so repeated runs do not test the same set
	rand.Shuffle(len(allDomains), func(i, j int) { allDomains[i], allDomains[j] = allDomains[j], allDomains[i] })
	// take care only for the domain-tests we were looking for
	numberOfDomains := appConfiguration.numberOfDomains
	if numberOfDomains <= 0 || numberOfDomains > len(allDomains) {
		fmt.Printf("requested %d domains, but %d are available - using %d\n", numberOfDomains, len(allDomains), len(allDomains))
		numberOfDomains = len(allDomains)
	}
	return allDomains[:numberOfDomains], nil
}

// readNameservers reads "ip,name,country" records; name and country are optional
func readNameservers(nsStore *nameserverList, r io.Reader) error {
	nameserverReader := csv.NewReader(bufio.NewReader(r))
	nameserverReader.FieldsPerRecord = -1
	nameserverReader.TrimLeadingSpace = true
	nameserverReader.Comment = '#'
	loaded := 0
	for {
		line, err := nameserverReader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("unable to read nameserver list: %w", err)
		}
		fields := make([]string, 3)
		copy(fields, line)
		ip := strings.TrimSpace(fields[0])
		if ip == "" {
			continue
		}
		nsStore.add(ip, strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2]))
		loaded++
	}
	if loaded == 0 {
		return fmt.Errorf("nameserver list is empty")
	}
	return nil
}

// readDomains returns the non-empty lines of the given reader
func readDomains(r io.Reader) ([]string, error) {
	var lines []string
	seen := make(map[string]bool)
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// the resolver expects fully qualified names, e.g. "example.com."
		name := strings.ToLower(dns.Fqdn(line))
		if seen[name] {
			continue
		}
		seen[name] = true
		lines = append(lines, name)
	}
	return lines, scanner.Err()
}
