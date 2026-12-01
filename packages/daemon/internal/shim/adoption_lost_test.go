package shim_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// recordedOperation is the operation the working copy records, read with no snapshot.
func (w podWorkspace) recordedOperation() string {
	w.t.Helper()
	record := w.as("tester", "jj", "--ignore-working-copy", "debug", "working-copy", "--color=never")
	_, rest, found := strings.Cut(record, `Current operation: OperationId("`)
	operation, _, closed := strings.Cut(rest, `")`)
	if !found || !closed || operation == "" {
		w.t.Fatalf("jj debug working-copy printed no recorded operation:\n%s", record)
	}
	return operation
}

// A working copy whose recorded operation no longer loads is brought up to date with no edit
// lost (decision 2 of dispatch://INFRA-3916/comment/40d8243a-d8b2-4f44-bc4f-681443124416). In a
// workspace an issue pod provisions, a role changes a tracked file and writes a new one with no
// jj command between, and another role's workspace writes an operation, abandons the operation
// this working copy recorded (`jj op abandon`) and deletes it (`jj util gc --expire=now`): every
// ordinary jj command here then fails with jj's "Could not read working copy's operation", whose
// hint is `jj workspace update-stale`. The adoption reads that working copy as stale and runs the
// update once, which recovers it into a described recovery commit with the edits kept on disk;
// it then runs `jj new` on that commit and answers success, naming no commit, and its log says
// the recorded operation no longer loads. No jj command wrote beside that `jj new`, which loads the
// head the update left, so no rewrite for git's HEAD follows it (`jj metaedit --force-rewrite`).
// The role's next `jj status` exits 0 and reports no stale working copy, both edits are on disk
// and in @-, the recovery commit, and @ is undescribed and authored by the adoption's identity.
// That holds where @'s tree is still the one the working copy recorded, which the check reads
// stale by the recorded operation alone, and where the other role first rebased @ onto its change
// of another file, which the check reads stale by the tree.
//
// The jj is the pinned one (fixturegit.PinnedJJ), which the shim runs through a recording wrapper.
func TestAnAdoptionRecoversAWorkingCopyWhoseRecordedOperationNoLongerLoads(t *testing.T) {
	jj := fixturegit.PinnedJJ(t)
	edits := map[string]string{"README.md": "smoke, edited by a role\n", "new.txt": "a file no jj command recorded\n"}
	for _, tc := range []struct {
		name string
		// rebase is whether the other role rebases @ onto its change of another file before it
		// abandons the recorded operation, so that @'s tree is no longer the recorded one.
		rebase bool
	}{
		{name: "the recorded tree kept"},
		{name: "@ rebased by another role", rebase: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPodWorkspace(t, jj)
			o := newOtherRole(w)
			recorded := w.recordedOperation()
			w.write(edits)
			if tc.rebase {
				o.rebase(o.change("other.txt", "another role's file\n", "another role's change"))
			} else {
				o.run("jj", "describe", "-m", "another role's change")
			}
			o.run("jj", "op", "abandon", recorded)
			o.run("jj", "util", "gc", "--expire=now")
			if status, err := w.try("tester", "jj", "status"); err == nil || !strings.Contains(status, "Could not read working copy's operation") {
				t.Fatalf("jj status before the adoption ended %v and printed:\n%s\nwant jj's refusal of a working copy whose recorded operation no longer loads", err, status)
			}
			bin, log := recordingJJ(t, jj, "")

			got, shim := w.adoptWith("tester", bin, 60_000)
			if !got.OK || len(got.EditsCommits) != 0 {
				t.Fatalf("the shim answered %#v, want a successful adoption that names no commit: no edit left the disk; log:\n%s", got, shim.log)
			}
			ran := commandsRan(t, log)
			if n := countLines(ran, "workspace update-stale"); n != 1 {
				t.Errorf("jj workspace update-stale ran %d time(s), want 1; jj ran:\n%s", n, strings.Join(ran, "\n"))
			}
			if n := countLines(ran, "--force-rewrite"); n != 0 {
				t.Errorf("jj metaedit --force-rewrite ran %d time(s), want none: no jj command wrote beside the adoption's jj new; jj ran:\n%s", n, strings.Join(ran, "\n"))
			}
			if n := shim.log.count("the operation the working copy recorded no longer loads"); n != 1 {
				t.Errorf("the shim's log says %d time(s) that the recorded operation no longer loads, want once; log:\n%s", n, shim.log)
			}
			if warnings := shim.log.count("warning: the freshness check"); warnings != 0 {
				t.Errorf("the shim wrote %d warning line(s) of the freshness check, want none; log:\n%s", warnings, shim.log)
			}
			for name, body := range edits {
				if onDisk, err := os.ReadFile(filepath.Join(w.dir, name)); err != nil || string(onDisk) != body {
					t.Errorf("%s on disk after the adoption is %q (%v), want the edit %q that no jj command recorded", name, onDisk, err, body)
				}
			}
			const recovery = "RECOVERY COMMIT FROM `jj workspace update-stale`"
			if parent := w.as("tester", "jj", "--ignore-working-copy", "log", "-r", "@-", "--no-graph", "-T", "description.first_line()"); parent != recovery {
				t.Errorf("@- after the adoption is described %q, want jj's %q", parent, recovery)
			}
			for name, body := range edits {
				if held, _ := w.fileIn("@-", name); held != strings.TrimSpace(body) {
					t.Errorf("the recovery commit @- holds %s as %q, want the edit %q", name, held, strings.TrimSpace(body))
				}
			}
			// The status prints @-'s description, which names jj workspace update-stale; any
			// other word of a stale working copy fails the row.
			status, err := w.try("tester", "jj", "status")
			if err != nil || strings.Contains(strings.ToLower(strings.ReplaceAll(status, recovery, "")), "stale") {
				t.Errorf("jj status after the adoption ended %v and printed:\n%s\nwant exit 0 and no stale working copy", err, status)
			}
			if at := w.as("tester", "jj", "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", `description ++ "|" ++ author.name() ++ " " ++ author.email()`); at != "|tester tester@example.test" {
				t.Errorf("@ after the adoption is %q (description|author), want an undescribed commit authored by tester tester@example.test", at)
			}
			for name, body := range edits {
				inAt, _ := w.fileIn("@", name)
				onDisk, err := os.ReadFile(filepath.Join(w.dir, name))
				if inAt != strings.TrimSpace(body) || err != nil || string(onDisk) != body {
					t.Errorf("after jj status, @ holds %s as %q and the disk as %q (%v), want the edit %q in both", name, inAt, onDisk, err, body)
				}
			}
		})
	}
}
