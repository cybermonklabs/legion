//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testenvoy"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const foldExpiryHorizon = 8 * time.Second

//nolint:paralleltest // The proof owns the daemon log, listener, and NATS stream.
func TestCommittedFoldRecoversAfterParentClaimExpiresLive(t *testing.T) {
	proveCommittedFoldAfterParentExpiry(t, claim.RoleImplementer)
}

//nolint:paralleltest // The proof owns the daemon log, listener, and NATS stream.
func TestCommittedFoldRecoversHeldRetroAfterParentClaimExpiresLive(t *testing.T) {
	proveCommittedFoldAfterParentExpiry(t, claim.RoleRetro)
}

func proveCommittedFoldAfterParentExpiry(t *testing.T, role claim.Role) {
	t.Helper()
	listenerBinary := os.Getenv("LEGION_E2E_FOLD_LISTENER")
	buckets := os.Getenv("LEGION_E2E_FOLD_FIXTURE_BUCKETS")
	if listenerBinary == "" || buckets == "" {
		t.Skip("the fold expiry proof needs the isolated Envoy listener and fixturebuckets binaries")
	}
	r := prepareHeldMergeCloseLive(t, true)
	r.missedFold.fold.slot.Role = string(role)
	workers := r.newFoldProcessRuntime()
	if log, err := exec.CommandContext(t.Context(), buckets, "-url", r.cfg.NatsURLs[0]).CombinedOutput(); err != nil {
		t.Fatalf("provision the listener's fixture buckets: %v\n%s", err, log)
	}
	listener := testenvoy.Start(t, listenerBinary, r.cfg.NatsURLs[0], testenvoy.Options{
		Env: []string{
			"ENVOY_SESSION_LIVE_WINDOW=3s",
			"ENVOY_SESSION_GONE_HORIZON=" + foldExpiryHorizon.String(),
			"ENVOY_ROLE_CLAIM_REAP_INTERVAL=1s",
		},
	})
	r.cfg.EnvoyURL = listener.BaseURL()
	r.cfg.EnvoyTokenFile = listener.TokenFile(t)
	r.bootWithArchitect(workers.tune)
	r.run("the-committed-fold-recovers-after-the-parent-claim-expires", func() {
		t := r.t
		expiring := foldExpiryRole{t: t, listener: listener, session: r.architect.session, role: string(r.architect.token)}
		architect := &liveClaimant{liveSession: r.architect}
		architect.startTurn("")
		architect.grant()
		child := r.missedFold
		r.requireOpenFoldGrant(child)
		r.requireFoldState(child, child.seq, false)
		original := r.bindFoldWorker(workers, child, 1)
		sibling := r.bindFoldWorker(workers, r.folded, 2)
		r.requireFoldWorkerLive(original)
		r.requireFoldSiblingLive(original, sibling)

		lastSeen := expiring.claim()
		before := child.seq
		raw, id := r.commitFold(child)
		r.d.stop()
		r.requireFoldState(child, before, false)
		r.requireOpenFoldGrant(child)
		expiredAfter := expiring.waitForExpiry(lastSeen)
		r.note("the role of %s became unclaimed after %s without a new registration", expiring.session, expiredAfter)
		r.requireOpenFoldGrant(child)
		r.requireFoldWorkerLive(original)
		r.requireFoldSiblingLive(original, sibling)
		r.note("before restart, the original grant is still open and both recorded worker processes are still alive")
		r.board.listing()

		allowClose := make(chan struct{})
		unholdClose := sync.OnceFunc(func() { close(allowClose) })
		defer unholdClose()
		r.board.mu.Lock()
		child.fold.allowClose = allowClose
		r.board.mu.Unlock()
		rebindHeldPorts(t, &r.cfg)
		r.boot(workers.tune)
		r.requireFoldCleanupWait(original)
		r.requireOpenFoldGrant(child)
		r.requireFoldWorkerLive(original)
		r.note("with the grant close held, the queued issue stop waited and the original worker stayed alive")
		unholdClose()
		r.processed("dispatch", fmt.Sprintf("fold-close:%s:%d", child.key, child.seq), "the fold recovered after the parent's claim expired")
		r.requireNoFoldDelivery(child)
		closedAt := r.requireFoldState(child, child.seq, true)
		r.requireClosedFoldGrant(child)
		r.requireFoldWorkerReleased(original)
		r.requireFoldExecutionWrite(child)
		r.requireFoldSiblingLive(original, sibling)
		r.deliverFold(child, raw, id)
		if replayed := r.requireFoldState(child, child.seq, true); !replayed.Equal(closedAt) {
			t.Fatalf("the fold replay changed the close time from %s to %s", closedAt, replayed)
		}
		r.requireClosedFoldGrant(child)
		r.requireFoldWorkerReleased(original)
		r.requireFoldExecutionWrite(child)
		r.requireFoldSiblingLive(original, sibling)
	})
}

