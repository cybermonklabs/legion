package workflowcore_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestLoadedSiblingPRRecoveryDoesNotStrandAnOpenReviewRound(t *testing.T) {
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
	at := workflowcore.TimeOf(r.clock.Now())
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

	approval := record.Approval{Yes: true, Head: old}
	pr := record.PullRequest{Issue: issueKey, Repo: repo, Number: 42, Generation: version, Task: a,
		Branch: aBranch, State: record.PullRequestOpen, HeadSHA: head, Base: "main", Failing: []string{},
		Approval: &approval, MergeState: record.MergeStateBehind,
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
	report := workflow.NewReport(workflowcore.TimeOf(r.clock.Now()), workflow.Report{Key: "retro-b", Task: b, Claim: bClaim,
		Role: workflow.Implementer, Generation: version, Serving: version, Entry: 1, Commit: head})
	loaded := r.load(report)
	var gotA, gotB bool
	for _, row := range loaded.Rows {
		if row.Role == workflow.Reviewer && row.Commit == head && row.Decision.State == workflow.DecisionApproved && row.Decision.Head == head {
			gotA = gotA || row.Task == a
			gotB = gotB || row.Task == b
		}
	}
	if loaded.PullRequest.Task != a || loaded.PullRequest.Number != 42 || loaded.PullRequest.Approval != (workflow.Approval{Yes: true, Head: old}) ||
		loaded.PullRequest.Checks == "" || !gotA || !gotB {
		t.Fatalf("fixture did not load a's PR and both completed verdicts: pull=%+v rows=%+v", loaded.PullRequest, loaded.Rows)
	}
	result := r.apply("retro-b", report)
	for _, effect := range workflowEffects(result.Effects) {
		if effect.Kind == workflow.EffectRefuse || effect.Kind == workflow.EffectRoleMessage && effect.Message.Role == workflow.Merger {
			t.Errorf("b's retro should neither be refused nor give permission to merge a's PR: %+v", effect)
		}
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		saved, err := records.PullRequestByNumber(ctx, tx, repo, 42)
		if err != nil {
			return err
		}
		if saved == nil || saved.Approval == nil || *saved.Approval != approval {
			t.Errorf("b's retro changed a's stored approval: PR=%+v, want approval %+v unchanged", saved, approval)
		}
		store, err := records.Plan(ctx, tx, issueKey, version)
		if err != nil {
			return err
		}
		if task, ok := store.TaskOf(b); !ok || task.Place.Kind != record.PlaceMerge {
			t.Errorf("b did not enter its merge: %+v", task)
		}
		return nil
	})
	for _, entry := range r.projectState().Table.Entries {
		if entry.ID.Kind == workflow.ObligationRound && entry.ID.Subject == subject && entry.ID.Episode == oldRound {
			return
		}
	}
	t.Error("b's retro changed a's open review episode")
}

