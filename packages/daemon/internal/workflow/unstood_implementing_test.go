package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532's stall WorkNotStanding (Cores/Workflow/ProgressClose.lean): an open task, running,
// waits for its attestation with its join ready, at a step whose row is not completed and holds no
// reviewer's own approval (WorkUnstood). #10082's settle skips such a task before any rejoin
// (core/workflow/attest.go's settleAttestations, the unstood `continue`), and main's settle skips it
// at a reviewer's row (workflow/attestation.go's settleAttestations). This file classifies the half
// of it whose task implements. The same file runs on #10082's head and on main; the glue file
// (unstood_implementing_glue_test.go) is each head's own.
//
// A task that implements waits for its attestation only at the merge's gate: the pass of its last
// step before its retro and merge, where the gate is shut (core/workflow/attest.go's passAttested,
// workflow/engine_transition.go's mergeAttested and waitAttestation). The one pass of that step that
// needs no completion of its row is a review round that the reviewer's own approval ends before the
// reviewer reports (review.go's pullRound): the task then waits at the gate on a row that holds that
// approval and no completion, and its reviewer's completion is refused while it waits
// (ATTESTATION_WAITING: core/workflow/attest.go's attestationOf, workflow/attestation.go's
// completionAttestations). A later review of the task's own pull request writes its decision over
// that row (workflow/review.go's review: `reviewer.Decision = &decision`) while the task stands there.

// unstoodGate is Z, the one task of its plan, so the task that merges, which implements: its line is
// the implementer then the reviewer, whose step attests Z itself. Z stands at its reviewer, running,
// and its reviewer's start was delivered. Its implementer passed at headOne, which is also its joined
// head and the head of its own pull request (the reviewer's own review must name a head spelled as
// GitHub spells one).
type unstoodGate struct {
	f     *attestationFixture
	apply func(id string, fact intake.Fact) intake.Result
}

func newUnstoodGate(t *testing.T) unstoodGate {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "z", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-z", "rev-z"}, state: record.TaskRunning, place: stepPlace(2)})
	pr := f.pulls["z"]
	pr.HeadSHA = headOne
	seedPR(t, f.pool, pr)
	f.pulls["z"] = pr
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs("z")
		if err := records.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "z", headOne, inputs); err != nil {
			return err
		}
		return records.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "z", headOne)
	})
	deliverStart(t, f.pool, f.issue.Key, "z", claim.RoleReviewer)
	return unstoodGate{f: f, apply: applyFactsRaw(t, f.pool, f.engine)}
}

// z is Z as the store holds it now.
func (g unstoodGate) z(t *testing.T) record.PlanTask {
	t.Helper()
	return tasksOf(t, g.f.pool, g.f.engine, g.f.issue.Key)["z"]
}

// row is Z's reviewer's phases row, the zero row where it has none.
func (g unstoodGate) row(t *testing.T) record.PhaseRow {
	t.Helper()
	var found record.PhaseRow
	seedRecord(t, g.f.pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(t.Context(), tx, g.f.issue.Key)
		for _, row := range rows {
			if row.Role == claim.RoleReviewer && row.StepTask == "z" {
				found = row
			}
		}
		return err
	})
	return found
}

// ownApproval is the reviewer's own approval of Z's pull request at headOne, with GitHub's id.
func (g unstoodGate) ownApproval(t *testing.T, id int64) intake.Result {
	t.Helper()
	return g.apply(fmt.Sprintf("own-approval-%d", id), unstoodReviewersOwn(t, g.f, "z", id, "approved", headOne))
}

// personsReview is a maintainer's review of Z's own pull request at headOne, of state.
func (g unstoodGate) personsReview(id int64, state string) intake.Result {
	pr := g.f.pulls["z"]
	return g.apply(fmt.Sprintf("persons-review-%d", id), intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id,
		SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute), State: state, CommitID: headOne, HeadSHA: headOne, Author: "maintainer",
		AuthorCanWrite: true, Body: "A person's review: " + state})
}

// reviewerReports applies Z's reviewer's completion at headOne, the head its own approval named.
func (g unstoodGate) reviewerReports(t *testing.T) intake.Result {
	t.Helper()
	report := completedBy(t, g.f.issue.Key, claim.RoleReviewer, "rev-z", "z", "")
	report.Commit, report.HandoffRecord = headOne, "z-review"
	report.Entry = taskRoleRun(t, g.f.pool, g.f.engine, g.f.issue.Key, "z", claim.RoleReviewer).Entry.Entry
	return g.apply("z-review", report)
}

// merged applies the merge of Z's own pull request at headOne, as a person merging it outside
// Legion writes it.
func (g unstoodGate) merged() intake.Result {
	pr := g.f.pulls["z"]
	return g.apply("z-merged", intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: "merge-z", HeadSHA: headOne})
}

