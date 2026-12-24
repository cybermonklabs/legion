package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const rolePushWritesDuringPush = `if [ -n "$is_push" ] && [ -z "$is_dry" ] && [ ! -e "$0.raced" ]; then : >"$0.raced"; printf 'raced\n' >"$PWD/` + rolePushRaceFile + `"; fi`

const rolePushRaceFile = "raced.txt"

func TestAWriteDuringThePushWaitsForTheNextCommand(t *testing.T) {
	t.Parallel()
	impl, rev := rolePushImplementer, rolePushReviewer
	rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
		f := newRolePushFixture(t, form, rolePushWritesDuringPush)
		p, e, y, q := f.descendant()
		written := func(c rolePushChange) rolePushCommit {
			return rolePushCommit{change: c.change, author: impl, file: "waiting.txt", content: rolePushWaitingContent, lacks: rolePushRaceFile}
		}
		under := rolePushCommit{change: p.change, author: impl}
		want := rolePushWant{
			refs: []rolePushRef{
				{ref: "refs/heads/be", commits: []rolePushCommit{written(e), under}},
				{ref: "refs/heads/by", commits: []rolePushCommit{written(y), written(e), under}},
				{ref: "refs/heads/bq"},
			},
			rewrites:  []rolePushRewrite{{role: "implementer", author: impl, change: p.change, old: p.commit}},
			same:      map[string]rolePushIdentity{q.commit: rev},
			ids:       []rolePushIDs{{argument: "mine()", commits: 2, words: 1, bound: rolePushRevisionBound}},
			snapshots: rolePushTakesOneSnapshot,
		}
		f.pushAndCheck([]string{"git", "push", "-r", "mine()"}, want)
		f.onlyRefs(want)
		if _, err := os.Stat(filepath.Join(f.repo, rolePushRaceFile)); err != nil {
			t.Errorf("the raced write is not on disk after the push: %v", err)
		}
		code, files, stderr := f.alone(impl, "file", "list", "-r", "@")
		if code != 0 || strings.Contains(files+stderr, "stale") || !slices.Contains(strings.Fields(files), rolePushRaceFile) {
			t.Errorf("jj file list -r @ after the push exited %d and printed %q, and %q on standard error; want exit 0, no stale working copy, and %s in @'s tree", code, files, stderr, rolePushRaceFile)
		}
	})
}

func TestALargeNewFilesWarningPrintsOnce(t *testing.T) {
	t.Parallel()
	impl, rev := rolePushImplementer, rolePushReviewer
	const refused = "Refused to snapshot some files"
	rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
		state := func(f *rolePushFixture) rolePushChange {
			c := f.commitOn(rev, impl, "main", rolePushMessage("work", "implementer"))
			f.bookmark("legion/K-1", c.commit)
			f.jj(impl, "edit", c.commit)
			f.writeFile(filepath.Join(f.repo, "waiting.txt"), rolePushWaitingContent)
			f.writeFile(filepath.Join(f.repo, "large.bin"), strings.Repeat("x", 2<<20))
			return c
		}
		twin := newRolePushFixture(t, form, "")
		state(twin)
		_, _, aloneErr := twin.alone(impl, rolePushBookmark...)
		if n := strings.Count(aloneErr, refused); n != 1 {
			t.Fatalf("jj alone printed %q %d times, want once:\n%s", refused, n, aloneErr)
		}
		f := newRolePushFixture(t, form, rolePushRecords)
		c := state(f)
		divergent := f.divergence()
		code, _, stderr := f.push(impl, rolePushBookmark...)
		if code != 0 {
			t.Fatalf("the push exited %d:\n%s", code, stderr)
		}
		if n := strings.Count(stderr, refused); n != 1 {
			t.Errorf("the push printed %q %d times, want once, as jj alone prints it:\n%s", refused, n, stderr)
		}
		want := rolePushSends("legion/K-1", c, "implementer", impl)
		want.rewrites[0].snapshotted = true
		want.refs[0].commits[0].lacks = "large.bin"
		f.check(want, rolePushBookmark, code, stderr, divergent, 0)
	})
}
