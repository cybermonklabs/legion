package rulehost

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// hostShapeRows are the hosts of the proxyrules package's own tests of proxyrules.HostShapeOK:
// every row of TestHostShapeOK (airlock_test.go) and every host of TestModelAgreesOnHostShapes
// (airlock_fuzz_test.go), which holds Go's Validate to the Lean model's. They are copied here
// because a test of another package cannot read them; the two lists overlap, and each host is
// read once.
var hostShapeRows = []string{
	"slack.com", "*.googleapis.com", "API.GitHub.com", "a-b.example.com", "localhost",
	"1e100.net", "*.0.example.com", "xn--p1ai", "93.184.216.34", "*.216.34", "*.34", "8080",
	"https://slack.com", "*", "slack.com/", "slack.com:443",
	".slack.com", "slack..com", "slack.com.", "*.", "", "-slack.com", "slack-.com",
	"slack_com", "*.*.com", "sl\u212aack.com",
}

// refusalRow is one host spelling the grammar refuses, and the form its refusal names: the
// grammar's spelling of the same host, the address in netaddr.Canonical's form, or "" for none.
type refusalRow struct {
	name string
	host string
	form string
}

// refusalRows is every host spelling outside the one grammar a rules host is written in, one row
// per way out of it. A row names the form to write where the host has one, and no form otherwise.
// cmd/cipherd drives a few of these spellings through `profiles check` and the boot, the ones a
// reader of the profiles file could change before Refusal reads them.
var refusalRows = func() []refusalRow {
	longLabel := strings.Repeat("a", 64) + ".example"
	longName := strings.Repeat(strings.Repeat("b", 63)+".", 4) + "example"
	wildcard251 := "*." + strings.Repeat(strings.Repeat("f", 63)+".", 3) + strings.Repeat("f", 59)
	return []refusalRow{
		{"a canonical IPv4 address", "93.184.216.34", ""},
		{"a canonical IPv6 address", "2001:db8:7::1", ""},
		{"a canonical IPv6 address with an embedded IPv4 part", "2001:db8::5db8:d822", ""},
		{"an IPv6 address in upper case", "2001:DB8:8::1", "2001:db8:8::1"},
		{"an IPv6 address not written in its canonical form", "2001:db8:7:0::1", "2001:db8:7::1"},
		{"an IPv6 address with a leading zero in a group", "2001:0db8:7::1", "2001:db8:7::1"},
		{"an IPv4-mapped IPv6 address", "::ffff:93.184.216.34", "93.184.216.34"},
		{"an IPv6 address written with an IPv4 part", "2001:db8::93.184.216.34", "2001:db8::5db8:d822"},
		{"an IPv6 address with a zone", `2001:db8:7::1%eth0 "x`, "2001:db8:7::1"},
		{"an IPv6 address in brackets", "[2001:db8:7::1]", "2001:db8:7::1"},
		{"an IPv6 address with a zone in brackets", `[2001:db8:7::1%eth0 "x]`, "2001:db8:7::1"},
		{"an IPv4-mapped IPv6 address in brackets", "[::ffff:93.184.216.34]", "93.184.216.34"},
		{"an IPv6 address after an opening bracket alone", "[2001:db8:7::1", "2001:db8:7::1"},
		{"an IPv4 address with a trailing dot", "93.184.216.34.", "93.184.216.34"},
		{"an IPv6 address with a trailing dot", "2001:db8:7::1.", "2001:db8:7::1"},
		{"an IPv4 address with a port", "93.184.216.34:443", "93.184.216.34"},
		{"an IPv6 address in brackets with a port", "[2001:db8:7::1]:443", "2001:db8:7::1"},
		{"a host name with a trailing dot", "api.github.com.", "api.github.com"},
		{"a host name in mixed case with a trailing dot", "API.GitHub.com.", "api.github.com"},
		{"a wildcard with a trailing dot", "*.googleapis.com.", "*.googleapis.com"},
		{"a wildcard in mixed case with a trailing dot", "*.GoogleAPIs.com.", "*.googleapis.com"},
		{"a name of 253 characters with a trailing dot", longestHost + ".", longestHost},
		{"a Unicode internationalized name", "bücher.example", "xn--bcher-kva.example"},
		{"a Unicode internationalized name under a wildcard", "*.bücher.example", "*.xn--bcher-kva.example"},
		{"a host name ending in an ideographic full stop", "api.github.com\u3002", "api.github.com"},
		{"a host name ending in a full-width full stop", "api.github.com\uff0e", "api.github.com"},
		{"a trailing dot and a zero-width space", "api.github.com.\u200b", "api.github.com"},
		{"a Kelvin sign", "sl\u212aack.com", "slkack.com"},
		{"a wildcard over 251 characters before a trailing dot", wildcard251 + ".", wildcard251},
		{"an empty host", "", ""},
		{"a wildcard alone", "*", ""},
		{"a wildcard over a wildcard", "*.*", ""},
		{"a wildcard before a doubled dot", "*..com", ""},
		{"a leading dot", ".api.github.com", ""},
		{"a doubled dot", "a..b.com", ""},
		{"a space", " ", ""},
		{"a tab", "\t", ""},
		{"a DEL character", "api\x7f.github.com", ""},
		{"a leading space", " api.github.com", ""},
		{"a trailing space", "api.github.com ", ""},
		{"a trailing dot and a space", "api.github.com. ", ""},
		{"a trailing dot and a newline", "api.github.com.\n", ""},
		{"a host name with a port", "api.github.com:443", ""},
		{"a scheme with one slash", "https:/slack.com", ""},
		{"a user and a password", "user:pw@slack.com", ""},
		{"a mail address", "mailto:ops@slack.com", ""},
		{"a host name with a service for its port", "api.github.com:https", ""},
		{"a host with a scheme", "https://slack.com", ""},
		{"a host name in brackets", "[api.github.com]", ""},
		{"a host name holding a %", "api%x.github.com", ""},
		{"a host name holding a slash", "a/b.example", ""},
		{"a colon in no IP address", "2001:db8::g", ""},
		{"an underscore", "a_b.example.com", ""},
		{"a label starting with a hyphen", "-api.github.com", ""},
		{"a label ending in a hyphen", "api-.github.com", ""},
		{"a label with -- as its third and fourth characters", "ab--cd.example", ""},
		{"an xn-- label that is no punycode", "xn--zz.example", ""},
		{"an xn-- label that decodes but no lookup reads", "xn--le-1b1n.example", ""},
		{"a label over 63 characters", longLabel, ""},
		{"a name over 253 characters", longName, ""},
		{"a name of 254 characters", longestHost + "c", ""},
		{"a trailing dot after text that is no host name", "api github.com.", ""},
		{"two trailing dots", "api.github.com..", ""},
		{"a trailing dot after numbers alone", "1.2.3.", ""},
		{"a trailing dot after a label starting with a hyphen", "-api.github.com.", ""},
		{"a trailing dot after a label ending in a hyphen", "api-.github.com.", ""},
		{"a trailing dot after a label over 63 characters", strings.Repeat("a", 64) + ".example.", ""},
		{"a trailing dot after a name of 254 characters", longestHost + "c.", ""},
		{"an underscore before a trailing dot", "a_b.example.com.", ""},
		{"a -- label before a trailing dot", "ab--cd.example.", ""},
		{"a Fake A-label before a trailing dot", "xn--zz.example.", ""},
		{"a last label of digits before a trailing dot", "foo.123.", ""},
		{"a wildcard over the last labels of an address before a trailing dot", "*.216.34.", ""},
		{"a wildcard over a number before a trailing dot", "*.123.", ""},
		{"a wildcard over 252 characters before a trailing dot", "*." + strings.Repeat(strings.Repeat("e", 63)+".", 3) + strings.Repeat("e", 60) + ".", ""},
		{"an IPv4 address with a leading zero", "093.184.216.34", ""},
		{"an IPv4 address of fewer than four parts", "93.184.54818", ""},
		{"an IPv4 address written as one number", "1572395042", ""},
		{"an IPv4 address written in hex", "0x5db8d822", ""},
		{"a name whose last label is a number", "foo.123", ""},
		{"a name whose last label is 0x alone", "foo.0x", ""},
		{"a last label of hex digits in upper case", "foo.0X1F", ""},
		{"one label before 0x alone", "a.0x", ""},
		{"a number before 0x alone", "10.0x", ""},
		{"0x alone", "0x", ""},
		{"a wildcard over the last labels of an address", "*.216.34", ""},
		{"a wildcard over 0x alone", "*.0x", ""},
		{"a bare wildcard with a trailing dot", "*.", ""},
		{"a path", "slack.com/x", ""},
		{"a wildcard inside a name", "*.*.com", ""},
	}
}()

