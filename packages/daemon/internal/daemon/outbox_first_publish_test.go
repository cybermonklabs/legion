package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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

type wireListener struct {
	mu          sync.Mutex
	maybeStored bool
	failFirst   bool
	holder      string
	sent        []wireEnvelope
}

type wireEnvelope struct {
	topic, message, payload, key string
}

func wireNoticePublisher(t *testing.T, listener *wireListener) *notify.HTTPPublisher {
	t.Helper()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	return notify.New(server.URL, "").WithSourceSession("legion-daemon:LEGION")
}

func (l *wireListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var request listenerwire.PublishRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" ||
		request.Keep == nil || !*request.Keep || request.KeepFor == "" || request.SourceSession != "legion-daemon:LEGION" {
		http.Error(w, "expected a kept notice from the daemon", http.StatusBadRequest)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := wireEnvelope{topic: request.Topic, message: request.Message, key: request.DedupeKey}
	if request.Payload != nil {
		sent.payload = *request.Payload
	}
	l.sent = append(l.sent, sent)
	w.Header().Set("Content-Type", "application/json")
	if len(l.sent) == 1 && l.maybeStored {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeMaybeStored,
			Error: "envoy: the message bus did not acknowledge the publish; it may have been stored"})
		return
	}
	if len(l.sent) == 1 && l.failFirst {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: "service starting"})
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(listenerwire.PublishResponse{Holder: l.holder})
}

func (l *wireListener) envelopes() []wireEnvelope {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]wireEnvelope(nil), l.sent...)
}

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

func requireWireCatchUpSpec(t *testing.T, payload []byte, version int) {
	t.Helper()
	var n record.Notice
	if err := json.Unmarshal(payload, &n); err != nil {
		t.Fatalf("decode the catch-up: %v", err)
	}
	want := []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Artifact: "artifact-spec", Version: version}}
	if n.CatchUp == nil || !slices.Equal(n.CatchUp.Gates, want) {
		t.Fatalf("UNKNOWN: catch-up %s does not name only the spec at version %d", payload, version)
	}
}

func keptWireFrame(t *testing.T, pool *store.Pool, id int64, sent wireEnvelope) bool {
	t.Helper()
	var created time.Time
	var encoded []byte
	if err := pool.QueryRow(t.Context(), `select created_at, first_publish from outbox where id = $1`, id).Scan(&created, &encoded); err != nil {
		t.Fatalf("read the first frame for row %d: %v", id, err)
	}
	var kept struct {
		record.FirstPublish
		NoticeRecorded bool `json:"notice_recorded"`
	}
	if err := json.Unmarshal(encoded, &kept); err != nil {
		t.Fatalf("decode the first frame for row %d: %v", id, err)
	}
	if want := fmt.Sprintf("legion-outbox:%d:%d", id, created.UnixMicro()); sent.key != want {
		t.Fatalf("wire key = %q, want %q from the row's stored creation time", sent.key, want)
	}
	if want := (record.FirstPublish{Message: sent.message, Payload: sent.payload, DedupeKey: sent.key}); kept.FirstPublish != want {
		t.Fatalf("stored first frame = %+v, want the first frame read off the wire: %+v", kept.FirstPublish, want)
	}
	return kept.NoticeRecorded
}

func wireCatchUp(t *testing.T, listener *wireListener) (*catchUpDelivery, record.OutboxRow) {
	t.Helper()
	d := newCatchUpDelivery(t)
	d.runner.now = func() time.Time { return d.now }
	d.runner.notices = wireNoticePublisher(t, listener)
	d.runner.dispatch = &noticeDispatch{}
	d.putSpecGate(t, "artifact-spec", 6)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	d.putSpecGate(t, "artifact-spec", 7)
	rows := catchUpRows(t, d.pool, "LEGION-1")
	if len(rows) != 1 {
		t.Fatalf("queued %d catch-ups, want one", len(rows))
	}
	return d, rows[0]
}

func runWireCatchUp(t *testing.T, d *catchUpDelivery, row record.OutboxRow) {
	t.Helper()
	if err := d.runner.runRow(t.Context(), row); err != nil {
		t.Fatalf("run the catch-up row %d: %v", row.ID, err)
	}
}