// answerRead answers the ancestry read of Z's head where one is queued (proveTaskHead: its head
// holds each input at its source head) and then deletes its outbox row, as the outbox does once it
// ran it. It says whether one was queued.
func (g unstoodGate) answerRead(t *testing.T) bool {
	t.Helper()
	if _, queued := g.f.queuedRead("z"); !queued {
		return false
	}
	proveTaskHead(t, g.f.pool, g.f.engine, g.f.issue.Key, "z")
	if _, err := g.f.pool.Exec(context.Background(), `delete from outbox where issue = $1 and kind = $2`,
		g.f.issue.Key, string(record.OutboxKindTaskBranch)); err != nil {
		t.Fatal(err)
	}
	return true
}

// unstood says whether task and row, its step's row, stand as WorkNotStanding's task does: running,
// waiting for its attestation, its row not completed as the core reads it (no completion time: the
// adapter's Row.Completed is TimeOf(CompletedAt)) and holding no reviewer's own approval. Z needs no
// task, so its join is ready.
func unstood(task record.PlanTask, row record.PhaseRow) bool {
	return task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation && row.CompletedAt.IsZero() && !ownApproval(row)
}

func ownApproval(row record.PhaseRow) bool {
	return row.Decision != nil && row.Decision.State == "approved" && !row.Decision.Person
}

// unstoodStanding names where task stands and what its step's row holds.
func unstoodStanding(task record.PlanTask, row record.PhaseRow) string {
	decision := "none"
	if row.Decision != nil {
		decision = fmt.Sprintf("%s at %s (person %t)", row.Decision.State, row.Decision.Head, row.Decision.Person)
	}
	return fmt.Sprintf("state %s, place %+v, wait %q, pass %d, passed head %q; reviewer's row: completed at %v, commit %q, record %q, decision %s",
		task.State, task.Place, task.StepWait, task.Counts.Pass, task.PassedHead, row.CompletedAt, row.HandoffCommit, row.HandoffRecord, decision)
}

