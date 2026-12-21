package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestOnlyAnOwnersDesignCompletionStartsWork(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const document = "04d1fab2-4602-47df-b107-e3d4589742c1"
	for _, withPlan := range []bool{false, true} {
		name, wantTask := "project default", "default"
		if withPlan {
			name, wantTask = "owner plan", "specified"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()})
			seedIssueAt(t, h, key, phase.Admitted)
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			worker := newLiveClaim(t, h, key, claim.RoleImplementer)
			h.handoffs.issues = map[string]dispatch.Issue{key: {Key: key, Status: "in_progress"}}
			if withPlan {
				h.handoffs.documents = map[string]string{document: key}
				h.handoffs.approvals = map[string]dispatch.Approval{document: {State: "none", LatestVersion: 1}}
				h.handoffs.plans = map[string]dispatch.DocumentVersion{}
				h.handoffs.givePlan(document, 1, taskBlock(wantTask, "planner implementer reviewer"))
				answer := registerPlan(h, owner.grant(t), key, document, 1)
				if answer.Code != http.StatusOK {
					t.Fatalf("give plan: %d: %s", answer.Code, answer.Body.String())
				}
			}
			wantRuns := func(point string, want int) {
				t.Helper()
				var got int
				if err := h.store.Pool().QueryRow(ctx, `select count(*) from step_starts where issue = $1 and kind = 'step'`, key).Scan(&got); err != nil || got != want {
					t.Errorf("%s: step runs = %d (%v), want %d", point, got, err, want)
				}
			}
			complete := func(grant, report string, want int) {
				t.Helper()
				response := h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
					"grantId": grant, "designComplete": true, "summary": "Design is complete", "report": report,
				}, nil)
				if response.Code != want {
					t.Errorf("complete design: %d: %s, want %d", response.Code, response.Body.String(), want)
				}
			}
			const report = `{"summary":"Use the issue plan."}`
			wantRuns("only a plan", 0)
			complete(worker.grant(t), report, http.StatusForbidden)
			wantRuns("non-owner completion", 0)
			complete(owner.grant(t), report, http.StatusOK)
			var recorded *record.StoredPlan
			if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				records := record.NewStore()
				recorded, err = records.Plan(ctx, tx, key, 1)
				if err != nil || recorded == nil {
					return err
				}
				if err := intake.SerializeFacts(ctx, tx); err != nil {
					return err
				}
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				ctx = engine.OpenFact(ctx)
				if err := engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
					return err
				}
				return engine.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatal(err)
			}
			if recorded == nil || len(recorded.Tasks) != 1 || recorded.Tasks[0].Task != wantTask {
				t.Errorf("plan read at work start = %+v, want one task %q", recorded, wantTask)
			}
			wantRuns("first admitted step", 1)
			complete(owner.grant(t), report, http.StatusOK)
			complete(owner.grant(t), `{"summary":"A different report"}`, http.StatusConflict)
			wantRuns("retries", 1)
		})
	}
}

func TestAnOrdinaryHandoffRefusesFalseDesignCompletion(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const ordinary = `,"summary":"planned","report":"{\"note\":\"planned\"}"`
	for _, tc := range []struct {
		name, marker    string
		status, records int
	}{
		{name: "omitted", status: http.StatusOK, records: 1},
		{name: "null", marker: `,"designComplete":null`, status: http.StatusOK, records: 1},
		{name: "false", marker: `,"designComplete":false`, status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, key, phase.Planning)
			planner := newLiveClaim(t, h, key, claim.RolePlanner)

			// A Go request literal with false omits the marker when marshaled.
			response := h.completeRaw(planner.grant(t), ordinary+tc.marker)
			if response.Code != tc.status {
				t.Errorf("handoff = %d: %s; want %d", response.Code, response.Body, tc.status)
			}
			if got := recordedCompletions(t, h, claim.RolePlanner); got != tc.records {
				t.Errorf("recorded phase completions = %d, want %d", got, tc.records)
			}
			if got := len(h.handoffs.written); got != tc.records {
				t.Errorf("Dispatch handoff records = %d, want %d", got, tc.records)
			}
		})
	}
}

