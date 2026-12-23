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
	registerEngineContractCase("wait-person-answer", func(t *testing.T) { testEnginePersonAnswerWait(t, false) })
	registerEngineContractCase("wait-person-answer-test-first", func(t *testing.T) { testEnginePersonAnswerWait(t, true) })
}

func testEnginePersonAnswerWait(t *testing.T, testFirst bool) {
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
	code, body := dispatchAnswerWith(t, d.base, http.MethodPost, "/api/v2/issues/"+key+"/asks", map[string]any{
		"question": "Continue this work?", "options": []any{map[string]any{"label": "Yes"}},
		"actor": map[string]string{"kind": "session", "id": session},
	}, architect)
	var ask struct{ ID string }
	if code != http.StatusCreated || json.Unmarshal(body, &ask) != nil || ask.ID == "" {
		t.Fatalf("open a Dispatch ask: %d %s", code, body)
	}

	pool := isolatedOutboxPool(t)
	at := time.Now().UTC()
	attempt := record.SessionAttempt{ID: uuid.NewString(), Issue: key, Role: "architect", Claim: "fixture-architect",
		RunEpoch: 1, ModeEpoch: 1, IntentAt: at}
	wait := record.EngineWait{ID: "person-answer", Issue: key, SessionID: session, WaitingOn: "the person's answer",
		Deadline: at.Add(time.Hour), DeclaredAt: at, EndsOn: []record.WaitPredicate{{Type: "ask.answered", ID: ask.ID}}}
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
	var ready []record.EngineWaitKey
	check := func() {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			ready, err = record.ReadyEngineWaits(ctx, tx, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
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
	if testFirst {
		check()
	} else {
		declare()
	}
	code, body = dispatchAnswerWith(t, d.base, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
		map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, person)
	if code != http.StatusOK {
		t.Fatalf("answer the ask: %d %s", code, body)
	}
	subject := "notifications.dispatch.engine." + project + "." + key + ".ask.answered"
	tap.await(subject, "")
	stream, err := r.nats.js.Stream(ctx, engineFeedStream)
	if err != nil {
		t.Fatal(err)
	}
	delivered, err := stream.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyEngineFeedEvent(ctx, pool, project, delivered.Data); err != nil {
		t.Fatal(err)
	}
	if testFirst {
		declare()
	} else {
		check()
	}
	if want := (record.EngineWaitKey{AttemptID: attempt.ID, WaitID: wait.ID}); len(ready) != 1 || ready[0] != want {
		t.Fatalf("a person's answer did not wake the architect: got %v, want %v", ready, want)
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