// longestHost is a name of 253 characters, the longest the grammar reads, and longestLabel a name
// whose first label is 63 characters, the longest label it reads: a row one character past either
// is refused, and these two are read.
var (
	longestHost  = strings.Repeat(strings.Repeat("c", 63)+".", 3) + strings.Repeat("c", 61)
	longestLabel = strings.Repeat("d", 63) + ".example"
)

// canonicalHosts are hosts the grammar reads, one of each shape a deployment's rules file names -
// a name, a wildcard, a name with a hyphen and a digit in a label, an internationalized name as
// its punycode, a single-label name, and a name in upper or mixed case, which proxyrules.HostShapeOK
// accepts and proxyrules.HostBound folds on both sides, the punycode in upper case among them, which
// the grammar reads as its lower case - and the edges of the grammar it reads: the longest name,
// the longest label, and a number as a label other than the last.
var canonicalHosts = []string{"api.github.com", "*.googleapis.com", "s3.us-east-1.amazonaws.com", "xn--bcher-kva.example", "localhost",
	"API.GitHub.com", "*.GoogleAPIs.com", "XN--BCHER-KVA.example", longestHost, longestLabel, "123.foo"}

// TestRefusalRefusesEveryHostTheProxyNeverCompares: a rules host is served only in the one grammar
// a rules host is written in, the one spelling the proxy compares a request's host in, and every
// other spelling is refused, naming the form to write where one exists. The control is a host of
// each shape a deployment names, in the grammar's spelling: each is served and names no form.
func TestRefusalRefusesEveryHostTheProxyNeverCompares(t *testing.T) {
	for _, c := range refusalRows {
		t.Run(c.name, func(t *testing.T) {
			text, form := refusal(c.host)
			if text == "" {
				t.Fatalf("refusal(%q) serves the host; want it refused", c.host)
			}
			if form != c.form {
				t.Fatalf("refusal(%q) names the form %q; want %q", c.host, form, c.form)
			}
		})
	}
	t.Run("the control: a host of each shape a deployment names, in the grammar's spelling", func(t *testing.T) {
		for _, host := range canonicalHosts {
			if text, form := refusal(host); text != "" || form != "" {
				t.Errorf("refusal(%q) = %q naming the form %q; want a host in the grammar's spelling served", host, text, form)
			}
		}
	})
}

