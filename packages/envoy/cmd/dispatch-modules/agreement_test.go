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
	sources[dispatchDir+"/asks/asks.go"] = "package asks\n\nimport _ \"example.org/held/piece\"\n"
	sources[tables.EnvoyTree+"/internal/unclaimed/u.go"] = "package unclaimed\n"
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
	graph, wire, lib, libEnvoy := at(orderPrefix+"graph"), at(wireRule), at(orderPrefix+"lib"), at(libEnvoyRule)
	decide := func(r rule) *decided { return fixture.decide([]rule{r}, files)[0] }
	with := func(i int, d *decided) []*decided {
		changed := slices.Clone(rules)
		changed[i] = d
		return changed
	}

	added := rules[graph].rule
	added.Name = orderPrefix + "extra"
	replaced := func(entries []string, from, to string) []string {
		entries = slices.Clone(entries)
		entries[slices.Index(entries, from)] = to
		return entries
	}
	compiledAs := func(i int, r rule) []*decided {
		d := decide(r)
		d.rule = rules[i].rule
		return with(i, d)
	}
	everyFile := rules[graph].rule
	everyFile.Files = replaced(everyFile.Files, "!$test", "!**/*.go")
	allowing := func(i int, entry string) rule {
		r := rules[i].rule
		r.Allow = append(slices.Clone(r.Allow), entry)
		return r
	}
	lessPgx := rules[lib].rule
	lessPgx.Deny = replaced(lessPgx.Deny, "github.com/jackc/pgx/", "github.com/jackc/pgx/v5")

	requireOne := func(t *testing.T, c *checker, wants ...string) {
		t.Helper()
		if len(c.failures) != 1 {
			t.Fatalf("the comparison gives %q; want one failure", c.failures)
		}
		for _, want := range wants {
			if !strings.Contains(c.failures[0], want) {
				t.Errorf("the comparison gives %q; want it to name %q", c.failures[0], want)
			}
		}
	}

	for _, tc := range []struct {
		name  string
		rules []*decided
		want  []string
	}{
		{name: "the rules that write makes", rules: rules},
		{name: "a rule dropped", rules: slices.Delete(slices.Clone(rules), graph, graph+1), want: []string{orderPrefix + "graph"}},
		{name: "a rule added", rules: append(slices.Clone(rules), decide(added)), want: []string{orderPrefix + "extra"}},
		{name: "a rule that matches no file, with its text unchanged", rules: compiledAs(graph, everyFile),
			want: []string{orderPrefix + "graph", dispatchDir + "/graphstore/graphstore.go", fixtureMod + "/cmd/dispatch "}},
		{name: "a rule that allows one more import", rules: with(wire, decide(allowing(wire, "k8s.io/"))),
			want: []string{wireRule, tables.WireRoot + "/asks/asks.go", "k8s.io/"}},
		{name: "a rule that allows a package that no note claims and no file imports, with its text unchanged",
			rules: compiledAs(libEnvoy, allowing(libEnvoy, fixtureMod+"/internal/unclaimed$")),
			want:  []string{libEnvoyRule, fixtureMod + "/internal/unclaimed "}},
		{name: "a rule that allows an import that a file of another rule holds, with its text unchanged",
			rules: compiledAs(wire, allowing(wire, "example.org/held/")), want: []string{wireRule, "example.org/held/piece"}},
		{name: "a rule that refuses less of pgx", rules: with(lib, decide(lessPgx)),
			want: []string{orderPrefix + "lib", "github.com/jackc/pgx/zz"}},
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
			requireOne(t, c, tc.want...)
		})
	}

	t.Run("a refusal of the notes by a rule that neither list names", func(t *testing.T) {
		pol, err := newPolicy(set, fsys, repo.modulePath)
		if err != nil {
			t.Fatal(err)
		}
		file := tables.EnvoyTree + "/internal/extra/extra.go"
		pol.fileModules[file] = fileModuleAnswer{module: "extra"}
		c := &checker{repo: repo, fsys: fsys}
		c.agreement(pol, rules, append(slices.Clone(files), file), imports)
		if !slices.ContainsFunc(c.failures, func(failure string) bool {
			return strings.Contains(failure, orderPrefix+"extra") && strings.Contains(failure, file)
		}) {
			t.Errorf("the comparison gives %q; want a failure that names %s and %s", c.failures, orderPrefix+"extra", file)
		}
	})

	t.Run("check compares the rules that it applies", func(t *testing.T) {
		c := &checker{repo: repo, fsys: fsys}
		c.runModel(set, m, true, false)
		if len(c.failures) > 0 {
			t.Fatalf("check fails for unchanged rules: %q", c.failures)
		}
		changed := *m
		changed.Rules = slices.DeleteFunc(slices.Clone(m.Rules), func(r rule) bool { return r.Name == orderPrefix+"graph" })
		c.runModel(set, &changed, true, false)
		requireOne(t, c, orderPrefix+"graph")
	})
}
