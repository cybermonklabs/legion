package join

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	modD = "github.com/sjawhar/legion/daemon"
	modE = "github.com/sjawhar/envoy"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func fixtureRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	code := func(lines int) string {
		var b strings.Builder
		b.WriteString("package fixture\n")
		for i := 2; i <= lines; i++ {
			fmt.Fprintf(&b, "// line %d\n", i)
		}
		return b.String()
	}
	files := map[string]string{
		"packages/daemon/go.mod":                         "module " + modD + "\n\ngo 1.27\n",
		"packages/envoy/go.mod":                          "module " + modE + "\n\ngo 1.27\n",
		"packages/daemon/internal/client/client.go":      code(20),
		"packages/daemon/internal/worker/loop.go":        code(20),
		"packages/daemon/internal/clicmd/launcher.go":    code(20),
		"packages/envoy/internal/api/issues.go":          code(20),
		"packages/envoy/internal/store/issues.go":        code(20),
		"packages/envoy/internal/store/migrations/1.sql": "CREATE TABLE issues (id int);\n",
		"packages/envoy/cmd/dispatch-seed/main.go":       code(20),
		"main.go":                    code(5),
		"scripts/nats-census/go.mod": "module census\n\ngo 1.27\n",
		"packages/envoy/internal/dispatch/graphcensus/backfill.go":                                code(20),
		"packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fissues%2F%7Bkey%7D.json": `{"get": {"description": "Read one issue. Then more words.", "tags": ["issues"]}}`,
		"packages/claude-envoy/package.json":                                                      `{"name": "@sjawhar/claude-envoy", "version": "1.0.0"}`,
		"packages/claude-envoy/codex/package.json":                                                `{"name": "@sjawhar/codex-envoy"}`,
		"packages/daemon/docker/package.json":                                                     `{"name": "legion-worker-claude-code"}`,
		"packages/kit/node_modules/x/package.json":                                                `{"name": "@sjawhar/claude-envoy"}`,
	}
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, "init", "-q")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "fixture")
	return dir, gitIn(t, dir, "rev-parse", "HEAD")
}

type e2e struct {
	t                *testing.T
	repo, work       string
	rowIndex         map[string]int
	joined, reviews  string
	facts, cand, div string
	byFunction       map[string][]string
	unsettled        map[string]any
}

func newE2E(t *testing.T, expr string, more ...func(*fixture, *e2e)) *e2e {
	repo, commit := fixtureRepo(t)
	f := newFixture(t)
	f.commit = commit
	e := &e2e{t: t, repo: repo, work: t.TempDir(), rowIndex: map[string]int{}}
	callVia := via("http", "dispatch", "GET /api/v1/issues/{key}", "call")
	callVia["waits"] = true
	call := at("packages/daemon/internal/client/client.go", 5, modD+"/internal/client.Get")
	call["expr"] = expr
	e.rowIndex["call"] = f.row("http", call, open("the client"), callVia)
	e.rowIndex["serve"] = f.row("http", at("packages/envoy/internal/api/issues.go", 3, modE+"/internal/api.routes"),
		to(at("packages/envoy/internal/api/issues.go", 8, modE+"/internal/api.getIssue")), via("http", "packages/envoy/cmd/dispatch", "GET /api/v1/issues/{key}", "serve"))
	e.rowIndex["start"] = f.row("process", at("packages/daemon/internal/worker/loop.go", 5, modD+"/internal/worker.Loop"),
		to(at("packages/daemon/internal/clicmd/launcher.go", 4, modD+"/internal/clicmd.launcherRunE")), via("process", "", "legion launcher", "start"))
	e.rowIndex["receive"] = f.row("process", at("packages/daemon/internal/clicmd/launcher.go", 4, modD+"/internal/clicmd.launcherRunE"),
		to(at("packages/daemon/internal/clicmd/launcher.go", 4, modD+"/internal/clicmd.launcherRunE")), via("process", "", "legion launcher", "receive"))
	e.rowIndex["create"] = f.row("sql", at("packages/envoy/internal/store/migrations/1.sql", 1, ""), nil, via("postgres", "packages/envoy/internal/store", "issues", "create"))
	e.rowIndex["write"] = f.row("sql", at("packages/envoy/internal/dispatch/graphcensus/backfill.go", 5, modE+"/internal/dispatch/graphcensus.Backfill"), nil, via("postgres", "packages/envoy/internal/store", "issues", "write"))
	dynamic := via("postgres", "", "", "call")
	dynamic["open"] = "the statement is built at run time"
	e.rowIndex["dynamic"] = f.row("sql", at("packages/envoy/internal/store/issues.go", 9, modE+"/internal/store.Any"), nil, dynamic)
	e.rowIndex["seed"] = f.row("nats", at("packages/envoy/cmd/dispatch-seed/main.go", 5, modE+"/cmd/dispatch-seed.main"), nil, via("nats", "", "x.y", "publish"))
	e.rowIndex["unplaced"] = f.row("http", at("packages/daemon/internal/client/client.go", 12, modD+"/internal/client.Other"), open("c"), via("http", "dispatch", "GET /api/v1/issues/{key}", "call"))
	f.functions = map[string]any{modE + "/internal/api.getIssue": map[string]any{"file": "packages/envoy/internal/api/issues.go", "line": 7, "col": 6}}
	for _, m := range more {
		m(f, e)
	}
	rf := f.file()
	byFunction := map[string][]string{
		modD + "/internal/client.Get": {legiondP}, modE + "/internal/api.getIssue": {dispatchP}, modD + "/internal/worker.Loop": {shimP},
		modD + "/internal/clicmd.launcherRunE": {launcherP}, modE + "/internal/dispatch/graphcensus.Backfill": {dispatchP}, modE + "/internal/store.Any": {dispatchP},
		modE + "/cmd/dispatch-seed.main": {seedP},
	}
	maps.Copy(byFunction, e.byFunction)
	pl, err := placementWith(t, []string{dispatchP, legiondP, shimP, launcherP}, []string{seedP}, byFunction, nil, e.unsettled)
	if err != nil {
		t.Fatal(err)
	}
	e.joined = filepath.Join(e.work, "joined.json")
	if err := writeJSON(e.joined, Join(pl, []*RowFile{rf})); err != nil {
		t.Fatal(err)
	}
	e.reviews = filepath.Join(e.work, "reviews")
	if err := os.MkdirAll(e.reviews, 0o755); err != nil {
		t.Fatal(err)
	}
	e.facts, e.cand, e.div = filepath.Join(e.work, "facts.json"), filepath.Join(e.work, "candidates.json"), filepath.Join(e.work, "trivial.json")
	return e
}

