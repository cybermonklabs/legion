package main

import (
	"cmp"
	"reflect"
	"slices"
	"testing"
)

func TestAnImportResolvesIntoTheModuleThatHoldsGo(t *testing.T) {
	files := []string{
		"packages/envoy/go.mod", "packages/envoy/agentloop/decide.go", "packages/envoy/internal/clock/clock.go",
		"bazel/tools/served-modules/36267ca7/go.mod", "bazel/tools/served-modules/36267ca7/go.sum",
	}
	declared := []module{{"bazel/tools/served-modules/36267ca7", "github.com/sjawhar/envoy"}, {"packages/envoy", "github.com/sjawhar/envoy"}}
	for _, order := range [][]module{declared, {declared[1], declared[0]}} {
		modules, err := resolvableModules(order, files)
		if err != nil {
			t.Fatal(err)
		}
		if got := importTarget("github.com/sjawhar/envoy/internal/clock", modules); got != "packages/envoy/internal/clock" {
			t.Fatalf("internal/clock resolves to %q", got)
		}
	}
	files = append(files, "bazel/tools/served-modules/36267ca7/x.go")
	if _, err := resolvableModules(declared, files); err == nil {
		t.Fatal("two modules with Go files that declare one path were not refused")
	}
}

func TestReferencesAndLongestOwner(t *testing.T) {
	notes := map[string]note{
		"wide":   {id: "wide", paths: []string{"packages/a"}},
		"narrow": {id: "narrow", paths: []string{"packages/a/sub"}},
		"peer":   {id: "peer", paths: []string{"packages/b"}},
	}
	if got := owner("packages/a/sub/f.go", notes); got != "narrow" {
		t.Fatalf("owner = %q", got)
	}
	if got := owner("packages/ab/f.go", notes); got != "" {
		t.Fatalf("non-segment prefix owns file: %q", got)
	}
	notes["tie"] = note{id: "tie", paths: []string{"packages/a/sub"}}
	if got := owner("packages/a/sub/f.go", notes); got != "" {
		t.Fatalf("tie owner = %q", got)
	}
	n, err := parseNote("x", []byte("---\nparent: wide\ndepends_on:\n  - peer\npaths: [packages/x, 'packages/y']\n---\n"))
	if err != nil || n.parent != "wide" || !reflect.DeepEqual(n.depends, []string{"peer"}) || !reflect.DeepEqual(n.paths, []string{"packages/x", "packages/y"}) {
		t.Fatalf("note = %#v, %v", n, err)
	}
	files := map[string]bool{"packages/b/decoder.go": true, "packages/b": true, "packages/a": true}
	mods := []module{{dir: "packages/a", name: "example.test/a"}, {dir: "packages/b", name: "example.test/b"}}
	body := []byte("package a\nimport \"example.test/b\"\n// packages/b/decoder.go is the wire reader.\nconst decoder = \"packages/b/decoder.go\"\n")
	refs, err := goReferences("packages/a/a.go", body, mods, files)
	if err != nil || len(refs) != 3 {
		t.Fatalf("Go refs = %#v, %v", refs, err)
	}
	for i, r := range refs {
		if r.line != i+2 || (r.target != "packages/b" && r.target != "packages/b/decoder.go") {
			t.Fatalf("Go ref = %#v", r)
		}
	}
	refs, err = buildReferences("packages/a/BUILD.bazel", []byte("load(\"//packages/b:defs.bzl\", \"rule\")\nrule(\n deps = select({\"//conditions:default\": [\"//packages/b:lib\"]}),\n visibility = [\"//not/a/dependency:__pkg__\"],\n)\n"))
	if err != nil || len(refs) != 2 || refs[0].target != "packages/b/defs.bzl" || refs[1].target != "packages/b" {
		t.Fatalf("BUILD refs = %#v, %v", refs, err)
	}
	refs, err = dockerReferences("packages/a/Dockerfile", []byte("COPY packages/b/decoder.go ./\nCOPY --from=builder /out/b /bin/b\nCOPY [\"packages/b\", \"/src\"]\n"))
	if err != nil || len(refs) != 2 || refs[0].line != 1 || refs[1].line != 3 {
		t.Fatalf("Docker refs = %#v, %v", refs, err)
	}
}

