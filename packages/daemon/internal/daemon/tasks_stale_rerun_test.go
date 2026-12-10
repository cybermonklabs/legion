// The whole-daemon test of the run again of a step whose pass a later step's commit made stale
// (dispatch://INFRA-3570/spec R24), on the tasks rig (tasksRig, tasks_rig_test.go): every report
// goes through the completion route, and every commit is pushed to the repository behind the
// rig's GitHub.
package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A pass a step gave its task stands until a later commit of the task's work makes it stale, and
// the step then runs again, in its agent's session, before the task merges (root R24). Task a runs
// `implementer tester reviewer` and merges, on the issue's own branch. Its implementer pushes H1
// and completes, and its tester passes at H1. Its reviewer pushes one commit that changes no
// behavior, a note of wording beside a's work (H2), completes at H2, the route proving on GitHub
// that H2 holds H1, and a person approves H2 once the daemon's read of the pull request after that
// completion holds it there. No merger starts: the next step the daemon gives is a's tester again,
// on its own claim and in its own session, told that its step runs again and to read what changed
// from H1 to H2. Its report at H1, a head other than H2, is refused 409 RERUN_COMMIT_PUSHED; its
// pass at H2 is taken. a then reaches its merge, which holds H2, the walk having run the tester
// twice and the reviewer once.
//
// The fault it catches is a merge on a pass a later commit made stale (its control: workflow's
// passStale returning false, under which the approval takes a to its merge once a's head is read,
// and the check after the approval fails with "after a's reviewer pushed <H2> and approved it, the
// next step the daemon gave is task a's retro step ..." or "... task a's merging step ...").
func TestATestersPassAReviewersCommitMadeStaleRunsAgainBeforeTheMerge(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester reviewer"}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a")
	implemented, _ := taskStepOf(starts["a"].prompt)
	r.workStep(starts["a"].agent, implemented)
	h1 := r.lasts["a"]

	tester, tested := r.nextStep("a's tester")
	if tested.task != "a" || tested.phase != string(phase.Testing) || tested.place != 2 {
		t.Fatalf("after a's implementer pushed %s, the daemon gave task %s's %s step %d: want a's tester at step 2", h1, tested.task, tested.phase, tested.place)
	}
	r.workStep(tester, tested)
	if read := r.passRead("a", 2); read != h1 {
		t.Fatalf("a's tester's pass read %q, want %s, the head a's implementer pushed", read, h1)
	}

	reviewer, reviewed := r.nextStep("a's reviewer")
	if reviewed.task != "a" || reviewed.phase != string(phase.Reviewing) || reviewed.place != 3 {
		t.Fatalf("after a's tester passed %s, the daemon gave task %s's %s step %d: want a's reviewer at step 3", h1, reviewed.task, reviewed.phase, reviewed.place)
	}
	h2 := r.pushWording(reviewed)
	completed := api.HandoffCompleteRequest{Summary: "approved task a once its wording was fixed", Commit: h2}
	completed.HandoffID, completed.HandoffVersion = r.writeHandoff(reviewer.session, "review")
	if status, body := r.complete(reviewer, completed); status != http.StatusOK {
		t.Fatalf("the completion of a's reviewer at %s, the commit it pushed, = %d %s, want 200", h2, status, body)
	}
	reviewer.endTurn()
	number := r.openPullOf(reviewed.branch)
	testwait.Eventually(t, "the daemon's record of a's pull request at "+h2, func() bool {
		var head string
		if err := r.st.Pool().QueryRow(context.Background(), `select head_sha from pull_requests where issue = $1 and number = $2`, r.key, number).Scan(&head); err != nil {
			t.Fatalf("read the head of a's pull request #%d: %v", number, err)
		}
		return head == h2
	})
	r.waitProcessed(r.personReviews(number, "APPROVED", h2))

	retester, retest := r.nextStep("a's tester again")
	if retest.task != "a" || retest.phase != string(phase.Testing) || retest.place != 2 || retester.token != tester.token || retester.session != tester.session {
		t.Fatalf("after a's reviewer pushed %s and approved it, the next step the daemon gave is task %s's %s step %d by %s in session %s: want a's tester again at step 2, in its claim %s and session %s",
			h2, retest.task, retest.phase, retest.place, retester.token, retester.session, tester.token, tester.session)
	}
	for _, want := range []string{"Step 2 of task a runs again", "read what changed from " + h1 + " to " + h2, "pushes no commit"} {
		if !strings.Contains(retest.text, want) {
			t.Fatalf("the start of a's tester again is told %q: want it to carry %q", retest.text, want)
		}
	}

	stale := api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: h1}
	stale.HandoffID, stale.HandoffVersion = r.writeHandoff(retester.session, "test")
	if status, body := r.complete(retester, stale); status != http.StatusConflict || !strings.Contains(body, "RERUN_COMMIT_PUSHED") {
		t.Fatalf("the pass of a's tester again at %s, a head other than %s, = %d %s, want 409 RERUN_COMMIT_PUSHED", h1, h2, status, body)
	}
	if read := r.passRead("a", 2); read != h1 {
		t.Fatalf("after its refused report, a's tester's pass reads %q, want %s: the refusal records nothing", read, h1)
	}
	r.workStep(retester, retest)
	if read := r.passRead("a", 2); read != h2 {
		t.Fatalf("after a's tester passed again, its pass reads %q, want %s", read, h2)
	}

	r.walkOn(nil)
	if tests, reviews, merges := r.took("a", phase.Testing), r.took("a", phase.Reviewing), r.took("a", phase.Merging); tests != 2 || reviews != 1 || merges != 1 {
		t.Fatalf("the walk of a ran its tester %d times, its reviewer %d times and its merger %d times: want 2, 1 and 1. The steps taken: %v",
			tests, reviews, merges, r.walkedLines())
	}
	r.githubMu.Lock()
	merge := r.merged[number]
	r.githubMu.Unlock()
	if !r.ancestor(h2, merge) {
		t.Fatalf("a's merge %s does not hold %s, the head its tester passed again", merge, h2)
	}
}

