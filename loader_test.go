package main

import (
	"strings"
	"testing"
)

func TestReadNameserversToleratesShortAndCommentLines(t *testing.T) {
	nsStore := newNameserverList()
	input := "8.8.8.8,google,US\n# comment\n\n1.1.1.1\n 9.9.9.9 , quad9\n"
	if err := readNameservers(nsStore, strings.NewReader(input)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nsStore.list) != 3 {
		t.Fatalf("expected 3 nameservers, got %d: %v", len(nsStore.list), nsStore.list)
	}
	if nsStore.index["9.9.9.9"].Name != "quad9" {
		t.Errorf("expected name quad9, got %q", nsStore.index["9.9.9.9"].Name)
	}
}

func TestReadNameserversEmpty(t *testing.T) {
	nsStore := newNameserverList()
	if err := readNameservers(nsStore, strings.NewReader("\n# nothing\n")); err == nil {
		t.Fatal("expected an error for an empty nameserver list")
	}
}

func TestReadDomainsMakesNamesFullyQualified(t *testing.T) {
	domains, err := readDomains(strings.NewReader("example.com\n\nexample.org.\n# skipped\nExample.com.\n"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(domains) != 2 || domains[0] != "example.com." || domains[1] != "example.org." {
		t.Fatalf("unexpected domains: %v", domains)
	}
}

func TestPrepareBenchmarkDomainsClampsToAvailable(t *testing.T) {
	appConfiguration = AppConfig{numberOfDomains: 1000000}
	domains, err := prepareBenchmarkDomains()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(domains) == 0 || len(domains) >= 1000000 {
		t.Fatalf("expected the built-in domain list to be used in full, got %d", len(domains))
	}
}

func TestEmbeddedNameserversLoad(t *testing.T) {
	appConfiguration = AppConfig{}
	nsStore := newNameserverList()
	if err := prepareBenchmarkNameservers(nsStore); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nsStore.list) == 0 {
		t.Fatal("expected nameservers from the embedded list")
	}
}

func TestReadNameserversDeduplicates(t *testing.T) {
	nsStore := newNameserverList()
	if err := readNameservers(nsStore, strings.NewReader("8.8.8.8,a\n1.1.1.1\n8.8.8.8,b\n")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nsStore.list) != 2 || nsStore.list[0].IPAddr != "8.8.8.8" || nsStore.list[0].Name != "b" {
		t.Fatalf("unexpected nameservers: %+v", nsStore.list)
	}
}
