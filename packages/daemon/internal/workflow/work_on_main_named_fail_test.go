package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// attesterReport is the report of C's reviewer an attesterReported fixture seeds: its verdict, the
// inputs it failed (each a fail of C's run's entry and join attempt), the inputs it read (a read at
// the joined head), the inputs whose passed head the base holds (on main), whether C's own pull
// request merged, the head C's pull request stands at (headOne, its joined head, where empty), the
// GitHub decision the reviewer's row holds (none where nil), C's steps, its reviewer's last
// (["reviewer"] where empty), the commit the report names (headOne where empty), whether a task D
// that needs C merges in C's place (C the merging task where not), and the failed tasks the row
// keeps with the report (record.PhaseRow.FailedTasks): nil, no record, as a row the release before
// 20261222010428 wrote, unless keeps, when the row keeps named, the empty list where it is nil.
type attesterReport struct {
	verdict      string
	failed, read []string
	onMain       []string
	ownMerged    bool
	head         string
	decision     *record.ReviewDecision
	steps        []string
	commit       string
	downstream   bool
	keeps        bool
	named        []string
	// done is each input standing done rather than passed, which a return passes over: it starts no
	// task that does not stand passed (record.TaskDone).
	done []string
}

// attesterReported is a plan that attests: each of inputs (a, b, ...) implements and passed at
// head-<id>, and C, of r's steps, attests them all and implements nothing, joined at headOne and
// standing at its reviewer's step, its last. C's reviewer started and completed at headOne as r
// says, before any of r.onMain reached main; then the base holds the passed head of each of
// r.onMain, and C's own pull request merged where r.ownMerged. It answers the fixture and C's pull
// request.
func attesterReported(t *testing.T, r attesterReport, inputs ...string) (*attestationFixture, record.PullRequest) {
	t.Helper()
	tasks := make([]planTask, 0, len(inputs)+1)
	for _, id := range inputs {
		state := record.TaskPassed
		if slices.Contains(r.done, id) {
			state = record.TaskDone
		}
		tasks = append(tasks, planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("impl-" + id)},
			state: state, place: stepPlace(1)})
	}
	steps := r.steps
	if len(steps) == 0 {
		steps = []string{"reviewer"}
	}
	agents := make([]claim.Agent, len(steps))
	for i, role := range steps {
		agents[i] = claim.Agent(role[:3] + "-c")
	}
	at := len(steps)
	tasks = append(tasks, planTask{id: "c", steps: steps, agents: agents, needs: inputs, state: record.TaskRunning, place: stepPlace(at)})
	if r.downstream {
		tasks = append(tasks, planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"c"},
			state: record.TaskWaiting, place: stepPlace(1)})
	}
	f := newAttestationFixture(t, tasks...)
	pr := f.pulls["c"]
	pr.HeadSHA = cmp.Or(r.head, headOne)
	seedPR(t, f.pool, pr)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		joined, _ := stored.JoinInputs("c")
		return records.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "c", headOne, joined)
	})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		c, _ := stored.TaskOf("c")
		for verdict, ids := range map[string][]string{"fail": r.failed, "read": r.read} {
			for _, id := range ids {
				input, _ := stored.TaskOf(id)
				evidence := record.Attestation{Issue: f.issue.Key, Generation: 1, Task: id,
					Attester: "c", Position: at, Entry: run.Entry.Entry, Attempt: c.JoinAttempt, SourceHead: "head-" + id, ReadHead: headOne,
					Verdict: verdict, Report: "c-review"}
				if verdict == "fail" {
					// What this release records of a fail: the receipt that it sent nothing back, under
					// the input's gap as it stands (record.Receipt, record.PlanTask.PassGap, the engine's
					// rejectedAttestation and the core's putAttestation).
					evidence.ReturnedFor = record.Receipt(run.Entry.Entry, c.JoinAttempt, false, input.PassGap())
				}
				if err := f.engine.store.PutAttestation(t.Context(), tx, evidence); err != nil {
					return err
				}
			}
		}
		return nil
	})
	reviewed := reviewerRowOf(t, f.pool, f.issue.Key, "c")
	reviewed.HandoffCommit, reviewed.HandoffRecord, reviewed.HandoffVersion, reviewed.Verdict, reviewed.Summary = cmp.Or(r.commit, headOne), "c-review", 1, r.verdict, "a breaks"
	reviewed.CompletedAt, reviewed.Decision = stepClock, r.decision
	if r.keeps {
		// The list is kept under the stamp of the report the row holds, as the workflow core writes
		// it (record.PhaseRow.ReportStamp, corerun/workflowcore's saveRows).
		reviewed.FailedTasks, reviewed.FailedTasksReport = append([]string{}, r.named...), reviewed.ReportStamp()
	}
	seedPhase(t, f.pool, reviewed)
	for _, id := range r.onMain {
		seedPassedHeadOnBase(t, f, id, "head-"+id)
	}
	if r.ownMerged {
		pr.State, pr.MergeSHA = record.PullRequestMerged, "merge-c"
		seedPR(t, f.pool, pr)
		f.pulls["c"] = pr
	}
	return f, pr
}

