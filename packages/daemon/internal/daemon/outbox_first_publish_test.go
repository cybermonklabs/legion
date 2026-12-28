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

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workerevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

type wireListener struct {
	mu               sync.Mutex
	maybeStored      int
	receiptTimeoutAt int
	sent             []wireEnvelope
}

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

func TestAnOwnerStepRunAgainAfterItsFinishWasLostSendsItsFirstBytesAgain(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{false, true} {
		for _, callerHasPin := range []bool{false, true} {
			t.Run(fmt.Sprintf("a saved send, kept %t, caller has pin %t", keep, callerHasPin), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				listener := newListenerStandIn(t, http.StatusOK, `{}`)
				runner, id, topic := queueRoleMessage(t, listener)
				row := claimedRow(t, runner, id)
				first := record.FirstPublish{Message: "the saved summary", Payload: `"the saved instructions"`,
					DedupeKey: fmt.Sprintf("legion-outbox:%d:%d", id, row.CreatedAt.Add(-time.Hour).UnixMicro())}
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := runner.records.KeepFirstPublish(ctx, tx, id, row.LeaseToken, first, nil)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if callerHasPin {
					row.FirstPublish = &first
				}
				var err error
				if keep {
					_, err = runner.publishKept(ctx, row, topic, "a later summary", "later instructions")
				} else {
					_, err = runner.publishTo(ctx, row, topic, "a later summary", "later instructions")
				}
				if err != nil {
					t.Fatal(err)
				}
				sent := listener.publishes()
				if len(sent) != 1 || sent[0].DedupeKey != first.DedupeKey || sent[0].Message != first.Message ||
					sent[0].Payload == nil || *sent[0].Payload != first.Payload || sent[0].Keep == nil || *sent[0].Keep != keep {
					t.Fatalf("HTTP publications %+v, want saved complete publication %+v with keep %t", sent, first, keep)
				}
			})
		}
	}
	t.Run("a merge-queue removal whose guidance changed between its attempts", func(t *testing.T) {
		t.Parallel()
		row := refusalRow{kind: record.OutboxKindMergeQueueRemoval, queue: queueMergeQueueRemoval, heldMessage: true}
		listener := newListenerStandIn(t, 0, "")
		service := listener.answersAsRoleService(answeredMaybe)
		runner, id, topic := row.queue(t, listener)
		var createdAt time.Time
		if err := runner.pool.QueryRow(t.Context(), `select created_at from outbox where id = $1`, id).Scan(&createdAt); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("legion-outbox:%d:%d", id, createdAt.UnixMicro())
		launch := runner.supervisedClaim(claim.Token(strings.TrimPrefix(topic, notify.RoleTopicPrefix))).Generation
		if launch == 0 {
			t.Fatal("UNKNOWN: the merger has no launch, so no saved publication can name one")
		}
		attempt := func(commentReviews bool, wantKey string) wireEnvelope {
			t.Helper()
			before := len(listener.publishes())
			runner = restarted(runner)
			runner.supervisor.deps.CommentReviews = commentReviews
			runRowAt(t, runner, id, 5*time.Minute)
			published := listener.publishes()
			if len(published) != before+1 {
				t.Fatalf("the attempt made %d publishes, want one", len(published)-before)
			}
			sent := published[before]
			if sent.Topic != topic || sent.DedupeKey != wantKey || sent.Payload == nil {
				t.Fatalf("the attempt published to %s under %s, payload present %t; want a payload to %s under %s",
					sent.Topic, sent.DedupeKey, sent.Payload != nil, topic, wantKey)
			}
			return wireEnvelope{topic: sent.Topic, message: sent.Message, payload: *sent.Payload, key: sent.DedupeKey}
		}
		wantSaved := func(sent *wireEnvelope, refusals int) {
			t.Helper()
			var saved []byte
			var counted int
			if err := runner.pool.QueryRow(t.Context(), `select first_publish, refusals from outbox where id = $1`, id).Scan(&saved, &counted); err != nil {
				t.Fatal(err)
			}
			if counted != refusals || (saved != nil) != (sent != nil) {
				t.Fatalf("row %d counts %d refusals and saved %s; want %d refusals and a saved publication %t", id, counted, saved, refusals, sent != nil)
			}
			if sent == nil {
				return
			}
			var pin record.FirstPublish
			if err := json.Unmarshal(saved, &pin); err != nil {
				t.Fatal(err)
			}
			if want := (record.FirstPublish{Message: sent.message, Payload: sent.payload, DedupeKey: sent.key, Launch: launch}); pin != want {
				t.Fatalf("row %d saved %+v, want the publication the listener was sent, %+v", id, pin, want)
			}
		}

		first := attempt(false, key)
		wantSaved(&first, 0)

		service.answer(refusedUnclaimed)
		sameEnvelopeAgain(t, "the removal whose answer was unknown", []wireEnvelope{first, attempt(true, key)})
		wantSaved(nil, 1)

		role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
		listener.holds(role, launchSession(t, runner, role))
		service.answer(answeredUnreadTake)
		fresh := attempt(true, key+":r1")
		if fresh.message == first.message || fresh.payload == first.payload {
			t.Fatalf("the attempt after the refusal sent summary %q and payload %s, want both composed under the changed guidance", fresh.message, fresh.payload)
		}
		wantSaved(&fresh, 1)

		service.holderTakes()
		sameEnvelopeAgain(t, "the removal whose take was not answered", []wireEnvelope{fresh, attempt(false, key+":r1")})
		if taken := service.takenKeys(); len(taken) != 1 || taken[0] != key+":r1" {
			t.Fatalf("the merger took %v, want the removal once, under %s", taken, key+":r1")
		}
		wantHeldDeliveryFinished(t, service, runner, row, topic, key+":r1")
	})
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

