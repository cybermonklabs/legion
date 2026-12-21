//go:build e2e

// The live proof's driver for a tester's failure of work already on main (INFRA-3570 spec v129
// R7, the contract entry 20261219222820 failed-inputs-on-main-stand): a current failing completion
// whose step's own task has its own pull request merged is taken, not refused 409
// FAILED_INPUTS_ON_MAIN. The failure stands: the issue records one defect of kind defect at the
// tester and at the head the completion names, or, where it names no commit (the contract lets a
// tester's completion name none), at the head of the merged pull request, the work on main the
// record holds; the defect's text names the task and holds the report; the tester's phases row
// is linked to it (phases.main_failure_defect_id), and the loader reads that link; the tester's
// step ends failed; the owning architect is told (defect-reported); and the task goes on as after
// a pass, to its reviewer. The control is the same failure on the same pull request open: it is
// applied as before, with no defect, and the work goes back to the implementer.
//
// Each case boots its own daemon, as the three are independent: the seeded implementer completes
// implementing at the proof's head, which hands testing to the tester, who registers and takes
// its task; in the two cases on main, GitHub's merge of the pull request at that head reaches the
// daemon while the tester tests, as a merge does once a person merges a pull request early; the
// tester then fails the work from its turn, and ends that turn, so the step the failure moved the
// task to is delivered. scripts/e2e/failure-on-main-stands.sh builds this driver with
// `-tags e2e` and owns the nats-server and the PostgreSQL it runs against.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLogging): the real configuration, store and migrations, HTTP
// API, claim supervision and its worker stream, openWorkflow and its workflow core, JetStream
// consumers and outbox lanes. Facts enter only as production's do: the merge as GitHub's
// pull-request envelope on the ENVOY_NOTIFICATIONS stream, and each role's registration,
// readiness, grants and completions over the daemon's own HTTP routes, the completion over POST
// /legion/v1/handoff/complete, and its turns over the worker stream, which this driver speaks as
// `legion worker-shim` does. The issue's phase is read from GET /legion/v1/state and each next
// task from the prompt the daemon sends; what no route shows is read from the daemon's own store
// (the defects, the tester's phases row and its run, the pull request's row) and from the Dispatch
// stand-in the daemon writes the tester's step record to. What the proof stands in for is
// liveIssueProof's (live_issue_proof_test.go): GitHub's REST stand-in, the board, the notice
// listener and the fake runtime.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// mainFailureScript is the entry script that builds and runs this driver.
const mainFailureScript = "scripts/e2e/failure-on-main-stands.sh"

// mainFailureHead is the head the implementer completes at, the tester tests and, in the cases on
// main, the pull request merges at: a full commit ID, as GitHub spells a head, since a defect
// names one (the defects table's check) and the reviewer's launch reads no other spelling.
const mainFailureHead = "f3a0000000000000000000000000000000000000"

// mainFailureSummary is the summary of the tester's failing completion, which the defect's text
// holds.
const mainFailureSummary = "the tests fail on the merged change"

// mainFailureCase is one case: whether the pull request merges before the failure, and the commit
// the failure names ("" for none).
type mainFailureCase struct {
	name   string
	merged bool
	commit string
}

// mainFailureLive is one case's run: the booted daemon, the one issue it drives, and the roles the
// driver acts as.
type mainFailureLive struct {
	liveIssueProof
	c         mainFailureCase
	imp, test *liveClaimant
}