func (e *e2e) run() (*FactsFile, error) {
	if err := mainFacts([]string{"--banned", testBanned, "--join", e.joined, "--repo", e.repo, "--reviews", e.reviews, "--out", e.facts, "--candidates", e.cand, "--division", e.div}); err != nil {
		return nil, err
	}
	var f FactsFile
	if err := readJSON(e.facts, &f); err != nil {
		e.t.Fatal(err)
	}
	return &f, nil
}

func (e *e2e) mustRun() *FactsFile {
	e.t.Helper()
	f, err := e.run()
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

func gateOf(f *FactsFile, key string) GateEntry {
	for _, g := range f.Gate {
		if g.Key == key {
			return g
		}
	}
	return GateEntry{}
}

func count(f *FactsFile, what string) int {
	for _, c := range f.Counts {
		if c.What == what {
			return c.Rows
		}
	}
	return 0
}

func (e *e2e) review(key, seed string, round int, verdict string, digest string) {
	e.t.Helper()
	out := filepath.Join(e.work, "bundle-"+key)
	if err := mainSample([]string{"--facts", e.facts, "--key", key, "--seed", seed, "--n", "20", "--repo", e.repo, "--reviews", e.reviews, "--out", out}); err != nil {
		e.t.Fatal(err)
	}
	var rec Review
	if err := readJSON(filepath.Join(out, "review-"+key+".template.json"), &rec); err != nil {
		e.t.Fatal(err)
	}
	if rec.Round != round {
		e.t.Fatalf("template round %d, want %d", rec.Round, round)
	}
	rec.By, rec.At, rec.Reviewed = "FixtureAgent.Gate (openai/model-fixture)", "2026-12-31T00:00:00Z", len(rec.Verdicts)
	for i := range rec.Verdicts {
		rec.Verdicts[i].Verdict, rec.Verdicts[i].Why, rec.Verdicts[i].Evidence = verdict, "fixture", []string{"a.go:1"}
		if verdict == "right" {
			rec.Right++
		}
	}
	if digest != "" {
		rec.PopulationDigest = digest
	}
	if err := writeJSON(filepath.Join(e.reviews, fmt.Sprintf("%s-r%d.json", key, round)), rec); err != nil {
		e.t.Fatal(err)
	}
}

func TestFactsEndToEnd(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)")
	f := e.mustRun()
	data, err := os.ReadFile(e.facts)
	if err != nil {
		t.Fatal(err)
	}
	if bad := bannedText("facts", data); len(bad) > 0 {
		t.Fatalf("banned text: %v", bad)
	}
	if !strings.Contains(string(data), `"packages/envoy/internal/api.getIssue"`) {
		t.Error("an end's symbol does not name its repository folder in place of the module path")
	}
	if count(f, "rows read") != 9 {
		t.Fatalf("rows read %d", count(f, "rows read"))
	}
	sum := 0
	for _, c := range f.Counts {
		if c.What != "rows read" {
			sum += c.Rows
		}
	}
	if sum != 9 || count(f, "held: kind not passed") != 5 || count(f, "held: not a crossing") != 1 || count(f, "held: open end") != 1 ||
		count(f, "held: test-only") != 1 || count(f, "held: end not placed") != 1 {
		t.Errorf("counts %+v", f.Counts)
	}
	if len(f.HeldConnections) != 4 {
		t.Errorf("held connections %d, want 4", len(f.HeldConnections))
	}
	nodes := map[string]FactNode{}
	for _, n := range f.Nodes {
		nodes[n.ID] = n
		if !slices.Contains([]string{"program", "package", "function", "thing"}, n.Kind) || n.Layer != nil {
			t.Errorf("node %s: kind %q layer %v", n.ID, n.Kind, n.Layer)
		}
	}
	for id, want := range map[string]struct {
		name, file string
		line       int
	}{
		dispatchP: {"dispatch", "main.go", 1},
		launcherP: {"legion launcher", "main.go", 1},
		dispatchP + "|pkg:packages/envoy/internal/api":              {"packages/envoy/internal/api", "packages/envoy/internal/api/issues.go", 1},
		dispatchP + "|pkg:packages/envoy/internal/api|fn:getIssue":  {"getIssue", "packages/envoy/internal/api/issues.go", 7},
		"thing:postgres:packages/envoy/internal/store|table:issues": {"table issues", "packages/envoy/internal/store/migrations/1.sql", 1},
		"thing:postgres:packages/envoy/internal/store":              {"PostgreSQL packages/envoy/internal/store", "", 0},
	} {
		n, ok := nodes[id]
		if !ok {
			t.Errorf("no node %s", id)
			continue
		}
		if n.Name != want.name || (want.file == "") != (n.Code == nil) || n.Code != nil && (n.Code.File != want.file || n.Code.Line != want.line) {
			t.Errorf("node %s: name %q code %+v, want %q at %s:%d", id, n.Name, n.Code, want.name, want.file, want.line)
		}
	}
	for _, l := range f.Lines {
		if nodes[l.From].ID == "" || nodes[l.To].ID == "" {
			t.Errorf("line %s names a node that is not defined", l.ID)
		}
		for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
			if c.File == "" || c.Line == 0 {
				t.Errorf("line %s has an end without code", l.ID)
			}
		}
		if l.Kind == "http" && (l.Words == nil || *l.Words != "the route's API description says: “Read one issue.”" || l.Group == nil || l.Group.Key != "dispatch-api:issues") {
			t.Errorf("HTTP line words %v group %+v", l.Words, l.Group)
		}
	}
	var cand Candidates
	if err := readJSON(e.cand, &cand); err != nil {
		t.Fatal(err)
	}
	if len(cand.Parts) != len(f.Nodes) || cand.Format != "stack-facts/1" {
		t.Errorf("candidates: %d parts for %d nodes, format %q", len(cand.Parts), len(f.Nodes), cand.Format)
	}
	if g := gateOf(f, "http"); g.Passed || g.Rows != 1 || !strings.Contains(g.Why, "no review record") {
		t.Errorf("http gate before review: %+v", g)
	}

	seed := "66a79e824470cc3c743e281651d9d030"
	e.review("http", seed, 1, "right", "")
	e.review("process", seed, 1, "wrong", "")
	f = e.mustRun()
	if g := gateOf(f, "http"); !g.Passed || g.RowsShown != 1 || g.Review == nil || g.Review.Round != 1 || g.Review.By != "a reviewer on a model from openai" {
		t.Errorf("http gate after a right review: %+v", g)
	}
	if g := gateOf(f, "process"); g.Passed || !strings.Contains(g.Why, "not real or not right at an end") {
		t.Errorf("process gate after a wrong review: %+v", g)
	}
	if count(f, "in a drawable line") != 2 || count(f, "held: kind not passed") != 3 {
		t.Errorf("counts after review %+v", f.Counts)
	}

	e.review("http", seed, 2, "unclear", "")
	if g := gateOf(e.mustRun(), "http"); g.Passed || g.Review.Round != 2 {
		t.Errorf("http gate after an unclear round 2: %+v", g)
	}
	e.review("http", seed, 3, "right", "sha256:0000")
	if g := gateOf(e.mustRun(), "http"); g.Passed || !strings.Contains(g.Why, "changed") {
		t.Errorf("http gate after a review of another population: %+v", g)
	}
	e.review("http", seed, 4, "right", "")
	if g := gateOf(e.mustRun(), "http"); !g.Passed {
		t.Errorf("http gate after a right round 4: %+v", g)
	}

	var bundle struct {
		Items []SampleItem `json:"items"`
	}
	if err := readJSON(filepath.Join(e.work, "bundle-http", "sample-http.json"), &bundle); err != nil {
		t.Fatal(err)
	}
	if len(bundle.Items) != 1 || len(bundle.Items[0].From.Ends) != 1 || len(bundle.Items[0].From.Ends[0].Code.Lines) != 12 ||
		bundle.Items[0].From.Ends[0].Code.Lines[4] != "// line 5" || !bundle.Items[0].Waits {
		t.Errorf("bundle: %+v", bundle.Items)
	}
}

