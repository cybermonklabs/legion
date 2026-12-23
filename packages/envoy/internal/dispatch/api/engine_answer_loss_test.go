package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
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
				s.maybeLoseEngineAnswer(r.Header.Get("Request-Kind"), r.Header.Get("New-Commit") == "1")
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
