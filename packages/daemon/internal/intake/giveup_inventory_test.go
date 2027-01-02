package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type inventoryEnvelope struct {
	consumer string
	subject  string
	data     []byte
	fact     string
}

func dispatchEventEnvelope(t *testing.T, feed *dispatchFeed, id int, eventType string, payload map[string]any) []byte {
	t.Helper()
	event, err := json.Marshal(map[string]any{"id": id, "issue_key": "CAPTURE-3", "project": "CAPTURE", "seq": id, "type": eventType,
		"actor": map[string]string{"kind": "user", "id": "someone"}, "notify": true, "created_at": "2026-11-20T00:00:00Z", "payload": payload})
	if err != nil {
		t.Fatalf("marshal the Dispatch event: %v", err)
	}
	return feed.published(t, string(event))
}

func TestEveryFactTypeTheDecoderReturnsIsGivenUpAtTheBound(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	recordCaptureIssue(t, pool, "CAPTURE-3")
	dispatch, wake, kept := dispatchConsumerName("CAPTURE"), wakeConsumerName("CAPTURE"), keptConsumerName("CAPTURE")
	const issue = "notifications.dispatch.issue.CAPTURE-3."
	wakeReport, err := json.Marshal(map[string]any{"kind": ListenerWakeAgent, "session": "session-inventory", "at": time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	feed := newDispatchFeed()
	envelopes := []inventoryEnvelope{
		{dispatch, issue + "issue.updated", dispatchEventEnvelope(t, feed, 1, "issue.updated", map[string]any{
			"key": "CAPTURE-3", "status": "todo", "title": "widgets", "rank": "A", "labels": []string{}, "resolved_repo": "sjawhar/legion",
			"blocked_by": []string{}, "claim": nil}), "intake.DispatchIssue"},
		{dispatch, issue + "artifact.approved", dispatchEventEnvelope(t, feed, 2, "artifact.approved", map[string]any{"artifact_id": "plan-md", "version": 2}),
			"intake.DispatchArtifact"},
		{dispatch, issue + "ask.opened", dispatchEventEnvelope(t, feed, 3, "ask.opened", map[string]any{"id": "ask-1", "kind": "question", "restored": true}),
			"intake.DispatchAskRestored"},
		{dispatch, issue + "ask.opened", dispatchEventEnvelope(t, feed, 4, "ask.opened", map[string]any{"id": "ask-2", "kind": "question",
			"author": map[string]string{"kind": "user", "id": "someone"}}), "intake.DispatchAskOpened"},
		{dispatch, issue + "ask.answered", dispatchEventEnvelope(t, feed, 5, "ask.answered", map[string]any{"id": "ask-3", "kind": "question"}),
			"intake.DispatchAskClosed"},
		{dispatch, issue + "comment.created", dispatchEventEnvelope(t, feed, 6, "comment.created", map[string]any{"id": "comment-1", "ask_id": "ask-4",
			"ask_state": "open", "ask_waiting_on": "human"}), "intake.DispatchAskReply"},
		{dispatch, issue + "ask.edited", dispatchEventEnvelope(t, feed, 7, "ask.edited", map[string]any{"id": "ask-5", "kind": "approval",
			"approval": map[string]any{"artifact_id": "plan-md", "version": 3, "requested_version": 2}}), "intake.DispatchApprovalMoved"},
		{dispatch, issue + "issue.claimed", dispatchEventEnvelope(t, feed, 8, "issue.claimed", map[string]any{
			"claim": map[string]any{"actor": map[string]string{"kind": "session", "id": "ses-1"}}}), "intake.DispatchClaim"},
		{dispatch, issue + "check.state_changed", dispatchEventEnvelope(t, feed, 10, "check.state_changed", map[string]any{"issue": "CAPTURE-3",
			"repo": "sjawhar/legion", "head": "1111111111111111111111111111111111111111", "checks": []string{"k1"}, "check": "k1",
			"state": "no", "reason": "fail", "roles": []string{}, "ci_case": ""}), "intake.DispatchCheckState"},
		{dispatch, issue + "result.recorded", dispatchEventEnvelope(t, feed, 9, "result.recorded", map[string]any{"result_id": "result-1",
			"issue": "CAPTURE-3", "check_issue": "CAPTURE-3", "check_block_id": "c-close", "verdict": "fail"}), "intake.DispatchResultChanged"},
		{dispatch, issue + DeployRecordedEventType, dispatchEventEnvelope(t, feed, 11, DeployRecordedEventType, map[string]any{"repo": "sjawhar/legion",
			"program": "dispatch", "commit": "2222222222222222222222222222222222222222", "deployed_at": "2027-01-02T10:00:00Z", "source": "route"}),
			"intake.DispatchDeployRecorded"},
		{wake, legionWakeSubject, envelopeJSON(t, "envoy-inventory-wake", "envoy", string(wakeReport)), "intake.ListenerWake"},
		{dispatch, issue + "issue.updated", []byte(`{`), ""},
	}
	type inventoryRow struct {
		inventoryEnvelope
		name    string
		headers nats.Header
	}
	rows := make([]inventoryRow, 0, len(envelopes)+3)
	for _, envelope := range envelopes {
		rows = append(rows, inventoryRow{inventoryEnvelope: envelope, name: "a message that does not decode"})
	}
	notice := expiredKeptNotice()
	stored := keptNoticeOn(t, notice, "CAPTURE")
	withID := nats.Header{jetstream.MsgIDHeader: []string{notice.id}}
	rows = append(rows,
		inventoryRow{inventoryEnvelope{kept, stored, []byte(notice.body), "intake.KeptNotice"}, "", withID},
		inventoryRow{inventoryEnvelope{kept, stored, []byte(notice.body), ""}, "a stored notice with no id", nil},
		inventoryRow{inventoryEnvelope{kept, stored, []byte(`null`), ""}, "a stored notice whose body is no report", withID},
	)

	logs := &lockedBuffer{}
	spec, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), ReadDispatchEvent: feed.read,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the give-up inventory")})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	spec.GiveUpDeliveries, spec.GiveUpAfter = 1, 0
	run := consumerRun{spec: spec, pool: testpg.ForProject(pool), names: &issueNames{}, remade: &remadeFailures{}, placed: &time.Time{}}
	failing := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		return Result{}, errors.New("the handler fails")
	})

	giveUps := giveUpsOf(t, pool, spec, failing)
	types := map[string]bool{}
	for i, row := range rows {
		name := row.fact
		if name == "" {
			name = row.name
		}
		t.Run(name, func(t *testing.T) {
			seq := uint64(1000 + i)
			delivery := newDelivery(t, row.consumer, row.subject, row.data, seq, time.Now().Add(-time.Minute))
			delivery.headers = row.headers
			decoded, decodeErr := decodeDelivery(delivery.Subject(), delivery.Headers(), delivery.Data(), spec.Project, nil)
			switch {
			case row.fact == "" && decodeErr == nil:
				t.Fatalf("decoded %#v, want a message that does not decode", decoded.Fact)
			case row.fact != "" && (decodeErr != nil || fmt.Sprintf("%T", decoded.Fact) != row.fact):
				t.Fatalf("decoded %T (%v), want %s", decoded.Fact, decodeErr, row.fact)
			}
			if row.fact != "" {
				types[row.fact] = true
			}
			var committed bool
			var readErr error
			delivery.onTerm = func() {
				committed, readErr = committedGiveUp(context.Background(), pool, row.consumer, seq)
			}
			consumeDelivery(context.Background(), delivery, run, failing)
			acks, terms, naks := delivery.asked()
			if terms != 1 || acks != 0 || len(naks) != 0 {
				t.Fatalf("asked %d acks, %d terms and naks %v of JetStream, want the message terminated at the bound:\n%s", acks, terms, naks, logs)
			}
			if readErr != nil || !committed {
				t.Fatalf("at the termination a committed give-up record was there: %t (%v), want one before the message is terminated", committed, readErr)
			}
			given, found := intakeRecordOf(t, pool, row.consumer, seq)
			if !found {
				t.Fatal("the give-up record is gone once the message is terminated")
			}
			replayed, replayErr := giveUps.decode(given)
			if !reflect.DeepEqual(replayed, decoded) || fmt.Sprint(replayErr) != fmt.Sprint(decodeErr) {
				t.Fatalf("a replay of the record decodes to %#v (%v), want what the live message decoded to, %#v (%v)", replayed, replayErr, decoded, decodeErr)
			}
		})
	}
	if len(types) != 13 {
		t.Fatalf("the inventory holds %d fact types, want 13", len(types))
	}
}