// aNoteOn is a maintainer's comment on pr at its head: it decides nothing, and its fact settles the
// review round of the task pr is of as it stands (settleReview).
func aNoteOn(pr record.PullRequest) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 9, State: "commented", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA,
		Author: "maintainer", AuthorCanWrite: true, Body: "a note"}
}

// C reviews A alone and implements nothing. Its reviewer completed with no verdict, with fail
// evidence of A at C's run's entry and join attempt, while A was off main and GitHub decided C's
// step, its round undecided. Then the base holds A's passed head: every input C attests is on main,
// and the report alone decides C's step (githubDecides). A maintainer's comment settles the round.
//
//   - With no request for changes on GitHub, the evidence is the report's own names: a report that
//     names a failed task and is not itself a pass is a fail (reportFails,
//     core/workflow/attest.go:278-280), and the fail of work on main stands, recording one defect of
//     the issue for A in the core's words, and C goes on.
//   - Beside a request for changes, the evidence may be GitHub's alone (the core writes it where the
//     request made the report fail, attest.go:757-794), so the engine takes it as no fail of the
//     report: it records no defect and hands the step to the core, which joins the task again only
//     where a failed input went back for the failure (returnedFailure, LEGION 2026-12-21). A never
//     went back here, so nothing is re-attested and C's place and attempt stand. Two arms: the report
//     beside a request at its own head, and the control of the finding, a report at headOne beside
//     GitHub's request at headTwo, whose evidence is GitHub's alone.
//   - An explicit fail of the report (its verdict fail) is the report's own fail whatever GitHub
//     holds: beside a request at another head it records the defect and C goes on, with no fresh
//     review.
//   - The control keeps A off main: GitHub decides C's step, its round stays undecided, and
//     nothing is recorded.
//
// The fault it catches is fail evidence read as the report's whatever wrote it: an empty verdict
// read as a pass drops a named fail, evidence GitHub's request wrote read as named records a defect
// the report never gave, and an explicit fail beside a request sent to a fresh review drops it.
func TestAReviewThatNamesAFailedInputOfWorkOnMainIsAFail(t *testing.T) {
	t.Parallel()
	request := func(head string) *record.ReviewDecision {
		return &record.ReviewDecision{State: "changes_requested", Head: head, Body: "a is wrong", Person: true}
	}
	for _, tc := range []struct {
		name     string
		onMain   bool
		verdict  string
		decision *record.ReviewDecision
	}{
		{name: "a's passed head on the base", onMain: true},
		{name: "beside a request for changes", onMain: true, decision: request(headOne)},
		{name: "control: github-only evidence beside a request at another head", onMain: true, decision: request(headTwo)},
		{name: "an explicit fail beside a request at another head", onMain: true, verdict: "fail", decision: request(headTwo)},
		{name: "control: a off main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := attesterReport{verdict: tc.verdict, failed: []string{"a"}, decision: tc.decision}
			if tc.onMain {
				r.onMain = []string{"a"}
			}
			f, pr := attesterReported(t, r, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if !tc.onMain {
				if c.State != before.State || c.Place != before.Place || c.StepWait != before.StepWait {
					t.Fatalf("with A off main, after the comment C = state %s, place %+v, wait %q; want it as it was: GitHub decides, and its round is undecided",
						c.State, c.Place, c.StepWait)
				}
				wantDefects(t, f.pool, f.issue.Key)
				return
			}
			if tc.decision != nil && tc.verdict != "fail" {
				wantDefects(t, f.pool, f.issue.Key)
				if c.Place != before.Place || c.JoinAttempt != before.JoinAttempt {
					t.Fatalf("beside a request for changes, after the comment C = place %+v (was %+v), attempt %d (was %d); want its place and attempt "+
						"to stand with no defect: the evidence is GitHub's, and no input went back to re-attest",
						c.Place, before.Place, c.JoinAttempt, before.JoinAttempt)
				}
				return
			}
			source := "record c-review"
			if run.Entry.Entry == 0 {
				source += ", no run of the step was open"
			}
			wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: headOne,
				text: fmt.Sprintf("Step 1 (reviewer) of task c of %s failed task a, whose work is already on main, so no return can take it back. Its report (%s): a breaks",
					f.issue.Key, source)})
			if c.State == before.State && c.Place == before.Place && c.StepWait == before.StepWait {
				t.Fatalf("with A on main, after the comment C = state %s, place %+v, wait %q; want it gone on: the fail of work on main stands",
					c.State, c.Place, c.StepWait)
			}
		})
	}
}

