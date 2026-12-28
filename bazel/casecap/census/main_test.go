package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