// owed names what the record owes or queues for Z, and says whether anything is: a queued ancestry
// read of its head, a queued start of one of its steps, or an obligation of the head's own
// (unstoodObligations); with the issue's outbox rows by kind beside them.
func (g unstoodGate) owed(t *testing.T) (string, bool) {
	t.Helper()
	read, queued := g.f.queuedRead("z")
	var starts []string
	for _, start := range taskStarts(t, g.f.pool, g.f.issue.Key, "z") {
		starts = append(starts, string(start.Role))
	}
	kinds := map[string]int{}
	rows, err := g.f.pool.Query(context.Background(), `select kind from outbox where issue = $1`, g.f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds[kind]++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	obligations, open := unstoodObligations(t, g.f)
	return fmt.Sprintf("read of Z's head queued %t (attempt %d, position %d, entry %d); Z's starts %v; outbox rows by kind %v; %s",
		queued, read.Attempt, read.AttestationPosition, read.AttestationEntry, starts, kinds, obligations), queued || len(starts) > 0 || open > 0
}

// unstoodProbe is one later event given to Z once it stands as WorkUnstood and the settles have
// left it there, and whether it moves Z (moves): the same on #10082's head and on main. Nothing owes
// any of the four: no start, no obligation and no read stands queued for Z when it is given.
type unstoodProbe struct {
	name  string
	event func(t *testing.T, g unstoodGate) intake.Result
	moves bool
}

var unstoodProbes = []unstoodProbe{
	// The worker of the step Z waits at: refused while Z waits (ATTESTATION_WAITING).
	{name: "Z's reviewer reports", event: func(t *testing.T, g unstoodGate) intake.Result { return g.reviewerReports(t) }},
	// The reviewer's own approval again: its work stands, and the settle passes Z through the gate.
	{name: "Z's reviewer approves again", event: func(t *testing.T, g unstoodGate) intake.Result { return g.ownApproval(t, 3) }, moves: true},
	// A person's request for changes: the round sends Z back to its implementer.
	{name: "a person requests changes", event: func(_ *testing.T, g unstoodGate) intake.Result { return g.personsReview(3, "changes_requested") }, moves: true},
	// A person merges Z's own pull request outside Legion: the settle still skips Z, so its gate,
	// which a merged task's own merge would open, is never read again.
	{name: "a person merges Z's pull request", event: func(_ *testing.T, g unstoodGate) intake.Result { return g.merged() }},
}

// TestAnImplementingTaskAtItsGateWhoseOwnApprovalIsDecidedOver drives Z through its real facts: its
// reviewer's own approval at headOne ends its review round before its reviewer reports, so Z waits
// for its attestation at its merge's gate on a row that holds that approval and no completion, the
// gate's ancestry read of Z's head queued. A person then approves Z's pull request at the same head:
// the round needs the reviewer's completion for a person's approval, so it moves nothing, and the row
// holds a person's approval and no completion (WorkUnstood). The read is answered and the issue
// settled; then one later event (unstoodProbes) is given.
//
// It asserts what each head does today: the state is reached; the settles leave Z in it with nothing
// owed or queued for it; and of the later events only the reviewer's own approval again and a
// person's request for changes move it, neither of which anything owes. Its control has the reviewer
// report before its own approval, so the row holds a completion, and the same person's approval
// leaves no WorkUnstood. A rule that gives such a task a next move turns this test red where it
// asserts the wait, which that rule's pull request then restates.
func TestAnImplementingTaskAtItsGateWhoseOwnApprovalIsDecidedOver(t *testing.T) {
	t.Parallel()
	t.Run("control: the reviewer reported before its own approval", func(t *testing.T) {
		t.Parallel()
		g := newUnstoodGate(t)
		reported := g.reviewerReports(t)
		t.Logf("the reviewer's completion before any review: refusal %+v, unspent %t; %s", reported.Refusal, reported.Unspent, unstoodStanding(g.z(t), g.row(t)))
		mustTake(t, "Z's reviewer's own approval", g.ownApproval(t, 1))
		z, row := g.z(t), g.row(t)
		t.Logf("after the reviewer's own approval: %s", unstoodStanding(z, row))
		if z.StepWait != record.StepWaitAttestation || row.CompletedAt.IsZero() {
			t.Fatalf("setup: Z = %s; want it waiting at its gate on a row its reviewer completed", unstoodStanding(z, row))
		}
		mustTake(t, "a person's approval", g.personsReview(2, "approved"))
		z, row = g.z(t), g.row(t)
		t.Logf("OUTCOME control: after the person's approval Z = %s; WorkUnstood %t", unstoodStanding(z, row), unstood(z, row))
		if unstood(z, row) {
			t.Errorf("control: Z = %s stands as WorkUnstood though its reviewer completed its row", unstoodStanding(z, row))
		}
	})
	for _, probe := range unstoodProbes {
		t.Run(probe.name, func(t *testing.T) {
			t.Parallel()
			g := newUnstoodGate(t)
			mustTake(t, "Z's reviewer's own approval", g.ownApproval(t, 1))
			z, row := g.z(t), g.row(t)
			owed, _ := g.owed(t)
			t.Logf("after the reviewer's own approval: %s; owed: %s", unstoodStanding(z, row), owed)
			if z.State != record.TaskRunning || z.StepWait != record.StepWaitAttestation || !ownApproval(row) || !row.CompletedAt.IsZero() {
				t.Fatalf("setup: after its reviewer's own approval Z = %s; want it waiting at its gate on a row that holds that approval and no completion",
					unstoodStanding(z, row))
			}
			mustTake(t, "a person's approval", g.personsReview(2, "approved"))
			z, row = g.z(t), g.row(t)
			owed, _ = g.owed(t)
			t.Logf("after the person's approval: %s; WorkUnstood %t; owed: %s", unstoodStanding(z, row), unstood(z, row), owed)
			if !unstood(z, row) {
				t.Fatalf("WorkUnstood not reached: after the person's approval Z = %s", unstoodStanding(z, row))
			}
			answered := g.answerRead(t)
			unstoodSettle(t, g.f)
			z, row = g.z(t), g.row(t)
			owed, anything := g.owed(t)
			t.Logf("after the read's answer (queued %t) and a settle: %s; WorkUnstood %t; owed: %s; anything owed %t",
				answered, unstoodStanding(z, row), unstood(z, row), owed, anything)
			if !answered || !unstood(z, row) || anything {
				t.Errorf("after the read's answer (queued %t) and a settle, Z = %s, anything owed %t; want the read answered and Z left in WorkUnstood with nothing owed",
					answered, unstoodStanding(z, row), anything)
			}
			before := z
			result := probe.event(t, g)
			z, row = g.z(t), g.row(t)
			moved := z.State != before.State || z.Place != before.Place || z.StepWait != before.StepWait
			owed, _ = g.owed(t)
			code := ""
			if result.Refusal != nil {
				code = result.Refusal.Code
			}
			t.Logf("OUTCOME %s: refusal %q, unspent %t; then Z = %s; moved %t; issue in %s; owed: %s",
				probe.name, code, result.Unspent, unstoodStanding(z, row), moved, issueAt(t, g.f.pool, g.f.issue.Key), owed)
			if moved != probe.moves {
				t.Errorf("%s moved Z %t, want %t: Z = %s", probe.name, moved, probe.moves, unstoodStanding(z, row))
			}
		})
	}
}
