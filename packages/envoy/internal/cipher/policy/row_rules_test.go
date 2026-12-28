package policy

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

const (
	rulesApp   = "RULES_APP"
	rulesMoved = "RULES_MOVED"
	rulesStays = "RULES_STAYS"
	rulesPlain = "RULES_PLAIN_TOKEN"
	rulesHost  = "api.github.com"
	rulesGit   = "codeload.github.com"
	rulesRead  = "/repos/acme/widgets/"
)

// rulesGitHub is the scope every entry of a GitHub App carries here, so the file's parser reads
// the entry rather than refusing it for its block.
const rulesGitHub = `"github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}`

// rulesFile is a profiles file that declares no kinds, which is what every deployment's file was
// before the kinds: each entry's proxy block becomes a kind of its own, named for the entry
// (policyrev.PrivateKindName). moved is the block of the entry whose profile the policy store now
// serves from a row, and "" leaves that entry out of the file.
func rulesFile(t *testing.T, moved string) Profiles {
	t.Helper()
	entries := []string{`{"name": "` + rulesStays + `", "source": "` + rulesPlain + `", ` +
		`"proxy": {"hosts": ["` + rulesHost + `"], "headers": ["Authorization"]}}`}
	if moved != "" {
		entries = append([]string{`{"name": "` + rulesMoved + `", "source": "` + rulesApp + `", ` + rulesGitHub + `, "proxy": ` + moved + `}`}, entries...)
	}
	file := `{"profiles": [` + entries[0]
	for _, entry := range entries[1:] {
		file += ", " + entry
	}
	profiles, err := ParseProfiles([]byte(file + `]}`))
	if err != nil {
		t.Fatalf("the fixture file is refused: %v", err)
	}
	return profiles
}

// rulesRowKind is the kind the moved profile's row carries: one host and one allowed read, which
// is narrower than the widened file entry below in both.
func rulesRowKind(t *testing.T) proxyrules.Kind {
	t.Helper()
	return proxyrules.Kind{
		Name: policyrev.PrivateKindName(rulesMoved), Hosts: []string{rulesHost}, Headers: []string{"authorization"},
		Variables: []string{}, Ways: []string{proxyrules.WayMint}, Allow: []proxyrules.Allow{{Method: "GET", PathPrefix: rulesRead}},
	}
}

// rulesRow is the profile row of the moved name, holding that kind whole.
func rulesRow(t *testing.T) policyrev.ProfileRow {
	t.Helper()
	kind := rulesRowKind(t)
	private, err := policyrev.EncodePrivateKind(kind)
	if err != nil {
		t.Fatalf("encode the row's own kind: %v", err)
	}
	return policyrev.ProfileRow{
		Name: rulesMoved, Credential: rulesApp, ProxyKind: kind.Name, PrivateKind: private,
		GitHub: json.RawMessage(`{"accounts": ["acme"], "permissions": {"metadata": "read"}}`),
	}
}

// rulesServed is the set's secrets as serveFromRows leaves them: the moved name served from its
// row, behind the row's own kind, and the unmoved entry served by the file as before.
func rulesServed(t *testing.T) map[string]Secret {
	t.Helper()
	return map[string]Secret{
		rulesMoved: {Name: rulesMoved, Source: rulesApp, Proxy: rulesRowKind(t).Name, Way: proxyrules.WayMint},
		rulesStays: {Name: rulesStays, Source: rulesPlain, Proxy: policyrev.PrivateKindName(rulesStays), Way: proxyrules.WaySwap},
	}
}

// kindsNamed is every kind of name in rules, so a test can say that two of one name are there,
// which is the fault an order alone hides.
func kindsNamed(rules proxyrules.Rules, name string) []proxyrules.Kind {
	var held []proxyrules.Kind
	for _, kind := range rules.Kinds {
		if kind.Name == name {
			held = append(held, kind)
		}
	}
	return held
}

// servedKind reads the kind of name as the proxy reads it: its binding, and the kind that binding
// names (proxyrules.Rules.KindOf), which is what decides where the credential may go.
func servedKind(t *testing.T, rules proxyrules.Rules, name string) (*proxyrules.Binding, *proxyrules.Kind) {
	t.Helper()
	binding := rules.Lookup(name)
	if binding == nil {
		t.Fatalf("the rules bind %s to nothing; a served profile keeps its binding", name)
	}
	return binding, rules.KindOf(binding)
}

