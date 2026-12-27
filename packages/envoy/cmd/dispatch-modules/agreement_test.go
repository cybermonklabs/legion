package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestCheckRulesAgreeWithTheNotes(t *testing.T) {
	t.Parallel()
	sources := checkFiles()
	sources[dispatchDir+"/access/access.go"] = "package access\n"
	sources[tables.WireRoot+"/asks/asks.go"] = "package asks\n"
	sources[fixtureBase] = ""
	root := writeRepo(t, moduleRepo(checkModules(), sources))
	mustWrite(t, root)
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	fsys := os.DirFS(root)
	set, err := tables.ReadModules(fsys)
	if err != nil {
		t.Fatal(err)
	}
	m, err := makeModel(repo, set)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := newPolicy(set, fsys, repo.modulePath)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &checker{repo: repo, fsys: fsys}
	files, imports := fixture.files(set, pol, nil)
	rules := fixture.decide(m.Rules, files)
	if len(fixture.failures) > 0 {
		t.Fatalf("the fixture fails before the comparison: %v", fixture.failures)
	}

	at := func(name string) int {
		i := slices.IndexFunc(rules, func(d *decided) bool { return d.rule.Name == name })
		if i < 0 {
			t.Fatalf("write makes no rule %s over the fixture", name)
		}
		return i
	}
	graph, wire := at(orderPrefix+"graph"), at(wireRule)
	decide := func(r rule) *decided { return fixture.decide([]rule{r}, files)[0] }
	with := func(i int, d *decided) []*decided {
		changed := slices.Clone(rules)
		changed[i] = d
		return changed
	}

	added := rules[graph].rule
	added.Name = orderPrefix + "extra"
	everyFile := rules[graph].rule
	everyFile.Files = slices.Clone(everyFile.Files)
	everyFile.Files[slices.Index(everyFile.Files, "!$test")] = "!**/*.go"
	effect := decide(everyFile)
	effect.rule = rules[graph].rule
	wider := rules[wire].rule
	wider.Allow = append(slices.Clone(wider.Allow), "k8s.io/")

	for _, tc := range []struct {
		name  string
		rules []*decided
		want  []string
	}{
		{name: "the rules that write makes", rules: rules},
		{name: "a rule dropped", rules: slices.Delete(slices.Clone(rules), graph, graph+1), want: []string{orderPrefix + "graph"}},
		{name: "a rule added", rules: append(slices.Clone(rules), decide(added)), want: []string{orderPrefix + "extra"}},
		{name: "a rule that matches no file, with its text unchanged", rules: with(graph, effect),
			want: []string{orderPrefix + "graph", dispatchDir + "/graphstore/graphstore.go", fixtureMod + "/cmd/dispatch "}},
		{name: "a rule that allows one more import", rules: with(wire, decide(wider)),
			want: []string{wireRule, tables.WireRoot + "/asks/asks.go", "k8s.io/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &checker{repo: repo, fsys: fsys}
			c.agreement(pol, tc.rules, files, imports)
			if tc.want == nil {
				if len(c.failures) > 0 {
					t.Errorf("the comparison fails for unchanged rules: %q", c.failures)
				}
				return
			}
			if len(c.failures) != 1 {
				t.Fatalf("the comparison gives %q; want one failure", c.failures)
			}
			for _, want := range tc.want {
				if !strings.Contains(c.failures[0], want) {
					t.Errorf("the comparison gives %q; want it to name %q", c.failures[0], want)
				}
			}
		})
	}
}
