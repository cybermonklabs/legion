package shim_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// otherRole is a second workspace of the issue's clone, as another role of the issue works one:
// what it runs rewrites the working-copy commit of the workspace under test, which jj then finds
// stale where that rewrite changed its tree.
type otherRole struct {
	w   podWorkspace
	dir string
}

// newOtherRole adds the second workspace, on the parent of the working-copy commit of the
// workspace under test.
func newOtherRole(w podWorkspace) otherRole {
	w.t.Helper()
	dir := filepath.Join(w.t.TempDir(), "second")
	w.as("implementer", "jj", "workspace", "add", dir, "--name", "second", "-r", "@-")
	return otherRole{w: w, dir: dir}
}

// workingCopy is the revset of the working-copy commit of the workspace under test, which
// workspace.Provision names after its directory.
func (o otherRole) workingCopy() string { return filepath.Base(o.w.dir) + "@" }

// run runs one jj command in the other role's workspace, as reviewer.
func (o otherRole) run(argv ...string) string {
	o.w.t.Helper()
	return o.w.asIn(o.dir, "reviewer", argv...)
}

// change describes a change of name to body in the other role's workspace, and answers its commit.
func (o otherRole) change(name, body, message string) string {
	o.w.t.Helper()
	o.w.writeIn(o.dir, map[string]string{name: body})
	o.run("jj", "describe", "-m", message)
	return o.run("jj", "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", "commit_id")
}

// rebase rebases the working-copy commit of the workspace under test onto onto.
func (o otherRole) rebase(onto string) {
	o.w.t.Helper()
	o.run("jj", "rebase", "-r", o.workingCopy(), "-d", onto)
}

// reauthor re-authors the working-copy commit of the workspace under test with no snapshot, which
// keeps its tree.
func (o otherRole) reauthor() {
	o.w.t.Helper()
	o.run("jj", "--ignore-working-copy", "metaedit", "--update-author", "-r", o.workingCopy())
}

