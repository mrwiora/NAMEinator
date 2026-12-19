NAMEinator [![CodeQL](https://github.com/mrwiora/NAMEinator/actions/workflows/codeql.yml/badge.svg)](https://github.com/mrwiora/NAMEinator/actions/workflows/codeql.yml) [![Code Climate](https://codeclimate.com/github/mwiora/NAMEinator/badges/gpa.svg)](https://codeclimate.com/github/mwiora/NAMEinator)
=========

Are you a power-user with 5 minutes to spare? Do you want a faster internet experience?

Try out NAMEinator. It hunts down the fastest DNS servers available for your
computer to use. NAMEinator runs a fair and thorough benchmark using standardized
datasets in order to provide an individualized recommendation. NAMEinator is completely
free and does not modify your system in any way.
This project began as a 20% project at Google.

NAMEinator runs on Windows (10), Linux (tested on Ubuntu 16.04) and is available with a
a command-line interface and in the near future with a graphical user interface.

This project has been forked from google/namebench. While it seems that the initial Author wanted to move the application towards GO with another application use - I just wanted to continue and maintain the python variant as it did what it should.
After investigation the python code showed up some very frustrating complications, which were leading to my decision to reimplement the initial application idea - also in GO.

requirements and getting started
---------------

prerequisite: on Windows the tool "nslookup" is used to find the locally configured DNS
server - it is installed by default.

* download and run the corresponding compiled files from releases. execute them on the desired platform

or

* install with go (requirement: a recent go toolchain as described here https://go.dev/doc/install)
```
go install github.com/mrwiora/NAMEinator@latest
NAMEinator
```

or

* compile yourself
```
git clone https://github.com/mrwiora/NAMEinator.git
cd NAMEinator
go build
./NAMEinator
```

help & start parameters
---------------

```
$ ./NAMEinator -h
Usage of ./NAMEinator:
  -contest
        contest=true/false : enable or disable a contest against your locally configured DNS server (default true)
  -debug
        debug=true/false : enable or disable debugging
  -domains int
        number of domains to be tested (default 100)
  -domains-file string
        path to a text file with one domain per line (default: built-in list)
  -nameserver string
        specify one or more nameservers (comma separated, e.g. 1.1.1.1,9.9.9.9 or 127.0.0.1:5353) instead of using defaults
  -nameservers-file string
        path to a CSV file (ip,name,country) with nameservers to test (default: built-in list)
  -timeout duration
        time to wait for an answer; unanswered queries count with this time in the ranking (default 2s)
```

The default nameserver and domain lists are embedded into the binary, so NAMEinator
can be run from any directory - no `datasrc` folder is required next to it.
Use `-nameservers-file` / `-domains-file` to benchmark your own lists.

The locally configured DNS server is read from `/etc/resolv.conf` (Linux, macOS) or
from the output of `nslookup` (Windows). If it cannot be found, the contest is skipped
with a warning.

how the measurement works
---------------

* Queries are sent like a modern stub resolver sends them: recursion desired, EDNS0
  (1232 byte buffer) and the AD bit. A truncated UDP reply is repeated over TCP and the
  time of both exchanges counts.
* Every nameserver gets one unrecorded warm-up query first, so one-time costs (ARP/NDP,
  NAT state, route lookups) do not end up in the results.
* Every domain is queried **twice** against every nameserver. The first query is what
  a user experiences: a mix of cache hits and cache misses. The immediately repeated query
  is answered from the resolver cache and shows the pure network latency.
* For each domain the nameservers are queried in a **new random order**. Many resolvers
  share a cache (e.g. `1.1.1.1`/`1.0.0.1`, `8.8.8.8`/`8.8.4.4`). With a fixed order, the
  nameserver asked first would always pay the cache miss and its partner would look
  much faster than it really is.
* Domains that fail on most nameservers (expired, broken delegation) are excluded for all
  nameservers. These failures come from the domain, not from the nameserver.
* IPv6 nameservers are skipped (and listed) when the host has no IPv6 connectivity.

reading the results
---------------

| column    | meaning |
|-----------|---------|
| score     | median of all queries, every failed query counts as the timeout - **used for the ranking**. A nameserver failing more than half of the queries gets the timeout as score. |
| median    | median response time of successful first queries - the typical lookup |
| avg       | average of successful first queries. Dominated by a few cache misses, so it is usually far above the median and varies a lot between runs. |
| p95       | 95th percentile - the slow lookups you notice |
| min / max | fastest / slowest successful first query. The minimum is a cache hit, which is basically the network latency. |
| cached    | median of the repeated queries (answered from the resolver cache) - the network latency to the nameserver |
| success / failed | share of answered queries, and the number of timeouts, network errors and error responses (SERVFAIL, REFUSED, ...). NXDOMAIN and NODATA are valid answers. |
| DNSSEC AD | positive answers the resolver authenticated with DNSSEC (AD flag). Only domains signed with DNSSEC can be authenticated - for the built-in list this is only a small share. |
| validates | `yes` if the resolver refuses `dnssec-failed.org` (deliberately broken signatures) with SERVFAIL and authenticates the signed `isc.org`. `no` if it answers for the broken zone. A forwarder that only passes on the AD flag of its upstream resolver shows `no`. |

sample output of current version (debug off)
---------------

```
$ ./NAMEinator -domains 100
starting NAMEinator - version custom
...
warming up and checking DNSSEC validation
LETS GO - 100 domains, each queried twice against 20 nameservers

finished - presenting results (times in ms, best first):

   #       nameserver                          name  score  median    avg     p95    min     max  cached  success  failed  DNSSEC AD  validates
   1          1.0.0.1              one.one.one.one.    8.3     8.3   71.5   519.4    3.2   866.9     3.8   100.0%       0  5/84 (6%)        yes
   2          1.1.1.1              one.one.one.one.    9.6     9.6   63.4   322.5    3.2  1089.0     4.0   100.0%       0  5/84 (6%)        yes
   3    94.140.14.141   unfiltered.adguard-dns.com.   10.5    10.5   62.0   252.8    8.9  1546.4     9.3   100.0%       0  5/84 (6%)        yes
   4  149.112.112.112                dns.quad9.net.   11.0    11.0   65.1   311.8    8.6  1530.6     9.4   100.0%       0  5/84 (6%)        yes
   5          9.9.9.9               dns9.quad9.net.   11.4    11.0   44.5   239.1    8.6   322.5     9.3    99.0%       1  5/83 (6%)        yes
   6          8.8.4.4  google-public-dns-b.google.…   13.2    13.2   53.6   280.5    3.5   361.5     5.4   100.0%       0  5/84 (6%)        yes
   7     172.31.202.1       local (system resolver)   13.6    13.6   80.6   314.4    1.1  1211.9     1.3   100.0%       0  0/84 (0%)         no
   8          8.8.8.8  google-public-dns-a.google.…   15.0    15.0   51.4   282.9    3.2   414.1     5.7   100.0%       0  5/84 (6%)        yes
 ...
  19     84.200.69.80          resolver1.dns.watch.  239.1   140.4  177.1   501.4    9.4   848.8    24.5    69.7%      30  4/59 (7%)        yes
  20    216.146.35.35  resolver1.dyndnsinternetgui…  456.3   456.3  480.8   831.1  226.5   955.1   449.5    99.0%       1  5/83 (6%)        yes

failures and truncations:
  9.9.9.9: 1 timeouts
  84.200.69.80: 30 timeouts
  ...

skipped 2001:470:20::2: no IPv6 connectivity on this host

1 domains failed on most nameservers and were excluded for all of them (dead or broken domains): ezinearticles.com.
```

tests
---------------

`go test ./...` runs a test suite against local fake nameservers (UDP and TCP) with
scripted reply delays and answers. It verifies that the measured times match the scripted
delays (never below, only slightly above), that the statistics of a run are correct, that
timeouts, SERVFAIL, NXDOMAIN and truncated replies are handled correctly, that failures
count in the ranking, that the query order is balanced, that dead domains are excluded and
that the DNSSEC AD counting and validation check give the expected results.

checklist
---------------
basics
- [x] perform DNS Requests
- [x] iterate through given nameservers (basic set) and measure time
- [x] randomly select domain names from alexa top 2000 list
- [x] produce cli report
- [x] test on windows and linux
- [x] release cli version

nice2have
- [x] implement a test suite with scripted fake nameservers
- [x] show DNSSEC validation status

to subsitute namebench 1.3.1
- [ ] support localization of execution
- [ ] select the best suitable DNS server
- [ ] provide basic GUI which has the CLI version as its base
- [ ] produce html/pdf report
- [ ] test on windows and linux
- [ ] release gui version

reimplement functions that were planned, but did not work with namebench 1.3.1
- [ ] detect censorship and manipulated dns entries
- [ ] optional upload of results

new features
- [ ] perform identification of best usable dns server not only based on location, but based also on network path traces
- [ ] test caching - disable cache if this option is selected and ask for the domains a second time (increasing number of domains)
