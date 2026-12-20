package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task that implements waits for its attestation only at the merge's gate: the pass of its last
// step before its merge, where the gate is shut (core/workflow's passAttested and mergeAttested). The
// one pass of that step that needs no completion of its row is a review round that the reviewer's own
// approval ends before the reviewer reports (review.go's pullRound): the task then waits at the gate
// on a row that holds that approval and no completion, and its reviewer's completion is refused while
// it waits (ATTESTATION_WAITING, core/workflow's attestationOf). A person's later review of the task's
// own pull request writes its decision over that row (review.go's review) while the task stands there,
// so the row holds a person's approval and no completion: work that does not stand (WorkUnstood,
// Cores/Workflow/ProgressClose.lean). The settle enters such a task's review again (core/workflow's
// settlePass and reenterReview): its wait ends, its reviewer's start is owed again at the same place
// with no pass counted, and the person's approval stays on the row (keepHeldApproval) to decide the
// reviewer's next report.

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

// reviewerReports applies Z's reviewer's completion at headOne, the head its own approval named, on
// the reviewer's latest run.
func (g unstoodGate) reviewerReports(t *testing.T) intake.Result {
	t.Helper()
	report := completedBy(t, g.f.issue.Key, claim.RoleReviewer, "rev-z", "z", "")
	report.Commit, report.HandoffRecord = headOne, "z-review"
	report.Entry = taskRoleRun(t, g.f.pool, g.f.engine, g.f.issue.Key, "z", claim.RoleReviewer).Entry.Entry
	return g.apply("z-review", report)
}

// startedReports has Z's reviewer take the start queued for it and report at headOne.
func (g unstoodGate) startedReports(t *testing.T) intake.Result {
	t.Helper()
	deliverStart(t, g.f.pool, g.f.issue.Key, "z", claim.RoleReviewer)
	return g.reviewerReports(t)
}

// merged applies the merge of Z's own pull request at headOne, as a person merging it outside
// Legion writes it.
func (g unstoodGate) merged() intake.Result {
	pr := g.f.pulls["z"]
	return g.apply("z-merged", intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: "merge-z", HeadSHA: headOne})
}

// answerRead answers, under the fact id, the ancestry read of Z's head where one is queued: its head
// holds each input at its source head, the fact proveTaskHead builds. It then deletes the read's
// outbox row, as the outbox does once it ran it, and says whether one was queued. Each answer takes
// an id of its own, since Z's head is read again after its review passes again, and proveTaskHead
// applies its fact under one fixed id, which a second answer would repeat.
func (g unstoodGate) answerRead(t *testing.T, id string) bool {
	t.Helper()
	if _, queued := g.f.queuedRead("z"); !queued {
		return false
	}
	var fact intake.TaskJoined
	onTask(t, g.f.pool, g.f.engine, g.f.issue.Key, "z", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		task, _ := s.plan.TaskOf("z")
		inputs, ready := s.plan.JoinInputs("z")
		if !ready {
			t.Fatalf("task z has no ready input snapshot")
		}
		evidence, err := g.f.engine.store.Attestations(ctx, tx, g.f.issue.Key, s.issue.Generation)
		if err != nil {
			return err
		}
		maps.Copy(inputs, s.plan.NeededAttestationHeads("z", evidence))
		run, err := g.f.engine.entryRunOn(ctx, tx, s.issue, s.walk, record.StepRoleAt(s.walk.Steps, task.Place))
		if err != nil {
			return err
		}
		fact = intake.TaskJoined{Issue: g.f.issue.Key, Generation: s.issue.Generation, Task: "z", Branch: task.BranchOf(g.f.issue.Key),
			Needs: task.Needs, Attempt: task.JoinAttempt, Head: task.JoinedHead, Inputs: maps.Clone(inputs), SourceHeads: inputs,
			ReadAttestations: true, AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}
		fact.Inputs["head:z"] = task.JoinedHead
		return nil
	})
	mustTake(t, "the read of Z's head", g.apply(id, fact))
	if _, err := g.f.pool.Exec(context.Background(), `delete from outbox where issue = $1 and kind = $2`,
		g.f.issue.Key, string(record.OutboxKindTaskBranch)); err != nil {
		t.Fatal(err)
	}
	return true
}

