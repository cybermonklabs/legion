package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// tree is a repository tree, each file's path to its text.
type tree map[string]string

// with is t with each of edits' files set to its text, and each of removed removed.
func (t tree) with(edits map[string]string, removed ...string) tree {
	out := maps.Clone(t)
	maps.Copy(out, edits)
	for _, p := range removed {
		delete(out, p)
	}
	return out
}

func (t tree) without(prefix string) tree {
	out := tree{}
	for p, text := range t {
		if !strings.HasPrefix(p, prefix) {
			out[p] = text
		}
	}
	return out
}

func (t tree) write(tb testing.TB, dir string) {
	tb.Helper()
	for p, text := range t {
		file := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
}

// changed is each path whose text differs between a and b, or that one of them lacks.
func changed(a, b tree) []string {
	var out []string
	for p := range a {
		if text, ok := b[p]; !ok || text != a[p] {
			out = append(out, p)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// base is a module laid out as Envoy's: Dispatch's API with three routes (/api/v1/a runs package
// a, /api/v1/b package b, /api/v1/c package c) and a keyed layer, Dispatch's and the listener's and
// the issuer's commands, and a harness of four shards: s-a holds the entry ra-1 (GET /api/v1/a),
// s-b the entry rb-1 (GET /api/v1/b) and the family fam-b, which its own harness file registers,
// main-control-r the main-control part that sends both entries' forms to B, and main-control the
// rest.
var base = tree{
	"packages/envoy/go.mod": "module github.com/sjawhar/envoy\n\ngo 1.22\n",
	"packages/envoy/internal/dispatch/api/server.go": `package api

type Writer interface{ Write(string) }

type Request struct{ Path string }

type server struct{}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, Writer, *Request)
}

var declared []routeDecl

func declareRoute(d routeDecl) bool {
	declared = append(declared, d)
	return true
}

func (s *server) routeHandler(d routeDecl) func(Writer, *Request) {
	return func(w Writer, r *Request) { d.Handler(s, w, r) }
}

func (s *server) routeLayers(d routeDecl) func(Writer, *Request) {
	return s.routeHandler(d)
}

func (s *server) ServeHTTP(w Writer, r *Request) {
	for _, d := range declared {
		if d.Pattern == r.Path {
			s.holdKey(r.Path)
			s.routeLayers(d)(w, r)
		}
	}
}

func New() *server { return &server{} }
`,
	"packages/envoy/internal/dispatch/api/request_keys.go": `package api

func (s *server) holdKey(key string) { _ = key }
`,
	"packages/envoy/internal/dispatch/api/route_a.go": `package api

import "github.com/sjawhar/envoy/internal/a"

var _ = declareRoute(routeDecl{Method: "GET", Pattern: "/api/v1/a", Handler: (*server).getA})

func (s *server) getA(w Writer, r *Request) { w.Write(a.A()) }
`,
	"packages/envoy/internal/dispatch/api/route_b.go": `package api

import "github.com/sjawhar/envoy/internal/b"

var _ = declareRoute(routeDecl{Method: "GET", Pattern: "/api/v1/b", Handler: (*server).getB})

func (s *server) getB(w Writer, r *Request) { w.Write(b.B()) }
`,
	"packages/envoy/internal/dispatch/api/route_c.go": `package api

import "github.com/sjawhar/envoy/internal/c"

var _ = declareRoute(routeDecl{Method: "GET", Pattern: "/api/v1/c", Handler: (*server).getC})

func (s *server) getC(w Writer, r *Request) { w.Write(c.C()) }
`,
	"packages/envoy/internal/dispatch/api/testdata/identifier-inventory.json": `{"entries": [
 {"id": "ra-1", "method": "GET", "pattern": "/api/v1/a"},
 {"id": "rb-1", "method": "GET", "pattern": "/api/v1/b"}
]}
`,
	"packages/envoy/internal/dispatch/store/migrations/0001_init.up.sql": "CREATE TABLE t (id int);\n",
	"packages/envoy/internal/a/a.go": `package a

func A() string {
	return "a"
}

// Spare is a function no program calls.
func Spare() string {
	return "spare"
}
`,
	"packages/envoy/internal/b/b.go": `package b

func B() string {
	return "b"
}
`,
	"packages/envoy/internal/c/c.go": `package c

func C() string { return "c" }
`,
	"packages/envoy/internal/unbuilt/unbuilt.go": `package unbuilt

func Unbuilt() string { return "no program imports this package" }
`,
	"packages/envoy/cmd/dispatch/main.go": `package main

import "github.com/sjawhar/envoy/internal/dispatch/api"

func main() { start(api.New()) }

func start(s interface{ ServeHTTP(api.Writer, *api.Request) }) { _ = s }
`,
	"packages/envoy/cmd/listener/main.go":        "package main\n\nfunc main() { listen() }\n\nfunc listen() {}\n",
	"packages/envoy/cmd/dev-oidc-issuer/main.go": "package main\n\nfunc main() {}\n",
	"packages/envoy/cmd/dispatch/identifier_refusals_e2e_test.go": `//go:build e2e

package main

import "testing"

type identifierFamilyHook struct {
	Name string
	Run  func(t *testing.T)
}

var families = map[string]identifierFamilyHook{}

func registerIdentifierFamily(h identifierFamilyHook) { families[h.Name] = h }

// send stands in for a request the harness sends a stack.
func send(method, path string) string { return method + " " + path }

func TestIdentifierRefusalsLive(t *testing.T) {
	for _, h := range families {
		h.Run(t)
	}
}
`,
	"packages/envoy/cmd/dispatch/identifier_refusals_shards_e2e_test.go": `//go:build e2e

package main

import "regexp"

const identifierShardCatchAll = "main-control"

type identifierShardRule struct {
	shard    string
	entries  *regexp.Regexp
	families []string
}

var identifierShardRules = []identifierShardRule{
	{shard: "s-a", entries: regexp.MustCompile(` + "`^ra-`" + `)},
	{shard: "s-b", entries: regexp.MustCompile(` + "`^rb-`" + `), families: []string{"fam-b"}},
	{shard: "main-control", families: []string{identifierMainControlFamily}},
	{shard: "main-control-r", families: []string{"main-control-r"}},
}

var _ = identifierShardRules
`,
	"packages/envoy/cmd/dispatch/identifier_refusals_r4_e2e_test.go": `//go:build e2e

package main

import "regexp"

const identifierMainControlFamily = "main-control"

var identifierMainControlParts = []struct {
	name    string
	entries *regexp.Regexp
}{
	{"main-control-r", regexp.MustCompile(` + "`^r`" + `)},
}

var _ = identifierMainControlParts
`,
	"packages/envoy/cmd/dispatch/identifier_refusals_fam_b_e2e_test.go": `//go:build e2e

package main

import "testing"

func init() {
	registerIdentifierFamily(identifierFamilyHook{Name: "fam-b", Run: runFamB})
}

func runFamB(t *testing.T) {
	_ = send("GET", "/api/v1/b")
}
`,
	"scripts/e2e/dispatch-identifier-refusals.sh": "#!/usr/bin/env bash\nidentifier_shards=(s-a s-b main-control main-control-r)\n",
}

// runRoutes is the routes each shard's previous run served on H and on B.
var runRoutes = map[string]map[string]string{
	"s-a":            {"H": "GET /api/v1/a\n", "B": "GET /api/v1/a\n"},
	"s-b":            {"H": "GET /api/v1/b\nGET /auth/start\n", "B": "GET /api/v1/b\n"},
	"main-control":   {"H": "", "B": "GET /auth/start\n"},
	"main-control-r": {"H": "", "B": "GET /api/v1/a\nGET /api/v1/b\n"},
}

const (
	oldHead = "1111111111111111111111111111111111111111"
	newHead = "2222222222222222222222222222222222222222"
	oldMain = "3333333333333333333333333333333333333333"
	newMain = "4444444444444444444444444444444444444444"
)

// writeEvidence writes a shard run's evidence directory as the harness leaves it: its record, and
// a routes-hit record for each role of routes.
func writeEvidence(t *testing.T, shard, head, main string, routes map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "evidence")
	rec, err := json.Marshal(map[string]any{
		"schema": "identifier-refusals-shard-record@v1", "shard": shard, "mode": "complete",
		"head_commit": head, "tested_main": main, "test_passed": true, "wrapper_verdict": "pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	files := tree{shardRecordName: string(rec)}
	for role, text := range routes {
		files["routes-hit/"+role+"/"+role+"-1.txt"] = text
	}
	files.write(t, dir)
	return dir
}

// verdicts runs the tool on the pairs oldHeadTree to newHeadTree and the same trees without the
// harness (B's trees, which hold none) as the mains, with the evidence of each shard of evidence,
// and answers the report.
func verdicts(t *testing.T, oldHeadTree, newHeadTree tree, evidence map[string]string) *report {
	t.Helper()
	in := reachInput{
		heads: commitPair{Old: oldHead, New: newHead},
		mains: commitPair{Old: oldMain, New: newMain},
		trees: map[string]string{},
		paths: map[pairKind][]string{},
	}
	oldMainTree := oldHeadTree.without("packages/envoy/cmd/dispatch/identifier_refusals_")
	newMainTree := newHeadTree.without("packages/envoy/cmd/dispatch/identifier_refusals_")
	for sha, tr := range map[string]tree{oldHead: oldHeadTree, newHead: newHeadTree, oldMain: oldMainTree, newMain: newMainTree} {
		dir := filepath.Join(t.TempDir(), sha)
		tr.write(t, dir)
		in.trees[sha] = dir
	}
	in.paths[headPair] = changed(oldHeadTree, newHeadTree)
	in.paths[mainPair] = changed(oldMainTree, newMainTree)
	for shard, dir := range evidence {
		ev, err := readEvidence(shard+"-run", dir)
		if err != nil {
			t.Fatal(err)
		}
		in.evidence = append(in.evidence, ev)
	}
	rep, err := reach(in)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func evidenceOfEveryShard(t *testing.T) map[string]string {
	out := map[string]string{}
	for shard, routes := range runRoutes {
		out[shard] = writeEvidence(t, shard, oldHead, oldMain, routes)
	}
	return out
}

// requireVerdicts holds rep's verdicts to want, shard by shard, and each reached shard to a
// deciding change in file.
func requireVerdicts(t *testing.T, rep *report, want map[string]string, file string) {
	t.Helper()
	for _, s := range rep.Shards {
		if s.Verdict != want[s.Shard] {
			t.Errorf("shard %s is %s, want %s; deciding %+v; routes %+v", s.Shard, s.Verdict, want[s.Shard], s.Deciding, s.Roots)
			continue
		}
		if s.Verdict == verdictReached && !slices.ContainsFunc(s.Deciding, func(d deciding) bool { return d.File == file }) {
			t.Errorf("shard %s is reached, but by no change of %s: %+v", s.Shard, file, s.Deciding)
		}
		t.Logf("%s %s routes=%+v deciding=%+v", s.Shard, s.Verdict, s.Roots, s.Deciding)
	}
	if len(rep.Shards) != len(want) {
		t.Errorf("%d shards, want %d", len(rep.Shards), len(want))
	}
}

func carriedBut(reached ...string) map[string]string {
	want := map[string]string{}
	for shard := range runRoutes {
		want[shard] = verdictCarried
		if slices.Contains(reached, shard) {
			want[shard] = verdictReached
		}
	}
	return want
}

// The first control: a no-op edit inside the closure of a shard's routes, in a function only
// /api/v1/a runs, reaches the shards whose runs served that route on either build, s-a and
// main-control-r (which sends ra-1's forms to B), and no other; with no edit, every shard carries.
func TestANoOpEditInsideAShardsClosureReachesThatShardAlone(t *testing.T) {
	evidence := evidenceOfEveryShard(t)
	requireVerdicts(t, verdicts(t, base, base, evidence), carriedBut(), "")

	const file = "packages/envoy/internal/a/a.go"
	edited := base.with(map[string]string{file: strings.Replace(base[file], `return "a"`, `return "a" + ""`, 1)})
	rep := verdicts(t, base, edited, evidence)
	requireVerdicts(t, rep, carriedBut("s-a", "main-control-r"), file)
	for _, s := range rep.Shards {
		for kind, r := range s.Roots {
			if r.Source != "evidence" {
				t.Errorf("shard %s took its %s routes from %s (%s), want its evidence", s.Shard, kind, r.Source, r.Reason)
			}
		}
	}
}

// The second control: a no-op edit outside every closure (a function of a built package that no
// program calls, and a package no program imports) reaches no shard, and names the change.
func TestANoOpEditOutsideEveryClosureReachesNoShard(t *testing.T) {
	const spare, unbuilt = "packages/envoy/internal/a/a.go", "packages/envoy/internal/unbuilt/unbuilt.go"
	edited := base.with(map[string]string{
		spare:   strings.Replace(base[spare], `return "spare"`, `return "spare" + ""`, 1),
		unbuilt: base[unbuilt] + "\nfunc Other() {}\n",
	})
	rep := verdicts(t, base, edited, evidenceOfEveryShard(t))
	requireVerdicts(t, rep, carriedBut(), "")
	for _, file := range []string{spare, unbuilt} {
		if !slices.ContainsFunc(rep.Changes, func(f finding) bool { return f.File == file && len(f.Shards) == 0 }) {
			t.Errorf("the report names no change of %s that reaches no shard: %+v", file, rep.Changes)
		}
	}
}

// The third control: a harness edit that makes fam-b send a route its shard's previous run never
// served (/api/v1/c) reaches s-b, the shard of the file that registers fam-b, and no other.
func TestAHarnessEditThatSendsANewRouteReachesItsShard(t *testing.T) {
	const file = "packages/envoy/cmd/dispatch/identifier_refusals_fam_b_e2e_test.go"
	edited := base.with(map[string]string{file: strings.Replace(base[file], `_ = send("GET", "/api/v1/b")`,
		`_ = send("GET", "/api/v1/b")
	_ = send("GET", "/api/v1/c")`, 1)})
	requireVerdicts(t, verdicts(t, base, edited, evidenceOfEveryShard(t)), carriedBut("s-b"), file)
}

// A shard whose previous run's routes the tool cannot know takes every route: one with no
// evidence, and one whose evidence is of another head, are reached by an edit only s-a's route
// runs.
func TestAShardWithoutItsRunsRoutesTakesEveryRoute(t *testing.T) {
	evidence := evidenceOfEveryShard(t)
	delete(evidence, "s-b")
	evidence["main-control"] = writeEvidence(t, "main-control", newHead, oldMain, runRoutes["main-control"])
	const file = "packages/envoy/internal/a/a.go"
	edited := base.with(map[string]string{file: strings.Replace(base[file], `return "a"`, `return "a" + ""`, 1)})
	rep := verdicts(t, base, edited, evidence)
	requireVerdicts(t, rep, carriedBut("s-a", "s-b", "main-control", "main-control-r"), file)
	for _, s := range rep.Shards {
		if (s.Shard == "s-b" || s.Shard == "main-control") && s.Roots[headPair].Source != "every-route" {
			t.Errorf("shard %s took its routes from %s, want every route", s.Shard, s.Roots[headPair].Source)
		}
	}
}

// What every shard's run runs reaches every shard: a migration, a build file, the keyed layer, and
// Dispatch's start.
func TestWhatEveryShardRunsReachesEveryShard(t *testing.T) {
	every := carriedBut(slices.Collect(maps.Keys(runRoutes))...)
	for file, text := range map[string]string{
		"packages/envoy/internal/dispatch/store/migrations/0001_init.up.sql": "CREATE TABLE t (id bigint);\n",
		"packages/envoy/go.mod":                                base["packages/envoy/go.mod"] + "\n",
		"packages/envoy/internal/dispatch/api/request_keys.go": strings.Replace(base["packages/envoy/internal/dispatch/api/request_keys.go"], "_ = key", "_, _ = key, 0", 1),
		"packages/envoy/cmd/dispatch/main.go":                  strings.Replace(base["packages/envoy/cmd/dispatch/main.go"], "{ _ = s }", "{ _, _ = s, 0 }", 1),
	} {
		t.Run(filepath.Base(file), func(t *testing.T) {
			requireVerdicts(t, verdicts(t, base, base.with(map[string]string{file: text}), evidenceOfEveryShard(t)), every, file)
		})
	}
}

// A function removed from a shard's closure is judged on the old side, where the closure held it.
func TestAFunctionRemovedFromAClosureReachesItsShard(t *testing.T) {
	const file = "packages/envoy/internal/b/b.go"
	edited := base.with(map[string]string{file: "package b\n\nfunc B() string { return bee() }\n\nfunc bee() string { return \"b\" }\n"})
	rep := verdicts(t, edited, base, evidenceOfEveryShard(t))
	requireVerdicts(t, rep, carriedBut("s-b", "main-control-r"), file)
	if !slices.ContainsFunc(rep.Changes, func(f finding) bool { return f.Side == "old" && f.Declaration == "func bee" && len(f.Shards) > 0 }) {
		t.Errorf("the removed function bee reaches no shard on the old side: %+v", rep.Changes)
	}
}
