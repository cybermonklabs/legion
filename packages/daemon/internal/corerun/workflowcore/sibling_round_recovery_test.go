package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

// The store can load a run whose remembered pull request now belongs to another
// task on the issue. This is a loader-admissibility test, not a claim that a new
// production start selects a sibling's pull request.
func TestLoadedSiblingPRRecoveryCanStrandAReviewRound(t *testing.T) {
	t.Parallel()
	const (
		repo    = "sjawhar/legion"
		head    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		old     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		a       = "a"
		b       = "b"
		aClaim  = "legion-legion-legion-208-reviewer"
		bClaim  = "legion-legion-legion-208-implementer-2"
		bReview = "legion-legion-legion-208-reviewer-2"
		aBranch = "legion/LEGION-208/a"
		version = 7
	)
	r := newRig(t, phase.Admitted, nil)
	records := record.NewStore()
	putRun := func(ctx context.Context, tx pgx.Tx, id string, place record.TaskPlace, role claim.Role, token claim.Token, pr *record.PullRequest) error {
		task, err := recordtest.TaskOf(ctx, tx, records, issueKey, version, id)
		if err != nil {
			return err
		}
		started := r.clock.Now().Add(-time.Minute)
		_, err = records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: started, PullRequestRead: true, PullRequest: pr,
			Entry: record.RunEntry{Entry: 1, Task: "Run " + string(role), Given: "Run " + string(role)}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: engine.StepID(issueKey, version, ref.Place(), ref.Starts()), Task: id, Step: place.Position,
					Kind: place.Kind, Role: string(role), Agent: string(token), Generation: version, StartedAt: &started}
			}})
		return err
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		roles := []string{"implementer", "reviewer"}
		if err := putContractPlan(ctx, tx, false, contractTask{id: a, roles: roles}, contractTask{id: b, needs: []string{a}, roles: roles}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set branch = $1 where issue = $2 and generation = $3 and task = $4`,
			aBranch, issueKey, version, a); err != nil {
			return err
		}
		if err := standTask(ctx, tx, a, contractStep(2), record.TaskRunning); err != nil {
			return err
		}
		return putRun(ctx, tx, a, contractStep(2), claim.RoleReviewer, aClaim, nil)
	})
	at := core.Time(r.clock.Now().UnixNano())
	first := workflow.NewReport(at, workflow.Report{Key: "review-a", Task: a, Claim: aClaim, Role: workflow.Reviewer,
		Generation: version, Serving: version, Entry: 1, Commit: head, Verdict: workflow.VerdictPass, Body: `{"review":"approved"}`, Record: "rec-a", Version: 1})
	r.apply("review-a", first)
	subject := workflow.RoundSubject(issueKey, a)
	var oldRound int64
	for _, entry := range r.projectState().Table.Entries {
		if entry.ID.Kind == workflow.ObligationRound && entry.ID.Subject == subject {
			oldRound = entry.ID.Episode
		}
	}
	if oldRound == 0 {
		t.Fatal("control did not open a's review round")
	}

	pr := record.PullRequest{Issue: issueKey, Repo: repo, Number: 42, Generation: version, Task: a,
		Branch: aBranch, State: record.PullRequestOpen, HeadSHA: head, Base: "main", Failing: []string{},
		Approval: &record.Approval{Yes: true, Head: old}, MergeState: record.MergeStateBehind,
		CheckedHead: head, CheckRuns: []record.AttemptRun{{Name: "unit", ID: 1, Head: head, Conclusion: record.RunSucceeded}}}
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		if err := standTask(ctx, tx, b, retro, record.TaskRunning); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: b, StepPlace: 2, Role: claim.RoleReviewer,
			Claim: bReview, HandoffCommit: head, Verdict: workflow.VerdictPass, CompletedAt: r.clock.Now().Add(-time.Second),
			Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: head, Entry: 1}}); err != nil {
			return err
		}
		return putRun(ctx, tx, b, retro, claim.RoleImplementer, bClaim, &pr)
	})
	r.clock.Advance(time.Second)
	report := workflow.NewReport(core.Time(r.clock.Now().UnixNano()), workflow.Report{Key: "retro-b", Task: b, Claim: bClaim,
		Role: workflow.Implementer, Generation: version, Serving: version, Entry: 1, Commit: head})
	loaded := r.load(report)
	gotA := false
	for _, row := range loaded.Rows {
		gotA = gotA || row.Task == a && row.Role == workflow.Reviewer &&
			row.Commit == head && row.Decision.State == workflow.DecisionApproved && row.Decision.Head == head
	}
	if loaded.PullRequest.Task != a || loaded.PullRequest.Number != 42 || loaded.PullRequest.Approval.Head != old ||
		loaded.PullRequest.Checks == "" || len(loaded.Tasks) != 2 || !gotA {
		t.Fatalf("fixture did not load a's PR and exact completed review: pull=%+v tasks=%+v rows=%+v",
			loaded.PullRequest, loaded.Tasks, loaded.Rows)
	}
	result := r.apply("retro-b", report)
	for _, effect := range workflowEffects(result.Effects) {
		if effect.Kind == workflow.EffectRefuse {
			t.Fatalf("b's report was refused: %+v", effect.Refuse)
		}
	}
	var saved *record.PullRequest
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		saved, err = records.PullRequestByNumber(ctx, tx, repo, 42)
		if err != nil {
			return err
		}
		store, err := records.Plan(ctx, tx, issueKey, version)
		if err != nil {
			return err
		}
		if task, ok := store.TaskOf(b); !ok || task.Place.Kind != record.PlaceMerge {
			t.Fatalf("b did not enter merge: %+v", task)
		}
		return nil
	})
	var sameRound bool
	for _, entry := range r.projectState().Table.Entries {
		sameRound = sameRound || entry.ID.Kind == workflow.ObligationRound && entry.ID.Subject == subject && entry.ID.Episode == oldRound
	}
	if saved == nil || saved.Approval == nil || !saved.Approval.Yes || saved.Approval.Head != head || !sameRound {
		t.Fatalf("witness did not reach sibling-owned recovery with a's episode still live: saved=%+v, same round=%t", saved, sameRound)
	}
	loaded.PullRequest.Approval = workflow.Approval{Yes: true, Head: head}
	if reason := workflow.StuckReason(loaded, a, report.At); reason == "" {
		t.Fatal("the recovered approval did not make a wait on the stored behind merge state")
	}
}