// starts is the role of each start queued for Z's steps, oldest first.
func (g unstoodGate) starts(t *testing.T) []claim.Role {
	t.Helper()
	var roles []claim.Role
	for _, start := range taskStarts(t, g.f.pool, g.f.issue.Key, "z") {
		roles = append(roles, start.Role)
	}
	return roles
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

// personsApprovalUnreported says whether row holds a person's approval of headOne and no report: no
// completion time, no commit and no record.
func personsApprovalUnreported(row record.PhaseRow) bool {
	return row.Decision != nil && row.Decision.State == "approved" && row.Decision.Head == headOne && row.Decision.Person &&
		row.CompletedAt.IsZero() && row.HandoffCommit == "" && row.HandoffRecord == ""
}

// reentered says whether task and row stand as the settle's re-entry of Z's review leaves them: Z
// running at its reviewer (place 2) with no wait and pass pass, and its reviewer's row holding the
// person's approval and no report.
func reentered(task record.PlanTask, row record.PhaseRow, pass int) bool {
	return task.State == record.TaskRunning && task.Place == stepPlace(2) && task.StepWait == record.StepWaitNone &&
		task.Counts.Pass == pass && personsApprovalUnreported(row)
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

// owed names what the record owes or queues for Z: a queued ancestry read of its head, the queued
// starts of its steps, and the workflow core's obligations of the issue (unstoodObligations); with
// the issue's outbox rows by kind beside them.
func (g unstoodGate) owed(t *testing.T) string {
	t.Helper()
	read, queued := g.f.queuedRead("z")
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
	obligations, _ := unstoodObligations(t, g.f)
	return fmt.Sprintf("read of Z's head queued %t (attempt %d, position %d, entry %d); Z's starts %v; outbox rows by kind %v; %s",
		queued, read.Attempt, read.AttestationPosition, read.AttestationEntry, g.starts(t), kinds, obligations)
}

// reach drives Z into the state this file is about and through the settle that re-enters its review,
// and answers Z as the re-entry left it. Its reviewer's own approval at headOne ends Z's review round
// before its reviewer reports, so Z waits at its gate on a row that holds that approval and no
// completion; a person approves Z's pull request at the same head; the gate's read is answered where
// it is still queued, and the issue is settled.
func (g unstoodGate) reach(t *testing.T) record.PlanTask {
	t.Helper()
	mustTake(t, "Z's reviewer's own approval", g.ownApproval(t, 1))
	z, row := g.z(t), g.row(t)
	t.Logf("after the reviewer's own approval: %s; owed: %s", unstoodStanding(z, row), g.owed(t))
	if z.State != record.TaskRunning || z.StepWait != record.StepWaitAttestation || !ownApproval(row) || !row.CompletedAt.IsZero() {
		t.Fatalf("setup: after its reviewer's own approval Z = %s; want it waiting at its gate on a row that holds that approval and no completion",
			unstoodStanding(z, row))
	}
	pass := z.Counts.Pass
	mustTake(t, "a person's approval", g.personsReview(2, "approved"))
	z, row = g.z(t), g.row(t)
	t.Logf("after the person's approval: %s; WorkUnstood %t; owed: %s", unstoodStanding(z, row), unstood(z, row), g.owed(t))
	if !personsApprovalUnreported(row) {
		t.Fatalf("setup: after the person's approval Z's reviewer row = %s; want that approval and no report", unstoodStanding(z, row))
	}
	answered := g.answerRead(t, "verified-head-z")
	unstoodSettle(t, g.f)
	z, row = g.z(t), g.row(t)
	starts := g.starts(t)
	t.Logf("after the read's answer (queued %t) and a settle: %s; WorkUnstood %t; owed: %s", answered, unstoodStanding(z, row), unstood(z, row), g.owed(t))
	if !reentered(z, row, pass) || !slices.Equal(starts, []claim.Role{claim.RoleReviewer}) {
		t.Fatalf("after the person's approval, the read's answer and a settle, Z = %s, its starts %v; want its review entered again: "+
			"running at place 2 with no wait and pass %d, its reviewer's row holding the person's approval and no report, and only its reviewer's start queued",
			unstoodStanding(z, row), starts, pass)
	}
	return z
}

// unstoodProbe is one later event given to Z once the settle entered its review again, whether it
// moves Z (moves), and what else the event leaves (after, where it is not nil).
type unstoodProbe struct {
	name  string
	event func(t *testing.T, g unstoodGate) intake.Result
	moves bool
	after func(t *testing.T, g unstoodGate, before record.PlanTask)
}

var unstoodProbes = []unstoodProbe{
	// Z's reviewer takes its new start and reports at headOne: the report is taken, and the person's
	// approval the row kept decides the round, since the report carries no decision of its own. Z
	// passes its review and holds at its gate until the read of its head is answered, then moves into
	// merging.
	{name: "Z's reviewer reports", event: func(t *testing.T, g unstoodGate) intake.Result { return g.startedReports(t) }, moves: true,
		after: func(t *testing.T, g unstoodGate, _ record.PlanTask) {
			z, row := g.z(t), g.row(t)
			if row.CompletedAt.IsZero() || row.HandoffCommit != headOne || row.Decision == nil || row.Decision.State != "approved" ||
				row.Decision.Head != headOne || !row.Decision.Person {
				t.Errorf("after the reviewer's report Z's reviewer row = %s; want it completed at %s and still holding the person's approval of it",
					unstoodStanding(z, row), headOne)
			}
			if z.State != record.TaskRunning || z.Place != stepPlace(2) || z.StepWait != record.StepWaitAttestation {
				t.Errorf("the person's approval did not decide the reviewer's report: Z = %s; want its review passed, Z waiting at its gate at place 2",
					unstoodStanding(z, row))
			}
			answered := g.answerRead(t, "verified-head-z-again")
			z, row = g.z(t), g.row(t)
			t.Logf("after the gate's read's answer (queued %t): Z = %s; owed: %s", answered, unstoodStanding(z, row), g.owed(t))
			if !answered || z.State != record.TaskRunning || z.Place.Kind != record.PlaceMerge {
				t.Errorf("after the gate's read's answer (queued %t), Z = %s; want it through its gate, running in merging", answered, unstoodStanding(z, row))
			}
		}},
	// The reviewer's own approval again: it decides the round, and Z passes its review to its gate.
	{name: "Z's reviewer approves again", event: func(t *testing.T, g unstoodGate) intake.Result { return g.ownApproval(t, 3) }, moves: true,
		after: func(t *testing.T, g unstoodGate, _ record.PlanTask) {
			if z := g.z(t); z.State != record.TaskRunning || z.Place != stepPlace(2) || z.StepWait != record.StepWaitAttestation {
				t.Errorf("after the reviewer's own approval Z = %s; want its review passed, Z waiting at its gate at place 2", unstoodStanding(z, g.row(t)))
			}
		}},
	// A person's request for changes: the round sends Z back to its implementer, a pass counted.
	{name: "a person requests changes", event: func(_ *testing.T, g unstoodGate) intake.Result { return g.personsReview(3, "changes_requested") }, moves: true,
		after: func(t *testing.T, g unstoodGate, before record.PlanTask) {
			if z := g.z(t); z.Place != stepPlace(1) || z.Counts.Pass != before.Counts.Pass+1 {
				t.Errorf("after the person's request for changes Z = %s; want it back at its implementer, place 1, pass %d",
					unstoodStanding(z, g.row(t)), before.Counts.Pass+1)
			}
		}},
	// A person merges Z's own pull request outside Legion. Z stands at its review, not at its gate, so
	// neither the merge nor the settle after it moves Z: the reviewer's start the re-entry queued stays
	// queued, and its step's obligation open. Its reviewer then takes it and reports at the merged
	// head, and Z passes its gate as merged work: the merge already made is taken, and Z is done at its
	// merge.
	{name: "a person merges Z's pull request", event: func(_ *testing.T, g unstoodGate) intake.Result { return g.merged() },
		after: func(t *testing.T, g unstoodGate, _ record.PlanTask) {
			if starts := g.starts(t); !slices.Equal(starts, []claim.Role{claim.RoleReviewer}) {
				t.Errorf("after the merge Z's starts = %v; want its reviewer's start still queued", starts)
			}
			if obligations, open := unstoodObligations(t, g.f); open != 1 {
				t.Errorf("after the merge the core holds %s; want one obligation open, its reviewer's step", obligations)
			}
			result := g.startedReports(t)
			z, row := g.z(t), g.row(t)
			t.Logf("after the reviewer's report on the merged head: refusal %+v, unspent %t; Z = %s; owed: %s",
				result.Refusal, result.Unspent, unstoodStanding(z, row), g.owed(t))
			if result.Refusal != nil || result.Unspent || z.State != record.TaskDone || z.Place.Kind != record.PlaceMerge {
				t.Errorf("the reviewer's report after the merge: refusal %+v, unspent %t, Z = %s; want it taken and Z done at its merge",
					result.Refusal, result.Unspent, unstoodStanding(z, row))
			}
		}},
}

// TestAnImplementingTaskAtItsGateWhoseOwnApprovalIsDecidedOver drives Z through its real facts into
// WorkUnstood (reach): its reviewer's own approval at headOne ends its review round before its
// reviewer reports, and a person then approves Z's pull request at the same head. The settle enters
// Z's review again, keeping the person's approval; then one later event (unstoodProbes) is given.
// Its control has the reviewer report before its own approval, so the row holds a completion, and
// the same person's approval leaves no WorkUnstood.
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
	t.Run("the settle enters Z's review again", func(t *testing.T) {
		t.Parallel()
		g := newUnstoodGate(t)
		z := g.reach(t)
		t.Logf("OUTCOME re-entered: Z = %s; owed: %s", unstoodStanding(z, g.row(t)), g.owed(t))
	})
	for _, probe := range unstoodProbes {
		t.Run(probe.name, func(t *testing.T) {
			t.Parallel()
			g := newUnstoodGate(t)
			before := g.reach(t)
			result := probe.event(t, g)
			z, row := g.z(t), g.row(t)
			moved := z.State != before.State || z.Place != before.Place || z.StepWait != before.StepWait
			code := ""
			if result.Refusal != nil {
				code = result.Refusal.Code
			}
			t.Logf("OUTCOME %s: refusal %q, unspent %t; then Z = %s; moved %t; issue in %s; owed: %s",
				probe.name, code, result.Unspent, unstoodStanding(z, row), moved, issueAt(t, g.f.pool, g.f.issue.Key), g.owed(t))
			if moved != probe.moves {
				t.Errorf("%s moved Z %t, want %t: Z = %s", probe.name, moved, probe.moves, unstoodStanding(z, row))
			}
			if probe.after != nil {
				probe.after(t, g, before)
			}
		})
	}
}
