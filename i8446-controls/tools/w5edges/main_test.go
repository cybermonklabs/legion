package main

import (
	"reflect"
	"testing"
)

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
