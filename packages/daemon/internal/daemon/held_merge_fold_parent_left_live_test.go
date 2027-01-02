//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The proof owns the daemon log, listener, and NATS stream.
func TestCommittedFoldRecoversAfterParentLeavesLive(t *testing.T) {
	proveCommittedFoldAfterParentLeft(t, claim.RoleImplementer)
}

//nolint:paralleltest // The proof owns the daemon log, listener, and NATS stream.
func TestCommittedFoldRecoversHeldRetroAfterParentLeavesLive(t *testing.T) {
	proveCommittedFoldAfterParentLeft(t, claim.RoleRetro)
}

func proveCommittedFoldAfterParentLeft(t *testing.T, role claim.Role) {
	t.Helper()
	r := prepareHeldMergeCloseLive(t, true)
	r.missedFold.fold.slot.Role = string(role)
	workers := r.newFoldProcessRuntime()
	natsURL := testnats.StartEndingServiceLogins(t)
	r.cfg.NatsURLs, r.js = []string{natsURL}, workflowJetStream(t, natsURL)
	testnats.CreateStream(t, r.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	listener := startIdleRigListener(t, natsURL, "fold-parent-left")
	r.cfg.EnvoyURL = listener.url
	r.bootWithArchitect(workers.tune)
	r.run("the-committed-fold-recovers-after-the-parent-left", func() {
		t := r.t
		parent := foldParent{t: t, listener: listener.url, role: string(r.architect.token),
			session: newRigSession(testnats.Connect(t, natsURL), r.architect.session, nil)}
		t.Cleanup(func() { _ = parent.session.end() })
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

		parent.claim()
		before := child.seq
		raw, id := r.commitFold(child)
		r.d.stop()
		r.requireFoldState(child, before, false)
		r.requireOpenFoldGrant(child)
		parent.leave()
		r.note("%s left, and its role %s is unclaimed", r.architect.session, r.architect.token)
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
		r.processed("dispatch", fmt.Sprintf("fold-close:%s:%d", child.key, child.seq), "the fold recovered after the parent left")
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

type foldParent struct {
	t        *testing.T
	listener string
	role     string
	session  *rigSession
}

func (p foldParent) claim() {
	p.t.Helper()
	for _, step := range []func() error{
		func() error { return p.session.open(false) },
		p.session.beat,
		func() error { return p.session.claim(p.role) },
	} {
		if err := step(); err != nil {
			p.t.Fatal(err)
		}
	}
	var held listenerwire.RoleHolder
	if status := p.lookup(&held); status != http.StatusOK || held.Holder != p.session.id || held.HolderState != "live" {
		p.t.Fatalf("the lookup of %s = %d %+v, want it held by the live session %s", p.role, status, held, p.session.id)
	}
}

func (p foldParent) leave() {
	p.t.Helper()
	if err := p.session.leave(); err != nil {
		p.t.Fatal(err)
	}
	var left listenerwire.RoleRefusal
	if status := p.lookup(&left); status != http.StatusNotFound || left.Reason != "unclaimed" {
		p.t.Fatalf("the lookup of %s after its holder left = %d %+v, want 404 unclaimed", p.role, status, left)
	}
}

func (p foldParent) lookup(result any) int {
	p.t.Helper()
	response, err := rigListenerClient.Get(p.listener + "/v1/roles/" + url.PathEscape(p.role))
	if err != nil {
		p.t.Fatal(err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(result); err != nil {
		p.t.Fatalf("read the lookup of %s: %v", p.role, err)
	}
	return response.StatusCode
}
