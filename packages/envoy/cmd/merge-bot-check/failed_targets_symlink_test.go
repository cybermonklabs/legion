package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// TestCheckoutFilesFollowsEveryLink reads inputs through a directory link, a file under a
// directory link, a two-hop chain and a link inside a linked directory. For each, a change to the
// real file, and to each link, reaches the target through mergebot.FindCause, and a change to a
// file the target does not read leaves it to land.
func TestCheckoutFilesFollowsEveryLink(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(name, target string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	write("b/data/case.json", "{}\n")
	write("b/data/deep/more.json", "{}\n")
	write("skills/x/SKILL.md", "x\n")
	write("c/final.txt", "final\n")
	write("other/unread.txt", "unread\n")
	write("e/real/file.txt", "inner\n")
	link("a/data", "../b/data")            // a directory link given as an input
	link("pkg/skills/x", "../../skills/x") // a file under a directory link given as an input
	link("hop/one.txt", "two.txt")         // the first hop of a chain
	link("hop/two.txt", "../c/final.txt")  // its second hop
	link("b/data/inner", "../../e/real")   // a link inside the linked directory
	write("real/dir/f.txt", "f\n")
	link("mid", "real/dir")           // an intermediate directory link that a hop's target crosses
	link("top/l.txt", "../mid/f.txt") // a file link whose target path passes through mid
	write("b/inner/file.txt", "inner\n")
	write("b/target.txt", "target\n")
	write("dir/target.txt", "the path a cleaned target would name\n")
	link("dir/link", "../b/inner")                // a link a target meets before its ".."
	link("a/normal", "../dir/link/file.txt")      // the direct path through dir/link: the control
	link("a/dotdot", "../dir/link/../target.txt") // ".." after dir/link applies to b/inner, not dir
	for _, tc := range []struct {
		input   string
		reached []string
	}{
		{"a/data", []string{"a/data", "b/data", "b/data/case.json", "b/data/deep/more.json", "b/data/inner", "e/real/file.txt"}},
		{"pkg/skills/x/SKILL.md", []string{"pkg/skills/x", "skills/x/SKILL.md"}},
		{"hop/one.txt", []string{"hop/one.txt", "hop/two.txt", "c/final.txt"}},
		{"top/l.txt", []string{"top/l.txt", "mid", "real/dir/f.txt"}},
		{"a/normal", []string{"a/normal", "dir/link", "b/inner/file.txt"}},
		{"a/dotdot", []string{"a/dotdot", "dir/link", "b/target.txt"}},
	} {
		files, missing := checkoutFiles(ws, []string{tc.input})
		if len(missing) != 0 {
			t.Fatalf("%s: missing %q", tc.input, missing)
		}
		file, err := json.Marshal(mergebot.FailedTargetsFile{
			Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"},
			GlobalSuffixes: []string{".bzl"}, GlobalDirs: []string{}, Packages: []string{""},
			Targets: []mergebot.FailedTarget{{Label: "//:t", Status: "FAILED", Inputs: files}},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, changed := range append(slices.Clone(tc.reached), "other/unread.txt") {
			want := mergebot.CauseLeaves
			if changed == "other/unread.txt" {
				want = mergebot.CauseLands
			}
			if !slices.Contains(files, changed) && want == mergebot.CauseLeaves {
				t.Errorf("%s: inputs %q omit %s", tc.input, files, changed)
			}
			cause := mergebot.FindCause([]mergebot.FailedJob{{TargetsFile: file}}, []mergebot.MemberChange{{Number: 7, Files: []string{changed}}})
			if verdict, _ := cause.Verdict(); verdict != want {
				t.Errorf("%s: a change to %s is %s, want %s", tc.input, changed, verdict, want)
			}
		}
	}
	// A link cycle ends, also one through a hop's parent directory; a dangling link is missing.
	link("loop/a", "b")
	link("loop/b", "a")
	link("dangling/x", "nowhere")
	link("ploop/a", "../pdir/a")
	link("pdir", "ploop")
	if _, missing := checkoutFiles(ws, []string{"loop/a", "dangling/x", "ploop/a"}); !slices.Equal(missing, []string{"loop/a", "dangling/x", "ploop/a"}) {
		t.Errorf("missing %q, want both cycles and the dangling link", missing)
	}
}
