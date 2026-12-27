package alertrules_test

import (
	"bytes"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/alertrules"
)

var update = flag.Bool("update", false, "write ../alerts/delivery.rules.rendered.yaml from a fresh render of ../alerts/delivery.rules.yaml with its production values")

var (
	rulesFile    = filepath.Join("..", "alerts", "delivery.rules.yaml")
	renderedFile = filepath.Join("..", "alerts", "delivery.rules.rendered.yaml")
)

const twoRules = `rules:
  - name: first
    summary: The first rule's series passed its bounds.
    expr: sum(first_total) > ${count} and sum(first_total) < ${ceiling}
    for: 5m
    params:
      count:
        value: 10
        reason: Ten is the first rule's floor.
      ceiling:
        value: 1000
        reason: A thousand is the first rule's ceiling.
  - name: second
    summary: The second rule's series passed its bound.
    expr: max(second_seconds) > ${count}
    for: 0s
    params:
      count:
        value: 2.5
        reason: Two and a half seconds is the second rule's bound.
`

const dollarRule = `rules:
  - name: hosts
    summary: More hosts answered than the bound allows.
    expr: 'count(label_replace(up{job=~"envoy-.*$"}, "host", "$1", "instance", "(.*):.*")) > ${count}'
    for: 0s
    params:
      count:
        value: 3
        reason: Three hosts is the bound.
`

func requireRender(t *testing.T, f alertrules.File, got alertrules.Group, exprs ...string) {
	t.Helper()
	if len(got.Rules) != len(f.Rules) || len(exprs) != len(f.Rules) {
		t.Fatalf("the render holds %d rules for the file's %d: %+v", len(got.Rules), len(f.Rules), got)
	}
	for i, r := range f.Rules {
		if got.Rules[i].Expr != exprs[i] {
			t.Errorf("rule %q renders the expression %q, and wants %q", r.Name, got.Rules[i].Expr, exprs[i])
		}
	}
}

func requireRefused(t *testing.T, err error, identifiers ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("accepted, and wanted a refusal naming %q", identifiers)
	}
	for _, identifier := range identifiers {
		if !strings.Contains(err.Error(), identifier) {
			t.Errorf("the refusal does not name %q:\n%v", identifier, err)
		}
	}
}

// A render replaces each placeholder by its parameter's production value, or by a caller's value
// for that parameter of that rule alone, keeps every other $ of an expression as it is, and refuses
// a placeholder or a caller's value that names no parameter of its rule.
func TestTheRenderSubstitutesEachParameterAndRefusesAnUnknownOne(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Parse([]byte(twoRules))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	t.Run("production values", func(t *testing.T) {
		t.Parallel()
		got, err := f.Render(nil)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		requireRender(t, f, got, "sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 2.5")
	})

	t.Run("a caller's value sets one rule's parameter", func(t *testing.T) {
		t.Parallel()
		got, err := f.Render(alertrules.Values{"second": {"count": 7}})
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		requireRender(t, f, got, "sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 7")
	})

	for _, row := range []struct {
		name        string
		values      alertrules.Values
		identifiers []string
	}{
		{"a rule the file does not have", alertrules.Values{"third": {"count": 1}}, []string{"third"}},
		{"a parameter no rule has", alertrules.Values{"first": {"floor": 1}}, []string{"floor", "first"}},
		{"another rule's parameter", alertrules.Values{"second": {"ceiling": 1}}, []string{"ceiling", "second"}},
	} {
		t.Run("refuses "+row.name, func(t *testing.T) {
			t.Parallel()
			_, err := f.Render(row.values)
			requireRefused(t, err, row.identifiers...)
		})
	}

	t.Run("refuses a placeholder that names no parameter", func(t *testing.T) {
		t.Parallel()
		_, err := alertrules.Parse([]byte(strings.Replace(twoRules, "< ${ceiling}", "< ${limit}", 1)))
		requireRefused(t, err, "limit", "first")
	})

	t.Run("keeps a regular expression's anchor and label_replace's $1", func(t *testing.T) {
		t.Parallel()
		hosts, err := alertrules.Parse([]byte(dollarRule))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		const kept = `count(label_replace(up{job=~"envoy-.*$"}, "host", "$1", "instance", "(.*):.*")) > `
		got, err := hosts.Render(nil)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		requireRender(t, hosts, got, kept+"3")
		got, err = hosts.Render(alertrules.Values{"hosts": {"count": 5}})
		if err != nil {
			t.Fatalf("render with count at 5: %v", err)
		}
		requireRender(t, hosts, got, kept+"5")
	})

	t.Run("refuses a placeholder that names no parameter beside the expression's own dollars", func(t *testing.T) {
		t.Parallel()
		_, err := alertrules.Parse([]byte(strings.Replace(dollarRule, "> ${count}", "> ${limit}", 1)))
		requireRefused(t, err, "limit", "hosts")
	})
}