func wireCatchUpDue(t *testing.T, d *catchUpDelivery, row record.OutboxRow, wantAttempts int) time.Time {
	t.Helper()
	var next time.Time
	var attempts int
	var lease string
	if err := d.pool.QueryRow(t.Context(), `select next_at, attempts, lease_token from outbox where id = $1`, row.ID).Scan(&next, &attempts, &lease); err != nil {
		t.Fatalf("read the next attempt of catch-up %d: %v", row.ID, err)
	}
	if attempts != wantAttempts || lease != "" || !next.After(d.now) || !next.Before(d.now.Add(noticeKeep)) {
		t.Fatalf("catch-up %d after run: attempts %d, lease %q, due %s at %s; want %d attempts and no lease, due within the keep window",
			row.ID, attempts, lease, next, d.now, wantAttempts)
	}
	return next
}

func readCatchUpWorkerEvents(t *testing.T, d *catchUpDelivery) []workerevent.Event {
	t.Helper()
	rows, err := d.pool.Query(t.Context(), `select payload from outbox where kind = 'worker_event' order by id`)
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

func TestACatchUpWhosePublishAnswerWasLostWaitsForItsTake(t *testing.T) {
	t.Parallel()
	listener := &wireListener{maybeStored: true}
	d, row := wireCatchUp(t, listener)
	events := &workflowRuntime{records: d.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	d.runner.queueWorkerEvent = events.queueWorkerEvent

	runWireCatchUp(t, d, row)
	sent := listener.envelopes()
	if len(sent) != 1 {
		t.Fatalf("the first attempt sent %+v, want one catch-up", sent)
	}
	requireWireCatchUpSpec(t, []byte(sent[0].payload), 7)
	if keptWireFrame(t, d.pool, row.ID, sent[0]) {
		t.Fatal("the lost answer was recorded as listener acceptance")
	}

	d.putSpecGate(t, "artifact-spec", 8)
	d.now = wireCatchUpDue(t, d, row, 1)
	runWireCatchUp(t, d, row)
	wireCatchUpDue(t, d, row, 2)
	if got := listener.envelopes(); len(got) != 1 || got[0] != sent[0] {
		t.Fatalf("waiting for a take after the lost answer sent another notice: %+v", got)
	}

	takePublishedNotice(t, d.runner, outboxPublish{topic: sent[0].topic, key: sent[0].key}, d.now)
	runWireCatchUp(t, d, row)
	if left := catchUpRows(t, d.pool, row.Issue); len(left) != 0 {
		t.Fatalf("%d catch-ups remain after the original frame's take, want none", len(left))
	}
	if got := listener.envelopes(); len(got) != 1 || got[0] != sent[0] {
		t.Fatalf("settling the take changed what reached Envoy: %+v", got)
	}
	if got := readCatchUpWorkerEvents(t, d); len(got) != 0 {
		t.Fatalf("the 503 and later take receipt recorded %+v, want no worker event without a listener acceptance answer", got)
	}
}

func TestAnOwnerStepRunAgainAfterItsFinishWasLostDoesNotRepublish(t *testing.T) {
	t.Parallel()
	const was, given = "Accept the widget as the spec says.", "Accept the widget once its benchmark passes."
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	givePlan := func(version int, text string) { giveOwnerStepPlan(t, c, version, text) }
	givePlan(1, was)
	notice := ownerStepOf("default", 1)
	notice.Reason = "Accept " + c.key + ". Task text: the text of the task's block, which the owner of the issue wrote in its plan, " +
		"between the two fence lines below.\n```\n" + was + "\n```\n"
	if !workflow.HoldsTaskText(notice.Reason) {
		t.Fatalf("UNKNOWN: the owner-step's Reason %q holds no task text the plan in force rewrites", notice.Reason)
	}
	listener := &wireListener{holder: "ses-owner"}
	publisher := wireNoticePublisher(t, listener)
	runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, notice, c.at.Add(-time.Minute)))
	id := noticeRowID(t, c.pool)

	lost := true
	runner.failFinish = func(row record.OutboxRow) error {
		if row.ID == id && lost {
			lost = false
			return errors.New("the daemon stopped before it could finish the taken row")
		}
		return nil
	}
	runOnce(t, runner)
	sent := listener.envelopes()
	if len(sent) != 1 || !strings.Contains(sent[0].payload, was) || strings.Contains(sent[0].payload, given) {
		t.Fatalf("UNKNOWN: the first attempt sent %+v, want one owner-step with the text of version 1", sent)
	}
	keptWireFrame(t, c.pool, id, sent[0])
	if !lost || !noticeEndedOf(t, c.pool, c.key, 1).IsZero() {
		t.Fatal("the owner-step tried to finish before its take receipt")
	}

	takePublishedNotice(t, runner, outboxPublish{topic: sent[0].topic, key: sent[0].key}, c.clock.Now())
	runOnce(t, runner)
	if lost || outboxRows(t, c.pool) != 1 || !noticeEndedOf(t, c.pool, c.key, 1).IsZero() {
		t.Fatal("the taken owner-step did not reach the injected finish failure with its row and notice end intact")
	}
	keptWireFrame(t, c.pool, id, sent[0])
	givePlan(2, given)
	restarted := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
	runOnce(t, restarted)
	if rows := outboxRows(t, c.pool); rows != 1 || !noticeEndedOf(t, c.pool, c.key, 1).IsZero() {
		t.Fatalf("the restarted runner touched the owner-step before its lease lapsed: %d rows left", rows)
	}
	c.clock.advance(outboxLease + time.Second)
	runOnce(t, restarted)
	if rows := outboxRows(t, c.pool); rows != 0 {
		t.Fatalf("%d rows after reclaiming the taken owner-step, want none", rows)
	}
	if ended := noticeEndedOf(t, c.pool, c.key, 1); !ended.Equal(c.clock.Now()) {
		t.Fatalf("owner notice ended at %s, want the successful finish at %s", ended, c.clock.Now())
	}
	if got := listener.envelopes(); len(got) != 1 || got[0] != sent[0] {
		t.Fatalf("reclaiming the taken owner-step sent another notice: %+v", got)
	}
}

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

