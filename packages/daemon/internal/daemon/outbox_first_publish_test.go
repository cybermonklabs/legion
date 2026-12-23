package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// wireListener is the listener's publish route as the daemon's own publisher reaches it over HTTP
// (notify.HTTPPublisher). It keeps each envelope it is sent by the fields the listener names a
// daemon's stored message by: the topic, and the dedupe key with a digest of the payload_summary
// and the payload (packages/envoy/internal/bus, MsgIDKey). It answers its first maybeStored
// publishes 503 maybe_stored, the route's answer to a forward whose acknowledgement it did not
// read, a later one at receiptTimeoutAt 504 receipt_timeout, and every other one 200.
type wireListener struct {
	mu          sync.Mutex
	maybeStored int
	// receiptTimeoutAt is the publish, counted from 1, answered 504 receipt_timeout: the answer of a
	// listener before the confirmed route's change for a forward its holder did not confirm.
	receiptTimeoutAt int
	sent             []wireEnvelope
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
	if len(l.sent) == l.receiptTimeoutAt {
		w.WriteHeader(http.StatusGatewayTimeout)
		_ = json.NewEncoder(w).Encode(listenerwire.RoleSendFailure{Error: "event was not confirmed by its holder (receipt_timeout)",
			Reason: notify.ReasonReceiptTimeout, DedupeKey: request.DedupeKey, Holder: "ses_architect"})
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
	events := &workflowRuntime{records: d.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	d.runner.queueWorkerEvent = events.queueWorkerEvent
	readNotices := func() []workerevent.Event {
		t.Helper()
		rows, err := d.pool.Query(ctx, `select payload from outbox where kind = 'worker_event' order by id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var found []workerevent.Event
		for rows.Next() {
			var message record.WorkerEvent
			if err := rows.Scan(&message); err != nil {
				t.Fatal(err)
			}
			found = append(found, message.Events...)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found
	}

	leased, queued := leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	failed := d.runner.notice(ctx, leased, queued)
	if failed == nil {
		t.Fatal("the catch-up answered 503 maybe_stored finished, want it to fail so that the row retries")
	}
	if got := readNotices(); len(got) != 0 {
		t.Fatalf("listener did not take the notice, but the worker lane holds %+v", got)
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
	if err := d.runner.notice(ctx, leased, queued); err != nil {
		t.Fatalf("retry the accepted notice before the row finishes: %v", err)
	}
	if got := listener.envelopes(); len(got) != 3 || got[2] != sent[0] {
		t.Fatalf("the accepted notice did not retry under its original envelope: %+v", got)
	}
	got := readNotices()
	if len(got) != 1 || got[0].Kind != "notice" || got[0].Issue != "LEGION-1" || got[0].Role != "architect" ||
		got[0].Session != "" || got[0].Notice == "" || got[0].Reason == "" ||
		got[0].TextSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(sent[0].payload))) {
		t.Fatalf("worker lane = %+v, want one notice of the accepted catch-up with the digest of the first payload, which carries its instructions", got)
	}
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
	givePlan := func(version int, text string) { giveOwnerStepPlan(t, c, version, text) }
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

// giveOwnerStepPlan gives version of c's plan, whose running task "default" has text.
func giveOwnerStepPlan(t *testing.T, c *endCase, version int, text string) {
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

// An owner-step queued with the text of version 1 and first published after the owner gave version
// 2 sends the text of version 2: its first publish reads the text the plan in force gives then
// (withTextInForce), not the text the Reason was composed with.
func TestAnOwnerStepFirstPublishedAfterALaterVersionSendsTheTextInForce(t *testing.T) {
	t.Parallel()
	const was, given = "Accept the widget as the spec says.", "Accept the widget once its benchmark passes."
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	giveOwnerStepPlan(t, c, 1, was)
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
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, notice, c.at.Add(-time.Minute)))
	giveOwnerStepPlan(t, c, 2, given)

	if err := runner.RunOnce(c.ctx); err != nil {
		t.Fatalf("run the owner-step: %v", err)
	}
	sent := listener.envelopes()
	if len(sent) != 1 {
		t.Fatalf("the listener was sent %d publishes of the owner-step, want one", len(sent))
	}
	if !strings.Contains(sent[0].payload, given) || strings.Contains(sent[0].payload, was) {
		t.Fatalf("the first publish %s holds the text of version 1 or not that of version 2 (%q)", sent[0].payload, given)
	}
}

// A catch-up whose retry the listener answers receipt_timeout is queued again as a copy, and the
// copy carries the catch-up the row's publishes sent, the first attempt's, version 7: not the one
// the row was queued with, version 6, nor one a read of the tree at the retry would make, version 8.
func TestACatchUpRetriedAndNotConfirmedIsCopiedWithItsFirstBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newCatchUpDelivery(t)
	d.putSpecGate(t, "artifact-spec", 6)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	d.putSpecGate(t, "artifact-spec", 7)
	listener := &wireListener{maybeStored: 1, receiptTimeoutAt: 2}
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
	if len(sent) != 2 || !strings.Contains(sent[0].payload, `"artifact":"artifact-spec","version":7`) {
		t.Fatalf("UNKNOWN: the publishes %+v are not the two of version 7 this test needs", sent)
	}
	var copied *record.Notice
	for _, row := range catchUpRows(t, d.pool, "LEGION-1") {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode catch-up row %d: %v", row.ID, err)
		}
		notice, ok := payload.(record.Notice)
		if ok && notice.ResendOf == leased.ID {
			copied = &notice
		}
	}
	if copied == nil {
		t.Fatalf("no copy of row %d was queued after the receipt_timeout: this test proves nothing", leased.ID)
	}
	encoded, err := json.Marshal(copied.CatchUp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"artifact":"artifact-spec","version":7`) ||
		strings.Contains(string(encoded), `"version":8`) || strings.Contains(string(encoded), `"version":6`) {
		t.Fatalf("the copy carries the catch-up %s, want the one the row sent, version 7", encoded)
	}
}

// A copy queued from a retry is the notice the row's first publish sent, read into a value of its
// own: a field the kept bytes do not name is empty in the copy, whatever the row's queued payload
// holds for it, but the account of the wake pacing, which the copy takes from that payload
// (record.Notice.WithPacingOf), and the Resends and ResendOf the re-hold writes (reholdNotice).
// Here the queued payload names a reason, a decision and a kept approval that the kept bytes do
// not, and the copy carries none of them.
func TestACopyTakesNoFieldTheKeptBytesDoNotNameFromItsQueuedPayload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newCatchUpDelivery(t)
	d.putSpecGate(t, "artifact-spec", 7)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	listener := &wireListener{maybeStored: 1, receiptTimeoutAt: 2}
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
	d.write(t, "make the queued payload name what the kept bytes do not", func(ctx context.Context, tx pgx.Tx) error {
		var encoded []byte
		if err := tx.QueryRow(ctx, `select first_publish from outbox where id = $1`, leased.ID).Scan(&encoded); err != nil {
			return err
		}
		var first record.FirstPublish
		if err := json.Unmarshal(encoded, &first); err != nil {
			return err
		}
		var sent record.Notice
		if err := json.Unmarshal([]byte(first.Payload), &sent); err != nil || sent.CatchUp == nil {
			return fmt.Errorf("UNKNOWN: the kept bytes %q hold no catch-up (%v)", first.Payload, err)
		}
		sent.Reason, sent.CatchUp.Decided, sent.CatchUp.Kept = "", "", nil
		payload, err := json.Marshal(sent)
		if err != nil {
			return err
		}
		first.Payload = string(payload)
		kept, err := json.Marshal(first)
		if err != nil {
			return err
		}
		queued.Reason = "the reason the row was queued with"
		queued.CatchUp.Decided = "the decision the row was queued with"
		queued.CatchUp.Kept = &record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec",
			Approved: 6, Latest: 7}}
		stated, err := json.Marshal(queued)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update outbox set first_publish = $2::jsonb, payload = $3::jsonb where id = $1`, leased.ID, string(kept), string(stated))
		return err
	})
	leased, queued = leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	if queued.Reason == "" || queued.CatchUp.Decided == "" || queued.CatchUp.Kept == nil {
		t.Fatalf("UNKNOWN: the queued payload %+v does not name a reason, a decision and a kept approval", queued)
	}
	if err := d.runner.notice(ctx, leased, queued); err != nil {
		t.Fatalf("retry the catch-up: %v", err)
	}
	var copied *record.Notice
	for _, row := range catchUpRows(t, d.pool, "LEGION-1") {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode catch-up row %d: %v", row.ID, err)
		}
		if notice, ok := payload.(record.Notice); ok && notice.ResendOf == leased.ID {
			copied = &notice
		}
	}
	if copied == nil || copied.CatchUp == nil {
		t.Fatalf("no copy of row %d was queued after the receipt_timeout: this test proves nothing", leased.ID)
	}
	if copied.Reason != "" || copied.CatchUp.Decided != "" || copied.CatchUp.Kept != nil {
		t.Fatalf("the copy carries reason %q, decided %q and kept %+v from the queued payload, want none: the kept bytes name none",
			copied.Reason, copied.CatchUp.Decided, copied.CatchUp.Kept)
	}
}

// The write that keeps a row's first publish lets go within its bound when the store does not
// answer, as a claim write does: an update ask publishes under its claim's machine lock
// (supervise.Machine.PublishUpdateAsk). The row's lock is held by another transaction, so the
// write waits; the publish answers an error within the bound and sends nothing.
func TestTheFirstPublishKeepLetsGoWithinItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.RoleMessage{Role: "legion-legion-legion-1-implementer", Body: "CI settled at head"}, time.Now()))
	locked, err := pool.BeginTx(pg.WithoutWriteBound(ctx), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locked.Rollback(context.Background()) })
	if _, err := locked.Exec(ctx, "select 1 from outbox where id = $1 for update", row.ID); err != nil {
		t.Fatal(err)
	}
	publisher := &outboxPublisher{}
	runner := &outbox{project: "legion", pool: pool, records: records, notices: publisher, log: quietLogger(), now: time.Now}
	done := make(chan error, 1)
	began := time.Now()
	go func() {
		done <- runner.publish(ctx, row, notify.RoleTopicPrefix+"legion-legion-legion-1-implementer", "CI settled", "CI settled at head")
	}()
	bound := firstPublishWrite + pg.CommitSettleBound + 5*time.Second
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the publish answered %v while its first publish could not be kept, want its write bound's deadline", err)
		}
		if waited := time.Since(began); waited > bound {
			t.Fatalf("the publish let go after %s, want within %s", waited, bound)
		}
	case <-time.After(bound):
		t.Fatalf("the publish still waits on the store after %s, past its bound", bound)
	}
	if sent := publisher.publishes(); len(sent) != 0 {
		t.Fatalf("the publish sent %+v, want nothing: its first publish was never kept", sent)
	}
}

// The write that counts a refused attempt lets go within the bound the keep of a first publish has,
// as a claim write does, since an update ask publishes under its claim's machine lock. The row kept
// its first publish already, so the publish writes nothing before the listener refuses it; the
// row's lock is then held by another transaction, so the count waits, and the publish answers the
// refusal beside the count's deadline within the bound.
func TestTheCountOfARefusalLetsGoWithinItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.RoleMessage{Role: "legion-legion-legion-1-implementer", Body: "CI settled at head"}, time.Now()))
	first := record.FirstPublish{Message: "CI settled", Payload: `"CI settled at head"`, DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, first)
		return err
	}); err != nil {
		t.Fatalf("keep the row's first publish: %v", err)
	}
	row.FirstPublish = &first
	locked, err := pool.BeginTx(pg.WithoutWriteBound(ctx), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locked.Rollback(context.Background()) })
	if _, err := locked.Exec(ctx, "select 1 from outbox where id = $1 for update", row.ID); err != nil {
		t.Fatal(err)
	}
	publisher := &outboxPublisher{err: fmt.Errorf("publish the message: listener returned 404 Not Found: %w", notify.ErrPublishRefused)}
	runner := &outbox{project: "legion", pool: pool, records: records, notices: publisher, log: quietLogger(), now: time.Now}
	done := make(chan error, 1)
	began := time.Now()
	go func() {
		done <- runner.publish(ctx, row, notify.RoleTopicPrefix+"legion-legion-legion-1-implementer", "CI settled", "CI settled at head")
	}()
	bound := firstPublishWrite + pg.CommitSettleBound + 5*time.Second
	select {
	case err := <-done:
		if !errors.Is(err, notify.ErrPublishRefused) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the publish answered %v while its refusal could not be counted, want the refusal and its count's write bound's deadline", err)
		}
		if waited := time.Since(began); waited > bound {
			t.Fatalf("the publish let go after %s, want within %s", waited, bound)
		}
	case <-time.After(bound):
		t.Fatalf("the publish still waits on the store after %s, past its bound", bound)
	}
	if sent := publisher.publishes(); len(sent) != 1 {
		t.Fatalf("the publish sent %+v, want the one refused attempt", sent)
	}
}