func TestReviewCompletionChangesOnlyItsTasksPullRequestApproval(t *testing.T) {
	t.Parallel()
	const task, reviewer = "b", "review-claim"
	for _, tc := range []struct {
		name, owner, verdict string
		want                 workflow.Approval
		result               string
	}{
		{name: "approve sibling", owner: "a", verdict: workflow.VerdictPass, want: workflow.Approval{Yes: true, Head: "h1"}},
		{name: "reject sibling", owner: "a", verdict: workflow.VerdictFail, want: workflow.Approval{Yes: true, Head: "h1"}, result: workflow.ResultFailed},
		{name: "approve own", owner: task, verdict: workflow.VerdictPass, want: workflow.Approval{Yes: true, Head: "h2"}, result: workflow.ResultPassed},
		{name: "reject own", owner: task, verdict: workflow.VerdictFail, result: workflow.ResultFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := workflow.State{Issue: issueKey, Generation: 7,
				Tasks: []workflow.Task{{ID: task, State: workflow.TaskRunning, At: 1,
					Line: []workflow.LineStep{{Phase: workflow.StepPhase, Type: workflow.TypeReview, Role: "auditor", Claim: reviewer}}}},
				Runs: []workflow.Run{{Task: task, Place: 1, Role: "auditor", Claim: reviewer, Entry: 1, Given: true, PullRequest: 42}},
				PullRequest: workflow.PullRequest{Task: tc.owner, Repo: "o/r", Number: 42, State: workflow.PullRequestOpen, Head: "h2",
					MergeState: workflow.MergeStateClean, Approval: workflow.Approval{Yes: true, Head: "h1"}}}
			report := workflow.Report{Key: "review", Task: task, Claim: reviewer, Role: "auditor", Generation: 7, Serving: 7,
				Entry: 1, Commit: "h2", Verdict: tc.verdict}
			next, effects := workflow.Step(start, workflow.NewReport(100, report))
			if tc.verdict == workflow.VerdictPass && (len(next.Rows) != 1 || next.Rows[0].Task != task ||
				next.Rows[0].Decision.State != workflow.DecisionApproved || next.Rows[0].Decision.Head != "h2" || next.Rows[0].Decision.Entry != 1) {
				t.Fatalf("b's approval was not recorded at h2: rows %+v, effects %+v", next.Rows, effects)
			}
			if tc.result == "" {
				if next.Tasks[0].Round == 0 || slices.ContainsFunc(effects, func(e workflow.Effect) bool { return e.Kind == workflow.EffectEndStep }) {
					t.Errorf("b's approval ended its round on a's clean merge state: %+v", effects)
				}
			} else if !slices.ContainsFunc(effects, func(e workflow.Effect) bool {
				return e.Kind == workflow.EffectEndStep && e.Step.Task == task && e.Step.Commit == "h2" && e.Step.Result == tc.result
			}) {
				t.Errorf("report did not end b's review at h2 with result %q: %+v", tc.result, effects)
			}
			if got := next.PullRequest.Approval; got != tc.want {
				t.Errorf("approval of %s's pull request = %+v, want %+v", tc.owner, got, tc.want)
			}
		})
	}
}

func TestSiblingApprovalCannotBindOrSilenceAnotherTasksReview(t *testing.T) {
	t.Parallel()
	const task, reviewer, head = "b", "review-claim", "h2"
	for _, tc := range []struct {
		name, mergeState string
		settle           bool
	}{
		{name: "clean sibling head", mergeState: workflow.MergeStateClean},
		{name: "checks hold the sibling head", mergeState: "behind"},
		{name: "settle a completed review", mergeState: workflow.MergeStateClean, settle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := workflow.State{Issue: issueKey, Generation: 7,
				Tasks: []workflow.Task{{ID: task, State: workflow.TaskRunning, At: 1,
					Line: []workflow.LineStep{{Phase: workflow.Reviewing, Type: workflow.TypeReview, Role: workflow.Reviewer, Claim: reviewer}}}},
				Runs: []workflow.Run{{Task: task, Place: 1, Role: workflow.Reviewer, Claim: reviewer, Entry: 1, Given: true, PullRequest: 42}},
				PullRequest: workflow.PullRequest{Task: "a", Repo: "o/r", Number: 42, State: workflow.PullRequestOpen, Head: head,
					MergeState: tc.mergeState, Checks: "unit", Approval: workflow.Approval{Yes: true, Head: head}}}
			report := workflow.Report{Key: "review-b", Task: task, Claim: reviewer, Role: workflow.Reviewer, Generation: 7, Serving: 7,
				Entry: 1, Commit: head, Verdict: workflow.VerdictPass, Body: `{"review":"approved"}`, Record: "rec-b", Version: 1}
			event := workflow.NewReport(200, report)
			if tc.settle {
				start.Attests = true
				start.Tasks[0].Wait, start.Tasks[0].PullHead, start.Tasks[0].PullNumber = workflow.WaitAttestation, head, 43
				start.Rows = []workflow.Row{{Task: task, Place: 1, Role: workflow.Reviewer, Claim: reviewer, Commit: head, Verdict: workflow.VerdictPass,
					Record: "rec-b", Completed: 100, Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: head, Entry: 1}}}
				event = workflow.NewSettle(200)
			}
			next, effects := workflow.Step(start, event)
			for _, effect := range effects {
				if effect.Kind == workflow.EffectBindApproval || effect.Kind == workflow.EffectRefuse {
					t.Errorf("b's review must not bind a's pull request or be refused: %+v", effect)
				}
			}
			if !tc.settle && (next.Tasks[0].State != workflow.TaskRunning || next.Tasks[0].Round == 0) {
				t.Errorf("b's task = %+v; want the review round still open", next.Tasks[0])
			}
			if tc.settle && next.Tasks[0].Wait != "" {
				t.Errorf("b's completed review did not leave its attestation wait: %+v", next.Tasks[0])
			}
		})
	}
}
