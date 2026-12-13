package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// wireListener is the listener's publish route as the daemon's own publisher reaches it over HTTP
// (notify.HTTPPublisher). It keeps each envelope it is sent by the fields the listener names a
// daemon's stored message by: the topic, and the dedupe key with a digest of the payload_summary
// and the payload (packages/envoy/internal/bus, MsgIDKey). It answers its first maybeStored
// publishes 503 maybe_stored, the route's answer to a forward whose acknowledgement it did not
// read, and every later one 200.
type wireListener struct {
	mu          sync.Mutex
	maybeStored int
	sent        []wireEnvelope
}

// wireEnvelope is one publish as the listener read it off the wire.
type wireEnvelope struct {
	topic, message, payload, key string
}

func (l *wireListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var request listenerwire.PublishRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := wireEnvelope{topic: request.Topic, message: request.Message, key: request.DedupeKey}
	if request.Payload != nil {
		sent.payload = *request.Payload
	}
	l.sent = append(l.sent, sent)
	if len(l.sent) <= l.maybeStored {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeMaybeStored,
			Error: "envoy: the message bus did not acknowledge the publish; it may have been stored"})
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (l *wireListener) envelopes() []wireEnvelope {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]wireEnvelope(nil), l.sent...)
}

// sameEnvelopeAgain fails the test unless the listener was sent two publishes and the second is the
// first byte for byte, every field the listener names a stored message by.
func sameEnvelopeAgain(t *testing.T, what string, sent []wireEnvelope) {
	t.Helper()
	if len(sent) != 2 {
		t.Fatalf("the listener was sent %d publishes of %s, want the first and the one after it", len(sent), what)
	}
	first, again := sent[0], sent[1]
	if again.topic != first.topic || again.key != first.key {
		t.Fatalf("%s went again to %s under %s, want %s under %s, the first publish's", what, again.topic, again.key, first.topic, first.key)
	}
	if again.message != first.message {
		t.Fatalf("%s went again with the summary %q, want the first publish's %q", what, again.message, first.message)
	}
	if again.payload != first.payload {
		t.Fatalf("%s went again with other bytes, so the listener stores it as a second message under %s:\nfirst: %s\nagain: %s",
			what, first.key, first.payload, again.payload)
	}
}

// A catch-up whose first publish the listener may have stored is published again with the bytes of
// that first publish, although its tree changed before the retry. The listener answers the first
// publish 503 maybe_stored, so the row retries; the architect registers the spec again, at version
// 8, before the retry. The listener names a daemon's message by its key and its bytes, so a retry
// composed again from the tree, which states version 8, would be stored as a second catch-up and
// wake the architect twice. The retry sends the catch-up the first publish composed, version 7.
func TestACatchUpRetriedAfterAMaybeStoredPublishSendsItsFirstBytesAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newCatchUpDelivery(t)
	d.putSpecGate(t, "artifact-spec", 7)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	listener := &wireListener{maybeStored: 1}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	d.runner.notices = notify.New(server.URL, "")

	leased, queued := leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	failed := d.runner.notice(ctx, leased, queued)
	if failed == nil {
		t.Fatal("the catch-up answered 503 maybe_stored finished, want it to fail so that the row retries")
	}
	d.write(t, "retry the catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.RetryOutbox(ctx, tx, leased.ID, leased.LeaseToken, d.now, failed.Error(), nil)
	})
	d.putSpecGate(t, "artifact-spec", 8)
	leased, queued = leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	if err := d.runner.notice(ctx, leased, queued); err != nil {
		t.Fatalf("retry the catch-up: %v", err)
	}

	sent := listener.envelopes()
	if len(sent) == 0 || !strings.Contains(sent[0].payload, `"artifact":"artifact-spec","version":7`) {
		t.Fatalf("UNKNOWN: the first publish %+v states no spec at version 7, so a tree read again at the retry could state the same", sent)
	}
	sameEnvelopeAgain(t, "the catch-up", sent)
	if left := catchUpRows(t, d.pool, "LEGION-1"); len(left) != 1 {
		t.Fatalf("%d catch-ups of LEGION-1 in the outbox after the retry, want its row alone, for the lane's finish", len(left))
	}
}

// An owner-step run again after its row's finish was lost is published with the bytes of its first
// publish, although the plan in force changed the text of its task since. The listener takes the
// first publish, and the daemon stops before the row's finish, so the row's lease lapses and the
// row runs again; the owner gives version 2 of the plan, with another text of the task, in between.
// A Reason that took the task's text from the plan again would make the run's second publish other
// bytes under the row's key, which the listener stores as a second owner-step. The second run sends
// the owner-step the first composed, with the text of version 1.
func TestAnOwnerStepRunAgainAfterItsFinishWasLostSendsItsFirstBytesAgain(t *testing.T) {
	t.Parallel()
	const was, given = "Accept the widget as the spec says.", "Accept the widget once its benchmark passes."
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	givePlan := func(version int, text string) {
		t.Helper()
		if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
			return c.records.PutPlan(ctx, tx, record.PlanVersion{Issue: c.key, Generation: 1, Version: version, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenBy: c.architect, GivenAt: c.at},
				[]record.PlanTask{{Issue: c.key, Generation: 1, Task: "default", PlanVersion: version, BlockText: text, State: record.TaskRunning,
					Place: record.TaskPlace{Kind: record.PlaceStep, Position: 5}}}, nil)
		}); err != nil {
			t.Fatalf("give version %d of %s's plan: %v", version, c.key, err)
		}
	}
	givePlan(1, was)
	notice := ownerStepOf("default", 1, 0)
	notice.Reason = "Accept " + c.key + ". Task text: the text of the task's block, which the owner of the issue wrote in its plan, " +
		"between the two fence lines below.\n```\n" + was + "\n```\n"
	if !workflow.HoldsTaskText(notice.Reason) {
		t.Fatalf("UNKNOWN: the owner-step's Reason %q holds no task text the plan in force rewrites", notice.Reason)
	}
	listener := &wireListener{}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := ownerRunner(c.pool, c.records, notify.New(server.URL, ""), c.sup, c.clock.Now)
	lost := true
	runner.failFinish = func(record.OutboxRow) error {
		if lost {
			lost = false
			return errors.New("the daemon stopped between the publish and the row's finish")
		}
		return nil
	}
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, notice, c.at.Add(-time.Minute)))

	if err := runner.RunOnce(c.ctx); err != nil {
		t.Fatalf("run the owner-step: %v", err)
	}
	if rows := outboxRows(t, c.pool); rows != 1 {
		t.Fatalf("%d rows after the publish whose finish was lost, want the owner-step's still queued", rows)
	}
	givePlan(2, given)
	c.clock.advance(outboxLease + time.Second)
	if err := runner.RunOnce(c.ctx); err != nil {
		t.Fatalf("run the owner-step again: %v", err)
	}
	if rows := outboxRows(t, c.pool); rows != 0 {
		t.Fatalf("%d rows after the owner-step ran again, want none", rows)
	}

	sent := listener.envelopes()
	if len(sent) == 0 || !strings.Contains(sent[0].payload, was) {
		t.Fatalf("UNKNOWN: the first publish %+v holds no text of version 1, so a Reason read again could hold the same", sent)
	}
	sameEnvelopeAgain(t, "the owner-step", sent)
}
