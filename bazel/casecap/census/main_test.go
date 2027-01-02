package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCollectExactTagWithTesthooks(t *testing.T) {
	dir := t.TempDir()
	var files []string
	reasons := map[string]string{}
	for _, fixture := range []struct {
		file, constraint, test string
	}{
		{"bare_test.go", "natslive", "TestBare"},
		{"compound_test.go", "natslive && testhooks", "TestCompound"},
		{"untagged_test.go", "", "TestUntagged"},
		{"other_test.go", "smoke", "TestOtherTag"},
		{"alternative_test.go", "natslive || smoke", "TestAlternative"},
		{"reordered_test.go", "testhooks && natslive", "TestReordered"},
		{"extra_test.go", "natslive && testhooks && smoke", "TestExtra"},
	} {
		text := "package fixture\n\nimport \"testing\"\n\nfunc " + fixture.test + "(t *testing.T) {}\n"
		if fixture.constraint != "" {
			text = "//go:build " + fixture.constraint + "\n\n" + text
		}
		file := filepath.Join(dir, fixture.file)
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
		reasons[fixture.test] = fmt.Sprintf("the build constraint of %s is %q and this target runs the tests of the files tagged %q", file, fixture.constraint, "natslive")
	}

	cache := map[string]parsed{}
	matched := map[string]bool{}
	for _, tc := range []struct {
		name      string
		tags      []string
		run, skip string
		want      []string
		left      []string
	}{
		{
			name: "compound_with_testhooks",
			tags: []string{"natslive", "testhooks", "smoke"},
			want: []string{"TestBare", "TestCompound"},
			left: []string{"TestUntagged", "TestOtherTag", "TestAlternative", "TestReordered", "TestExtra"},
		},
		{
			name: "compound_without_testhooks",
			tags: []string{"natslive", "smoke"},
			want: []string{"TestBare"},
			left: []string{"TestUntagged", "TestOtherTag", "TestAlternative"},
		},
		{
			name: "compound_without_requested_tag",
			tags: []string{"testhooks", "smoke"},
			want: []string{},
			left: []string{"TestUntagged", "TestOtherTag", "TestAlternative"},
		},
		{
			name: "explicit_run_overrides_exact_tag",
			tags: []string{"natslive", "testhooks", "smoke"},
			run:  "^Test(Untagged|OtherTag)$",
			want: []string{"TestUntagged", "TestOtherTag"},
		},
		{
			name: "explicit_run_keeps_build_constraints",
			tags: []string{"natslive", "smoke"},
			run:  "^Test(Compound|Untagged)$",
			want: []string{"TestUntagged"},
		},
		{
			name: "explicit_run_keeps_parent_skip",
			tags: []string{"natslive", "testhooks", "smoke"},
			run:  "^Test(Bare|Compound|Untagged|OtherTag)$",
			skip: "^TestCompound$|^TestOtherTag$",
			want: []string{"TestBare", "TestUntagged"},
		},
		{
			name: "child_skip_keeps_parent",
			tags: []string{"natslive", "testhooks", "smoke"},
			run:  "^TestCompound$/child",
			skip: "^TestCompound$/child",
			want: []string{"TestCompound"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, left, err := collect(request{
				Label:    "//fixture:tagged_test",
				Files:    files,
				Tags:     tc.tags,
				Arch:     "amd64",
				Run:      tc.run,
				Skip:     tc.skip,
				ExactTag: "natslive",
				Shards:   1,
			}, cache, matched)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("collect() = %q, want %q", got, tc.want)
			}
			if tc.run != "" {
				return
			}
			var want []absent
			for _, name := range tc.left {
				want = append(want, absent{Name: name, Reason: reasons[name]})
			}
			if !slices.Equal(left, want) {
				t.Errorf("collect() left out %+v, want %+v", left, want)
			}
		})
	}
}