// TestRowRulesComeFromTheRowAlone holds the set's proxy rules to one statement: for a name the
// policy store serves from a profile row, nothing in them comes from the profiles file. A file
// entry left beside its row, unchanged or widened, decides nothing about where that credential goes,
// and no second kind of its name is there for an order to choose between. Everything else the file
// gives stays as it was. So does a capability that the file gives the name of a row: the broker mints
// it, and the row is then the one that serves nobody.
func TestRowRulesComeFromTheRowAlone(t *testing.T) {
	t.Parallel()
	row := rulesRow(t)
	rows := map[string]policyrev.ProfileRow{rulesMoved: row}
	own := rulesRowKind(t)
	private := []proxyrules.Kind{own}
	narrow := `{"hosts": ["` + rulesHost + `"], "headers": ["Authorization"], "allow": [{"method": "GET", "pathPrefix": "` + rulesRead + `"}]}`
	// The same entry widened in both the ways a file can widen one: another host, and no allow,
	// which is any method and path.
	wide := `{"hosts": ["` + rulesHost + `", "` + rulesGit + `"], "headers": ["Authorization"]}`

	for _, c := range []struct {
		what  string
		entry string
	}{
		{"the entry is still in the file, unchanged", narrow},
		{"the entry is still in the file and wider than the row", wide},
		{"the entry is gone from the file", ""},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			file := rulesFile(t, c.entry)
			rules := rowRules(file, rulesServed(t), rows, private)
			held := kindsNamed(rules, own.Name)
			if len(held) != 1 {
				t.Fatalf("%s: the rules hold %d kinds named %s; want exactly one, so no order decides which", c.what, len(held), own.Name)
			}
			if !reflect.DeepEqual(held[0], own) {
				t.Fatalf("%s: the kind %s is %+v; want the row's own %+v", c.what, own.Name, held[0], own)
			}
			binding, kind := servedKind(t, rules, rulesMoved)
			if kind == nil || !reflect.DeepEqual(*kind, own) {
				t.Fatalf("%s: %s is bound to %+v; want the row's own kind", c.what, rulesMoved, kind)
			}
			if binding.Way != proxyrules.WayMint || binding.Inline != nil {
				t.Fatalf("%s: %s is bound %+v; want the row's way %s and no inline kind", c.what, rulesMoved, *binding, proxyrules.WayMint)
			}
			if !slices.Equal(kind.Hosts, []string{rulesHost}) || len(kind.Allow) != 1 {
				t.Fatalf("%s: %s may go to %v under the allow %v; want the row's one host and its one allowed read", c.what, rulesMoved, kind.Hosts, kind.Allow)
			}
		})
	}

	t.Run("the entry is rewritten as a dpop block", func(t *testing.T) {
		t.Parallel()
		// A dpop block makes the name a capability's, which the broker mints and holds itself, so it
		// names no source and no scope (profileEntry.checkMinted) and the fixture carries neither.
		// The load then serves the row to nobody and gives it no kind, and the one binding of the name
		// is the capability's.
		dpop := `{"profiles": [{"name": "` + rulesMoved + `", ` +
			`"proxy": {"kind": "dpop", "hosts": ["` + rulesHost + `"], "headers": ["Authorization"]}}]}`
		file, err := ParseProfiles([]byte(dpop))
		if err != nil {
			t.Fatalf("the dpop fixture is refused: %v", err)
		}
		capability := file.fileRules.Lookup(rulesMoved)
		if capability == nil {
			t.Fatalf("the dpop fixture writes no binding for %s, so this case tests nothing", rulesMoved)
		}
		if bound := rowRules(file, nil, rows, nil).Names; len(bound) != 1 || !reflect.DeepEqual(bound[0], *capability) {
			t.Fatalf("the rules bind %+v; want the capability's own binding alone, %+v, since no row takes its name", bound, *capability)
		}
	})

	t.Run("the file's other entries and kinds are untouched", func(t *testing.T) {
		t.Parallel()
		file := rulesFile(t, narrow)
		rules := rowRules(file, rulesServed(t), rows, private)
		stays := policyrev.PrivateKindName(rulesStays)
		if held := kindsNamed(rules, stays); len(held) != 1 {
			t.Fatalf("the rules hold %d kinds named %s; the entry that did not move keeps its block's kind", len(held), stays)
		}
		binding, kind := servedKind(t, rules, rulesStays)
		if kind == nil || !slices.Equal(kind.Hosts, []string{rulesHost}) || binding.Way != proxyrules.WaySwap {
			t.Fatalf("%s is bound %+v to %+v; want the file's own kind and way, unchanged by the move of another name", rulesStays, *binding, kind)
		}

		declared, err := ParseProfiles([]byte(`{"profiles": [], "kinds": [{"name": "plain", "hosts": ["` + rulesHost + `"], "headers": ["Authorization"], "ways": ["swap"]}]}`))
		if err != nil {
			t.Fatalf("the declared-kind fixture is refused: %v", err)
		}
		tagged := map[string]Secret{rulesPlain: {Name: rulesPlain, Source: rulesPlain, Proxy: "plain", Way: proxyrules.WaySwap}}
		withRow := rowRules(declared, tagged, rows, private)
		if held := kindsNamed(withRow, "plain"); len(held) != 1 {
			t.Fatalf("the rules hold %d kinds named plain; a kind the file declares is the deployment's and no move touches it", len(held))
		}
		if _, kind := servedKind(t, withRow, rulesPlain); kind == nil || kind.Name != "plain" {
			t.Fatalf("%s is bound to %+v; want the declared kind it is tagged with", rulesPlain, kind)
		}
	})

	t.Run("the row cannot be read, so nothing serves the name", func(t *testing.T) {
		t.Parallel()
		// serveFromRows refuses such a row (ReasonProfileRowUnreadable) and serves the name to
		// nobody, so it reaches here with its row listed, no served secret and no kind of its
		// own. The file's entry must not step in: a name whose policy the store holds and this
		// broker cannot read is served by nobody, not by the file it replaced.
		file := rulesFile(t, narrow)
		served := rulesServed(t)
		delete(served, rulesMoved)
		rules := rowRules(file, served, rows, nil)
		if held := kindsNamed(rules, own.Name); len(held) != 0 {
			t.Fatalf("the rules hold %d kinds named %s for a row nothing serves; want none, the file's included", len(held), own.Name)
		}
		if binding := rules.Lookup(rulesMoved); binding != nil {
			t.Fatalf("the rules bind %s to %+v for a row nothing serves; want no binding at all", rulesMoved, *binding)
		}
	})
}
