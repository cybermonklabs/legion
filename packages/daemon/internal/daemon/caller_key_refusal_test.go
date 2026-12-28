package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/publishfixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const notifyFixtures = "../notify/testdata/publish"

func TestCallerKeyRefusalRetriesTheSameOutboxRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reserved := publishFixture(t, "403-reserved-key")
	if reserved.Status != http.StatusForbidden {
		t.Fatalf("UNKNOWN: the captured reserved-key answer has status %d, want the listener's 403", reserved.Status)
	}
	listener := publishfixture.NewReplay(reserved)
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

	keys := replayedPublishKeys(t, listener)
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

	listener.Answers(publishFixture(t, "200-holder"))
	clock.advance(state.nextAt.Sub(clock.Now()))
	second := claimedRow(t, runner, id)
	accepted := runner.execute(ctx, second)
	runner.settle(ctx, second, accepted)

	if accepted != nil {
		t.Fatalf("the retry once the listener accepts = %v, want it published", accepted)
	}
	if retried := replayedPublishKeys(t, listener); len(retried) != 2 || retried[1] != record.AfterRefusals(keys[0], 1) {
		t.Fatalf("the listener received publishes under keys %q, want the refused publish under %s and its retry under %s", retried, keys[0], record.AfterRefusals(keys[0], 1))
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

func replayedPublishKeys(t *testing.T, listener *publishfixture.Replay) []string {
	t.Helper()
	received := listener.Received()
	keys := make([]string, len(received))
	for i, body := range received {
		var request listenerwire.PublishRequest
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatalf("decode publish %d the listener received: %v", i+1, err)
		}
		keys[i] = request.DedupeKey
	}
	return keys
}
