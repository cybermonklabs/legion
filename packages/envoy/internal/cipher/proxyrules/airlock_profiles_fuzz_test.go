package proxyrules

import (
	"testing"

	"github.com/sjawhar/envoy/leanwire"
)

var (
	// wayPool is every way CheckKind takes, a capital one, an empty one and one with a space, so
	// both of its ways refusals are reached; a list of more than one draw repeats a way often.
	wayPool = []string{"swap", "mint", "sign", "exchange", "dpop", "Swap", "", "mint "}
	// variablePool is shell variable names CheckKind takes and ones it refuses: a digit first,
	// a hyphen, a space, the empty name and a letter outside ASCII.
	variablePool = []string{"GH_TOKEN", "_", "_X1", "a", "A9", "9X", "X-Y", "X Y", "", "\u00c4B"}
	// durationPool is max_grant values around each rule of time.ParseDuration and CheckKind's one
	// second: each unit (the micro sign and the Greek mu among them), a fraction, a sign, the
	// largest durations and one past them, two components that sum to 2^64 nanoseconds, which
	// the Go's uint64 sum wraps to zero, and strings it refuses.
	durationPool = []string{"1s", "999ms", "1000ms", "1h30m", "0", "-1s", "+1s", "1.5s", ".5s", "1.s", ".s", "s", "1",
		"1e3s", "1000000us", "1000000\u00b5s", "1000000\u03bcs", "1000000000ns", "999999999ns",
		"9223372036854775807ns", "9223372036854775808ns", "-9223372036854775808ns", "2562047h", "2562048h",
		"2562047h47m16.854775807s", "2562047h47m16.854775808s", "0.0000000001s", "1.0000000001h",
		"0.9999999999999999999s", "1.99999999999999999999s", "9223372036854775808ns9223372036854775808ns",
		"18446744073709551616ns", "1h-1m", "1hh", "1 s", " 1s", "1S", ""}
	// rowSuffixPool is what a profile row's prefix adds to a kind row's: nothing, a "/" boundary,
	// a character past the boundary, and both.
	rowSuffixPool = []string{"", "/", "x", "/x", "X/", "/../x"}
	// quotePool is strings %q writes in each of its ways: printable ASCII and beyond, a quote and
	// a backslash, each named escape, other control characters, DEL, a code point Go calls
	// unprintable below U+10000 and one above it.
	quotePool = []string{"github", "a\"b", "a\\b", "\a\b\f\n\r\t\v", "\x00\x1f", "\x7f", "\u00ad", "\u0378", "\U000e0001", "\u212a", "\U0001f600", "*."}
)

// profileCase is one generated kind and the profile bound to it: the kind as the profiles file
// declares it, the profile's own allow, a request toward that allow, and more strings to parse
// as durations and to quote.
type profileCase struct {
	Kind    Kind
	Profile []Allow
	Grant   Grant
	Value   string
	Request *Request
	Extra   []string
}

// row draws a profile row near one of the kind's rows: its method or another, its prefix
// extended by a pick of rowSuffixPool or cut short by a character, and a host often, a kind's
// host or a fold of one.
func (s *src) row(kind []Allow) Allow {
	var a Allow
	if len(kind) == 0 || s.u8()%5 == 0 {
		a = Allow{Method: s.pick(methodPool), PathPrefix: s.pick(prefixPool)}
	} else {
		base := kind[int(s.u8())%len(kind)]
		a = Allow{Method: base.Method, PathPrefix: base.PathPrefix}
		switch s.u8() % 4 {
		case 0:
			a.Method = s.pick(methodPool)
		case 1:
			if a.PathPrefix != "" {
				a.PathPrefix = a.PathPrefix[:len(a.PathPrefix)-1]
			}
		default:
			a.PathPrefix += s.pick(rowSuffixPool)
		}
		if base.Host != "" && s.u8()%2 == 0 {
			a.Host = base.Host
		}
	}
	if s.u8()%3 == 0 {
		a.Host = s.pick(hostPool)
	}
	return a
}