func TestRule4IdentifierOfAnotherComponentsPackage(t *testing.T) {
	idx := newHeadIndex()
	if err := idx.addGo("packages/b/claim/claim.go", "b", []byte("package claim\n")); err != nil {
		t.Fatal(err)
	}
	mods := []module{{dir: "packages/b", name: "example.test/b"}}
	notes := map[string]note{"a": {id: "a", paths: []string{"packages/a"}}, "b": {id: "b", paths: []string{"packages/b"}}}
	comment := "// It splits a token as claim.Token.Cut does.\n"
	rows, err := idx.fileCandidates("packages/a/a.go", "a", []byte("package a\n\n"+comment), mods, map[string]bool{}, notes)
	want := []candidate{{"a", "b", "packages/a/a.go", 3, "identifier", "claim.Token", "packages/b/claim"}}
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %#v, %v", rows, err)
	}
	for _, imports := range []string{"import \"example.test/b/claim\"\n", "import claim \"example.test/other\"\n"} {
		rows, err = idx.fileCandidates("packages/a/a.go", "a", []byte("package a\n\n"+imports+comment), mods, map[string]bool{}, notes)
		if err != nil || len(rows) != 0 {
			t.Fatalf("%q: rows = %#v, %v", imports, rows, err)
		}
	}
}

