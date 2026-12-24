//go:build e2e

// The live proof drives a tester's failing completion when its task's own pull request
// has merged. The completion is taken, not refused with 409
// FAILED_INPUTS_ON_MAIN. The failure stands: the issue records one defect of kind defect at the
// tester and at the head the completion names, or, where it names no commit (the contract lets a
// tester's completion name none), at the head of the merged pull request, the work on main the
// record holds; the defect's text names the task and its report. The tester's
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

const mainFailureScript = "scripts/e2e/failure-on-main-stands.sh"

const mainFailureHead = "f3a0000000000000000000000000000000000000"

const mainFailureSummary = "the tests fail on the merged change"

type mainFailureCase struct {
	name   string
	merged bool
	commit string
}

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

func newMainFailureLive(t *testing.T, c mainFailureCase) *mainFailureLive {
	t.Helper()
	r := &mainFailureLive{c: c, liveIssueProof: newLiveIssueProof(t, mainFailureScript, "main", "the issue whose tester fails work on main")}
	r.serveGitHub(&liveGitHub{sha: mainFailureHead})
	r.seedImplementing(mainFailureHead)
	r.note("seeded: %s implementing on pull request #%d at %s, its implementer mid-launch serving run 1", r.key, r.number, mainFailureHead)
	r.boot(nil)
	return r
}

func (r *mainFailureLive) testerWorksItsTask() {
	t := r.t
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.takeTask("Phase: implementing")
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

func (r *mainFailureLive) testerFails() {
	t := r.t
	status, failure := r.test.complete(mainFailureSummary, r.c.commit, "fail", r.test.report("test"))
	if status != http.StatusOK {
		t.Fatalf("the tester's failing completion naming commit %q = %d %s %s, want 200", r.c.commit, status, failure.Code, failure.Error)
	}
	r.note("drove POST /legion/v1/handoff/complete for the tester, verdict fail, commit %q: %d", r.c.commit, status)
}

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

	r.testerStepFailed()
	told := fmt.Sprintf("Legion recorded defect %d of %s at head %s: the tester's failure names work already on main", d.id, r.key, mainFailureHead)
	testwait.Eventually(t, "the architect told of defect "+fmt.Sprint(d.id), func() bool {
		return slices.ContainsFunc(r.architectNotices(r.key, "defect-reported"), func(n listenerPublish) bool { return strings.Contains(n.Payload, told) })
	})
	r.note("read back: the architect of %s was told defect-reported: %q", r.key, told)
}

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

func (r *mainFailureLive) failureApplied() {
	t := r.t
	if defects := r.defects(); len(defects) != 0 {
		t.Fatalf("%s holds defects %+v after a failure on an open pull request, want none", r.key, defects)
	}
	r.note("read back: %s holds no defect", r.key)
	r.testerStepFailed()
}

func (r *mainFailureLive) goesBackToImplementing() {
	back := r.waitFor("the issue back in implementing", func(got api.Issue) bool { return got.Phase == phase.Implementing })
	r.test.endTurn()
	prompt := r.imp.takeTask("Phase: implementing")
	r.note("read back: %s is in %s, and the implementer was sent its implementing task again (%s)", r.key, back.Phase, firstLine(prompt.Message))
}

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

type mainFailureDefect struct {
	id                     int64
	kind, role, head, text string
}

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