// TestATesterFailureOfWorkOnMainStandsThroughTheCompletionRouteLive drives, on a booted daemon for
// each, a tester's failing completion over POST /legion/v1/handoff/complete: (a) the issue's own
// pull request merged at the head the completion names, (b) merged, the completion naming no
// commit, and (c), the control, the pull request open. Every case runs, whatever the one before it
// found.
func TestATesterFailureOfWorkOnMainStandsThroughTheCompletionRouteLive(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names, which each case
	// empties before it creates ENVOY_NOTIFICATIONS there again, and the file LEGION_E2E_DAEMON_LOG
	// names, which each case moves to a directory of its own (t.Setenv).
	broker := os.Getenv(liveNATSURLEnv)
	if broker == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; %s starts a nats-server and sets it", liveNATSURLEnv, mainFailureScript)
	}
	cases := []mainFailureCase{
		{name: "on-main-naming-its-commit", merged: true, commit: mainFailureHead},
		{name: "on-main-naming-no-commit", merged: true, commit: ""},
		{name: "control-pull-request-open", merged: false, commit: mainFailureHead},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
				dir := filepath.Join(filepath.Dir(daemonLog), c.name)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
			}
			if i > 0 {
				testnats.Empty(t, broker)
			}
			fmt.Printf("== case %s\n", c.name)
			r := newMainFailureLive(t, c)
			r.step("the tester works its testing task", r.testerWorksItsTask)
			if c.merged {
				r.step("the pull request merges while the tester tests", r.pullRequestMerges)
			}
			r.step("the tester fails the work", r.testerFails)
			if c.merged {
				r.step("the failure stands as a defect", r.failureStands)
				r.step("the task goes on to its reviewer", r.goesOnToReview)
			} else {
				r.step("the failure is applied as before", r.failureApplied)
				r.step("the work goes back to the implementer", r.goesBackToImplementing)
			}
		})
	}
}

// newMainFailureLive boots a daemon for c with the issue recorded as seedImplementing records it:
// one root implementing on an open pull request at mainFailureHead, its implementer's claim a
// launch a previous daemon began, which this boot relaunches.
func newMainFailureLive(t *testing.T, c mainFailureCase) *mainFailureLive {
	t.Helper()
	r := &mainFailureLive{c: c, liveIssueProof: newLiveIssueProof(t, mainFailureScript, "main", "the issue whose tester fails work on main")}
	r.serveGitHub(&liveGitHub{sha: mainFailureHead})
	r.seedImplementing(mainFailureHead)
	r.note("seeded: %s implementing on pull request #%d at %s, its implementer mid-launch serving run 1", r.key, r.number, mainFailureHead)
	r.boot(nil)
	return r
}