func TestRule4EnvWildcardMatchesByPrefix(t *testing.T) {
	idx := newHeadIndex()
	if err := idx.addGo("packages/b/main.go", "b", []byte("package main\n\nimport \"os\"\n\nvar id = os.Getenv(\"DISPATCH_APP_ID\")\n")); err != nil {
		t.Fatal(err)
	}
	idx.addScript("packages/c/env.ts", "c", []byte("export const pem =\n  process.env[\"DISPATCH_APP_PEM_B64\"];\n"))
	got := idx.envMatches("set the DISPATCH_APP_* variables, not DISPATCH_APPS", "a")
	sortMatches(got)
	want := []match{{8, "b", "DISPATCH_APP_*", "packages/b/main.go:5 DISPATCH_APP_ID"}, {8, "c", "DISPATCH_APP_*", "packages/c/env.ts:2 DISPATCH_APP_PEM_B64"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("matches = %#v", got)
	}
	if got := idx.envMatches("DISPATCH_APP_ID", "b"); len(got) != 0 {
		t.Fatalf("reader's own variable matched: %#v", got)
	}
}

func TestRule4RoutePatterns(t *testing.T) {
	idx := newHeadIndex()
	body := "package b\n\nfunc serve() {\n\tmux.HandleFunc(\"GET /legion/v1/issues/{key}/record\", record)\n}\n"
	if err := idx.addGo("packages/b/server.go", "b", []byte(body)); err != nil {
		t.Fatal(err)
	}
	if len(idx.routes) != 1 || !reflect.DeepEqual(idx.routes[0].segs, []string{"legion", "v1", "issues", "*", "record"}) {
		t.Fatalf("routes = %#v", idx.routes)
	}
	got := idx.routeMatches("reads /legion/v1/issues/ACME-7/record.", "a")
	want := []match{{6, "b", "/legion/v1/issues/ACME-7/record", "packages/b/server.go:4 GET /legion/v1/issues/{key}/record"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("matches = %#v", got)
	}
	if got := idx.routeMatches("reads /legion/v1/issues/ACME-7", "a"); len(got) != 0 {
		t.Fatalf("shorter path matched: %#v", got)
	}
}

func TestRule4ConstantOfAnotherComponent(t *testing.T) {
	idx := newHeadIndex()
	body := "package cipher\n\nconst TokenFileSetting = \"DISPATCH_TOKEN_FILE\"\n\nconst (\n\tKindA Kind = \"kind-a\"\n\tKindB = Kind(\"kind-b\")\n\tpair, other = \"x\", \"y\"\n\tempty = \"\"\n\tjoined = \"a\" + \"b\"\n\tword = \"error\"\n)\n"
	if err := idx.addGo("packages/b/cipher/client.go", "b", []byte(body)); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]constant{
		"DISPATCH_TOKEN_FILE": {"b": {"TokenFileSetting", site{"packages/b/cipher/client.go", 3}}},
		"kind-a":              {"b": {"KindA", site{"packages/b/cipher/client.go", 6}}},
		"kind-b":              {"b": {"KindB", site{"packages/b/cipher/client.go", 7}}},
		"error":               {"b": {"word", site{"packages/b/cipher/client.go", 11}}},
	}
	if !reflect.DeepEqual(idx.consts, want) {
		t.Fatalf("consts = %#v", idx.consts)
	}
	notes := map[string]note{"a": {id: "a", paths: []string{"packages/a"}}, "b": {id: "b", paths: []string{"packages/b"}}}
	src := "package a\n\nvar env = []string{\"DISPATCH_TOKEN_FILE=/run/token\", \"kind-a\", \"kind-a-b\", \"error\"}\n"
	rows, err := idx.fileCandidates("packages/a/a.go", "a", []byte(src), nil, map[string]bool{}, notes)
	wantRows := []candidate{
		{"a", "b", "packages/a/a.go", 3, "constant", "DISPATCH_TOKEN_FILE", "packages/b/cipher/client.go:3 TokenFileSetting"},
		{"a", "b", "packages/a/a.go", 3, "constant", "kind-a", "packages/b/cipher/client.go:6 KindA"},
	}
	if err != nil || !reflect.DeepEqual(sortCandidates(rows), wantRows) {
		t.Fatalf("rows = %#v, %v", rows, err)
	}
	if got := idx.constantMatches(goText{"string", 1, "kind-a", false}, "b"); len(got) != 0 {
		t.Fatalf("declarer's own constant matched: %#v", got)
	}
}

func TestRule4ReadsProductionText(t *testing.T) {
	for file, want := range map[string]bool{
		"packages/a/scripts/gate.jq": true, "packages/a/run.sh": true, "packages/a/tool.py": true, "packages/a/helper": true,
		"packages/a/deploy/compose/app.compose.yml": true, "packages/a/boot.sh.tmpl": true, "packages/a/.env.example": true, "packages/a/run.ts": true,
		"packages/a/run.test.sh": false, "packages/a/run_test.sh": false, "packages/a/test-rows-1.sh": false,
		"packages/a/tests/x.py": false, "packages/a/test/app.yml": false,
	} {
		if got := textCandidate(file); got != want {
			t.Errorf("textCandidate(%q) = %v", file, got)
		}
	}
	if textFile([]byte("\x1f\x8b\x08\x00\x00\x00")) || !textFile([]byte("services:\n  app:\n")) {
		t.Error("textFile does not tell binary bytes from text")
	}
	idx := newHeadIndex()
	if err := idx.addGo("packages/b/main.go", "b", []byte("package main\n\nimport \"os\"\n\nconst consumer = \"legion-dispatch\"\n\nvar u = os.Getenv(\"STORE_URL\")\n")); err != nil {
		t.Fatal(err)
	}
	notes := map[string]note{"a": {id: "a", paths: []string{"packages/a"}}, "b": {id: "b", paths: []string{"packages/b"}}}
	src := "#!/bin/sh\n# reads packages/b/main.go\nurl=\"$STORE_URL\"\nname='legion-dispatch'\n"
	rows, err := idx.fileCandidates("packages/a/run.sh", "a", []byte(src), nil, map[string]bool{"packages/b/main.go": true}, notes)
	want := []candidate{
		{"a", "b", "packages/a/run.sh", 2, "path", "packages/b/main.go", "packages/b/main.go"},
		{"a", "b", "packages/a/run.sh", 3, "env", "STORE_URL", "packages/b/main.go:7"},
		{"a", "b", "packages/a/run.sh", 4, "constant", "legion-dispatch", "packages/b/main.go:5 consumer"},
	}
	if err != nil || !reflect.DeepEqual(sortCandidates(rows), want) {
		t.Fatalf("rows = %#v, %v", rows, err)
	}
}

func sortMatches(m []match) {
	slices.SortFunc(m, func(a, b match) int {
		return cmp.Or(cmp.Compare(a.owner, b.owner), cmp.Compare(a.evidence, b.evidence))
	})
}
