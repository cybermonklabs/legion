package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The plan holder's architect uploads the source issue's plan document while another request
// holds the owner lock of the holder's own issue, as the daemon's launch confirmation of the
// holder's planner does. The upload waits for that lock up to planHolderIssueLockWait: a holder
// that lets go within the bound costs the upload nothing, and one that holds on past it gets the
// refusal that a retry answers, with nothing written.
func TestAPlanHoldersUploadWaitsBrieflyForTheHoldersIssue(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	const original = "The original plan paragraph."
	official := uploadIssueDocument(t, source.handler, source.issue.Key, "plan.md", original)
	selected := uploadIssueDocument(t, source.handler, source.issue.Key, "workflow.md", original+"\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
	wantStatus(t, "select the workflow document by version", source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{graphTask("work")}}), http.StatusOK)
	holder, team := activeTaskTeam(t, source.routeTour)
	workflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the source workflow",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil || workflow.PlanCustody.ReadinessRevision < 1 {
		t.Fatalf("no plan task in the source workflow: %+v", workflow)
	}
	wantStatus(t, "take the source plan", source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon,
		outsideTaskTakeBody(holder.issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)
	architect := holder.worker(t, "session-architect")

	upload := func(t *testing.T, text string) *http.Request {
		t.Helper()
		return source.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/issues/" + source.issue.Key + "/artifacts"}},
			tourRequest{As: architect, Body: map[string]any{
				"name": "plan.md", "content": original + "\n\n" + text + "\n", "precondition": uploadBase(t, source.handler, official.ID),
			}}, "")
	}
	holdTheHoldersIssue := func(t *testing.T) (pgx.Tx, int) {
		t.Helper()
		held, err := source.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the transaction that holds the holder's issue: %v", err)
		}
		t.Cleanup(func() { _ = held.Rollback(context.Background()) })
		if err := store.LockOwners(t.Context(), held, store.IssueOwner(holder.issue.Key)); err != nil {
			t.Fatalf("take the owner lock of the holder's issue %s: %v", holder.issue.Key, err)
		}
		var backend int
		if err := held.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatalf("read the backend that holds the holder's issue: %v", err)
		}
		return held, backend
	}
	send := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- source.serve(request) }()
		return answered
	}
	// waitedOrAnswered reads until the upload waits on the owner lock that backend holds, or
	// answers, and says whether it was seen waiting.
	waitedOrAnswered := func(t *testing.T, backend int, answered <-chan *httptest.ResponseRecorder) bool {
		t.Helper()
		return testwait.Until(t, "the holder's upload to wait on the owner lock of the holder's issue, or to answer", func() (bool, bool) {
			var waiting int
			if err := source.database.Pool.QueryRow(t.Context(), `
				select count(*) from pg_stat_activity
				where datname = current_database() and $1::int = any(pg_blocking_pids(pid)) and query = $2`,
				backend, storetest.OwnerLockStatement).Scan(&waiting); err != nil {
				t.Fatalf("read the requests that wait on the holder's issue: %v", err)
			}
			return waiting > 0, waiting > 0 || len(answered) > 0
		})
	}

	t.Run("a holder that lets go within the bound costs the upload nothing", func(t *testing.T) {
		const text = "The holder revises the plan while its own issue is busy."
		request := upload(t, text)
		held, backend := holdTheHoldersIssue(t)
		answered := send(request)
		waited := waitedOrAnswered(t, backend, answered)
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatalf("let go of the holder's issue: %v", err)
		}
		response := testwait.Receive(t, "the holder's upload to answer once the holder's issue is free", answered)
		if response.Code != http.StatusCreated {
			t.Fatalf("the holder's upload while another request held the holder's issue for less than %s got %d, want 201 (seen waiting on the lock: %t): %s",
				planHolderIssueLockWait, response.Code, waited, response.Body.String())
		}
		if stored := storedDocumentText(t, source.database, official.ID); !strings.Contains(stored, text) {
			t.Fatalf("the stored plan after the holder's upload = %q, want it to hold %q", stored, text)
		}
	})

	t.Run("a holder past the bound gets the refusal and nothing is written", func(t *testing.T) {
		const text = "The holder revises the plan while its own issue stays busy."
		before := uploadedVersionCount(t, source.database, official.ID)
		request := upload(t, text)
		held, backend := holdTheHoldersIssue(t)
		answered := send(request)
		waited := waitedOrAnswered(t, backend, answered)
		response := testwait.Receive(t, "the holder's upload to give up at its bound while the holder's issue stays held", answered)
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatalf("let go of the holder's issue: %v", err)
		}
		if !waited {
			t.Errorf("the holder's upload answered %d before it was seen waiting on the owner lock of the holder's issue: %s", response.Code, response.Body.String())
		}
		refusal := decodeBody[apiErrorBody](t, response)
		if response.Code != http.StatusConflict || refusal.Code != "STATE_STALE" || refusal.Error != "the plan holder's issue is changing" {
			t.Fatalf("the holder's upload while the holder's issue stayed held past %s got %d %+v, want 409 STATE_STALE %q",
				planHolderIssueLockWait, response.Code, refusal, "the plan holder's issue is changing")
		}
		if after := uploadedVersionCount(t, source.database, official.ID); after != before {
			t.Fatalf("the refused upload left %d versions of the plan, want the %d before it", after, before)
		}
		if stored := storedDocumentText(t, source.database, official.ID); strings.Contains(stored, text) {
			t.Fatalf("the stored plan after the refused upload = %q, want it without %q", stored, text)
		}
	})
}
