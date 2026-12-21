package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestDesignCompletionStartsWorkWithoutRequiredApproval(t *testing.T) {
	t.Parallel()
	assertDesignCompletion(t, false, false, false, false)
}

func TestDesignCompletionAndApprovalMeetInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} {
		name := "approval after design"
		if before {
			name = "approval before design"
		}
		t.Run(name, func(t *testing.T) {
			assertDesignCompletion(t, true, before, false, false)
		})
	}
	t.Run("approved before the daemon consumed the issue's events", func(t *testing.T) {
		assertDesignCompletion(t, true, true, true, false)
	})
	t.Run("approved before the daemon consumed events, with a backfilled receipt", func(t *testing.T) {
		assertDesignCompletion(t, true, true, true, true)
	})
}

func TestDesignCompletionRespectsAWithdrawalNotYetDeliveredToTheDaemon(t *testing.T) {
	t.Parallel()
	const key, spec, verification = "LEGION-208", "04d1fab2-4602-47df-b107-e3d4589742c1", "1ce35d8d-65a8-4e09-b104-f8bdc7564d66"
	steps := []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: steps})
	seedIssueAt(t, h, key, phase.Admitted)
	architect := newLiveClaim(t, h, key, claim.RoleArchitect)
	view := dispatch.Issue{Key: key, Status: "in_progress", PrimaryArtifactID: spec, VerificationArtifactID: verification, LastSeq: 4}
	h.handoffs.issues = map[string]dispatch.Issue{key: view}
	h.handoffs.documents = map[string]string{spec: key, verification: key}
	approval := dispatch.Review{State: "approved", Version: 1, Actor: dispatch.Actor{Kind: "user", ID: "reviewer"},
		At: time.Unix(20, 0).UTC()}
	withdrawal := approval
	withdrawal.State, withdrawal.At = "changes_requested", time.Unix(10, 0).UTC()
	h.handoffs.designReviews = map[string][]dispatch.Review{spec: {withdrawal, approval}, verification: {approval}}
	approve := func(id, document string, seq int64) {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "test", id, intake.DispatchArtifact{Key: key, Issue: &view,
			ArtifactID: document, Kind: intake.DispatchArtifactApproved, Version: 1,
			Mark: record.EventMark{Seq: seq, At: approval.At}, Actor: approval.Actor}, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply %s: %v, refusal: %+v", id, err, result.Refusal)
		}
	}
	check := func(wantOpen bool) {
		t.Helper()
		var open bool
		err := h.store.Pool().QueryRow(t.Context(), `select exists (select 1 from design_openings where issue = $1)`, key).Scan(&open)
		if err != nil || open != wantOpen {
			t.Fatalf("published gate opened %t, err %v; want opened %t", open, err, wantOpen)
		}
	}
	approve("approved-spec", spec, 2)
	approve("approved-verification", verification, 3)
	check(false)
	response := h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": architect.grant(t), "designComplete": true, "summary": "Design is complete", "report": `{"summary":"Use the issue plan."}`,
	}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("complete design: %d: %s", response.Code, response.Body.String())
	}
	if got := readIssue(t, h, key); got == nil || got.WorkStart == nil || got.WorkStart.Claim != architect.token {
		t.Fatalf("issue after design completion = %+v, want the architect's report", got)
	}
	check(false)
	approve("late-approval", spec, 2)
	check(false)
	approve("reapproved-spec", spec, 5)
	check(true)
}

func assertDesignCompletion(t *testing.T, needsApproval, approvedFirst, historical, backfilled bool) {
	t.Helper()
	const key, spec, verification = "LEGION-208", "04d1fab2-4602-47df-b107-e3d4589742c1", "1ce35d8d-65a8-4e09-b104-f8bdc7564d66"
	var steps []record.DesignStep
	if needsApproval {
		steps = []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}
	}
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: steps})
	seedIssueAt(t, h, key, phase.Admitted)
	architect := newLiveClaim(t, h, key, claim.RoleArchitect)
	view := dispatch.Issue{Key: key, Status: "in_progress", PrimaryArtifactID: spec, VerificationArtifactID: verification}
	h.handoffs.issues = map[string]dispatch.Issue{key: view}
	h.handoffs.documents = map[string]string{spec: key, verification: key}
	ctx := context.Background()
	apply := func(id string, f intake.DispatchArtifact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, h.store.Pool(), "test", id, f, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("%s: %v, refusal: %+v", id, err, result.Refusal)
		}
	}
	approve := func(id string, seq int64) {
		t.Helper()
		apply(id, intake.DispatchArtifact{Key: key, Issue: &view, ArtifactID: id,
			Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: seq},
			Actor: dispatch.Actor{Kind: "user", ID: "reviewer"}})
	}
	check := func(reason string, wantStart, wantOpen bool) {
		t.Helper()
		var started bool
		if err := h.store.Pool().QueryRow(ctx, `select work_start is not null from issues where key = $1`, key).Scan(&started); err != nil || started != wantStart {
			t.Errorf("%s: recorded start = %t (%v), want %t", reason, started, err, wantStart)
		}
		var open *bool
		if err := h.store.Pool().QueryRow(ctx, `select (payload->>'open')::boolean from outbox
			where issue = $1 and kind = 'design_gates_publish' order by id desc limit 1`, key).Scan(&open); err != nil {
			t.Fatalf("%s: read the queued design gate: %v", reason, err)
		}
		if open == nil || *open != wantOpen {
			t.Errorf("%s: queued design gate = %v, want %t", reason, open, wantOpen)
		}
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		return record.QueueGatePublication(ctx, records, tx, *issue, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	check("before either transition", false, false)
	if backfilled {
		if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().RecordWorkStart(ctx, tx, key, 1, record.WorkStart{At: time.Now().UTC(), Generation: 1})
		}); err != nil {
			t.Fatalf("seed the upgrade's receipt without an architect claim: %v", err)
		}
	}
	if historical {
		approval := dispatch.Review{State: "approved", Version: 1, Actor: dispatch.Actor{Kind: "user", ID: "reviewer"}}
		h.handoffs.designReviews = map[string][]dispatch.Review{spec: {approval}, verification: {approval}}
	} else if approvedFirst {
		approve(spec, 2)
		approve(verification, 3)
		check("approval without design completion", false, false)
	}
	complete := func(grant string) {
		t.Helper()
		response := h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
			"grantId": grant, "designComplete": true, "summary": "Design is complete", "report": `{"summary":"Use the issue plan."}`,
		}, nil)
		if response.Code != http.StatusOK {
			t.Errorf("complete design: %d: %s", response.Code, response.Body.String())
		}
	}
	complete(architect.grant(t))
	if got := readIssue(t, h, key); got == nil || got.WorkStart == nil || got.WorkStart.Claim != architect.token {
		t.Fatalf("issue after design completion = %+v, want the architect's report", got)
	}
	if needsApproval && !approvedFirst {
		check("design completion without approval", true, false)
		approve(spec, 2)
		check("requirements approval alone", true, false)
		approve(verification, 3)
	}
	check("after the last required fact", true, true)
	apply("draft", intake.DispatchArtifact{Key: key, Issue: &view, ArtifactID: spec,
		Kind: intake.DispatchArtifactVersion, Version: 2, Mark: record.EventMark{Seq: 4}})
	check("after a new draft", true, true)
	complete(architect.grant(t))
	check("after retrying design completion", true, true)
}