// recordingJJ writes the jj the shim runs, in a directory of its own for the shim's PATH: a
// script that logs each command it is run with, as one line of the log, and then runs the real
// jj, after cases, the branches of a shell `case " $* " in … esac` that may do something else for
// a row's command first. It answers the directory and the log.
func recordingJJ(t *testing.T, jj, cases string) (bin, log string) {
	t.Helper()
	bin, log = t.TempDir(), filepath.Join(t.TempDir(), "jj-commands")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuoted(log) + "\nREAL=" + shellQuoted(jj) + "\n" +
		"case \" $* \" in\n" + cases + "esac\nexec \"$REAL\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(bin, "jj"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// commandsRan is each command the recording jj logged, one line each.
func commandsRan(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read what the shim's jj ran: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// rewriteAfterMetaedit is the case of a recording jj in which the real metaedit runs and then the
// other role's workspace rebases the working-copy commit onto onto, while the adoption is still
// running: the flagged commands take no working-copy lock, so nothing holds that rebase back.
func rewriteAfterMetaedit(o otherRole, onto string) string {
	return "*' metaedit '*)\n\"$REAL\" \"$@\"\nstatus=$?\ncd " + shellQuoted(o.dir) + " && \"$REAL\" rebase -r " +
		shellQuoted(o.workingCopy()) + " -d " + shellQuoted(onto) + " >/dev/null 2>&1 || exit 9\nexit $status ;;\n"
}

// firstWorkingCopyRead is the case of a recording jj in which the first `jj debug working-copy`,
// the freshness check's first command before the adoption's change, runs answer in place of the
// real jj, and every later one runs the real jj. marker is a file of the test's own.
func firstWorkingCopyRead(marker, answer string) string {
	return "*' debug working-copy '*)\nif [ ! -e " + shellQuoted(marker) + " ]; then\n: > " + shellQuoted(marker) + "\n" + answer + "\nfi ;;\n"
}

// snapshots is how many operations of the issue's repository snapshotted a working copy.
func (w podWorkspace) snapshots() int {
	w.t.Helper()
	log := w.as("tester", "jj", "--ignore-working-copy", "op", "log", "--no-graph", "-T", `description ++ "\n"`, "--color=never")
	return strings.Count(log+"\n", "snapshot working copy\n")
}

// countLines is how many of lines contain substr.
func countLines(lines []string, substr string) int {
	n := 0
	for _, line := range lines {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

// spendUpdateBound spends bound of the adoption's budget on the shim's fake clock, which ends the
// adoption's `jj workspace update-stale` and leaves the budget running. Two deadlines are armed:
// the budget's whole span, and the update's, which runAt arms at bound after the budget began less
// what this process's monotonic clock read as gone of it when the update started, so by bound.
func (c *fakeClock) spendUpdateBound(t *testing.T, budget, bound time.Duration) {
	t.Helper()
	began := c.Now()
	if armed := c.AwaitArmed(t, "the update's bound beside the adoption's budget", 2); len(armed) != 2 || armed[0].After(began.Add(bound)) || !armed[1].Equal(began.Add(budget)) {
		t.Fatalf("the shim armed %v, want the update's bound by %v and the budget's end at %v", armed, began.Add(bound), began.Add(budget))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Advance(bound)
}

// A stale working copy no longer stops a phase task. In a workspace an issue pod provisions,
// another role's workspace rewrites the working-copy commit so that jj finds it stale, and a role
// changes a tracked file and writes a new one with no jj command between. The adoption reads the
// working copy stale with no snapshot, runs `jj workspace update-stale`, and answers success; the
// update leaves those edits in a commit of @'s change that is not checked out, and no longer on
// disk, so the answer names that commit, the shim's log line says so, and the role's next `jj
// status` finds the working copy fresh. The same holds where the rewrite lands during the
// adoption, after its change, and where the other role abandoned the working-copy commit, whose
// change the update writes the edits into. No jj command writes beside the adoption's change in
// any of them: a change after the update loads the head the update left, so no rewrite for git's
// HEAD follows it (`jj metaedit --force-rewrite`, exportHeadArgs). A refusal after the update, or
// an update cut off at its bound once it wrote, still names the commit. A freshness check that
// cannot read the working copy runs no update
// (TestAnAdoptionTakesNoEditOffTheDiskOfAWorkingCopyItDoesNotReadStale).
//
// The jj is the pinned one (fixturegit.PinnedJJ): the check reads jj's debug output, which no
// release holds stable, so a bump that changes its shape fails here by name. The shim runs it
// through a recording wrapper, which also stands for the rows' other actors.
func TestAdoptWorkingCopyBringsAStaleWorkspaceUpToDateAndNamesTheCommitThatHoldsItsEdits(t *testing.T) {
	useCommandBudget(t)
	jj := fixturegit.PinnedJJ(t)
	edits := map[string]string{"README.md": "smoke, edited by a role\n", "new.txt": "a file no jj command recorded\n"}
	staleByRebase := func(w podWorkspace) string {
		o := newOtherRole(w)
		o.rebase(o.change("other.txt", "another role's file\n", "another role's change"))
		if status, err := w.try("tester", "jj", "status"); err == nil || !strings.Contains(status, "The working copy is stale") {
			w.t.Fatalf("jj status after the other role's rebase ended %v and printed:\n%s\nwant the stale working copy every ordinary command meets", err, status)
		}
		return ""
	}
	// The other role rebases the working-copy commit once the adoption's metaedit has run, so the
	// freshness check before the change reads fresh and the one after it reads stale.
	staleDuringTheAdoption := func(w podWorkspace) string {
		o := newOtherRole(w)
		return rewriteAfterMetaedit(o, o.change("other.txt", "another role's file\n", "another role's change"))
	}
	// updateEnded is the file the recording jj of the row "stale, update cut off after it wrote"
	// writes once the real update has ended with success.
	updateEnded := filepath.Join(t.TempDir(), "update-stale-ended")
	for _, tc := range []struct {
		name string
		// arrange sets the workspace up and answers the cases of the shim's recording jj.
		arrange func(w podWorkspace) string
		// edits is whether a tracked file is changed and a new file written after arrange, with
		// no jj command between.
		edits    bool
		budget   int
		ok       bool
		errorHas []string
		// held is whether the answer names one commit, which holds the edits.
		held bool
		// updates is how many times `jj workspace update-stale` ran, and afterChange whether it
		// ran after the adoption's change, at the freshness check that follows it.
		updates     int
		afterChange bool
		// updateEnded, where set, is the file the row's recording jj writes once the real update
		// has ended with success; the test spends the update's bound only once it is there, so the
		// bound cuts off an update that wrote.
		updateEnded string
	}{
		{name: "stale with edits", arrange: staleByRebase, edits: true, ok: true, held: true, updates: 1},
		{name: "stale, clean", arrange: staleByRebase, ok: true, updates: 1},
		// The update's bound is the budget less its reserve, the smaller of 5 s and a quarter: 15 s
		// of 20 s, counted from the frame's start on the shim's clock. Once the real update has
		// ended with success, the recording jj marks it and sleeps, and the test then spends the
		// bound (spendUpdateBound), which cuts the update off after it wrote.
		{name: "stale, update cut off after it wrote",
			arrange: func(w podWorkspace) string {
				staleByRebase(w)
				return "*' workspace update-stale '*) \"$REAL\" \"$@\" && : > " + shellQuoted(updateEnded) + "; exec sleep 60 ;;\n"
			},
			edits: true, budget: 20_000, errorHas: []string{"Command timed out after 15 s", "workspace update-stale"}, held: true, updates: 1,
			updateEnded: updateEnded},
		{name: "stale, refused after the update",
			arrange: func(w podWorkspace) string {
				staleByRebase(w)
				return "*' metaedit '*) echo \"Error: the author could not be set\" >&2; exit 1 ;;\n"
			},
			edits: true, errorHas: []string{"Command failed (exit 1)", "metaedit", "the author could not be set"}, held: true, updates: 1},
		{name: "stale during the adoption", arrange: staleDuringTheAdoption, ok: true, updates: 1, afterChange: true},
		// The update at the check after the change leaves the edits in a commit, and that commit
		// reaches the answer.
		{name: "stale during the adoption, with edits", arrange: staleDuringTheAdoption,
			edits: true, ok: true, held: true, updates: 1, afterChange: true},
		{name: "an operation lands while a metaedit writes none",
			arrange: func(w podWorkspace) string {
				// @ already carries the adoption's identity, so its metaedit writes no operation.
				w.as("tester", "jj", "metaedit", "--update-author")
				o := newOtherRole(w)
				return rewriteAfterMetaedit(o, o.change("other.txt", "another role's file\n", "another role's change"))
			},
			ok: true, updates: 1, afterChange: true},
		{name: "stale, ws@ abandoned",
			arrange: func(w podWorkspace) string {
				w.write(map[string]string{"recorded.txt": "a change jj recorded\n"})
				w.as("implementer", "jj", "status")
				o := newOtherRole(w)
				o.run("jj", "abandon", o.workingCopy())
				return ""
			},
			edits: true, ok: true, held: true, updates: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPodWorkspace(t, jj)
			cases := tc.arrange(w)
			if tc.edits {
				w.write(edits)
			}
			bin, log := recordingJJ(t, jj, cases)
			budget := tc.budget
			if budget == 0 {
				budget = commandBudgetMillis(t)
			}

			p, shim := w.startShim(bin)
			p.send(t, shimwire.AdoptWorkingCopy{ID: "adopt", JJUser: "tester", JJEmail: "tester@example.test", TimeoutMs: budget})
			if tc.updateEnded != "" {
				testwait.Until(t, "the real jj workspace update-stale to end with success", func() (string, bool) {
					_, err := os.Stat(tc.updateEnded)
					return "the shim's log: " + shim.log.String(), err == nil
				})
				shim.clock.spendUpdateBound(t, time.Duration(budget)*time.Millisecond, 15*time.Second)
			}
			got, ok := p.next(t).(shimwire.AdoptWorkingCopyResult)
			if !ok || got.OK != tc.ok {
				t.Fatalf("the shim answered %#v, want the adoption's result with ok=%v; log:\n%s", got, tc.ok, shim.log)
			}
			for _, want := range tc.errorHas {
				if !strings.Contains(got.Error, want) {
					t.Errorf("the refusal %q does not say %q", got.Error, want)
				}
			}
			ran := commandsRan(t, log)
			if n := countLines(ran, "workspace update-stale"); n != tc.updates {
				t.Errorf("jj workspace update-stale ran %d time(s), want %d; jj ran:\n%s", n, tc.updates, strings.Join(ran, "\n"))
			}
			if n := countLines(ran, "--force-rewrite"); n != 0 {
				t.Errorf("jj metaedit --force-rewrite ran %d time(s), want none: no jj command wrote beside the adoption's change; jj ran:\n%s", n, strings.Join(ran, "\n"))
			}
			if tc.afterChange {
				change := slices.IndexFunc(ran, func(line string) bool { return strings.Contains(line, " metaedit ") })
				update := slices.IndexFunc(ran, func(line string) bool { return strings.Contains(line, "workspace update-stale") })
				if change < 0 || update < change {
					t.Errorf("jj workspace update-stale ran at %d and the metaedit at %d, want the update after the change, at the check that follows it; jj ran:\n%s",
						update, change, strings.Join(ran, "\n"))
				}
			}
			if warnings := shim.log.count("warning: the freshness check"); warnings != 0 {
				t.Errorf("the shim wrote %d warning line(s) of the freshness check, want none; log:\n%s", warnings, shim.log)
			}
			if tc.ok {
				// Read before the commit's content, so a working copy the adoption left stale is
				// named first, as the role's next command meets it.
				status, err := w.try("tester", "jj", "status")
				if err != nil || strings.Contains(strings.ToLower(status), "stale") {
					t.Errorf("jj status after the adoption ended %v and printed:\n%s\nwant exit 0 and no stale working copy", err, status)
				}
			}

			if !tc.held {
				if len(got.EditsCommits) != 0 {
					t.Errorf("the answer names %q, want no commit: no edit was left anywhere", got.EditsCommits)
				}
			} else {
				if len(got.EditsCommits) != 1 {
					t.Fatalf("the answer names %q, want the one commit that holds the edits; log:\n%s", got.EditsCommits, shim.log)
				}
				commit := got.EditsCommits[0]
				if shim.log.count(commit) != 1 || shim.log.count("no longer on disk") != 1 {
					t.Errorf("the shim's log does not name %s in one line saying the edits are there and no longer on disk:\n%s", commit, shim.log)
				}
				for name, body := range edits {
					if got := w.as("tester", "jj", "--ignore-working-copy", "file", "show", "-r", commit, "--", name); got != strings.TrimSpace(body) {
						t.Errorf("commit %s holds %s as %q, want the edit %q that no jj command recorded", commit, name, got, strings.TrimSpace(body))
					}
				}
				if body, err := os.ReadFile(filepath.Join(w.dir, "README.md")); err != nil || string(body) == edits["README.md"] {
					t.Errorf("README.md is still on disk as the role edited it (%v): want the edit only in %s", err, commit)
				}
				if _, err := os.Stat(filepath.Join(w.dir, "new.txt")); !os.IsNotExist(err) {
					t.Errorf("new.txt is still on disk (%v): want it only in %s", err, commit)
				}
			}
		})
	}
}

// On a working copy that is fresh the adoption runs no `jj workspace update-stale`, which would
// snapshot it, and names no commit: every command it runs carries --ignore-working-copy, and the
// repository's log gains no snapshot of a working copy while an edit no jj command recorded is on
// disk throughout. Fresh is what jj's own check finds: the working copy's recorded operation is
// the head, or it is behind the head and the working-copy commit still has the tree and the
// conflict labels the working copy recorded — after another workspace re-authored that commit
// with no snapshot, rebased it onto a commit of the same tree, or re-authored a conflicted one —
// and after the adoption's own change, which keeps both.
func TestAdoptWorkingCopyOnAFreshWorkspaceRunsNoUpdateStale(t *testing.T) {
	useCommandBudget(t)
	jj := fixturegit.PinnedJJ(t)
	conflicted := func(w podWorkspace) otherRole {
		w.write(map[string]string{"README.md": "the workspace's side\n"})
		w.as("implementer", "jj", "status")
		o := newOtherRole(w)
		o.rebase(o.change("README.md", "another role's side\n", "another role's side"))
		// An ordinary command fails on the stale working copy; the update checks the conflict out.
		w.as("implementer", "jj", "workspace", "update-stale")
		if conflict := w.as("implementer", "jj", "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", "conflict"); conflict != "true" {
			w.t.Fatalf("@ after the other role's rebase holds a conflict: %s, want true", conflict)
		}
		return o
	}
	for _, tc := range []struct {
		name    string
		arrange func(w podWorkspace)
	}{
		{name: "fresh", arrange: func(podWorkspace) {}},
		{name: "fresh, operation behind", arrange: func(w podWorkspace) { newOtherRole(w).reauthor() }},
		{name: "fresh, conflicted @, operations equal", arrange: func(w podWorkspace) { conflicted(w) }},
		{name: "conflicted @, operations differ", arrange: func(w podWorkspace) { conflicted(w).reauthor() }},
		{name: "rebased onto the same tree", arrange: func(w podWorkspace) {
			// The other role's working-copy commit is empty on the same parent: the same tree.
			newOtherRole(w).rebase("second@")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPodWorkspace(t, jj)
			tc.arrange(w)
			const unrecorded = "unrecorded.txt"
			w.write(map[string]string{unrecorded: "an edit no jj command recorded\n"})
			before := w.snapshots()
			bin, log := recordingJJ(t, jj, "")

			got, shim := w.adoptWith("tester", bin, commandBudgetMillis(t))
			if !got.OK || len(got.EditsCommits) != 0 {
				t.Fatalf("the shim answered %#v, want a successful adoption that names no commit; log:\n%s", got, shim.log)
			}
			ran := commandsRan(t, log)
			if n := countLines(ran, "workspace update-stale"); n != 0 {
				t.Errorf("jj workspace update-stale ran %d time(s) on a fresh working copy; jj ran:\n%s", n, strings.Join(ran, "\n"))
			}
			for _, command := range ran {
				if !strings.Contains(command, "--ignore-working-copy") {
					t.Errorf("the adoption ran jj %s without --ignore-working-copy", command)
				}
			}
			if after := w.snapshots(); after != before {
				t.Errorf("the adoption snapshotted a working copy: %d snapshot operations before it, %d after", before, after)
			}
			if body, err := os.ReadFile(filepath.Join(w.dir, unrecorded)); err != nil || string(body) != "an edit no jj command recorded\n" {
				t.Errorf("the edit on disk after the adoption is %q (%v), want it kept", body, err)
			}
			if warnings := shim.log.count("warning: the freshness check"); warnings != 0 {
				t.Errorf("the shim wrote %d warning line(s) of the freshness check; log:\n%s", warnings, shim.log)
			}
			status, err := w.try("tester", "jj", "status")
			if err != nil || strings.Contains(strings.ToLower(status), "stale") {
				t.Fatalf("jj status after the adoption ended %v and printed:\n%s\nwant exit 0 and no stale working copy", err, status)
			}
		})
	}
}
