//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func init() {
	registerEngineContractCase("wait-person-answer", func(t *testing.T) { testEngineWaitOrder(t, false) })
	registerEngineContractCase("wait-child-status-test-first", func(t *testing.T) { testEngineWaitOrder(t, true) })
}

func testEngineWaitOrder(t *testing.T, testFirst bool) {
	r := startEngineContract(t)
	d := r.startDispatch()
	tap := r.startTap(true)
	const project = "LEGION"
	key := createScratchDispatchIssue(t, d.base, "legion")
	architect, person := r.token("architect", project), r.token("person", project)
	session := r.caller(architect).Session
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	dispatchDB, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer dispatchDB.Close(ctx)
	if _, err := dispatchDB.Exec(ctx, `update issues set mode = 'a2', status = 'in_progress' where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	predicate := record.WaitPredicate{Type: "ask.answered"}
	eventIssue := key
	var publish func() (int, []byte)
	if testFirst {
		code, body := dispatchAnswerAs(t, d.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Child whose status changes first", "labels": []string{"legion"}}, asPerson)
		var child struct{ Key string }
		if code != http.StatusCreated || json.Unmarshal(body, &child) != nil || child.Key == "" {
			t.Fatalf("create Dispatch child: %d %s", code, body)
		}
		if _, err := dispatchDB.Exec(ctx, `update issues set parent_key = $1, mode = 'a2', status = 'todo' where key = $2`, key, child.Key); err != nil {
			t.Fatal(err)
		}
		eventIssue = child.Key
		predicate = record.WaitPredicate{Type: "issue.status_changed", ID: child.Key}
		publish = func() (int, []byte) {
			return dispatchAnswerAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+child.Key,
				map[string]string{"status": "in_progress"}, asPerson)
		}
	} else {
		code, body := dispatchAnswerWith(t, d.base, http.MethodPost, "/api/v2/issues/"+key+"/asks", map[string]any{
			"question": "Continue this work?", "options": []any{map[string]any{"label": "Yes"}},
			"actor": map[string]string{"kind": "session", "id": session},
		}, architect)
		var ask struct{ ID string }
		if code != http.StatusCreated || json.Unmarshal(body, &ask) != nil || ask.ID == "" {
			t.Fatalf("open a Dispatch ask: %d %s", code, body)
		}
		predicate.ID = ask.ID
		publish = func() (int, []byte) {
			return dispatchAnswerWith(t, d.base, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
				map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, person)
		}
	}

	pool := isolatedOutboxPool(t)
	at := time.Now().UTC()
	attempt := record.SessionAttempt{ID: uuid.NewString(), Issue: key, Role: "architect", Claim: "fixture-architect",
		RunEpoch: 1, ModeEpoch: 1, IntentAt: at}
	wait := record.EngineWait{ID: "architect-wait", Issue: key, SessionID: session, WaitingOn: predicate.Type,
		Deadline: at.Add(time.Hour), DeclaredAt: at, EndsOn: []record.WaitPredicate{predicate}}
	err = store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: key, Project: project,
			Status: "in_progress", Mode: "a2", RunEpoch: 1, ModeEpoch: 1}); err != nil {
			return err
		}
		if _, _, err := record.WantSessionAttempt(ctx, tx, attempt); err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, attempt.ID, 1, session); err != nil {
			return err
		}
		_, _, err := record.RunSessionAttempt(ctx, tx, attempt.ID, 1, session, at)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	declare := func() {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, accepted, err := record.DeclareEngineWait(ctx, tx, attempt.Claim, wait); err != nil || !accepted {
				t.Fatalf("declare the architect's wait: accepted %t, error %v", accepted, err)
			}
			return record.MarkEngineWaitFact(ctx, tx, record.EngineWaitKey{AttemptID: attempt.ID, WaitID: wait.ID}, at)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !testFirst {
		declare()
	}
	code, body := publish()
	if code != http.StatusOK {
		t.Fatalf("commit %s: %d %s", predicate.Type, code, body)
	}
	subject := "notifications.dispatch.engine." + project + "." + eventIssue + "." + predicate.Type
	tap.await(subject, "")
	stream, err := r.nats.js.Stream(ctx, engineFeedStream)
	if err != nil {
		t.Fatal(err)
	}
	delivered, err := stream.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		t.Fatal(err)
	}
	event, err := applyEngineFeedEvent(ctx, pool, project, delivered.Data)
	if err != nil || event.Type != predicate.Type || event.IssueKey != eventIssue {
		t.Fatalf("apply Dispatch's %s for %s: got %s for %s, error %v", predicate.Type, eventIssue, event.Type, event.IssueKey, err)
	}
	if testFirst {
		var order int64
		if err := pool.QueryRow(ctx, `select applied_order from engine_wait_signals where project = $1 and issue_key = $2 and event_type = $3 and event_seq = $4`,
			project, eventIssue, predicate.Type, event.EventSeq).Scan(&order); err != nil {
			t.Fatalf("the child's status did not reach the daemon's store: %v", err)
		}
		declare()
		t.Logf("applied the child's status at order %d before the architect declared the wait", order)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		ready, err := record.ReadyEngineWaits(ctx, tx, at)
		if err != nil {
			return err
		}
		if want := (record.EngineWaitKey{AttemptID: attempt.ID, WaitID: wait.ID}); len(ready) != 1 || ready[0] != want {
			t.Fatalf("Dispatch %s did not wake the registered architect: got %v, want %v", predicate.Type, ready, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if woken, err := record.ResolveEngineWait(ctx, tx, attempt.ID, wait.ID, at); err != nil || !woken {
			t.Fatalf("resolve answered wait: woken %t, error %v", woken, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