// A parameter whose reason is missing, empty or blank is refused, naming the parameter and its rule.
func TestAParameterWithNoReasonIsRefused(t *testing.T) {
	t.Parallel()
	const reasonLine = "        reason: Ten is the first rule's floor.\n"
	for _, row := range []struct{ name, replacement string }{
		{"left out", ""},
		{"empty", "        reason: \"\"\n"},
		{"blank", "        reason: \"   \"\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := alertrules.Parse([]byte(strings.Replace(twoRules, reasonLine, row.replacement, 1)))
			requireRefused(t, err, "count", "first")
		})
	}
}

const hubRule = `hubs: [hub.example:4222]
rules:
  - name: silent
    summary: A hub's census was silent for longer than the bound.
    expr: time() - max by (hub) (census_seconds{hub="${hub}"}) > ${seconds} or absent(census_seconds{hub="${hub}"})
    for: 0s
    params:
      seconds:
        value: 900
        reason: Fifteen minutes is the bound.
  - name: fleet
    summary: The fleet's census passed its bound.
    expr: sum(census_total) > ${count}
    for: 0s
    params:
      count:
        value: 1
        reason: One is the fleet's bound.
`

// A rule whose expression names ${hub} is rendered once for each hub, the file's or a caller's, with
// that hub alone in it, and a rule that names none is rendered once. A rule on one hub with no hub to
// render for is refused, so an alert that a deployment names no hub for is never left out in silence.
func TestARuleOnOneHubIsRenderedForEachHub(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, file string) alertrules.File {
		t.Helper()
		f, err := alertrules.Parse([]byte(file))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		return f
	}
	silent := func(hub, seconds string) string {
		return `time() - max by (hub) (census_seconds{hub="` + hub + `"}) > ` + seconds + ` or absent(census_seconds{hub="` + hub + `"})`
	}
	for _, row := range []struct {
		name   string
		hubs   []string
		values alertrules.Values
		want   []string
	}{
		{"the file's hub", nil, nil, []string{silent("hub.example:4222", "900"), "sum(census_total) > 1"}},
		{"a caller's two hubs, at a caller's value", []string{"a.example:4222", "b.example:4222"}, alertrules.Values{"silent": {"seconds": 60}},
			[]string{silent("a.example:4222", "60"), silent("b.example:4222", "60"), "sum(census_total) > 1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := parse(t, hubRule)
			if row.hubs != nil {
				f.Hubs = row.hubs
			}
			got, err := f.Render(row.values)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			exprs := make([]string, len(got.Rules))
			for i, rule := range got.Rules {
				exprs[i] = rule.Expr
			}
			if !slices.Equal(exprs, row.want) {
				t.Errorf("the render holds the expressions\n%s\nwant\n%s", strings.Join(exprs, "\n"), strings.Join(row.want, "\n"))
			}
		})
	}
	for _, row := range []struct {
		name        string
		hubs        []string
		identifiers []string
	}{
		{"no hub", []string{}, []string{"silent", "${hub}"}},
		{"an empty hub", []string{""}, []string{`""`}},
		{"a hub that ends its matcher", []string{`a.example"} or up{x="`}, []string{"a.example"}},
		{"one hub twice", []string{"a.example:4222", "a.example:4222"}, []string{"a.example:4222"}},
	} {
		t.Run("refuses "+row.name, func(t *testing.T) {
			t.Parallel()
			f := parse(t, hubRule)
			f.Hubs = row.hubs
			_, err := f.Render(nil)
			requireRefused(t, err, row.identifiers...)
		})
	}
	t.Run("refuses a file that lists no hub", func(t *testing.T) {
		t.Parallel()
		_, err := alertrules.Parse([]byte(strings.Replace(hubRule, "hubs: [hub.example:4222]\n", "", 1)))
		requireRefused(t, err, "silent", "${hub}")
	})
}

// A parameter that no placeholder of its rule's expression uses is refused, even when another
// rule's expression uses a parameter of that name.
func TestAParameterNoPlaceholderUsesIsRefused(t *testing.T) {
	t.Parallel()
	_, err := alertrules.Parse([]byte(strings.Replace(twoRules, "max(second_seconds) > ${count}", "max(second_seconds) > 2.5", 1)))
	requireRefused(t, err, "count", "second")
}

