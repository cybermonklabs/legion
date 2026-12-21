package api

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestReadinessAcceptanceCarryMatrix(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pass bool
	}{
		{name: "own_commit"},
		{name: "three_parents"},
		{name: "other_branch"},
		{name: "replaced_head"},
		{name: "edited_base_merge", pass: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, h := newAcceptanceGateRig(t, true)
			o := h.Origin
			work := o.Clone(t)
			git := func(args ...string) string { return o.Git(t, work, args...) }
			parents := func(commit string, want ...string) {
				t.Helper()
				if got := strings.Fields(git("show", "-s", "--format=%P", commit)); !slices.Equal(got, want) {
					t.Fatalf("parents of %s: got %v, want %v", commit, got, want)
				}
			}
			merge := func(tree, message string, parents ...string) string {
				args := []string{"commit-tree", tree, "-m", message}
				for _, parent := range parents {
					args = append(args, "-p", parent)
				}
				return git(args...)
			}
			requireReady := func(head string, want bool) {
				t.Helper()
				results, readiness := r.readinessAt(t, head, 70)
				if !results.Read || !results.AcceptanceRequired || results.AcceptancePassed != want || readiness.Ready != want ||
					!want && readiness.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
					t.Fatalf("owner acceptance at %s: results=%+v readiness=%+v; want read and required acceptance, passed=%t, and an acceptance-specific refusal when held",
						head, results, readiness, want)
				}
			}

			main, own := o.SHA("main"), o.SHA("p11")
			mergedBase := o.Commit(t, work, main, "advance main", map[string]string{"base.txt": "a base change\n"})
			base := o.Commit(t, work, mergedBase, "advance main again", map[string]string{"next-base.txt": "another base change\n"})
			parents(mergedBase, main)
			parents(base, mergedBase)
			if got := git("merge-base", own, base); got != main {
				t.Fatalf("merge base of the pull request and main: got %s, want %s", got, main)
			}
			o.Git(t, o.Repository(), "update-ref", "refs/heads/main", main)
			o.Git(t, o.Repository(), "update-ref", "refs/heads/main", base, main)
			if tag := h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, r.repo); tag.RowsAffected() != 1 {
				t.Fatalf("advance the stored base: updated %d repository rows, want 1", tag.RowsAffected())
			}
			r.base = base

			accepted := own
			var head string
			var added []string // The commits at head that neither accepted nor main holds.
			var cleanControl string
			if row.name == "own_commit" {
				head = o.Commit(t, work, own, "commit after acceptance", map[string]string{"own.txt": "a new change\n"})
				parents(head, own)
				added = []string{head}
			} else {
				// The first merge takes a commit held by main, not its current tip.
				cleanTree := git("merge-tree", "--write-tree", own, mergedBase)
				clean := merge(cleanTree, "merge the base", own, mergedBase)
				parents(clean, own, mergedBase)
				switch row.name {
				case "three_parents":
					// Keep the clean tree and both parents; only add main's old head as a third parent.
					head = merge(cleanTree, "merge the base with a third parent", own, mergedBase, main)
					parents(head, own, mergedBase, main)
					added = []string{head}
				case "other_branch":
					// Both branches start with clean base merges. The final merge has no parent on
					// main, and there is no one-parent commit in the range to mask that error.
					accepted = clean
					other := merge(cleanTree, "merge the base on another branch", own, mergedBase)
					parents(other, own, mergedBase)
					o.Git(t, work, "branch", "other-carry", other)
					head = merge(git("merge-tree", "--write-tree", accepted, "other-carry"), "merge another branch", accepted, other)
					parents(head, accepted, other)
					for _, parent := range []string{accepted, other} {
						if got := git("rev-list", parent, "^"+base); got == "" {
							t.Fatalf("main already holds %s; neither parent of the final merge may be on main", parent)
						}
					}
					added = []string{head, other}
				case "replaced_head":
					// Rewrite only the merge message. The clean tree and parents still match,
					// but the branch no longer contains the exact commit that was accepted.
					accepted = clean
					head = merge(cleanTree, "rewrite the base merge", own, mergedBase)
					parents(head, own, mergedBase)
					added = []string{head}
				case "edited_base_merge":
					cleanControl = clean
					secondTree := git("merge-tree", "--write-tree", clean, base)
					git("read-tree", "--reset", "-u", secondTree)
					if err := os.WriteFile(filepath.Join(work, "edit.txt"), []byte("an edit recorded by the merge\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					git("add", "--", "edit.txt")
					head = merge(git("write-tree"), "merge the rest of main with an edit", clean, base)
					parents(head, clean, base)
					if got := git("diff", "--name-only", secondTree, head); got != "edit.txt" {
						t.Fatalf("paths changed from a clean remerge: got %q, want edit.txt", got)
					}
					added = []string{head, clean}
				}
			}

			if got := git("rev-list", accepted, "^"+head); row.name == "replaced_head" && got != accepted || row.name != "replaced_head" && got != "" {
				t.Fatalf("accepted history missing at %s: %q; want only %s missing in replaced_head and none otherwise", head, got, accepted)
			}
			got := strings.Fields(git("rev-list", head, "^"+accepted, "^"+base))
			slices.Sort(got)
			slices.Sort(added)
			if !slices.Equal(got, added) {
				t.Fatalf("commits new to both the accepted head and main: got %v, want %v", got, added)
			}

			const ref = "refs/heads/b70"
			o.Push(t, work, accepted, head)
			o.Git(t, o.Repository(), "update-ref", ref, accepted)
			r.head(t, 70, "b70", accepted, nil)
			requireReady(accepted, false)
			passOwnerAcceptance(t, r, accepted)
			requireReady(accepted, true)
			from := accepted
			if cleanControl != "" {
				o.Git(t, o.Repository(), "update-ref", ref, cleanControl, from)
				r.head(t, 70, "b70", cleanControl, nil)
				requireReady(cleanControl, true)
				from = cleanControl
			}
			o.Git(t, o.Repository(), "update-ref", ref, head, from)
			r.head(t, 70, "b70", head, nil)
			t.Logf("main=%s accepted=%s current=%s commits new to both=%v", base, accepted, head, got)
			requireReady(head, row.pass)
		})
	}
}
