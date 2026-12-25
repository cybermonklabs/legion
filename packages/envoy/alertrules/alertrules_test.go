package alertrules_test

import (
	"bytes"
	"flag"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/alertrules"
)

var update = flag.Bool("update", false, "write ../alerts/delivery.rules.rendered.yaml and ../alerts/delivery.rules.test-stack.yaml from fresh renders of ../alerts/delivery.rules.yaml with its production values, and envoy_marks_fanout_lag's generated groups of ../alerts/delivery.rules.test.yaml")

var (
	rulesFile     = filepath.Join("..", "alerts", "delivery.rules.yaml")
	renderedFile  = filepath.Join("..", "alerts", "delivery.rules.rendered.yaml")
	testStackFile = filepath.Join("..", "alerts", "delivery.rules.test-stack.yaml")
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

// A Values entry for a rule's for renders that duration, in seconds, in place of the file's, beside
// the rule's thresholds, and a rule with no such entry renders the file's for. A for that is
// negative, not a number, infinite or finer than a millisecond is refused, naming its rule, and so
// is a parameter named for, the key that sets a rule's for.
func TestTheRenderTakesEachRulesFor(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Parse([]byte(twoRules))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, row := range []struct {
		name   string
		values alertrules.Values
		fors   []string
		exprs  []string
	}{
		{"no entry renders each rule's committed for", nil, []string{"5m", "0s"}, []string{"sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 2.5"}},
		{"30 seconds for the first rule", alertrules.Values{"first": {alertrules.For: 30}}, []string{"30s", "0s"}, []string{"sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 2.5"}},
		{"an hour for the second rule beside its threshold", alertrules.Values{"second": {alertrules.For: 3600, "count": 7}}, []string{"5m", "1h"}, []string{"sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 7"}},
		{"hours, minutes, seconds and milliseconds", alertrules.Values{"first": {alertrules.For: 3723.5}}, []string{"1h2m3s500ms", "0s"}, []string{"sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 2.5"}},
		{"zero", alertrules.Values{"first": {alertrules.For: 0}}, []string{"0s", "0s"}, []string{"sum(first_total) > 10 and sum(first_total) < 1000", "max(second_seconds) > 2.5"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := f.Render(row.values)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			requireRender(t, f, got, row.exprs...)
			for i, r := range got.Rules {
				if r.For != row.fors[i] {
					t.Errorf("rule %q renders the for %q, and wants %q", r.Alert, r.For, row.fors[i])
				}
			}
			written, err := got.Marshal()
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if want := "for: " + row.fors[0] + "\n"; !bytes.Contains(written, []byte(want)) {
				t.Errorf("the rules file does not write %q:\n%s", want, written)
			}
		})
	}
	for _, row := range []struct {
		name    string
		seconds float64
	}{
		{"a negative for", -30},
		{"a for that is not a number", math.NaN()},
		{"an infinite for", math.Inf(1)},
		{"a for finer than a millisecond", 0.0005},
	} {
		t.Run("refuses "+row.name, func(t *testing.T) {
			t.Parallel()
			_, err := f.Render(alertrules.Values{"first": {alertrules.For: row.seconds}})
			requireRefused(t, err, "first", "for", "whole number of milliseconds")
		})
	}
	t.Run("refuses a parameter named for", func(t *testing.T) {
		t.Parallel()
		_, err := alertrules.Parse([]byte(strings.NewReplacer("${ceiling}", "${for}", "      ceiling:\n", "      for:\n").Replace(twoRules)))
		requireRefused(t, err, `"for"`, "first", "alertrules.For")
	})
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

// Each committed render of the rules file is byte for byte a fresh render with the production
// values: delivery.rules.rendered.yaml with the stack placeholders as written, and
// delivery.rules.test-stack.yaml with the rule tests' fixed stack. A change to the rules file that
// does not commit both renders fails here. With -update the test writes them instead.
func TestTheCommittedRenderIsAFreshRender(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Load(rulesFile)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	production, err := f.Render(nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	stack, err := f.RenderForStack(nil, testStack)
	if err != nil {
		t.Fatalf("render for the test stack: %v", err)
	}
	for _, row := range []struct {
		path  string
		group alertrules.Group
	}{
		{renderedFile, production},
		{testStackFile, stack},
	} {
		fresh, err := row.group.Marshal()
		if err != nil {
			t.Fatalf("marshal %s: %v", row.path, err)
		}
		if *update {
			if err := os.WriteFile(row.path, fresh, 0o644); err != nil {
				t.Fatalf("write %s: %v", row.path, err)
			}
			continue
		}
		committed, err := os.ReadFile(row.path)
		if err != nil {
			t.Fatalf("read %s (go test -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/ -update writes it, from packages/envoy): %v", row.path, err)
		}
		if !bytes.Equal(committed, fresh) {
			t.Errorf("%s is not a fresh render of %s: commit the render with the change (go test -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/ -update writes it, from packages/envoy)\n--- committed\n%s--- fresh\n%s",
				row.path, rulesFile, committed, fresh)
		}
	}
}