func TestACopyTakesNoFieldTheKeptBytesDoNotNameFromItsQueuedPayload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, callerHasPin := range []bool{false, true} {
		t.Run("a saved publication with another key, caller has pin "+fmt.Sprint(callerHasPin), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(answeredUnconfirmed)
			runner, id, _ := queueWorkingArchitectsNotice(t, listener)
			row := claimedRow(t, runner, id)
			decoded, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			notice := decoded.(record.Notice)
			notice.Reason = "the saved attempt's instructions, not the queued reason"
			encoded, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			key := fmt.Sprintf("legion-outbox:%d:%d:r2", id, row.CreatedAt.Add(-time.Hour).UnixMicro())
			first := record.FirstPublish{Message: "the saved attempt's summary", Payload: string(encoded), DedupeKey: key}
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := runner.records.KeepFirstPublish(ctx, tx, id, row.LeaseToken, first, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if callerHasPin {
				row.FirstPublish = &first
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("publish the saved attempt and re-hold its receipt timeout: %v", err)
			}
			runner.settle(ctx, row, nil)
			sent := listener.publishes()
			if len(sent) != 1 || sent[0].DedupeKey != key || sent[0].Message != first.Message || sent[0].Payload == nil ||
				*sent[0].Payload != first.Payload {
				t.Fatalf("HTTP publications %+v, want the saved complete publication %+v", sent, first)
			}
			if kept, err := store.PublishedNoticeKeyKept(ctx, runner.pool, key); err != nil || !kept {
				t.Fatalf("the actual delivery key %s was retained: %t (%v)", key, kept, err)
			}
			copied := noticeRowID(t, runner.pool)
			var payload []byte
			var count int
			var at time.Time
			if err := runner.pool.QueryRow(ctx, `select payload, refusals, created_at from outbox where id = $1`, copied).Scan(&payload, &count, &at); err != nil {
				t.Fatal(err)
			}
			var reheld record.Notice
			if err := json.Unmarshal(payload, &reheld); err != nil || reheld.Reason != notice.Reason || reheld.ResendOf != id ||
				count != 2 || !at.Equal(row.CreatedAt.Add(-time.Hour)) {
				t.Fatalf("re-held payload %s, refusals %d, created_at %s (%v), want the saved instructions and saved attempt identity", payload, count, at, err)
			}
			service.holderTakes()
			runRowAt(t, restarted(runner), copied, 5*time.Minute)
			sent = listener.publishes()
			if len(sent) != 2 || sent[1].DedupeKey != key {
				t.Fatalf("re-held HTTP publications %+v, want the saved key %s again", sent, key)
			}
		})
	}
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