// C implements and then reviews, and its review attests its own work (AttestedInputs answers [c]
// past its implementation). Its own pull request merged, so its work is on main and the report alone
// decides its review step. Its reviewer completed with fail evidence of C itself at the run's entry
// and join attempt, beside a request for changes on GitHub. An implementer is never put in the
// attestation wait outside its merge gate (the core's rejoinAttester returns for one,
// core/workflow/attest.go:1345; the copy's Progress.lean:396).
//
//   - With no verdict the evidence may be GitHub's alone, so it is not counted as the report's
//     fail: C's review step starts again at the step it stands at (requeueJoin), a fresh review on
//     main whose report decides. No defect is recorded, and C waits for its new join, its attempt
//     raised, at its review step, not for attestation.
//   - With an explicit fail the report's own fail of work on main stands: one defect of the issue
//     for C, and C goes on, in no attestation wait.
//
// The faults it catches are the request-beside-evidence branch taken for a task that implements,
// which puts an implementer in the attestation wait, and GitHub-only evidence counted as an
// implementer's report's fail.
func TestAnImplementersReviewOfItsOwnWorkOnMainNeverWaitsForAttestation(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"", "fail"} {
		name := "no verdict: a fresh review"
		if verdict != "" {
			name = "an explicit fail: its defect"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, pr := attesterReported(t, attesterReport{steps: []string{"implementer", "reviewer"}, verdict: verdict, failed: []string{"c"}, ownMerged: true,
				decision: &record.ReviewDecision{State: "changes_requested", Head: headOne, Body: "c is wrong", Person: true}})
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.StepWait == record.StepWaitAttestation {
				t.Fatalf("after the comment C, which implements, waits for attestation (place %+v); want no attestation wait", c.Place)
			}
			if verdict == "" {
				wantDefects(t, f.pool, f.issue.Key)
				if c.Place != before.Place || c.StepWait != record.StepWaitJoin || c.JoinAttempt != before.JoinAttempt+1 {
					t.Fatalf("with no verdict, after the comment C = place %+v (was %+v), wait %q, attempt %d (was %d); want its review step "+
						"in a new join at its place: GitHub-only evidence is no report's fail, so a fresh review on main decides",
						c.Place, before.Place, c.StepWait, c.JoinAttempt, before.JoinAttempt)
				}
				return
			}
			source := "record c-review"
			if run.Entry.Entry == 0 {
				source += ", no run of the step was open"
			}
			wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: headOne,
				text: fmt.Sprintf("Step 2 (reviewer) of task c of %s failed task c, whose work is already on main, so no return can take it back. Its report (%s): a breaks",
					f.issue.Key, source)})
			if c.State == before.State && c.Place == before.Place && c.StepWait == before.StepWait {
				t.Fatalf("after the comment C = state %s, place %+v, wait %q; want it gone on: the fail of its own work on main stands", c.State, c.Place, c.StepWait)
			}
		})
	}
}
