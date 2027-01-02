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
// case, nor is TestMain, nor a func that returns a value. The pinned rules_go test main takes any
// qualifier of T, whatever the import. go test also takes a func with an empty result list and a *T
// with no qualifier, under a dot import or a local alias, but not a name with a lower-case letter
// after Test; -declared lists what either takes and -declared-rules-go what rules_go takes.
func TestDeclaredReadsTheCasesOfEachFileWhateverItsConstraint(t *testing.T) {
	dir := t.TempDir()
	var input, want, wantRulesGo strings.Builder
	for _, fixture := range []struct{ name, text, cases, goTest string }{
		{"a_test.go", "package a\n\nimport \"testing\"\n\nfunc /* note */ TestLive(t *testing.T) {}\n\n" +
			"func TestMain(m *testing.M) {}\n\nconst source = `\nfunc TestGone(t *testing.T) {}\n`\n\n" +
			"/*\nfunc TestCommented(t *testing.T) {}\n*/\n\nfunc TestResult(t *testing.T) int { return 0 }\n\n" +
			"func TestEmptyResults(t *testing.T) () {}\n", "TestLive", "TestEmptyResults"},
		{"b_test.go", "//go:build never\n\npackage a\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {}\n\n" +
			"func FuzzTagged(f *testing.F) {}\n\nfunc ExampleTagged() {\n\t// Output:\n}\n\nfunc ExampleNoOutput() {}\n",
			"TestTagged FuzzTagged ExampleTagged", ""},
		{"c_test.go", "package a\n\nimport tt `testing`\n\nfunc TestRaw(t *tt.T) {}\n", "TestRaw", ""},
		{"d_test.go", "package a\n\nimport . `testing`\n\nfunc TestDotted(t *T) {}\n", "", "TestDotted"},
		{"f_test.go", "package a\n\nimport \"testing\"\n\ntype T = testing.T\n\nfunc TestAlias(t *T) {}\n\n" +
			"func Testlower(t *testing.T) () {}\n", "", "TestAlias"},
		{"e_test.go", "package a\n\nfunc TestNoImport(t *testing.T) {}\n", "TestNoImport", ""},
	} {
		file := filepath.Join(dir, fixture.name)
		if err := os.WriteFile(file, []byte(fixture.text), 0600); err != nil {
			t.Fatal(err)
		}
		input.WriteString(file + "\x00")
		for _, name := range strings.Fields(fixture.cases) {
			want.WriteString(file + "\t" + name + "\n")
			wantRulesGo.WriteString(file + "\t" + name + "\n")
		}
		for _, name := range strings.Fields(fixture.goTest) {
			want.WriteString(file + "\t" + name + "\n")
		}
	}
	for _, mode := range []struct {
		goTest bool
		want   string
	}{{true, want.String()}, {false, wantRulesGo.String()}} {
		var out bytes.Buffer
		if err := declared(strings.NewReader(input.String()), &out, mode.goTest); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != mode.want {
			t.Errorf("declared(goTest=%v) wrote %q, want %q", mode.goTest, got, mode.want)
		}
	}

	broken := filepath.Join(dir, "broken_test.go")
	if err := os.WriteFile(broken, []byte("package a\n\nfunc TestBroken(t *testing.T) {\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, input, want string }{
		{"a file that does not parse", input.String() + broken + "\x00", "broken_test.go"},
		{"a missing file", filepath.Join(dir, "gone_test.go") + "\x00", "gone_test.go"},
		{"a path with no NUL byte after it", filepath.Join(dir, "a_test.go"), "NUL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := declared(strings.NewReader(tc.input), &bytes.Buffer{}, true)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("declared() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}
