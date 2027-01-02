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

// A case is a declaration the parser reads, whatever the file's build constraint, as the pinned
// rules_go test main or go test reads it. A line of a string or a comment that looks like one is no
// case, nor is TestMain, nor a func that returns a value. go test also takes a func with an empty
// result list, but not a name with a lower-case letter after Test, and a *T with no qualifier where
// T is testing.T: under a dot import, or through an alias of the package, in any of its files. A
// qualifier that names no import of testing makes a case only where its type is testing.T.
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
		{"d_test.go", "package a\n\nimport . `testing`\n\nfunc TestDotted(t *T) {}\n\nfunc FuzzDotted(f *F) {}\n", "TestDotted FuzzDotted"},
		{"f_test.go", "package a\n\nimport \"testing\"\n\ntype T = testing.T\n\nfunc TestAlias(t *T) {}\n\n" +
			"func Testlower(t *testing.T) () {}\n", "TestAlias"},
		{"e_test.go", "package a\n\nfunc TestNoImport(t *testing.T) {}\n", ""},
		{"other/other_test.go", "package other\n\ntype T struct{}\n\nfunc TestStruct(t *T) {}\n", ""},
		{"defined/defined_test.go", "package defined\n\nimport \"testing\"\n\ntype T testing.T\n\nfunc TestDefined(t *T) {}\n", ""},
		{"chain/chain_test.go", "package chain\n\nimport tt \"testing\"\n\ntype T = U\n\ntype U = (tt.T)\n\nfunc TestChain(t *T) {}\n", "TestChain"},
		// lib/lib.go, which is no input, declares the alias.
		{"lib/lib_test.go", "package lib\n\nfunc TestLib(t *T) {}\n", "TestLib"},
		{"lib/ext_test.go", "package lib_test\n\nfunc TestExternal(t *T) {}\n", ""},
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
		t.Fatal(err)
	}
	if got := out.String(); got != want.String() {
		t.Errorf("declared() wrote %q, want %q", got, want.String())
	}

	broken := filepath.Join(dir, "broken_test.go")
	if err := os.WriteFile(broken, []byte("package a\n\nfunc TestBroken(t *testing.T) {\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// A file beside a bare *T that does not parse could hold the alias.
	bare := filepath.Join(dir, "bare", "bare_test.go")
	for path, text := range map[string]string{bare: "package bare\n\nfunc TestBare(t *T) {}\n", filepath.Join(dir, "bare", "bare.go"): "package bare\n\nfunc (\n"} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, input, want string }{
		{"a file that does not parse", input.String() + broken + "\x00", "broken_test.go"},
		{"a missing file", filepath.Join(dir, "gone_test.go") + "\x00", "gone_test.go"},
		{"a path with no NUL byte after it", filepath.Join(dir, "a_test.go"), "NUL"},
		{"a file beside a bare *T that does not parse", bare + "\x00", "bare.go"},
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
// where go test builds the package with it: in some build configuration, the package's types make
// it testing.T. Each fixture's comment says what the pinned go test -list gives for it.
func TestDeclaredResolvesAParameterByTheTypesOfItsBuild(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	const alias = "import \"testing\"\n\ntype T = testing.T\n"
	write("go.mod", "module example.com/fixture\n\ngo 1.22\n")
	// -tags rigalias lists TestGone, whichever file name sorts first.
	for _, files := range [][2]string{{"tag/aa_good.go", "tag/zz_other.go"}, {"rev/zz_good.go", "rev/aa_other.go"}} {
		pkg := filepath.Dir(files[0])
		write(files[0], "//go:build rigalias\n\npackage "+pkg+"\n\n"+alias)
		write(files[1], "//go:build !rigalias\n\npackage "+pkg+"\n\ntype T = int\n")
		write(pkg+"/extra_test.go", "//go:build rigalias\n\npackage "+pkg+"\n\nfunc TestGone(t *T) {}\n")
	}
	// Lists TestGone: helper.Alias is testing.T.
	write("helper/helper.go", "package helper\n\nimport \"testing\"\n\ntype Alias = testing.T\n")
	write("cross/x_test.go", "package cross\n\nimport \"example.com/fixture/helper\"\n\ntype T = helper.Alias\n\nfunc TestGone(t *T) {}\n")
	// Lists TestGone: the external test package reads the alias of an internal test file.
	write("ext/ext.go", "package ext\n")
	write("ext/export_test.go", "package ext\n\n"+alias)
	write("ext/x_test.go", "package ext_test\n\nimport \"example.com/fixture/ext\"\n\nfunc TestGone(t *ext.T) {}\n")
	// Builds no test binary: the type is another package's.
	write("std/s_test.go", "package std\n\nimport \"strings\"\n\ntype T = strings.Builder\n\nfunc TestGone(t *T) {}\n")
	write("other/o_test.go", "package other\n\nimport \"example.com/fixture/helper\"\n\nfunc TestGone(t *helper.T) {}\n")
	// Lists TestBare: go build skips a file whose name starts with _ or a dot.
	write("ign/types.go", "package ign\n\n"+alias)
	write("ign/_scratch.go", "package ign\n\nfunc (\n")
	write("ign/.scratch.go", "package ign\n\nfunc (\n")
	write("ign/i_test.go", "package ign\n\nfunc TestBare(t *T) {}\n")
	// No module of this repository gives check.T, so the census cannot say; the case counts.
	write("third/t_test.go", "package third\n\nimport \"example.org/check\"\n\nfunc TestMaybe(t *check.T) {}\n")
	var input, want strings.Builder
	for _, tc := range []struct{ file, cases string }{
		{"tag/extra_test.go", "TestGone"},
		{"rev/extra_test.go", "TestGone"},
		{"cross/x_test.go", "TestGone"},
		{"ext/x_test.go", "TestGone"},
		{"std/s_test.go", ""},
		{"other/o_test.go", ""},
		{"ign/i_test.go", "TestBare"},
		{"third/t_test.go", "TestMaybe"},
	} {
		file := filepath.Join(dir, tc.file)
		input.WriteString(file + "\x00")
		for _, name := range strings.Fields(tc.cases) {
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

	// A file that go build reads beside the bare *T is left out by a sparse checkout, or does not parse.
	sparse := filepath.Join(dir, "ign", "i_test.go") + "\x00\x00" + filepath.Join(dir, "ign", "more.go") + "\x00"
	write("bad/bad.go", "package bad\n\nfunc (\n")
	bad := write("bad/b_test.go", "package bad\n\nfunc TestBare(t *T) {}\n") + "\x00"
	for _, tc := range []struct{ name, input, want string }{
		{"a Go file beside it outside the sparse checkout", sparse, "more.go is outside the sparse checkout"},
		{"a Go file beside it that does not parse", bad, "bad.go"},
		{"two empty names", "\x00\x00", "more than one empty name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := declared(strings.NewReader(tc.input), &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("declared() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}
