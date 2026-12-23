package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestEngineAnswerLossAbortsOnlyFirstNewCommitPerKind(t *testing.T) {
	t.Parallel()
	s := &server{deps: Deps{
		TestHooksEnabled: true,
		EngineAnswerLoss: NewEngineAnswerLoss([]string{"architect_authority", "session_fact", "architect_authority"}),
	}}
	const path = "/api/v2/engine-answer-test"
	handler := s.routeHandler(apiRoute{
		Version: apiV2,
		routeRow: routeRow{
			Method:  http.MethodPost,
			Pattern: path,
			Handler: func(w http.ResponseWriter, r *http.Request) {
				s.maybeLoseEngineAnswer(r, r.Header.Get("Request-Kind"), r.Header.Get("New-Commit") == "1")
				w.WriteHeader(http.StatusNoContent)
			},
		},
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second

	call := func(kind string, committedNow bool) bool {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, nil)
		if err != nil {
			t.Errorf("make the HTTP request: %v", err)
			return false
		}
		r.Header.Set("Request-Kind", kind)
		if committedNow {
			r.Header.Set("New-Commit", "1")
		}
		resp, err := client.Do(r)
		if errors.Is(err, io.EOF) && resp == nil {
			return true
		}
		if err != nil {
			t.Errorf("%s: got %v, want a response or EOF before headers", kind, err)
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("%s: got HTTP %d, want 204", kind, resp.StatusCode)
		}
		return false
	}

	if call("architect_authority", false) {
		t.Error("a stored answer consumed the armed loss")
	}
	if call("unlisted_kind", true) {
		t.Error("an unconfigured kind lost its answer")
	}
	const requests = 8
	start := make(chan struct{})
	outcomes := make(chan bool, requests)
	var senders sync.WaitGroup
	for range requests {
		senders.Go(func() {
			<-start
			outcomes <- call("architect_authority", true)
		})
	}
	close(start)
	senders.Wait()
	close(outcomes)
	lost := 0
	for aborted := range outcomes {
		if aborted {
			lost++
		}
	}
	if lost != 1 {
		t.Errorf("%d concurrent answers were lost, want exactly one", lost)
	}
	if call("architect_authority", false) {
		t.Error("retry did not receive the stored answer")
	}
	if !call("session_fact", true) || call("session_fact", true) {
		t.Error("the second configured kind did not lose exactly its first answer")
	}
}

func TestEngineAnswerLossKeepsTheKeyedReply(t *testing.T) {
	t.Parallel()
	_, db, _, s := newRegisteredTestServer(t, testServerOptions{})
	s.deps.TestHooksEnabled = true
	s.deps.EngineAnswerLoss = NewEngineAnswerLoss([]string{"architect_authority"})
	if _, err := db.Pool.Exec(t.Context(), `create table engine_answer_effects (id integer generated always as identity primary key)`); err != nil {
		t.Fatal(err)
	}

	const path = "/api/v2/engine-answer-test"
	handler := s.routeHandler(apiRoute{
		Version: apiV2,
		routeRow: routeRow{
			Method: http.MethodPost, Pattern: path,
			Handler: func(w http.ResponseWriter, r *http.Request) {
				var id int
				tx, err := s.begin(r.Context())
				if err == nil {
					defer tx.Rollback(r.Context())
					if err = tx.QueryRow(r.Context(), `insert into engine_answer_effects default values returning id`).Scan(&id); err == nil {
						err = tx.Commit(r.Context())
					}
				}
				if err != nil {
					t.Errorf("commit the request effect: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				s.maybeLoseEngineAnswer(r, "architect_authority", true)
				WriteJSON(w, http.StatusCreated, map[string]int{"id": id})
			},
		},
	})
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()
	client := httpServer.Client()
	client.Timeout = 10 * time.Second

	send := func() (*http.Response, error) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, httpServer.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set(contracts.IdempotencyKeyHeader, "one-engine-write")
		return client.Do(req)
	}
	first, err := send()
	if first != nil {
		first.Body.Close()
	}
	if first != nil || !errors.Is(err, io.EOF) {
		t.Fatalf("first request = %v, %v; want an aborted answer", first, err)
	}
	retry, err := send()
	if err != nil {
		t.Fatal(err)
	}
	defer retry.Body.Close()
	if retry.StatusCode != http.StatusCreated || retry.Header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
		body, _ := io.ReadAll(retry.Body)
		t.Fatalf("retry = %d %s; want the stored 201 answer with a replay marker", retry.StatusCode, body)
	}
	var answer struct {
		ID int `json:"id"`
	}
	if err := json.NewDecoder(retry.Body).Decode(&answer); err != nil || answer.ID != 1 {
		t.Fatalf("retry body = %+v, %v; want the first effect", answer, err)
	}
	var effects int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from engine_answer_effects`).Scan(&effects); err != nil || effects != 1 {
		t.Fatalf("effects = %d, %v; want one committed effect", effects, err)
	}
}