// FuzzRefusalIsNoLooserThanHostShapeOK holds the grammar to proxyrules.HostShapeOK, the Lean-proved
// shape proxyrules.Validate holds every host to: a host Refusal serves (an empty reason) is one
// HostShapeOK accepts, so policy.ParseProfiles, which reads every host of a proxy block here
// first, never passes a host for Validate to refuse in words that quote it. It holds by
// construction: Refusal serves a host only where why does, and why serves one only on its branch
// for a host HostShapeOK accepts; without that branch's test the grammar's own refusals past it
// read no character and no empty label, and the seeds below fail. The seeds are the proxyrules
// package's own hosts and the shapes of this program's host rows; go test runs each seed, and go
// test -fuzz searches beyond them.
func FuzzRefusalIsNoLooserThanHostShapeOK(f *testing.F) {
	for _, host := range hostShapeRows {
		f.Add(host)
	}
	for _, host := range []string{
		"2001:db8:7::1", "[2001:db8:7::1]", "2001:db8:7::1%eth0", "::ffff:192.0.2.10", "0x1f", "*.0x1f",
		"a.0x7f000001", "093.184.216.34", "api.github.com.", "a_b.example.com.", "api github.com.",
		"ab--cd.example.", "xn--zz.example.", "foo.123.", "https:/slack.com", "user:pw@slack.com",
		"mailto:ops@slack.com", "0x", "a.0x", "*.0x", "10.0x", "API.GitHub.com.", "bücher.example",
	} {
		f.Add(host)
	}
	f.Fuzz(func(t *testing.T, host string) {
		if why := Refusal(host); why == "" && !proxyrules.HostShapeOK(host) {
			t.Fatalf("Refusal serves %q, which proxyrules.HostShapeOK refuses", host)
		}
	})
}