func genProfileCase(data []byte) profileCase {
	s := &src{b: data}
	k := Kind{Name: s.pick(kindNamePool)}
	k.Hosts = s.list(int(s.u8()%3), func() string { return s.pick(hostPool) })
	if s.u8()%5 == 0 {
		k.Hosts = nil
	}
	switch s.u8() % 3 {
	case 1:
		k.Headers = []string{}
	case 2:
		k.Headers = s.list(1+int(s.u8()%3), func() string { return s.pick(hdrPool) })
	}
	switch s.u8() % 4 {
	case 0:
	case 1:
		k.Ways = []string{}
	default:
		k.Ways = s.list(1+int(s.u8()%3), func() string { return s.pick(wayPool) })
	}
	if s.u8()%3 != 0 {
		k.Variables = s.list(int(s.u8()%3), func() string { return s.pick(variablePool) })
	}
	k.Allow = s.allow(6)
	if s.u8()%2 == 0 {
		k.MaxGrant = s.pick(durationPool)
	}
	if s.u8()%4 == 0 {
		k.PlaceholderPrefix = s.pick(phPool)
	}
	var profile []Allow
	switch s.u8() % 4 {
	case 0:
	case 1:
		profile = []Allow{}
	default:
		for n := 1 + int(s.u8()%3); n > 0; n-- {
			profile = append(profile, s.row(k.Allow))
		}
	}
	g := Grant{Secret: "PROFILE", Placeholder: s.pick(phPool)}
	value := s.pick(valuePool)
	r := &Request{ConnectHost: s.pick(hostPool), ConnectPort: s.port(), Method: s.pick(methodPool), Path: s.pick(pathPool), Headers: [][2]string{}}
	if len(k.Hosts) > 0 && s.u8()%3 != 0 {
		r.ConnectHost = k.Hosts[int(s.u8())%len(k.Hosts)]
	}
	if rows := append(append([]Allow{}, profile...), k.Allow...); len(rows) > 0 && s.u8()%3 != 0 {
		row := rows[int(s.u8())%len(rows)]
		r.Method, r.Path = row.Method, row.PathPrefix+s.pick(rowSuffixPool)
		if row.Host != "" && s.u8()%2 == 0 {
			r.ConnectHost = row.Host
		}
	}
	r.RawPath = s.rawPath(r.Path)
	r.SNI, r.HostHeader = r.ConnectHost, r.ConnectHost
	for n := int(s.u8() % 3); n > 0; n-- {
		r.Headers = append(r.Headers, [2]string{s.pick(hdrPool), s.headerValue(g, value)})
	}
	c := profileCase{Kind: k, Profile: profile, Grant: g, Value: value, Request: r}
	for n := int(s.u8() % 4); n > 0; n-- {
		switch s.u8() % 3 {
		case 0:
			c.Extra = append(c.Extra, s.pick(durationPool))
		case 1:
			c.Extra = append(c.Extra, s.pick(quotePool))
		default:
			c.Extra = append(c.Extra, s.text())
		}
	}
	return c
}

func withProfileOperations(c profileCase, data []byte) profileCase {
	if len(data) == 0 {
		return c
	}
	s := &src{b: data}
	operations := []string{"", OperationQuery, OperationLegionFullSuiteStatus, "other"}
	for i := range c.Kind.Allow {
		c.Kind.Allow[i].Operation = s.pick(operations)
	}
	for i := range c.Profile {
		c.Profile[i].Operation = s.pick(operations)
	}
	return c
}

