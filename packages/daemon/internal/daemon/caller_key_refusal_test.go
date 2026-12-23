package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const notifyFixtures = "../notify/testdata/publish"

func TestCallerKeyRefusalRetriesTheSameOutboxRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reserved := publishFixture(t, "403-reserved-key")
	if reserved.Status != http.StatusForbidden {
		t.Fatalf("UNKNOWN: the captured reserved-key answer has status %d, want the listener's 403", reserved.Status)
	}
	listener := &replayListener{answer: reserved}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)

	runner, sup, pool := hookRunner(t, notify.New(server.URL, "shared-bearer"))
	clock := microClock()
	runner.now = clock.Now
	startedClaim(t, sup, claim.RoleImplementer)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(token), Body: "CI settled at head"}, clock.Now()))
	id := noticeRowID(t, pool)

	first := claimedRow(t, runner, id)
	refused := runner.execute(ctx, first)
	runner.settle(ctx, first, refused)

	keys := listener.keys(t)
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "legion-") {
		t.Fatalf("UNKNOWN: the listener received publishes under keys %q, want the row's one publish under a legion- key, which the listener reserves to the daemon's broker token", keys)
	}
	if _, kept := outboxRowOf(t, pool, id); !kept {
		t.Fatalf("the role message's row is finished after the listener refused its key to the caller's credential (%v); want it kept for its retry: the refusal is of the credential, not of the message", refused)
	}
	state := rowStateOf(t, pool, id)
	if state.attempts != 1 || state.leaseToken != "" || state.leaseUntil != nil || !state.nextAt.After(clock.Now()) {
		t.Fatalf("the refused row holds %d attempts and lease %q until %v, next attempt at %s; want one attempt, no lease, and its next attempt after now (%s)",
			state.attempts, state.leaseToken, state.leaseUntil, state.nextAt, clock.Now())
	}

	listener.answers(publishFixture(t, "200-holder"))
	// The runner's own claim leases only a due row, so the retry is the one its settle scheduled.
	clock.advance(state.nextAt.Sub(clock.Now()))
	second := claimedRow(t, runner, id)
	accepted := runner.execute(ctx, second)
	runner.settle(ctx, second, accepted)

	if accepted != nil {
		t.Fatalf("the retry once the listener accepts = %v, want it published", accepted)
	}
	if retried := listener.keys(t); len(retried) != 2 || retried[1] != retried[0] {
		t.Fatalf("the listener received publishes under keys %q, want the refused publish and its retry under the one key %s", retried, keys[0])
	}
	if _, kept := outboxRowOf(t, pool, id); kept {
		t.Fatal("the role message's row is still queued after the listener accepted its retry, want it finished")
	}
}

func publishFixture(t *testing.T, id string) publishfixture.Response {
	t.Helper()
	fixture, _, err := publishfixture.Read(notifyFixtures, id)
	if err != nil {
		t.Fatalf("read the captured answer %s: %v", id, err)
	}
	return fixture.Response
}

type replayListener struct {
	mu       sync.Mutex
	answer   publishfixture.Response
	received [][]byte
}

func (l *replayListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		http.Error(w, "the stand-in takes a publish alone", http.StatusTeapot)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.received = append(l.received, body)
	for name, value := range l.answer.Headers {
		if name != "Content-Length" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(l.answer.Status)
	_, _ = io.WriteString(w, l.answer.Body)
}

func (l *replayListener) answers(answer publishfixture.Response) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answer = answer
}

func (l *replayListener) keys(t *testing.T) []string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	keys := make([]string, len(l.received))
	for i, body := range l.received {
		var request listenerwire.PublishRequest
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatalf("decode publish %d the listener received: %v", i+1, err)
		}
		keys[i] = request.DedupeKey
	}
	return keys
}