func (r *heldMergeCloseLive) requireFoldCleanupWait(worker *heldMergeFoldWorker) {
	r.t.Helper()
	ctx := r.t.Context()
	issue := worker.launch.Issue
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		var waiting bool
		if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'issue_close'
			  and payload->>'claim' = $2 and last_error like '%waits for its task release%')`,
			issue, worker.launch.Claim).Scan(&waiting); err != nil {
			r.t.Fatalf("read the queued stop for %s: %v", worker.launch.Claim, err)
		}
		return waiting
	}) {
		r.t.Fatalf("the issue stop of %s did not wait for task custody to close", worker.launch.Claim)
	}
}

type foldExpiryRole struct {
	t        *testing.T
	listener *testenvoy.Listener
	session  string
	role     string
}

func (r foldExpiryRole) claim() time.Time {
	r.t.Helper()
	r.requirePost("/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: r.session, Topics: []string{}, Capabilities: []string{}, Title: "Fold expiry proof",
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true},
	})
	r.requirePost("/v1/roles/set", listenerwire.RoleSetRequest{SessionID: r.session, Role: r.role})
	var held listenerwire.RoleHolder
	status := r.call(http.MethodGet, "/v1/roles/"+url.PathEscape(r.role), nil, &held)
	if status != http.StatusOK || held.Holder != r.session || held.HolderState != "live" || held.LastSeen == nil {
		r.t.Fatalf("original parent claim lookup = %d %+v, want live role held by %s", status, held, r.session)
	}
	return time.UnixMilli(*held.LastSeen)
}

func (r foldExpiryRole) waitForExpiry(lastSeen time.Time) time.Duration {
	r.t.Helper()
	var state listenerwire.RoleRefusal
	var status int
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		state = listenerwire.RoleRefusal{}
		status = r.call(http.MethodGet, "/v1/roles/"+url.PathEscape(r.role), nil, &state)
		return status == http.StatusNotFound && state.Reason == "unclaimed"
	}) {
		r.t.Fatalf("parent role after its expiry window = %d %+v, want unclaimed", status, state)
	}
	age := time.Since(lastSeen)
	if age < foldExpiryHorizon {
		r.t.Fatalf("role was released at registration age %s, before its %s expiry", age, foldExpiryHorizon)
	}
	var registration listenerwire.SessionRegistration
	status = r.call(http.MethodGet, "/v1/registry/"+url.PathEscape(r.session)+"?view=registration", nil, &registration)
	if status != http.StatusOK || registration.State != "gone" || registration.LastSeen != lastSeen.UnixMilli() {
		r.t.Fatalf("parent registration = %d %+v, want gone at the original last-seen time", status, registration)
	}
	return age
}

func (r foldExpiryRole) requirePost(route string, payload any) {
	r.t.Helper()
	var answer json.RawMessage
	if status := r.call(http.MethodPost, route, payload, &answer); status != http.StatusOK {
		r.t.Fatalf("listener %s answered %d, want 200: %s\n%s", route, status, answer, r.listener.Output())
	}
}

func (r foldExpiryRole) call(method, route string, payload, result any) int {
	r.t.Helper()
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			r.t.Fatal(err)
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(r.t.Context(), method, r.listener.BaseURL()+route, body)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+r.listener.Token())
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := rigListenerClient.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	if result != nil {
		if err := json.NewDecoder(response.Body).Decode(result); err != nil {
			r.t.Fatalf("read listener %s: %v", route, err)
		}
	}
	return response.StatusCode
}
