package config

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// requiredBy is the vocabulary a descriptor's RequiredBy is held to, the Dispatch settings table's
// (packages/envoy/cmd/dispatch/settings.go) and the one its generator already enforces.
var requiredBy = regexp.MustCompile(`^(yes|no|when .+)$`)

// keyName is the shape of a key's own name, the last part of the path an operator writes it
// under. Every name the key table holds is lowercase snake_case; the pattern accepts a capital
// as well, which no row uses, so it refuses only a name that is no key name at all.
var keyName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// The key table is the whole of the loader's top-level dispatch, and every nested key name the
// loader accepts carries a line of its own (describedMembers, the loader's one reader of a
// mapping). This is what makes "a key with no description fails the build" true: a description
// left empty, a RequiredBy outside the vocabulary, a row with no reader, a descriptor naming a key
// the loader classifies rather than dispatches, and a key named twice each fail here.
func TestNoKeyBypassesTheKeyTable(t *testing.T) {
	described := map[string]bool{}
	for _, row := range topLevelKeys {
		if described[row.Name] {
			t.Errorf("%s is in the key table twice", row.Name)
		}
		described[row.Name] = true
		checkDescriptor(t, row.Name, row.Name, row.RequiredBy, row.Description)
		if row.Read == nil {
			t.Errorf("%s: no Read, so the loader dispatches the key to nothing", row.Name)
		}
		// A positive-integer key resolves into one field of the configuration, and its default
		// is the number the table renders its line from.
		if p := row.Positive; p != nil {
			if (p.Duration == nil) == (p.Count == nil) {
				t.Errorf("%s names a Positive naming neither one duration field nor one count field", row.Name)
			}
			if p.Value <= 0 {
				t.Errorf("%s names the positive default %d", row.Name, p.Value)
			}
		}
		// A key the loader classifies is a key it does not dispatch: it is refused, or accepted
		// and read for nothing, so a row for it would describe a key no value reaches.
		for _, class := range []struct {
			name string
			why  map[string]string
		}{{"tossed", tossedKeys}, {"a migration refusal", migrationKeys}, {"warned", warnedKeys}} {
			if _, held := class.why[row.Name]; held {
				t.Errorf("%s is in the key table and is %s: the loader does not dispatch it", row.Name, class.name)
			}
		}
	}

	checkNestedKeys(t, described)
}

// checkDescriptor holds one row, top-level or nested, to the vocabulary and to one line of prose.
// label is the key as an operator writes it, which a failure names; name is the key's own last
// part, which carries the shape.
func checkDescriptor(t *testing.T, label, name, required, description string) {
	t.Helper()
	if !keyName.MatchString(name) {
		t.Errorf("%q is no configuration key name", label)
	}
	if !requiredBy.MatchString(required) {
		t.Errorf("%s: RequiredBy %q, want yes, no, or when <condition>", label, required)
	}
	if description == "" || strings.Contains(description, "\n") {
		t.Errorf("%s: Description %q, want one line", label, description)
	}
}

// checkNestedKeys holds the nested half of the table: every group belongs to a top-level key, and
// every member carries a line. It holds groups, not
// mappings: describedMembers reads a mapping against the one group its site names, so a name
// described under one group never stands in for the same name under another, and every mapping
// read against one group shares that group's lines. readObjectSource's one site reads an item of
// the `items` of every Secret and ConfigMap source, a volume's own and a projected one's alike,
// against `secret.items[]`, so this holds the lines of those four mappings' items once, there.
func checkNestedKeys(t *testing.T, described map[string]bool) {
	t.Helper()
	for _, group := range nestedKeys {
		if !described[group.topLevel()] {
			t.Errorf("the nestedKeys group %s belongs to %s, which is no top-level key", group.Path, group.topLevel())
		}
		seen := map[string]bool{}
		for _, member := range group.Members {
			if seen[member.Name] {
				t.Errorf("%s names %s twice", group.Path, member.Name)
			}
			seen[member.Name] = true
			checkDescriptor(t, group.Path+"."+member.Name, member.Name, member.RequiredBy, member.Description)
		}
	}
}

// The reference prints every top-level key whole, and under each the nested keys of the mapping
// that carries their lines, so the reference never carries a key with no description.
func TestConfigReferenceCarriesEveryDescribedKey(t *testing.T) {
	entries := ConfigReference()
	if len(entries) != len(topLevelKeys) {
		t.Fatalf("the reference holds %d entries, want one per top-level key (%d)", len(entries), len(topLevelKeys))
	}
	for index, entry := range entries {
		row := topLevelKeys[index]
		if entry.Name != row.Name || entry.Required != row.RequiredBy || entry.Description != row.Description || entry.Default != row.Default {
			t.Errorf("entry %d is %+v, want the table's %+v", index, entry, row)
		}
	}
	for _, entry := range entries {
		for _, key := range entry.Nested {
			group, described := nestedByPath[key.Path]
			if !described {
				t.Errorf("the reference carries %s.%s, whose mapping no nestedKeys group describes", key.Path, key.Name)
				continue
			}
			if !slices.ContainsFunc(group.Members, func(m member) bool {
				return m.Name == key.Name && m.Description == key.Description && m.Description != ""
			}) {
				t.Errorf("the reference carries %s.%s with no line of its mapping's own", key.Path, key.Name)
			}
		}
	}
	for _, group := range nestedKeys {
		index := slices.IndexFunc(entries, func(e ConfigKey) bool { return e.Name == group.topLevel() })
		if index < 0 {
			t.Fatalf("no reference entry for %s", group.topLevel())
		}
		for _, member := range group.Members {
			if !slices.ContainsFunc(entries[index].Nested, func(k ConfigNestedKey) bool {
				return k.Path == group.Path && k.Name == member.Name
			}) {
				t.Errorf("the reference leaves out %s.%s", group.Path, member.Name)
			}
		}
	}
}

// Every nested entry's path begins with the top-level key it is printed under, so a generator can
// render one table per key with no further parsing.
func TestConfigReferenceNestsEveryKeyUnderItsOwn(t *testing.T) {
	for _, entry := range ConfigReference() {
		for _, key := range entry.Nested {
			if key.Path != entry.Name && !strings.HasPrefix(key.Path, entry.Name+".") && !strings.HasPrefix(key.Path, entry.Name+"[") {
				t.Errorf("%s is printed under %s", key.Path+"."+key.Name, entry.Name)
			}
		}
	}
}