func TestAnEarlierArchitectRunCannotCompleteTheCurrentDesign(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories})
	seedIssueAt(t, h, key, phase.Admitted)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	if _, err := h.store.Pool().Exec(t.Context(), `update issues set generation = 2, tree_generation = 2 where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	response := h.complete(HandoffCompleteRequest{
		GrantID: owner.grant(t), DesignComplete: new(true), Summary: "Design complete.", Report: `{"summary":"Use the issue plan."}`,
	})
	refused(t, response, http.StatusConflict, "DESIGN_COMPLETION_STALE")
	if started := readIssue(t, h, key).WorkStart; started != nil {
		t.Fatalf("earlier architect recorded current work start: %+v", started)
	}
}

func TestADesignCompletionRetryKeepsItsKeyAcrossArchitectSessions(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const report = `{"summary":"Use the issue plan."}`
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories})
	seedIssueAt(t, h, key, phase.Admitted)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	complete := func(report string) *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
			"grantId": owner.grant(t), "designComplete": true, "summary": "Design is complete", "report": report,
		}, nil)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from processed_events
			where source = 'api' and event_id like 'legion-handoff-%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := complete(report); got.Code != http.StatusOK {
		t.Fatalf("first completion = HTTP %d %s, want HTTP 200", got.Code, got.Body)
	}
	if got := count(); got != 1 {
		t.Fatalf("receipt events after the first completion = %d, want one", got)
	}
	machine, _ := h.supervisor.Machine(owner.token)
	if err := machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: owner.token}); err != nil {
		t.Fatalf("end the first architect session's turn: %v", err)
	}
	boot := h.abandon(owner.token, owner.session)
	owner.session = "ses_replacement_architect"
	registration := h.registered(boot, owner.session)
	owner.secret = registration.Secret
	h.readyAt(owner.token, owner.session, registration)

	if got := complete(report); got.Code != http.StatusOK {
		t.Errorf("same report from a new session = HTTP %d %s, want an accepted retry", got.Code, got.Body)
	}
	refused(t, complete(`{"summary":"Changed."}`), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
	if got := count(); got != 1 {
		t.Fatalf("receipt events after the retries = %d, want the original event only", got)
	}
}

func TestAnArchitectCanReportDesignWhileItsApprovalAskIsOpen(t *testing.T) {
	t.Parallel()
	const key, document = "LEGION-401", "04d1fab2-4602-47df-b107-e3d4589742c1"
	const approvalAsk, question = "ask-design", "ask-question"
	const report = `{"summary":"Use the approved design."}`
	h, handlers, statuses := statusHarness(t)
	view := dispatch.Issue{Key: key, Status: "in_progress", PrimaryArtifactID: document}
	statuses.issues[key] = view
	statuses.documents = map[string]string{document: key}
	pool := h.store.Pool()
	ctx := t.Context()
	now := time.Now().UTC()
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, pool, "dispatch", id, fact, handlers...)
		if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("apply %s = %+v (%v), want it taken", id, result, err)
		}
		settleOwedPasses(t, pool, handlers...)
		testrank.Drain(t, pool, handlers...)
	}
	wantWorkerStarts := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `select count(*) from step_starts where issue = $1 and kind = 'step'`, key).Scan(&got); err != nil || got != want {
			t.Fatalf("worker starts for %s = %d (%v), want %d", key, got, err, want)
		}
	}

	h.recordIssue(record.Issue{Key: key, Tree: key, Project: testDispatchProject, Title: key, Rank: "C",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.AwaitingPerson,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1, HandedOver: true,
		Awaiting: &record.Awaiting{Ask: question, Since: record.EventMark{Seq: 3, At: now}}})
	h.openTree(t, testDispatchProject, key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: key, Index: 1, AdmittedAt: now})
	}); err != nil {
		t.Fatalf("seed the admitted root's slot: %v", err)
	}
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	apply("open-approval-ask", intake.DispatchAskOpened{Key: key, Ask: approvalAsk, Kind: record.AskApproval,
		Artifact: document, AuthorSession: owner.session, Mark: record.EventMark{Seq: 2, At: now}})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		ask, err := record.NewStore().RootAsk(ctx, tx, key, approvalAsk)
		if err != nil {
			return err
		}
		if ask == nil || !ask.WithHuman() || ask.Artifact != document {
			t.Errorf("approval ask = %+v, want an open request on %s", ask, document)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the mirrored approval ask: %v", err)
	}
	apply("open-question", intake.DispatchAskOpened{Key: key, Ask: question, Kind: record.AskQuestion,
		AuthorSession: owner.session, Mark: record.EventMark{Seq: 3, At: now}})
	if got := readIssue(t, h, key); got == nil || !got.AwaitingPerson() || got.Answered() ||
		got.Awaiting.Ask != question || got.WorkStart != nil {
		t.Fatalf("root before design completion = %+v, want it awaiting %s with no receipt", got, question)
	}

	response := h.complete(HandoffCompleteRequest{GrantID: owner.grant(t), DesignComplete: new(true), Summary: "Design complete.", Report: report})
	if response.Code != http.StatusOK {
		t.Fatalf("design completion with an open approval ask = HTTP %d %s, want HTTP 200", response.Code, response.Body)
	}
	if got := readIssue(t, h, key); got == nil || !got.AwaitingPerson() || got.Answered() ||
		got.Awaiting.Ask != question || got.WorkStart == nil || got.WorkStart.Claim != owner.token {
		t.Fatalf("root after design completion = %+v, want the architect's receipt and the same open wait", got)
	}
	wantWorkerStarts(0)

	reviewer := dispatch.Actor{Kind: "user", ID: "alice"}
	apply("approval-ask-answered", intake.DispatchAskClosed{Key: key, Ask: approvalAsk, Kind: record.AskApproval,
		Artifact: document, Actor: reviewer, State: "answered", Mark: record.EventMark{Seq: 4, At: now}})
	wantWorkerStarts(0)
	apply("design-approved", intake.DispatchArtifact{Key: key, Issue: &view, ArtifactID: document, Kind: intake.DispatchArtifactApproved,
		Version: 1, Actor: reviewer, Mark: record.EventMark{Seq: 5, At: now}})
	wantWorkerStarts(0)
	apply("question-answered", intake.DispatchAskClosed{Key: key, Ask: question, Kind: record.AskQuestion,
		Actor: reviewer, State: "answered", Mark: record.EventMark{Seq: 6, At: now}})
	if got := readIssue(t, h, key); got == nil || got.Phase != phase.Planning || got.Awaiting != nil || got.WorkStart == nil || got.WorkStart.Claim != owner.token {
		t.Fatalf("root after the person answers the question = %+v, want planning with the original receipt and no wait", got)
	}
	wantWorkerStarts(1)
}