// pushWording is the reviewer of step's task pushing one commit that changes no behavior onto its
// task's branch, and answers that commit, which GitHub then holds as the branch's head. It works in
// the directory its task names: on the issue's own branch that is the reviewer's own clone, which
// the reviewer's role-init makes in a pod (workspace.ReviewRequestFor) and the rig's pod does not,
// so it makes it where it is not there yet, a clone of the repository at the branch's head. There
// it brings the branch up to origin, writes a note of wording beside the task's work, commits it
// and pushes the branch.
func (r *tasksRig) pushWording(step taskStep) string {
	t := r.t
	t.Helper()
	if step.dir == "" {
		t.Fatalf("the reviewer of task %s is told no directory: %q", step.task, step.text)
	}
	if _, err := os.Stat(r.local(r.key, step.dir)); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(r.local(r.key, path.Dir(step.dir)), 0o755); err != nil {
			t.Fatal(err)
		}
		r.inPod(path.Dir(step.dir), "clone", "--quiet", r.repo.Dir(), path.Base(step.dir))
		r.inPod(step.dir, "checkout", "--quiet", "-B", step.branch, "origin/"+step.branch)
	} else if err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	note := filepath.Join(r.local(r.key, step.dir), step.task+"-wording.md")
	if err := os.WriteFile(note, []byte("Task "+step.task+" writes "+step.task+".txt.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": the wording of task "+step.task)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	pushed := r.inPod(step.dir, "rev-parse", "HEAD")
	if head := r.repo.Head(t, step.branch); head != pushed {
		t.Fatalf("GitHub holds %s at %s after the reviewer of task %s pushed %s from %s", step.branch, head, step.task, pushed, step.dir)
	}
	return pushed
}

// passRead is the head the step at position of task read at its pass of the task's own work, as
// the store holds that step's evidence now; "" where it holds no pass.
func (r *tasksRig) passRead(task string, position int) string {
	r.t.Helper()
	var head string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(read_head), '') from task_attestations
		where issue = $1 and task = $2 and attester = $2 and position = $3 and verdict = 'pass'`, r.key, task, position).Scan(&head); err != nil {
		r.t.Fatalf("read the pass of step %d of task %s: %v", position, task, err)
	}
	return head
}