// A rule's optional owner renders as its `owner` annotation beside `summary`; a rule with none
// renders `summary` alone, and an owner that is present but blank is refused, naming its rule.
func TestTheRenderWritesTheOwnerAnnotation(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"marks", "infra-ops-7", "Marks", "a b"} {
		t.Run(owner, func(t *testing.T) {
			owned := strings.Replace(twoRules, "    for: 5m\n", "    for: 5m\n    owner: "+owner+"\n", 1)
			f, err := alertrules.Parse([]byte(owned))
			if err != nil {
				t.Fatalf("parse a file whose first rule names an owner: %v", err)
			}
			group, err := f.Render(nil)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			want := []map[string]string{
				{"summary": "The first rule's series passed its bounds.", "owner": owner},
				{"summary": "The second rule's series passed its bound."},
			}
			if len(group.Rules) != len(want) {
				t.Fatalf("the render holds %d rules, and wants %d", len(group.Rules), len(want))
			}
			for i, rule := range group.Rules {
				if !maps.Equal(rule.Annotations, want[i]) {
					t.Errorf("rule %q renders the annotations %v, and wants %v", rule.Alert, rule.Annotations, want[i])
				}
			}
			written, err := group.Marshal()
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			first, second := bytes.Index(written, []byte("alert: first\n")), bytes.Index(written, []byte("alert: second\n"))
			at := bytes.Index(written, []byte("owner: "+owner+"\n"))
			if first < 0 || second < 0 || at < first || at > second || bytes.Count(written, []byte("owner:")) != 1 {
				t.Errorf("the rules file does not write the owner annotation %q in the first rule alone:\n%s", owner, written)
			}
		})
	}
	for _, blank := range []string{`""`, `"  "`} {
		_, err := alertrules.Parse([]byte(strings.Replace(twoRules, "    for: 0s\n", "    for: 0s\n    owner: "+blank+"\n", 1)))
		requireRefused(t, err, "second", "owner")
	}
}

// A file outside the schema is refused, naming what is wrong: a key the schema does not have, a
// field left out, a value left out, two rules of one name, and a file with no rule.
func TestAFileOutsideTheSchemaIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, file  string
		identifiers []string
	}{
		{"a key the schema does not have", strings.Replace(twoRules, "    for: 5m\n", "    for: 5m\n    severity: page\n", 1), []string{"severity"}},
		{"a field left out", strings.Replace(twoRules, "    for: 5m\n", "", 1), []string{"first", "for"}},
		{"a value left out", strings.Replace(twoRules, "        value: 10\n", "", 1), []string{"count", "first"}},
		{"two rules of one name", strings.Replace(twoRules, "name: second", "name: first", 1), []string{"first"}},
		{"no rule", "rules: []\n", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := alertrules.Parse([]byte(row.file))
			requireRefused(t, err, row.identifiers...)
		})
	}
}

// A rules file is one YAML document: a second document after it, or content after it that does not
// parse, is refused rather than dropped, and one document with its own start and end markers reads
// as the same file without them.
func TestAFileOfMoreThanOneDocumentIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, file string }{
		{"a second document", twoRules + "---\nrules: []\n"},
		{"content after the document that does not parse", twoRules + "---\n: : [\n"},
	} {
		t.Run("refuses "+row.name, func(t *testing.T) {
			t.Parallel()
			_, err := alertrules.Parse([]byte(row.file))
			requireRefused(t, err)
		})
	}
	t.Run("reads one document with its markers", func(t *testing.T) {
		t.Parallel()
		f, err := alertrules.Parse([]byte("---\n" + twoRules + "...\n"))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got, err := f.Render(nil)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		requireRender(t, f, got, "sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 2.5")
	})
}

// The committed render of the rules file, delivery.rules.rendered.yaml, is byte for byte a fresh
// render with the production values, so a change to the rules file that does not commit its render
// fails here. With -update the test writes the committed render instead.
func TestTheCommittedRenderIsAFreshRender(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Load(rulesFile)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	g, err := f.Render(nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	fresh, err := g.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if *update {
		if err := os.WriteFile(renderedFile, fresh, 0o644); err != nil {
			t.Fatalf("write %s: %v", renderedFile, err)
		}
		return
	}
	committed, err := os.ReadFile(renderedFile)
	if err != nil {
		t.Fatalf("read %s (go test -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/ -update writes it, from packages/envoy): %v", renderedFile, err)
	}
	if !bytes.Equal(committed, fresh) {
		t.Fatalf("%s is not a fresh render of %s: commit the render with the change (go test -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/ -update writes it, from packages/envoy)\n--- committed\n%s--- fresh\n%s",
			renderedFile, rulesFile, committed, fresh)
	}
}