// testerWorksItsTask: the implementer completes implementing at the head, which hands testing to
// the tester, and the tester registers and takes its testing task.
func (r *mainFailureLive) testerWorksItsTask() {
	t := r.t
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.startTurn("")
	if status, failure := r.imp.complete("implemented it", mainFailureHead, "", r.imp.report("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.imp.endTurn()
	got := r.waitFor("the issue in testing at the head", func(got api.Issue) bool {
		return got.Phase == phase.Testing && got.PullRequest != nil && got.PullRequest.Head == mainFailureHead
	})
	r.test = r.claimant(claim.RoleTester, "ses_tester")
	prompt := r.test.takeTask("Phase: testing")
	r.note("read back: %s is in %s at head %s, and the tester is working its testing task (%s)",
		r.key, got.Phase, got.PullRequest.Head, firstLine(prompt.Message))
}

// pullRequestMerges publishes GitHub's merge of the issue's own pull request at the head into the
// repository's default branch, waits for the daemon to apply it, and reads the row it wrote: the
// pull request merged as the task's own, at that head, with the issue still in testing.
func (r *mainFailureLive) pullRequestMerges() {
	t := r.t
	r.waitProcessed(r.publishMergeOf(r.number, r.key, mainFailureHead, r.base))
	var state, head string
	var own bool
	if err := r.st.Pool().QueryRow(context.Background(), `select state, head_sha, merged_as_own from pull_requests where issue = $1 and number = $2`,
		r.key, r.number).Scan(&state, &head, &own); err != nil {
		t.Fatalf("read the pull request of %s: %v", r.key, err)
	}
	if state != string(record.PullRequestMerged) || head != mainFailureHead || !own {
		t.Fatalf("the pull request of %s is %s at %s, merged as its own %t; want merged at %s as the task's own", r.key, state, head, own, mainFailureHead)
	}
	if got := r.issue(r.key); got.Phase != phase.Testing {
		t.Fatalf("%s is in %s after the merge, want testing: a merge outside merging moves no phase", r.key, got.Phase)
	}
	r.note("read back: pull request #%d is %s at %s as the task's own (pull_requests.merged_as_own), and %s is still in testing", r.number, state, head, r.key)
}

// testerFails sends the tester's failing completion from its turn, naming the case's commit, and
// holds that it is taken: 200.
func (r *mainFailureLive) testerFails() {
	t := r.t
	status, failure := r.test.complete(mainFailureSummary, r.c.commit, "fail", r.test.report("test"))
	if status != http.StatusOK {
		t.Fatalf("the tester's failing completion naming commit %q = %d %s %s, want 200", r.c.commit, status, failure.Code, failure.Error)
	}
	r.note("drove POST /legion/v1/handoff/complete for the tester, verdict fail, commit %q: %d", r.c.commit, status)
}

// failureStands reads what the taken failure recorded: one defect of kind defect at the tester, at
// the head the completion named or, naming none, at the merged pull request's head; its text
// naming the task and holding the report's record and summary; the tester's row linked to it, in
// the column and as the loader reads the row; the tester's run ended and its step record failed;
// and the architect told.
func (r *mainFailureLive) failureStands() {
	t := r.t
	row := rolePhaseRow(t, r.st.Pool(), r.key, claim.RoleTester)
	if row.Verdict != "fail" || row.HandoffCommit != r.c.commit || row.HandoffRecord == "" {
		t.Fatalf("the tester's phases row holds verdict %q at commit %q, record %q; want fail at %q with the report's record", row.Verdict, row.HandoffCommit, row.HandoffRecord, r.c.commit)
	}
	defects := r.defects()
	if len(defects) != 1 {
		t.Fatalf("%s holds defects %+v, want exactly one", r.key, defects)
	}
	d := defects[0]
	words := []string{
		fmt.Sprintf("of task %s of %s failed task %s, whose work is already on main", planwords.DefaultTask, r.key, planwords.DefaultTask),
		fmt.Sprintf("Its report (record %s): %s", row.HandoffRecord, mainFailureSummary),
	}
	if d.kind != string(record.DefectKindDefect) || d.role != string(claim.RoleTester) || d.head != mainFailureHead || !containsAll(d.text, words) {
		t.Fatalf("the defect is %+v; want kind defect, role tester, head %s, its text holding %q", d, mainFailureHead, words)
	}
	r.note("read back: defect %d of kind %s, role %s, head %s: %q", d.id, d.kind, d.role, d.head, d.text)

	var linked *int64
	if err := r.st.Pool().QueryRow(context.Background(), `select main_failure_defect_id from phases where issue = $1 and role = 'tester'`, r.key).Scan(&linked); err != nil {
		t.Fatalf("read the tester's row of %s: %v", r.key, err)
	}
	if linked == nil || *linked != d.id || row.MainFailureDefectID != d.id || row.MainFailureTask != planwords.DefaultTask {
		t.Fatalf("the tester's row links defect %v (loaded %d, task %q); want defect %d of task %s, in the column and as the loader reads it",
			linked, row.MainFailureDefectID, row.MainFailureTask, d.id, planwords.DefaultTask)
	}
	r.note("read back: the tester's phases row (handoff_commit %q, record %s) has main_failure_defect_id %d, and the loader reads defect %d of task %s",
		row.HandoffCommit, row.HandoffRecord, *linked, row.MainFailureDefectID, row.MainFailureTask)

	r.testerStepFailed()
	told := fmt.Sprintf("Legion recorded defect %d of %s at head %s: the tester's failure names work already on main", d.id, r.key, mainFailureHead)
	testwait.Eventually(t, "the architect told of defect "+fmt.Sprint(d.id), func() bool {
		return slices.ContainsFunc(r.architectNotices(r.key, "defect-reported"), func(n listenerPublish) bool { return strings.Contains(n.Payload, told) })
	})
	r.note("read back: the architect of %s was told defect-reported: %q", r.key, told)
}

// goesOnToReview ends the tester's turn and holds that the task went on as after a pass: the
// issue in reviewing, and the reviewer launched and sent its review task.
func (r *mainFailureLive) goesOnToReview() {
	moved := r.waitFor("the issue past testing", func(got api.Issue) bool { return got.Phase != phase.Testing })
	if moved.Phase != phase.Reviewing {
		r.t.Fatalf("%s moved to %s after the failure of work on main, want reviewing: the task goes on as after a pass", r.key, moved.Phase)
	}
	r.test.endTurn()
	review := r.claimant(claim.RoleReviewer, "ses_reviewer")
	prompt := review.takeTask("Phase: reviewing")
	r.note("read back: %s is in %s, and the reviewer was launched and sent its review task (%s)", r.key, moved.Phase, firstLine(prompt.Message))
}

// failureApplied reads what the control's failure recorded: no defect, no link on the tester's
// row, the tester's run ended and its step record failed.
func (r *mainFailureLive) failureApplied() {
	t := r.t
	if defects := r.defects(); len(defects) != 0 {
		t.Fatalf("%s holds defects %+v after a failure on an open pull request, want none", r.key, defects)
	}
	var linked *int64
	if err := r.st.Pool().QueryRow(context.Background(), `select main_failure_defect_id from phases where issue = $1 and role = 'tester'`, r.key).Scan(&linked); err != nil {
		t.Fatalf("read the tester's row of %s: %v", r.key, err)
	}
	if linked != nil {
		t.Fatalf("the tester's row links defect %d after a failure on an open pull request, want none", *linked)
	}
	r.note("read back: %s holds no defect, and the tester's row links none (main_failure_defect_id null)", r.key)
	r.testerStepFailed()
}

// goesBackToImplementing holds that the control's work went back: the issue in implementing, and,
// once the tester's turn ends, the implementer sent its implementing task again.
func (r *mainFailureLive) goesBackToImplementing() {
	back := r.waitFor("the issue back in implementing", func(got api.Issue) bool { return got.Phase == phase.Implementing })
	r.test.endTurn()
	prompt := r.imp.takeTask("Phase: implementing")
	r.note("read back: %s is in %s, and the implementer was sent its implementing task again (%s)", r.key, back.Phase, firstLine(prompt.Message))
}

// testerStepFailed holds that the tester's step ended failed: the run whose start raised the
// tester's entry is ended, and the step record the daemon writes to Dispatch for it says failed.
func (r *mainFailureLive) testerStepFailed() {
	t := r.t
	run := roleEntryRun(t, r.st.Pool(), r.key, claim.RoleTester)
	if run.Mark != record.RunEnded {
		t.Fatalf("the tester's run of %s is %s, want ended", r.key, run.Mark)
	}
	var result string
	testwait.Eventually(t, "the tester's step record failed on the board", func() bool {
		result = r.testerStepResult()
		return result == "failed"
	})
	r.note("read back: the tester's run (step_starts) is %s, and its step record on the board is %s", run.Mark, result)
}

// testerStepResult is the result the board holds on the tester's step record of the issue, "" for
// none yet.
func (r *mainFailureLive) testerStepResult() string {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	for _, step := range r.board.steps {
		if step["issue"] == r.key && step["role"] == string(claim.RoleTester) {
			if result, ok := step["result"].(string); ok {
				return result
			}
		}
	}
	return ""
}

// mainFailureDefect is one defects row of the issue.
type mainFailureDefect struct {
	id                     int64
	kind, role, head, text string
}

// defects is every defect the daemon's store holds of the issue, oldest first.
func (r *mainFailureLive) defects() []mainFailureDefect {
	t := r.t
	rows, err := r.st.Pool().Query(context.Background(), `select id, kind, role, head, text from defects where issue = $1 order by id`, r.key)
	if err != nil {
		t.Fatalf("read the defects of %s: %v", r.key, err)
	}
	defer rows.Close()
	var found []mainFailureDefect
	for rows.Next() {
		var d mainFailureDefect
		if err := rows.Scan(&d.id, &d.kind, &d.role, &d.head, &d.text); err != nil {
			t.Fatalf("read a defect of %s: %v", r.key, err)
		}
		found = append(found, d)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the defects of %s: %v", r.key, err)
	}
	return found
}