func TestAPublishLetsGoOfItsLockedRowWithinItsWriteBound(t *testing.T) {
	t.Parallel()
	for _, controller := range []bool{false, true} {
		for _, failedPin := range []bool{false, true} {
			t.Run(fmt.Sprintf("a failed pre-publish write, controller %t, pin %t", controller, failedPin), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				listener := newListenerStandIn(t, 0, "")
				listener.answersAsRoleService(answeredTaken).holderTakes()
				queue := queueWorkingArchitectsNotice
				if controller {
					queue = queueControllerNotice
				}
				runner, id, _ := queue(t, listener)
				row := claimedRow(t, runner, id)
				if failedPin {
					runner.records = &pinFailsOnce{Store: runner.records}
				} else {
					table, condition := "processed_events", "new.source = 'outbox-notice-published'"
					if controller {
						table, condition = "published_controller_notices", "true"
					}
					statements := []string{
						`create function fail_publication_retention() returns trigger language plpgsql as $$
							begin raise exception 'publication retention failed'; end $$`,
						`create trigger fail_publication_retention before insert on ` + table + ` for each row
							when (` + condition + `) execute function fail_publication_retention()`,
					}
					for _, statement := range statements {
						if _, err := runner.pool.Exec(ctx, statement); err != nil {
							t.Fatal(err)
						}
					}
				}
				err := runner.execute(ctx, row)
				if sent := listener.publishes(); err == nil || len(sent) != 0 {
					t.Fatalf("pre-publish write failed: execution answered %v and sent %+v, want an error and no HTTP publication", err, sent)
				}
				var saved []byte
				if err := runner.pool.QueryRow(ctx, `select first_publish from outbox where id = $1`, id).Scan(&saved); err != nil {
					t.Fatal(err)
				}
				if (saved == nil) != failedPin {
					t.Fatalf("saved publication %s after failed pin %t, want a complete pin only when pinning succeeded", saved, failedPin)
				}
				if !failedPin {
					var first record.FirstPublish
					if err := json.Unmarshal(saved, &first); err != nil || first.Message == "" || first.Payload == "" || first.DedupeKey == "" {
						t.Fatalf("saved publication %s (%v), want a complete publication", saved, err)
					}
				}
			})
		}
	}
	refused := fmt.Errorf("publish the message: listener returned 404 Not Found: %w", notify.ErrPublishRefused)
	for _, tc := range []struct {
		name   string
		kept   bool
		answer error
		want   []error
		sent   int
	}{
		{name: "the keep of its first publish", want: []error{context.DeadlineExceeded}},
		{name: "the count of its refusal, its first publish kept", kept: true, answer: refused,
			want: []error{notify.ErrPublishRefused, context.DeadlineExceeded}, sent: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.RoleMessage{Role: "legion-legion-legion-1-implementer", Body: "CI settled at head"}, time.Now()))
			if tc.kept {
				first := record.FirstPublish{Message: "CI settled", Payload: `"CI settled at head"`, DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, first, nil)
					return err
				}); err != nil {
					t.Fatalf("keep the row's first publish: %v", err)
				}
				row.FirstPublish = &first
			}
			locked, err := pool.BeginTx(pg.WithoutWriteBound(ctx), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = locked.Rollback(context.Background()) })
			if _, err := locked.Exec(ctx, "select 1 from outbox where id = $1 for update", row.ID); err != nil {
				t.Fatal(err)
			}
			publisher := &outboxPublisher{err: tc.answer}
			runner := &outbox{project: "legion", pool: pool, records: records, notices: publisher, log: quietLogger(), now: time.Now}
			done := make(chan error, 1)
			began := time.Now()
			go func() {
				_, err := runner.publishTo(ctx, row, notify.RoleTopicPrefix+"legion-legion-legion-1-implementer", "CI settled", "CI settled at head")
				done <- err
			}()
			bound := firstPublishWrite + pg.CommitSettleBound + 5*time.Second
			select {
			case err := <-done:
				for _, want := range tc.want {
					if !errors.Is(err, want) {
						t.Fatalf("the publish answered %v while another transaction held its row, want %v", err, tc.want)
					}
				}
				if waited := time.Since(began); waited > bound {
					t.Fatalf("the publish let go after %s, want within %s", waited, bound)
				}
			case <-time.After(bound):
				t.Fatalf("the publish still waits on the store after %s, past its bound", bound)
			}
			if sent := publisher.publishes(); len(sent) != tc.sent {
				t.Fatalf("the publish sent %+v, want %d attempts", sent, tc.sent)
			}
		})
	}
}
