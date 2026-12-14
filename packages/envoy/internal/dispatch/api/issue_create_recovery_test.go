package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestIssueCreateRecoversItsCommittedAnswer(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			createAssigneeProject(t, handler)
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `create function lose_issue_answer() returns trigger language plpgsql as $$
				begin raise exception 'the test loses the answer'; end $$;
				create trigger lose_issue_answer before update on request_keys
				for each row when (new.idempotency_key = 'lost-issue' and new.status is not null)
				execute function lose_issue_answer()`); err != nil {
				t.Fatal(err)
			}
			body := map[string]any{"project": "CORE", "title": "Recovery issue", "force": true}
			send := func(key string, value any) *httptest.ResponseRecorder {
				return keyedRequest(t, handler, http.MethodPost, path, value, "alice", key)
			}
			first := send("lost-issue", body)
			if first.Code != http.StatusCreated {
				t.Fatalf("first create: %d %s", first.Code, first.Body.String())
			}
			created := decodeBody[model.Issue](t, first)
			if created.Key == "" {
				t.Fatal("the first create answered no issue key")
			}
			if _, err := database.Pool.Exec(ctx, `drop trigger lose_issue_answer on request_keys;
				update request_keys set leased_at = now() - interval '1 hour' where login = 'alice' and idempotency_key = 'lost-issue'`); err != nil {
				t.Fatal(err)
			}
			repeat := send("lost-issue", body)
			if repeat.Code != http.StatusCreated || !replayed(repeat) {
				t.Fatalf("lost-answer retry: %d %s replayed=%v", repeat.Code, repeat.Body.String(), replayed(repeat))
			}
			if got := decodeBody[model.Issue](t, repeat); got.Key != created.Key || got.Title != created.Title {
				t.Fatalf("recovered issue = %+v, want key %s and title %q", got, created.Key, created.Title)
			}
			changed := send("lost-issue", map[string]any{"project": "CORE", "title": "Different issue", "force": true})
			if changed.Code != http.StatusUnprocessableEntity {
				t.Fatalf("changed retry: %d %s, want 422", changed.Code, changed.Body.String())
			}
			if code, _ := refusalOf(t, changed); code != contracts.IdempotencyKeyReused {
				t.Fatalf("changed retry code = %s", code)
			}
			var count int
			if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = 'CORE'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("created issue count = %d, %v, want 1", count, err)
			}
		})
	}
}

func TestConcurrentKeyedIssueCreatesMakeOneIssue(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createAssigneeProject(t, handler)
	body := map[string]any{"project": "CORE", "title": "Concurrent create", "force": true}
	responses := make([]*httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	var group sync.WaitGroup
	for i := range responses {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			responses[i] = keyedRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice", "concurrent-issue")
		}()
	}
	close(start)
	group.Wait()
	var firstKey string
	for _, answer := range responses {
		switch answer.Code {
		case http.StatusCreated:
			key := decodeBody[model.Issue](t, answer).Key
			if key == "" || firstKey != "" && key != firstKey {
				t.Fatalf("concurrent creates answered inconsistent keys %q and %q", firstKey, key)
			}
			firstKey = key
		case http.StatusConflict:
			if code, _ := refusalOf(t, answer); code != contracts.IdempotencyKeyInFlight {
				t.Fatalf("concurrent refusal = %s: %s", code, answer.Body.String())
			}
		default:
			t.Fatalf("concurrent create: %d %s", answer.Code, answer.Body.String())
		}
	}
	if firstKey == "" {
		t.Fatal("neither concurrent create returned its issue")
	}
	retry := keyedRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice", "concurrent-issue")
	if retry.Code != http.StatusCreated || !replayed(retry) || decodeBody[model.Issue](t, retry).Key != firstKey {
		t.Fatalf("retry = %d %s replayed=%t, want %s", retry.Code, retry.Body.String(), replayed(retry), firstKey)
	}
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issues where project_key = 'CORE'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("concurrent creates stored %d issues, %v, want one", count, err)
	}
}