// Controls: the facts command refuses banned text and a join whose rows do not add up.
func TestFactsRefuses(t *testing.T) {
	e := newE2E(t, "read(\"/home/someone/notes\")")
	_, err := e.run()
	var fail *failed
	if !errors.As(err, &fail) || !strings.Contains(err.Error(), "/home/") {
		t.Fatalf("banned text: err %v", err)
	}
	if _, statErr := os.Stat(e.facts); !os.IsNotExist(statErr) {
		t.Error("facts were written although they hold banned text")
	}

	e = newE2E(t, "client.Get(ctx, key)")
	var j map[string]any
	if err := readJSON(e.joined, &j); err != nil {
		t.Fatal(err)
	}
	j["counts"].(map[string]any)["rows read"] = 10
	data, _ := json.Marshal(j)
	if err := os.WriteFile(e.joined, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(); !errors.As(err, &fail) || !strings.Contains(err.Error(), "do not add up") {
		t.Fatalf("counts: err %v", err)
	}

	e = newE2E(t, "client.Get(ctx, key)")
	if err := readJSON(e.joined, &j); err != nil {
		t.Fatal(err)
	}
	j["functions"].(map[string]any)[modE+"/internal/api.getIssue"].(map[string]any)["file"] = "packages/nowhere/gone.go"
	data, _ = json.Marshal(j)
	if err := os.WriteFile(e.joined, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(); !errors.As(err, &fail) || !strings.Contains(err.Error(), "packages/nowhere/gone.go") {
		t.Fatalf("missing file: err %v", err)
	}
	if _, statErr := os.Stat(e.facts); !os.IsNotExist(statErr) {
		t.Error("facts were written although they name a file that is not at the commit")
	}
}

// Module paths are replaced only as whole paths with a host name: a module named "census" at
// scripts/nats-census once turned graphcensus/ into graphscripts/nats-census/.
func TestScrubberReplacesWholeModulePaths(t *testing.T) {
	s := newScrubber(map[string]string{"census": "scripts/nats-census", modE: "packages/envoy", modE + "/infra": "packages/envoy/infra"})
	for in, want := range map[string]string{
		"packages/envoy/internal/dispatch/graphcensus/backfill.go": "packages/envoy/internal/dispatch/graphcensus/backfill.go",
		"census.Run":                          "census.Run",
		"(*" + modE + "/internal/x.T).M":      "(*packages/envoy/internal/x.T).M",
		modE + "/infra/y.F":                   "packages/envoy/infra/y.F",
		"github.com/sjawhar/envoyx/z.F":       "github.com/sjawhar/envoyx/z.F",
		`"` + modE + `"`:                      `"packages/envoy"`,
		"a " + modE + "/p.F," + modE + "/q.G": "a packages/envoy/p.F,packages/envoy/q.G",
		"x/" + modE + "/p.F":                  "x/" + modE + "/p.F",
	} {
		if got := s.text(in); got != want {
			t.Errorf("text(%q) = %q, want %q", in, got, want)
		}
	}
}

// The TypeScript placement names programs by their npm package ("@sjawhar/claude-envoy bundle
// dist/envoy-channel.js"); a scoped name names an account, so the page shows its folder, and only
// as a whole name.
func TestScrubberReplacesScopedNpmNames(t *testing.T) {
	repo, commit := fixtureRepo(t)
	src, err := openSource(repo, commit)
	if err != nil {
		t.Fatal(err)
	}
	mods, err := src.modules()
	if err != nil {
		t.Fatal(err)
	}
	if mods["@sjawhar/claude-envoy"] != "packages/claude-envoy" || mods["@sjawhar/codex-envoy"] != "packages/claude-envoy/codex" {
		t.Fatalf("scoped npm names: %v", mods)
	}
	if _, ok := mods["legion-worker-claude-code"]; ok {
		t.Errorf("an unscoped npm name names no account, but is mapped: %v", mods)
	}
	s := newScrubber(mods)
	for in, want := range map[string]string{
		"@sjawhar/claude-envoy bundle dist/envoy-channel.js":                       "packages/claude-envoy bundle dist/envoy-channel.js",
		`"@sjawhar/codex-envoy"`:                                                   `"packages/claude-envoy/codex"`,
		"@sjawhar/claude-envoy/hooks/codex-hook.ts":                                "packages/claude-envoy/hooks/codex-hook.ts",
		"@sjawhar/claude-envoyx":                                                   "@sjawhar/claude-envoyx",
		"runs `node -e ${X} ${Y}/node_modules/@sjawhar/claude-envoy/package.json`": "runs `node -e ${X} ${Y}/node_modules/<the npm package in packages/claude-envoy>/package.json`",
		`'<v>'/node_modules/@sjawhar/codex-envoy <c>`:                              `'<v>'/node_modules/<the npm package in packages/claude-envoy/codex> <c>`,
		"/node_modules/@sjawhar/claude-envoyx/package.json":                        "/node_modules/@sjawhar/claude-envoyx/package.json",
		"/node_modules/@anthropic-ai/claude-code":                                  "/node_modules/@anthropic-ai/claude-code",
	} {
		if got := s.text(in); got != want {
			t.Errorf("text(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := npmScopedNames(map[string][]byte{"a/package.json": []byte(`{"name":"@x/y"}`), "b/package.json": []byte(`{"name":"@x/y"}`)},
		[]string{"a/package.json", "b/package.json"}); err == nil || !strings.Contains(err.Error(), "declared in a, b") {
		t.Errorf("a scoped name in two folders: err %v", err)
	}
}

// A route's description is the repository's text: GET /api/v1/lenses says "?on= the node's
// dispatch:// address", which the explorer's export refuses, so facts were not written at all.
// Words that stay are quoted as the description's, never claimed as what the handler does: GET
// /api/v2/legion/admission-blocks says "every project", and its handler drops the projects the
// viewer cannot read.
func TestRouteDescriptionWithBannedTextIsLeftOut(t *testing.T) {
	b := &factsBuilder{scrub: &scrubber{}, nodes: map[string]*FactNode{}, openapi: map[string][2]string{
		"GET /api/v1/lenses": {"The lenses on one node: ?on= the node's dispatch:// address. More.", "lenses"},
		"GET /api/v1/issues": {"Read one issue. More.", "issues"},
	}}
	for name, want := range map[string]string{"GET /api/v1/lenses": "", "GET /api/v1/issues": "the route's API description says: “Read one issue.”"} {
		fl, err := b.line(&Line{Kind: "http", Name: name, ToProgram: storeWords["dispatch"]})
		if err != nil {
			t.Fatal(err)
		}
		if got := ""; fl.Words != nil {
			got = *fl.Words
			if got != want {
				t.Errorf("%s: words %q, want %q", name, got, want)
			}
		} else if want != "" {
			t.Errorf("%s: no words, want %q", name, want)
		}
		if fl.Group == nil || fl.Group.Words != strings.Fields(name)[1][len("/api/v1/"):] {
			t.Errorf("%s: group %+v", name, fl.Group)
		}
	}
	if !slices.Equal(b.wordsLeftOut, []string{"GET /api/v1/lenses"}) {
		t.Errorf("left out %v", b.wordsLeftOut)
	}
}

// At 9cacb143182b, github.com/sjawhar/envoy is declared in packages/envoy and in a served copy
// under bazel/tools; the facts once named the copy or the module at random, run by run.
func TestModuleFolderIsTheOneGoWorkUses(t *testing.T) {
	served := "bazel/tools/served-modules/36267ca7f326fe9dc622d65c27a76e24c028df27"
	got, err := pickModuleFolders(map[string][]string{modE: {served, "packages/envoy"}, "census": {"scripts/nats-census"}},
		[]string{"packages/daemon", "packages/envoy"})
	if err != nil || got[modE] != "packages/envoy" || got["census"] != "scripts/nats-census" {
		t.Errorf("folders %v, err %v", got, err)
	}
	got, err = pickModuleFolders(map[string][]string{modE: {"packages/envoy", served}}, nil)
	if err == nil || !strings.Contains(err.Error(), "go.work uses 0 of them") {
		t.Errorf("no go.work: folders %v, err %v", got, err)
	}
}

// A held row whose end runs in two production programs shows on both programs' boxes: the facts
// hold one held connection per program, each from that program's function node, each with its own
// id (the dispatch and listener copies of one PullOwn row once shared one id) and the row's id.
func TestHeldRowShowsOnEveryProgram(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)")
	var j map[string]any
	if err := readJSON(e.joined, &j); err != nil {
		t.Fatal(err)
	}
	var id string
	for _, r := range j["rows"].([]any) {
		s := r.(map[string]any)
		if int(s["index"].(float64)) == e.rowIndex["dynamic"] {
			s["programs"] = []string{dispatchP, legiondP}
			id = s["id"].(string)
		}
	}
	data, _ := json.Marshal(j)
	if err := os.WriteFile(e.joined, data, 0o644); err != nil {
		t.Fatal(err)
	}
	f := e.mustRun()
	var from, ids []string
	for _, hc := range f.HeldConnections {
		if hc.Row == id && hc.From != nil {
			from = append(from, *hc.From)
			ids = append(ids, hc.ID)
			prog, _, _ := strings.Cut(*hc.From, "|")
			if hc.ID != HeldID(id, prog) {
				t.Errorf("held connection on %s: id %s, want HeldID(row, program)", prog, hc.ID)
			}
		}
	}
	slices.Sort(from)
	want := []string{legiondP + "|pkg:packages/envoy/internal/store|fn:Any", dispatchP + "|pkg:packages/envoy/internal/store|fn:Any"}
	if !slices.Equal(from, want) {
		t.Errorf("held connections of the row: %q, want %q", from, want)
	}
	if len(ids) == 2 && ids[0] == ids[1] {
		t.Errorf("the two copies of one held row share the id %s", ids[0])
	}
	if rep := repeatedIDs(f); rep != nil {
		t.Errorf("ids repeat across lines and held connections: %v", rep)
	}
}

// The facts refuse to write when an id repeats across lines and held connections.
func TestRepeatedIDsAreRefused(t *testing.T) {
	f := &FactsFile{Lines: []FactLine{{ID: "sha256:a", Name: "x"}}, HeldConnections: []HeldConnection{{ID: "sha256:b", Row: "r1"}, {ID: "sha256:a", Row: "r2"}}}
	if rep := repeatedIDs(f); len(rep) != 1 || !strings.Contains(rep[0], "sha256:a (line x and held row r2)") {
		t.Errorf("repeated ids %v", rep)
	}
	f.HeldConnections[1].ID = HeldID("r2", "")
	if rep := repeatedIDs(f); rep != nil {
		t.Errorf("no id repeats, but %v", rep)
	}
}

// Every line's key is a gate key: a plugin line has its own gate, which a review passes, and a
// line whose key no gate has is refused (it could never pass, so it would be held in silence).
func TestEveryLineKeyIsAGateKey(t *testing.T) {
	hook := func(medium string) func(*fixture, *e2e) {
		return func(f *fixture, e *e2e) {
			e.rowIndex[medium] = f.row(medium, at("packages/daemon/internal/client/client.go", 15, modD+"/internal/client.Get"),
				map[string]any{"thing": "outside|omp"}, via(medium, "", "tool_call", "receive"))
		}
	}
	e := newE2E(t, "client.Get(ctx, key)", hook("plugin"))
	f := e.mustRun()
	g := gateOf(f, "plugin")
	if g.Key != "plugin" || g.Rows != 1 || g.Passed || g.Words == nil {
		t.Fatalf("plugin gate %+v", g)
	}
	e.review("plugin", "00112233445566778899aabbccddeeff", 1, "right", "")
	if g := gateOf(e.mustRun(), "plugin"); !g.Passed {
		t.Errorf("plugin gate after a right review: %+v", g)
	}
	e = newE2E(t, "client.Get(ctx, key)", hook("signal"))
	if _, err := e.run(); err == nil || !strings.Contains(err.Error(), "names gate key signal") {
		t.Errorf("a line keyed signal was written: %v", err)
	}
}

// The explorer's export refuses session IDs. A recorded line whose words quote one keeps its name
// and loses its words, as a route's description does; the facts then hold none.
func TestRecordedWordsWithASessionIDAreLeftOut(t *testing.T) {
	const sid = "019b7a11-0b55-7000-8000-0000000000c1"
	loadTestBanned(t)
	for text, banned := range map[string]bool{
		"wake legion.wake.agent." + sid + ".envoy":                         true,
		"WAKE " + strings.ToUpper(sid):                                     true,
		"read /Home/someone/notes":                                         true,
		"a version 4 id 1b9d6bcd-bbfd-4b2d-9b5d-ab8dfbbd4bed":              false,
		"an id without its 01 prefix 9b7a11aa-0b55-7000-8000-0000000000c1": false,
	} {
		if got := len(bannedText("x", []byte(text))) > 0; got != banned {
			t.Errorf("bannedText(%q): %v, want %v", text, got, banned)
		}
	}
	e := newE2E(t, "client.Get(ctx, key)")
	e.mustRun()
	line := func(id, words string) map[string]any {
		return map[string]any{"id": id, "kind": "recorded:nats-stop", "gates": []string{"recorded:nats-stop"}, "from": legiondP, "to": dispatchP,
			"name": "NATS stopped " + id, "words": words, "ends": map[string]any{"from": []any{}, "to": []any{}}}
	}
	recorded := filepath.Join(e.work, "recorded.lines.json")
	if err := writeJSON(recorded, map[string]any{"format": "legion-recorded/1", "lines": []any{
		line("rec:1", `logged 4 lines ("legion.wake.agent.`+sid+`.envoy")`), line("rec:2", "logged 2 lines"),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := mainFacts([]string{"--banned", testBanned, "--join", e.joined, "--repo", e.repo, "--reviews", e.reviews, "--out", e.facts, "--candidates", e.cand, "--recorded", recorded}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(e.facts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), sid) {
		t.Error("the facts hold the session id")
	}
	var f FactsFile
	if err := readJSON(e.facts, &f); err != nil {
		t.Fatal(err)
	}
	words := map[string]*string{}
	for _, l := range f.Lines {
		if l.Kind == "recorded:nats-stop" {
			words[l.ID] = l.Words
		}
	}
	if len(words) != 2 || words["rec:1"] != nil || words["rec:2"] == nil || *words["rec:2"] != "logged 2 lines" {
		t.Errorf("recorded lines' words %v, want rec:1 without words and rec:2 with its own", words)
	}
}

// A review record with a field no rule reads (a verdict list under another name, a claim the
// Verdict type does not have) does not pass its key: the gate would judge the round without it.
func TestReviewRecordWithAnUnknownFieldIsNotRead(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)")
	e.mustRun()
	e.review("http", "66a79e824470cc3c743e281651d9d030", 1, "right", "")
	if g := gateOf(e.mustRun(), "http"); !g.Passed {
		t.Fatalf("control: http gate after a right review: %+v", g)
	}
	path := filepath.Join(e.reviews, "http-r1.json")
	var rec map[string]any
	if err := readJSON(path, &rec); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(map[string]any){
		"a top-level field": func(r map[string]any) { r["verdict_list"] = []any{} },
		"a verdict field":   func(r map[string]any) { r["verdicts"].([]any)[0].(map[string]any)["claims"] = "waits" },
		"a field verdict on another name": func(r map[string]any) {
			v := r["verdicts"].([]any)[0].(map[string]any)
			v["real"], v["ends_from"], v["ends_to"], v["fields"] = "REAL", "RIGHT", "RIGHT", map[string]any{"wait": "RIGHT"}
		},
	} {
		var r map[string]any
		data, _ := json.Marshal(rec)
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
		edit(r)
		if err := writeJSON(path, r); err != nil {
			t.Fatal(err)
		}
		if g := gateOf(e.mustRun(), "http"); g.Passed || !strings.Contains(g.Why, "has a field no rule reads") {
			t.Errorf("%s: http gate %+v", name, g)
		}
	}
}

// A line held because its program is not settled is never in its key's population, so a sample
// never draws it and a passed gate never draws it either: the page shows it as a held connection
// between its two ends, with the reason in words. The sample and its review template count the
// key's connections held by each rule. The control is the same facts without the mark: the line
// is in the population, and nothing is held as "program not settled".
func TestHeldLineIsNeverSampledAndShowsItsReason(t *testing.T) {
	const why = "reached in legiond only when the caller's argument fetch is true; every caller passes false (client.go:3)"
	things := func(f *fixture, e *e2e) {
		f.row("http", at("packages/envoy/internal/api/issues.go", 3, modE+"/internal/api.routes"),
			to(at("packages/envoy/internal/api/issues.go", 12, modE+"/internal/api.getThing")), via("http", "packages/envoy/cmd/dispatch", "GET /api/v1/things", "serve"))
		f.row("http", at("packages/daemon/internal/client/client.go", 15, modD+"/internal/client.Things"), open("the client"), via("http", "dispatch", "GET /api/v1/things", "call"))
		e.byFunction = map[string][]string{modE + "/internal/api.getThing": {dispatchP}, modD + "/internal/client.Things": {launcherP}}
	}
	marked := func(f *fixture, e *e2e) {
		e.unsettled = map[string]any{modD + "/internal/client.Get": map[string]any{legiondP: map[string]any{
			"program_settled": false, "settled_why": why, "branch": map[string]any{"file": "packages/daemon/internal/client/client.go", "line": 4}}}}
	}
	issue := "GET /api/v1/issues/{key}"
	sample := func(e *e2e) SampleBundle {
		t.Helper()
		out := filepath.Join(e.work, "bundle")
		if err := mainSample([]string{"--facts", e.facts, "--key", "http", "--seed", "00", "--n", "20", "--over", OverProgramPairs, "--repo", e.repo, "--reviews", e.reviews, "--out", out}); err != nil {
			t.Fatal(err)
		}
		var b SampleBundle
		if err := readJSON(filepath.Join(out, "sample-http.json"), &b); err != nil {
			t.Fatal(err)
		}
		var rec Review
		if err := readJSON(filepath.Join(out, "review-http.template.json"), &rec); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(rec.HeldByRule, b.HeldByRule) {
			t.Errorf("review template held_by_rule %v, bundle %v", rec.HeldByRule, b.HeldByRule)
		}
		return b
	}
	names := func(b SampleBundle) []string {
		var out []string
		for _, it := range b.Items {
			out = append(out, it.Thing)
		}
		slices.Sort(out)
		return out
	}

	e := newE2E(t, "client.Get(ctx, key)", things)
	f := e.mustRun()
	if pop, _ := Population(f.Lines, "http"); len(pop) != 2 || count(f, "held: program not settled") != 0 {
		t.Fatalf("control: population %d, held %d", len(pop), count(f, "held: program not settled"))
	}
	if b := sample(e); !slices.Equal(names(b), []string{issue, "GET /api/v1/things"}) || b.HeldByRule["program not settled"] != 0 || b.HeldByRule["end not placed"] != 1 {
		t.Errorf("control: sampled %q, held by rule %v", names(b), b.HeldByRule)
	}

	e = newE2E(t, "client.Get(ctx, key)", things, marked)
	f = e.mustRun()
	pop, _ := Population(f.Lines, "http")
	if len(pop) != 1 || pop[0].Name != "GET /api/v1/things" {
		t.Errorf("population %+v, want only GET /api/v1/things", pop)
	}
	if count(f, "held: program not settled") != 2 {
		t.Errorf("rows held as program not settled: %d, want 2 (the call and the route)", count(f, "held: program not settled"))
	}
	nodes := map[string]bool{}
	for _, n := range f.Nodes {
		nodes[n.ID] = true
	}
	var held []HeldConnection
	for _, h := range f.HeldConnections {
		if strings.HasPrefix(h.Why, "program not settled: ") {
			held = append(held, h)
		}
	}
	if len(held) != 1 || held[0].Why != "program not settled: "+why+" (packages/daemon/internal/client/client.go:4)" || held[0].From == nil || held[0].To == nil ||
		!nodes[*held[0].From] || !nodes[*held[0].To] || !strings.HasPrefix(*held[0].From, legiondP) || !strings.HasPrefix(*held[0].To, dispatchP) {
		t.Errorf("held connections %+v, want one from legiond to dispatch with the reason", held)
	}
	if b := sample(e); !slices.Equal(names(b), []string{"GET /api/v1/things"}) || b.HeldByRule["program not settled"] != 1 || b.HeldByRule["end not placed"] != 1 {
		t.Errorf("sampled %q, held by rule %v", names(b), b.HeldByRule)
	}
}

const testBanned = "testdata/banned-patterns.txt"

func loadTestBanned(t *testing.T) {
	t.Helper()
	list, err := readBanned(testBanned)
	if err != nil {
		t.Fatal(err)
	}
	bannedPatterns = list
}

func TestFactsWithoutBannedListFail(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)")
	err := mainFacts([]string{"--join", e.joined, "--repo", e.repo, "--reviews", e.reviews, "--out", e.facts, "--candidates", e.cand})
	if err == nil || !strings.Contains(err.Error(), "--banned FILE") {
		t.Fatalf("facts without --banned: %v", err)
	}
	if _, statErr := os.Stat(e.facts); !os.IsNotExist(statErr) {
		t.Errorf("facts written without a list of banned texts: %v", statErr)
	}
	empty := filepath.Join(e.work, "empty.txt")
	if err := os.WriteFile(empty, []byte("\n# nothing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mainFacts([]string{"--banned", empty, "--join", e.joined, "--repo", e.repo, "--reviews", e.reviews, "--out", e.facts, "--candidates", e.cand}); err == nil || !strings.Contains(err.Error(), "holds no pattern") {
		t.Errorf("facts with an empty list of banned texts: %v", err)
	}
	saved := bannedPatterns
	bannedPatterns = nil
	defer func() { bannedPatterns = saved }()
	if len(bannedText("x", []byte("plain text"))) == 0 || !hasBanned("plain text") {
		t.Error("with no list loaded, a text passed the banned-text check")
	}
}