func TestAnOwnerStepFirstPublishedAfterALaterVersionSendsTheTextInForce(t *testing.T) {
	t.Parallel()
	const was, given = "Accept the widget as the spec says.", "Accept the widget once its benchmark passes."
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	giveOwnerStepPlan(t, c, 1, was)
	notice := ownerStepOf("default", 1)
	notice.Reason = "Accept " + c.key + ". Task text: the text of the task's block, which the owner of the issue wrote in its plan, " +
		"between the two fence lines below.\n```\n" + was + "\n```\n"
	if !workflow.HoldsTaskText(notice.Reason) {
		t.Fatalf("UNKNOWN: the owner-step's Reason %q holds no task text the plan in force rewrites", notice.Reason)
	}
	listener := &wireListener{holder: "ses-owner"}
	runner := ownerRunner(c.pool, c.records, wireNoticePublisher(t, listener), c.sup, c.clock.Now)
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, notice, c.at.Add(-time.Minute)))
	id := noticeRowID(t, c.pool)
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
	keptWireFrame(t, c.pool, id, sent[0])
}

func TestACatchUpRetriedBeforeAcceptanceSendsItsFirstBytesAgain(t *testing.T) {
	t.Parallel()
	listener := &wireListener{failFirst: true}
	d, row := wireCatchUp(t, listener)
	events := &workflowRuntime{records: d.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	d.runner.queueWorkerEvent = events.queueWorkerEvent
	requireWireCatchUpSpec(t, row.Payload, 6)

	runWireCatchUp(t, d, row)
	sent := listener.envelopes()
	if len(sent) != 1 {
		t.Fatalf("the failed first attempt sent %+v, want one catch-up", sent)
	}
	requireWireCatchUpSpec(t, []byte(sent[0].payload), 7)
	if keptWireFrame(t, d.pool, row.ID, sent[0]) || len(readCatchUpWorkerEvents(t, d)) != 0 {
		t.Fatal("the pre-storage failure recorded listener acceptance")
	}
	d.putSpecGate(t, "artifact-spec", 8)
	d.now = wireCatchUpDue(t, d, row, 1)
	runWireCatchUp(t, d, row)
	sameEnvelopeAgain(t, "the catch-up", listener.envelopes())
	if !keptWireFrame(t, d.pool, row.ID, sent[0]) {
		t.Fatal("the listener accepted the retry, but its acceptance was not recorded on the kept frame")
	}

	wantDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(sent[0].payload)))
	checkWorkerEvent := func() {
		t.Helper()
		got := readCatchUpWorkerEvents(t, d)
		if len(got) != 1 || got[0].Kind != "notice" || got[0].Issue != "LEGION-1" || got[0].Role != "architect" ||
			got[0].Session != "" || got[0].Notice == "" || got[0].Reason == "" || got[0].TextSHA256 != wantDigest {
			t.Fatalf("worker lane = %+v, want one event for the accepted catch-up with the first payload's digest %s", got, wantDigest)
		}
	}
	checkWorkerEvent()
	d.now = wireCatchUpDue(t, d, row, 2)
	runWireCatchUp(t, d, row)
	wireCatchUpDue(t, d, row, 3)
	sameEnvelopeAgain(t, "the catch-up while waiting for a take", listener.envelopes())
	checkWorkerEvent()

	takePublishedNotice(t, d.runner, outboxPublish{topic: sent[0].topic, key: sent[0].key}, d.now)
	runWireCatchUp(t, d, row)
	if left := catchUpRows(t, d.pool, row.Issue); len(left) != 0 {
		t.Fatalf("%d catch-ups remain after the take of the retried frame, want none", len(left))
	}
	sameEnvelopeAgain(t, "the catch-up after its take", listener.envelopes())
	checkWorkerEvent()
}

