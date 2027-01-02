// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package egresspolicy evaluates an Actor's EgressPolicy against a
// destination. ateapi validates patterns with the same parser the gateway
// matches with, so the two cannot drift.
//
// Requests and tunnels a tcp rule relays are decided here; the dataplane
// receives the compiled policy without its tcp rules via Rules().
//
// The package is pure: no I/O, no logging.
package egresspolicy

import (
	"fmt"
	"k8s.io/apimachinery/pkg/api/validate/content"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Destination is what a request is going to, as far as the leg evaluating it
// can tell: the Hostname it named, or the IP when it named a literal, and the
// port the actor dialed.
type Destination struct {
	// Hostname is the normalized DNS name: lowercase ASCII, no trailing dot.
	// Empty when the destination was not named by a hostname.
	Hostname string
	// IP is the address named instead of a hostname, when it was. Only the
	// "*" pattern matches it.
	IP netip.Addr
	// Port is the port the actor dialed, when the leg knows it. Zero when it
	// does not, in which case a rule's ports are not enforced. A port in a
	// request's authority is not this.
	Port uint16
}

// Ports read for an http or https rule that names none. ateapi fills these
// in before storing a policy; the gateway repeats them so an unset field
// can only ever narrow a rule, never widen it.
const (
	defaultHTTPPort  uint16 = 80
	defaultHTTPSPort uint16 = 443
)

// Pattern ranks, most specific first. The API only distinguishes a pattern
// with a wildcard from one without; "*" ranks below a labeled wildcard so the
// two never tie.
const (
	rankExact = iota
	rankWildcard
	rankAny
)

// HostnamePattern is one parsed host or SNI pattern: an exact name, a
// wildcard standing in for the whole leftmost label, or "*" for every name
// and every address.
type HostnamePattern struct {
	// name is the exact name, or the suffix after "*." for a wildcard.
	name     string
	wildcard bool
	any      bool
	// dotSuffix is "." + name, built once so Matches does not allocate per call.
	dotSuffix string
}

// HostnamePatternOption configures ParseHostnamePattern.
type HostnamePatternOption func(*hostnamePatternOptions)

type hostnamePatternOptions struct {
	withoutWildcards bool
}

// WithoutWildcards makes ParseHostnamePattern reject "*" and "*.example.com".
func WithoutWildcards() HostnamePatternOption {
	return func(o *hostnamePatternOptions) {
		o.withoutWildcards = true
	}
}

// ParseHostnamePattern parses a host or SNI pattern. A pattern is a lowercase
// DNS-1123 subdomain, optionally prefixed with "*." to match exactly one
// non-empty leftmost label, or "*" alone to match every name. IP literals,
// ports, URLs, trailing dots, and any other placement of "*" are rejected.
func ParseHostnamePattern(raw string, opts ...HostnamePatternOption) (HostnamePattern, error) {
	var cfg hostnamePatternOptions
	for _, opt := range opts {
		opt(&cfg)
	}
	var pattern HostnamePattern
	if raw == "*" {
		pattern = HostnamePattern{any: true}
	} else {
		name, wildcard := strings.CutPrefix(raw, "*.")
		if !isHostname(name) {
			return HostnamePattern{}, fmt.Errorf("%q is not a valid hostname pattern", raw)
		}
		pattern = HostnamePattern{name: name, wildcard: wildcard}
		if wildcard {
			pattern.dotSuffix = "." + name
		}
	}
	if cfg.withoutWildcards && pattern.rank() != rankExact {
		return HostnamePattern{}, fmt.Errorf("%q is a wildcard; exact hostnames only", raw)
	}
	return pattern, nil
}

// String returns the pattern in the form it was written.
func (p HostnamePattern) String() string {
	switch {
	case p.any:
		return "*"
	case p.wildcard:
		return "*." + p.name
	}
	return p.name
}

// Matches reports whether hostname, already normalized as by
// NormalizeAuthority, matches the pattern. "*.example.com" matches
// "api.example.com" but neither "example.com" nor "a.b.example.com"; "*"
// matches every name.
func (p HostnamePattern) Matches(hostname string) bool {
	switch {
	case hostname == "":
		return false
	case p.any:
		return true
	case !p.wildcard:
		return hostname == p.name
	}
	label, found := strings.CutSuffix(hostname, p.dotSuffix)
	return found && label != "" && !strings.Contains(label, ".")
}

func (p HostnamePattern) rank() int {
	switch {
	case p.any:
		return rankAny
	case p.wildcard:
		return rankWildcard
	}
	return rankExact
}

// NormalizeHostname turns raw into the canonical form HostnamePattern.Matches
// expects: ASCII lowercased, one trailing dot removed, and checked as a
// DNS-1123 subdomain whose last label is not all digits.
func NormalizeHostname(raw string) (string, bool) {
	name := lowerASCII(strings.TrimSuffix(raw, "."))
	if !isHostname(name) {
		return "", false
	}
	return name, true
}

// TokenURLDestination is the hostname and port a token exchange's token_url
// names, the port defaulting to 443. The URL must be https with a DNS
// hostname and no userinfo, query, or fragment.
func TokenURLDestination(raw string) (Destination, bool) {
	u, err := url.Parse(raw)
	// ForceQuery and the '#' check catch an empty query or fragment, which
	// url.Parse otherwise drops.
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.ContainsRune(raw, '#') {
		return Destination{}, false
	}
	name, ok := NormalizeHostname(u.Hostname())
	if !ok {
		return Destination{}, false
	}
	port := defaultHTTPSPort
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return Destination{}, false
		}
		port = uint16(n)
	}
	return Destination{Hostname: name, Port: port}, true
}

// isHostname reports whether name is a lowercase DNS-1123 subdomain whose last
// label is not all digits. RFC 1123 section 2.1 requires that, and it is what
// keeps a dotted-decimal address from passing as a name, including spellings
// like "01.2.3.4" that netip rejects but resolvers accept. IPv6 literals fail
// the subdomain check on their own.
func isHostname(name string) bool {
	if len(content.IsDNS1123Subdomain(name)) != 0 {
		return false
	}
	return !allDigits(name[strings.LastIndexByte(name, '.')+1:])
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// lowerASCII folds A-Z only. strings.ToLower would also fold non-ASCII onto
// ASCII letters (U+212A KELVIN SIGN onto "k") and let a non-ASCII spelling
// match a pattern for a different name.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