// withExactRoutes is c with the kind's rows and the profile's redrawn by exactRow and its request
// pointed at one of the exact rows by exactRequest. It reads data again after its first byte, so
// a committed seed keeps what it means for genProfileCase.
func withExactRoutes(c profileCase, data []byte) profileCase {
	s := &src{b: data}
	s.u8()
	c.Kind.Allow = s.exactRows(c.Kind.Allow)
	c.Profile = s.exactRows(c.Profile)
	c.Request = s.exactRequest(c.Request, append(append([]Allow{}, c.Profile...), c.Kind.Allow...))
	return c
}

func operationProbes() []probe {
	path := "/graphql"
	unrestricted := Allow{Method: "POST", PathPrefix: path}
	query := Allow{Method: "POST", PathPrefix: path, Operation: OperationQuery}
	status := Allow{Method: "POST", PathPrefix: LegionFullSuiteStatusPrefix, Operation: OperationLegionFullSuiteStatus}
	var probes []probe
	for _, a := range []Allow{unrestricted, query, status, {Method: "GET", PathPrefix: path, Operation: OperationQuery},
		{Method: "POST", PathPrefix: path, Operation: OperationLegionFullSuiteStatus}, {Operation: "unknown"}} {
		probes = append(probes, probeCheckRow(a), probeCheckKind(Kind{Ways: []string{WaySwap}, Allow: []Allow{a}}))
	}
	probes = append(probes, probeCovers([]Allow{query}, unrestricted), probeCovers([]Allow{unrestricted}, query))
	for _, rows := range [][]Allow{{query, unrestricted, query}, {unrestricted, query, query}, {query}, nil, {}} {
		k := Kind{Name: "example", Hosts: []string{"example.com"}, Allow: rows, MaxGrant: "60m"}
		rules := Rules{Kinds: []Kind{k}, Names: []Binding{{Name: "PROFILE", Kind: k.Name, Allow: []Allow{query}}}}
		probes = append(probes, probeCanonicalScope(k),
			probeOperation(rules, Grant{Secret: "PROFILE"}, &Request{ConnectHost: "example.com", Method: "POST", Path: path, Headers: [][2]string{}}))
	}
	return probes
}

// profileRules binds the case's profile to its kind, as the policy load does: one binding of
// the profile's name under the kind, with the profile's allow, and one of the kind alone.
func (c profileCase) profileRules() Rules {
	return Rules{Kinds: []Kind{c.Kind}, Names: []Binding{
		{Name: "PROFILE", Kind: c.Kind.Name, Way: WaySwap, Allow: c.Profile},
		{Name: "KIND", Kind: c.Kind.Name, Way: WaySwap},
	}}
}

func profileProbes(c profileCase) []probe {
	k := c.Kind
	rules := c.profileRules()
	kindAlone := Grant{Secret: "KIND", Placeholder: c.Grant.Placeholder}
	probes := []probe{
		probeCheckKind(k), probeHeaderNames(k), probeAllowHosts(k.Allow), probeAllowHosts(c.Profile),
		probeOutside(k.Allow, c.Profile), probeOutside(nil, c.Profile), probeParseDuration(k.MaxGrant),
		probeValidate(rules), probeLookup(rules, c.Grant.Secret), probeKind(rules, k.Name),
		probeKindOf(rules, rules.Lookup(c.Grant.Secret)), probeHostsOf(rules, c.Grant.Secret),
		probeAdmit(rules, c.Grant, c.Request), probeAdmit(rules, kindAlone, c.Request),
		probeDecide(rules, c.Grant, c.Value, c.Request), probeRewrite(rules, c.Grant, c.Value, c.Request),
		probeSwapForScan(k, c.Grant.Placeholder, c.Request), probeHostBound(k.Hosts, c.Request.ConnectHost),
		probeQuote(k.Name), probeQuote(k.MaxGrant),
		probeCanonicalScope(k), probeOperation(rules, c.Grant, c.Request), probePathUnder("/", c.Request),
	}
	for _, row := range c.Profile {
		probes = append(probes, probeCovers(k.Allow, row), probeCovers(nil, row), probeCheckRow(row), probePathUnder(row.PathPrefix, c.Request))
	}
	probes = append(probes, probeRowOrders(append(append([]Allow{}, c.Profile...), k.Allow...))...)
	for _, h := range k.Hosts {
		probes = append(probes, probeHostShapeOK(h))
	}
	for _, v := range k.Variables {
		probes = append(probes, probeQuote(v), probeShellName(v))
	}
	for _, x := range c.Extra {
		probes = append(probes, probeParseDuration(x), probeQuote(x))
	}
	return probes
}

