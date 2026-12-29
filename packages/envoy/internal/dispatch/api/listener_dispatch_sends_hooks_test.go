//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/testcheckout"
)

const stalledReadAnswer = "packages/envoy/cmd/listener/testdata/stalled-session-read-answer.json"

func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	var answer struct {
		Status        int             `json:"status"`
		RetryAfter    string          `json:"retry_after"`
		Body          json.RawMessage `json:"body"`
		AnsweredAfter string          `json:"answered_after"`
	}
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), stalledReadAnswer))
	if err == nil {
		err = json.Unmarshal(data, &answer)
	}
	if err != nil {
		t.Fatalf("read the listener's answer %s: %v", stalledReadAnswer, err)
	}
	if after, err := time.ParseDuration(answer.AnsweredAfter); err != nil || after <= 0 || after >= min(dispatchenvoy.CallWindow, broadcastResolveTimeout) {
		t.Fatalf("the listener answers a stalled read after %q (%v), want sooner than Dispatch's window of a call, %s, and of a broadcast's reads, %s",
			answer.AnsweredAfter, err, dispatchenvoy.CallWindow, broadcastResolveTimeout)
	}
	var beside struct {
		sync.Mutex
		requests []string
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			beside.Lock()
			beside.requests = append(beside.requests, r.Method+" "+r.URL.RequestURI())
			beside.Unlock()
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if answer.RetryAfter != "" {
			w.Header().Set("Retry-After", answer.RetryAfter)
		}
		w.WriteHeader(answer.Status)
		_, _ = w.Write(answer.Body)
	}))
	testcleanup.Add(t, listener.Close)
	fake := clocktest.New(time.Now())
	rig := &dispatchSendRig{url: listener.URL, database: migratedDispatchDatabase(t)}
	tokenFile := filepath.Join(t.TempDir(), "dispatch-account-token")
	if err := os.WriteFile(tokenFile, []byte("dispatch-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's account token: %v", err)
	}
	published := NewAgentPublishRecorder()
	rig.dispatch = rig.dispatchMux(t, fake, func(input *DepsInput) {
		input.EnvoyAccountTokenFile, input.AgentPublisher = tokenFile, published
	})
	key := rig.issueKey(t, "A mention while the bucket cannot be read")

	response := rig.asHuman(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "Stand down and report status.", "delivery": rigDeliveryMode, "session_ids": []string{"ses_planner", "ses_tester"},
	})
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("broadcast while the session bucket cannot be read: status=%d body=%s, want 503", response.Code, response.Body.String())
	}
	if failure := decodeRigBody[rigFailure](t, response); failure.Code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("the refusal = %#v, want ENVOY_UNAVAILABLE", failure)
	}
	var rows int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from broadcasts`).Scan(&rows); err != nil {
		t.Fatalf("count the broadcasts: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d broadcasts were written, want none: a send whose reads did not answer commits nothing", rows)
	}
	beside.Lock()
	requests := append([]string(nil), beside.requests...)
	beside.Unlock()
	if queued := published.Published(); len(requests) != 0 || len(queued) != 0 {
		t.Fatalf("beside its session reads, the refused broadcast made the requests %q of the listener and published %+v, want neither: no session may receive it", requests, queued)
	}

	try := rig.mention(t, key, "ses_planner", "Please take this one.", tried)
	if try.attempt.State != "pending" || try.attempt.Error != nil || try.tries < 1 || try.lastError == nil {
		t.Fatalf("the mention's first try: %s; want its attempt pending, no error on it, and the try backed off with a recorded cause", try)
	}
	if strings.HasPrefix(*try.lastError, contracts.NoLiveSession+" ") {
		t.Fatalf("the mention's try recorded %q, which Dispatch and the dashboard read as a session that has ended", *try.lastError)
	}
}