// The rules_go test main lists a func whose parameter is *X.T, whatever X names and whatever type
// parameters the func has, and none whose parameter has no qualifier, so the census of a target lists
// the same and its shards match the binary's.
func TestSourceOfListsACaseOnlyThroughAQualifier(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a_test.go")
	text := "package a\n\nimport (\n\t. \"testing\"\n\ttt \"testing\"\n\th \"example.com/h\"\n)\n\n" +
		"func TestDotted(t *T) {}\n\nfunc TestSelector[P int](t *tt.T) {}\n\nfunc Testgone[P int](t *T) {}\n\n" +
		"func TestMain[P any](t *T) {}\n\nfunc TestHelper(t *h.T) {}\n\nfunc TestKept(t *tt.T) {}\n"
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := source(file)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"TestSelector", "TestHelper", "TestKept"}; !slices.Equal(p.tests, want) {
		t.Errorf("sourceOf() listed %q, want %q", p.tests, want)
	}
}

// A case is a declaration the parser reads, whatever the file's build constraint, as the pinned
// rules_go test main or go test reads it. A line of a string or a comment that looks like one is no
// case, nor is TestMain, nor a func that returns a value. go test also takes a func with an empty
// result list, but not a name with a lower-case letter after Test, and a *T with no qualifier where
// T is testing.T: under a dot import, or through an alias of the package, in any of its files. A
// qualifier that names no import of testing makes a case unless the file shows that its type is not
// testing.T. go build reads no file whose name starts with a dot, or with _ but not _cgo, which the
// pinned rules_go compiles.
func TestDeclaredReadsTheCasesOfEachFileWhateverItsConstraint(t *testing.T) {
	dir := t.TempDir()
	var input, want strings.Builder
	for _, fixture := range []struct{ name, text, cases string }{
		{"a_test.go", "package a\n\nimport \"testing\"\n\nfunc /* note */ TestLive(t *testing.T) {}\n\n" +
			"func TestMain(m *testing.M) {}\n\nconst source = `\nfunc TestGone(t *testing.T) {}\n`\n\n" +
			"/*\nfunc TestCommented(t *testing.T) {}\n*/\n\nfunc TestResult(t *testing.T) int { return 0 }\n\n" +
			"func TestEmptyResults(t *testing.T) () {}\n", "TestLive TestEmptyResults"},
		{"b_test.go", "//go:build never\n\npackage a\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {}\n\n" +
			"func FuzzTagged(f *testing.F) {}\n\nfunc ExampleTagged() {\n\t// Output:\n}\n\nfunc ExampleNoOutput() {}\n",
			"TestTagged FuzzTagged ExampleTagged"},
		{"c_test.go", "package a\n\nimport tt `testing`\n\nfunc TestRaw(t *tt.T) {}\n", "TestRaw"},
		{"d_test.go", "package a\n\nimport . `testing`\n\nfunc TestDotted(t *T) {}\n\nfunc FuzzDotted(f *F) {}\n\n" +
			"func Testdotted(t *T) {}\n", "TestDotted FuzzDotted"},
		{"f_test.go", "package a\n\nimport \"testing\"\n\ntype T = testing.T\n\nfunc TestAlias(t *T) {}\n\n" +
			"func Testlower(t *testing.T) () {}\n", "TestAlias"},
		{"e_test.go", "package a\n\nfunc TestNoImport(t *testing.T) {}\n\nfunc FuzzNoImport(f *testing.F) {}\n", ""},
		{"_scratch_test.go", "package a\n\nfunc (\n", ""},
		{".scratch_test.go", "package a\n\nfunc (\n", ""},
		{"_cgo_live_test.go", "package a\n\nimport \"testing\"\n\nfunc TestCgoName(t *testing.T) {}\n", "TestCgoName"},
		{"other/other_test.go", "package other\n\ntype T struct{}\n\nfunc TestStruct(t *T) {}\n", ""},
		{"defined/defined_test.go", "package defined\n\nimport \"testing\"\n\ntype T testing.T\n\nfunc TestDefined(t *T) {}\n", ""},
		{"chain/chain_test.go", "package chain\n\nimport tt \"testing\"\n\ntype T = U\n\ntype U = (tt.T)\n\nfunc TestChain(t *T) {}\n", "TestChain"},
		// lib/lib.go, which is no input, declares the alias. Another file of lib_test, or of a
		// source set that names it, could declare one too.
		{"lib/lib_test.go", "package lib\n\nfunc TestLib(t *T) {}\n", "TestLib"},
		{"lib/ext_test.go", "package lib_test\n\nfunc TestExternal(t *T) {}\n", "TestExternal"},
		// The rules_go test main reads no type parameters, and go test takes a generic TestMain with
		// a parameter *T as a test. Go 1.27.5 stops with an internal compiler error on each generated
		// main, but a compiler that instantiates the func runs it.
		{"generic/g_test.go", "package generic\n\nimport \"testing\"\n\nfunc TestRulesGo[P int](t *testing.T) {}\n\n" +
			"func FuzzRulesGo[P int](f *testing.F) {}\n\nfunc TestResults[P int](t *testing.T) () {}\n\n" +
			"func TestBare[T any](t *T) {}\n", "TestRulesGo FuzzRulesGo"},
		{"genericmain/m_test.go", "package genericmain\n\ntype T struct{}\n\nfunc TestMain[T any](t *T) {}\n", "TestMain"},
		{"genericdot/d_test.go", "package genericdot\n\nimport . \"testing\"\n\nfunc Testgone[P int](t *T) {}\n\n" +
			"func TestBare[P int](t *T) {}\n\nfunc TestMain[P int](t *T) {}\n", "TestMain"},
	} {
		file := filepath.Join(dir, fixture.name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(fixture.text), 0600); err != nil {
			t.Fatal(err)
		}
		input.WriteString(file + "\x00")
		for _, name := range strings.Fields(fixture.cases) {
			want.WriteString(file + "\t" + name + "\n")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "lib", "lib.go"), []byte("package lib\n\nimport \"testing\"\n\ntype T = testing.T\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := declared(strings.NewReader(input.String()), &out); err != nil {
		t.Errorf("declared() = %v", err)
	} else if got := out.String(); got != want.String() {
		t.Errorf("declared() wrote %q, want %q", got, want.String())
	}

	broken := filepath.Join(dir, "broken_test.go")
	if err := os.WriteFile(broken, []byte("package a\n\nfunc TestBroken(t *testing.T) {\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, input, want string }{
		{"a file that does not parse", input.String() + broken + "\x00", "broken_test.go"},
		{"a missing file", filepath.Join(dir, "gone_test.go") + "\x00", "gone_test.go"},
		{"a path with no NUL byte after it", filepath.Join(dir, "a_test.go"), "NUL"},
		{"an empty name", filepath.Join(dir, "a_test.go") + "\x00\x00", "empty name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := declared(strings.NewReader(tc.input), &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("declared() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// A parameter that does not name testing's type through its file's import of testing makes a case
// unless its file alone shows that no build makes it testing's type. The census reads no other
// file: go test can name any Go file of the directory, whatever its build constraint, and a Bazel
// target names its own sources and the packages of its imports. A file that a build constraint or
// its name can leave out holds each such case whatever its declarations.
func TestDeclaredCountsAnOpenCaseUnlessItsFileShowsItIsNone(t *testing.T) {
	dir := t.TempDir()
	const alias = "import \"testing\"\n\ntype T = testing.T\n"
	var input, want strings.Builder
	for _, fixture := range []struct{ name, text, cases string }{
		// -tags rigalias lists TestGone in tag/, whose test file the tag selects, and in rev/, whose
		// alias it selects.
		{"tag/aa_good.go", "//go:build rigalias\n\npackage tag\n\n" + alias, ""},
		{"tag/zz_other.go", "//go:build !rigalias\n\npackage tag\n\ntype T = int\n", ""},
		{"tag/extra_test.go", "//go:build rigalias\n\npackage tag\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"rev/zz_good.go", "//go:build rigalias\n\npackage rev\n\n" + alias, ""},
		{"rev/aa_other.go", "//go:build !rigalias\n\npackage rev\n\ntype T = int\n", ""},
		{"rev/extra_test.go", "package rev\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		// Each of these files a build can leave out, so its case counts, though T is a struct in it.
		{"gobuild/g_test.go", "//go:build !amd64\n\npackage gobuild\n\ntype T = struct{}\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"gobuildtab/g_test.go", "//go:build\t!amd64\n\npackage gobuildtab\n\ntype T = struct{}\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"plus/p_test.go", "// +build ignore\n\npackage plus\n\ntype T = struct{}\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"plusnospace/p_test.go", "//+build ignore\n\npackage plusnospace\n\ntype T = struct{}\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"goos/x_windows_test.go", "package goos\n\ntype T = struct{}\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"goarch/x_linux.x_test.go", "package goarch\n\ntype T = struct{}\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		// Another file, or another package's T, decides: each counts.
		{"osalias/types_linux.go", "package osalias\n\n" + alias, ""},
		{"osalias/o_test.go", "package osalias\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"helper/helper.go", "package helper\n\ntype T = int\n", ""},
		{"cross/x_test.go", "package cross\n\nimport \"example.com/fixture/helper\"\n\ntype T = helper.T\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"named/x_test.go", "package named\n\nimport h \"example.com/fixture/helper\"\n\nfunc TestGone(t *h.T) {}\n", "TestGone"},
		{"std/s_test.go", "package std\n\nimport \"strings\"\n\ntype T = strings.Builder\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		// A file of the package can declare int as testing.T.
		{"predeclared/p_test.go", "package predeclared\n\ntype T = int\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		{"generic/g_test.go", "package generic\n\nimport \"testing\"\n\ntype G[P any] = testing.T\n\ntype T = G[int]\n\nfunc TestGone(t *T) {}\n", "TestGone"},
		// The pinned rules_go test main takes any *X.T after Test and no result list, with no
		// lower-case rule; go test takes the empty result list.
		{"rulesgo/r_test.go", "package rulesgo\n\nimport h \"example.com/fixture/helper\"\n\nfunc Testgone(t *h.T) {}\n\n" +
			"func Testempty(t *h.T) () {}\n\nfunc FuzzEmpty(f *h.F) () {}\n", "Testgone FuzzEmpty"},
		// The file shows that T is no type of testing in any build that holds it.
		{"local/l_test.go", "package local\n\ntype T = struct{}\n\nfunc TestGone(t *T) {}\n", ""},
		{"ptr/p_test.go", "package ptr\n\nimport \"testing\"\n\ntype T = *testing.T\n\nfunc TestGone(t *T) {}\n", ""},
		{"bench/b_test.go", "package bench\n\nimport \"testing\"\n\ntype T = testing.B\n\nfunc TestGone(t *T) {}\n", ""},
		{"value/v_test.go", "package value\n\nvar T int\n\nfunc TestGone(t *T) {}\n", ""},
		{"noimport/n_test.go", "package noimport\n\nimport h \"example.com/fixture/helper\"\n\nvar _ h.T\n\nfunc TestGone(t *x.T) {}\n", ""},
	} {
		file := filepath.Join(dir, fixture.name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(fixture.text), 0600); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(fixture.name, "_test.go") {
			continue
		}
		input.WriteString(file + "\x00")
		for _, name := range strings.Fields(fixture.cases) {
			want.WriteString(file + "\t" + name + "\n")
		}
	}
	var out bytes.Buffer
	if err := declared(strings.NewReader(input.String()), &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != want.String() {
		t.Errorf("declared() wrote %q, want %q", got, want.String())
	}
}