func FuzzKindProfiles(f *testing.F) {
	if !airlockCopy.Available() {
		f.Skip(skipNoModel)
	}
	airlockCopy.Compare(f, operationProbes())
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		c := genProfileCase(data)
		airlockCopy.Compare(t, profileProbes(c))
		c = withProfileOperations(c, data)
		airlockCopy.Compare(t, profileProbes(c))
		airlockCopy.Compare(t, profileProbes(withExactRoutes(c, data)))
	})
}

// fixedSeeds and fixedCases are the comparison's fixed seeds and how many byte strings each draws
// for each generator; the manifest's ci depth names the same, and leanwire.FixedSeeds reads the
// pipeline's overrides.
var (
	fixedSeeds = []uint64{0x6751, 0xa1e0c4, 0x5eed}
	fixedCases = 4000
)

// fixedGenerators is each comparison TestAirlockAgreesOnFixedSeeds makes of one byte string.
var fixedGenerators = []struct {
	name    string
	compare func(t *testing.T, data []byte)
}{
	{"ordinary", func(t *testing.T, data []byte) { compare(t, genCase(data)) }},
	{"exact routes", func(t *testing.T, data []byte) { compare(t, exactCase(genCase(data), data)) }},
	{"profiles", func(t *testing.T, data []byte) { airlockCopy.Compare(t, profileProbes(genProfileCase(data))) }},
	{"profile operations", func(t *testing.T, data []byte) {
		airlockCopy.Compare(t, profileProbes(withProfileOperations(genProfileCase(data), data)))
	}},
	{"profile exact routes", func(t *testing.T, data []byte) {
		airlockCopy.Compare(t, profileProbes(withExactRoutes(withProfileOperations(genProfileCase(data), data), data)))
	}},
}

// wantFixedGenerators names the generators TestAirlockAgreesOnFixedSeeds must count in full, so
// a generator dropped from fixedGenerators fails it.
var wantFixedGenerators = []string{"ordinary", "exact routes", "profiles", "profile operations", "profile exact routes"}

// TestAirlockAgreesOnFixedSeeds compares the two sides on every case FuzzAirlock's and
// FuzzKindProfiles' generators make of the fixed seeds' byte strings, and counts the completed
// comparisons of each seed and generator.
func TestAirlockAgreesOnFixedSeeds(t *testing.T) {
	if !airlockCopy.Available() {
		t.Skip(skipNoModel)
	}
	seeds, cases := leanwire.FixedSeeds(t, fixedSeeds, fixedCases)
	counts := map[uint64]map[string]int{}
	for _, seed := range seeds {
		counts[seed] = map[string]int{}
		for _, data := range leanwire.FixedInputs(seed, cases) {
			for _, g := range fixedGenerators {
				g.compare(t, data)
				counts[seed][g.name]++
			}
		}
	}
	total := 0
	for _, name := range wantFixedGenerators {
		for _, seed := range seeds {
			if n := counts[seed][name]; cases == 0 || n != cases {
				t.Fatalf("seed %d: the %s generator compared %d cases, want %d", seed, name, n, cases)
			}
			t.Logf("seed %d: %s: %d comparisons", seed, name, counts[seed][name])
			total += cases
		}
		t.Logf("%s: %d comparisons", name, cases*len(seeds))
	}
	t.Logf("compared %d cases from %d seeds", total, len(seeds))
}