func TestACatchUpRetryTakesNoFieldTheKeptBytesDoNotNameFromItsQueuedPayload(t *testing.T) {
	t.Parallel()
	listener := &wireListener{}
	d, row := wireCatchUp(t, listener)
	leased, queued := leaseCatchUp(t, d.pool, d.records, row.Issue, d.now)
	first, _ := queued.Published(leased.ID)
	catchUp := *first.CatchUp
	first.CatchUp = &catchUp
	first.Reason, first.CatchUp.Decided, first.CatchUp.Kept = "", "", nil
	encoded, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	frame := record.FirstPublish{Message: "catch-up before the restart", Payload: string(encoded),
		DedupeKey: record.OutboxPublishKey(leased.ID, leased.CreatedAt)}
	queued.Reason = "the reason the row was queued with"
	queued.CatchUp.Decided = "the decision the row was queued with"
	queued.CatchUp.Kept = &record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec",
		Approved: 6, Latest: 7}}
	stated, err := json.Marshal(queued)
	if err != nil {
		t.Fatal(err)
	}
	d.write(t, "keep an unsent attempt's frame and change its queued payload", func(ctx context.Context, tx pgx.Tx) error {
		kept, err := d.records.KeepFirstPublish(ctx, tx, leased.ID, leased.LeaseToken, frame)
		if err != nil {
			return err
		}
		if kept != frame {
			return fmt.Errorf("first frame = %+v, want %+v", kept, frame)
		}
		if _, err := tx.Exec(ctx, `update outbox set payload = $2::jsonb where id = $1`, leased.ID, string(stated)); err != nil {
			return err
		}
		return d.records.RetryOutbox(ctx, tx, leased.ID, leased.LeaseToken, d.now, "the first attempt could not connect to Envoy", nil)
	})
	rows := catchUpRows(t, d.pool, row.Issue)
	if len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("UNKNOWN: want the original catch-up after the fixture update, got %+v", rows)
	}
	var changed record.Notice
	if err := json.Unmarshal(rows[0].Payload, &changed); err != nil {
		t.Fatal(err)
	}
	if changed.Reason == "" || changed.CatchUp == nil || changed.CatchUp.Decided == "" || changed.CatchUp.Kept == nil {
		t.Fatalf("UNKNOWN: the persisted queued payload %s does not name a reason, a decision and a kept approval", rows[0].Payload)
	}

	runWireCatchUp(t, d, row)
	sent := listener.envelopes()
	if len(sent) != 1 || sent[0].message != frame.Message || sent[0].payload != frame.Payload || sent[0].key != frame.DedupeKey {
		t.Fatalf("retry sent %+v, want the kept frame without fields from the queued payload: %+v", sent, frame)
	}
	keptWireFrame(t, d.pool, row.ID, sent[0])
	wireCatchUpDue(t, d, row, 2)
}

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
		_, err := runner.publishKeptNotice(ctx, row, notify.RoleTopicPrefix+"legion-legion-legion-1-implementer", "CI settled", "CI settled at head", record.OutboxKey(row.ID), 0)
		done <- err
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
