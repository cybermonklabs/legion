package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type standInReader struct {
	stored *bus.StoredMessage
	reads  int
}

func (r *standInReader) StoredCopyAt(ctx context.Context, seq uint64, _ ...string) (bus.StoredMessage, error) {
	return r.StoredMessageAt(ctx, "", seq)
}

func (r *standInReader) StoredMessageAt(ctx context.Context, _ string, _ uint64) (bus.StoredMessage, error) {
	r.reads++
	if r.stored != nil {
		return *r.stored, nil
	}
	<-ctx.Done()
	return bus.StoredMessage{}, ctx.Err()
}

func TestARepeatWhoseCopyReadDoesNotAnswerAnswers503(t *testing.T) {
	t.Parallel()
	const seq = 7
	item := contracts.MessageEnvelope(contracts.Message{SourceSession: "ses_slow_read", Text: "read slowly"},
		"notifications.team.slow-read", bus.PublishDedupePrefix+uuid.NewString())
	sender := requestSender{source: item.Source, session: item.SourceSession}
	duplicateVerdict := func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
		return bus.StoredAck{Sequence: seq, Duplicate: true}, nil
	}

	t.Run("control: a read that answers the copy at once is the answer", func(t *testing.T) {
		copied := item
		copied.EventID = id.New()
		data, err := json.Marshal(copied)
		if err != nil {
			t.Fatal(err)
		}
		repeat := item
		reader := &standInReader{stored: &bus.StoredMessage{Sequence: seq, Subject: item.Topic, Data: data}}
		duplicate, err := publishHeld(context.Background(), reader, repeat.Topic, duplicateVerdict, &requestRecord{}, sender, &repeat)
		if err != nil || !duplicate || repeat.EventID != copied.EventID {
			t.Fatalf("a read that answers answered duplicate %t, event %s (%v); want duplicate and the copy's %s", duplicate, repeat.EventID, err, copied.EventID)
		}
	})

	t.Run("case: a read that does not answer within the budget is the stored-copy 503", func(t *testing.T) {
		repeat := item
		reader := &standInReader{}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := publishHeld(ctx, reader, repeat.Topic, duplicateVerdict, &requestRecord{}, sender, &repeat)
		if reader.reads != 1 || !errors.Is(err, errStoredCopyUnread) || repeat.EventID != item.EventID {
			t.Fatalf("a read that did not answer gave %d reads, error %v, event %s; want one read, errStoredCopyUnread and the request's own envelope untouched",
				reader.reads, err, repeat.EventID)
		}
		var logs strings.Builder
		record := &requestRecord{logger: logging.NewWithWriter("test", &logs), line: "listener publish", laneKey: "topic", item: &repeat}
		recorder := httptest.NewRecorder()
		record.refuseBusUnavailable(recorder, err)
		body := recorder.Body.String()
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
			t.Fatalf("a read that did not answer was answered %d with Retry-After %q, want 503 with 1; body %s", recorder.Code, recorder.Header().Get("Retry-After"), body)
		}
		if !strings.Contains(body, storedCopyUnreadablePrefix+": read sequence 7 of notifications.team.slow-read: context deadline exceeded") || strings.Contains(body, `"event_id"`) {
			t.Fatalf("a read that did not answer was answered %s, want the stored-copy error naming the read's deadline once, and no envelope", body)
		}
		lines := linesIn(logs.String(), "listener publish", nil)
		if len(lines) != 1 || lines[0]["outcome"] != string(outcomeStoredCopyUnreadable) {
			t.Fatalf("a read that did not answer wrote %v, want one line recorded %s", lines, outcomeStoredCopyUnreadable)
		}
	})
}

func TestARepeatAfterTheStreamForgetsTheIdStoresANewCopy(t *testing.T) {
	t.Parallel()
	rig, _ := newSenderLimitRigOnServer(t, bus.WithKeepInterval(backgroundReadsHeld))
	js := rig.harness.client.JS()
	const sender = "ses_forgotten_id"
	subject := "notifications.team.forgotten-" + id.New()
	key := map[string]any{"idempotency_key": uuid.NewString()}

	first := held(t, rig.publishFrom(t, sender, subject, key))
	first.requireStatus(t, "the first publish", http.StatusOK)
	stored, err := readStored(testwait.Context(t), rig.harness.client, subject)
	if err != nil || len(stored) != 1 {
		t.Fatalf("the stream holds %d copies on %s (%v), want the first publish's one", len(stored), subject, err)
	}
	if err := js.DeleteMsg(bus.Stream, stored[0].Sequence); err != nil {
		t.Fatalf("delete the first copy: %v", err)
	}

	remembered := rig.publishFrom(t, sender, subject, key)
	remembered.requireStatus(t, "the repeat while the stream remembers the id", http.StatusServiceUnavailable)
	remembered.requireOutcome(t, "the repeat while the stream remembers the id", "stored_copy_unreadable")

	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if err := cutTheDuplicateWindow(js, info.Config, forgottenIdWindow); err != nil {
		t.Fatal(err)
	}
	fresh := awaitARepeatStoredOnceForgotten(t, rig, sender, subject, key, first)
	fresh.requireHeld(t, "the repeat after the stream forgot the id", heldCopy(t, rig.harness.client, subject), false)
}

const forgottenIdWindow = 3 * time.Second

func awaitARepeatStoredOnceForgotten(t *testing.T, rig *senderLimitRig, sender, subject string, key map[string]any, first heldAnswer) heldAnswer {
	t.Helper()
	var fresh heldAnswer
	cutAt := time.Now()
	if !testwait.HeldBeforeGiveUp(t, func() bool {
		fresh = held(t, rig.publishFrom(t, sender, subject, key))
		return fresh.status == http.StatusOK && !fresh.Duplicate
	}) {
		window := "unreadable"
		if latest, infoErr := rig.harness.client.JS().StreamInfo(bus.Stream); infoErr == nil {
			window = latest.Config.Duplicates.String()
		} else {
			window = "unreadable: " + infoErr.Error()
		}
		t.Fatalf("a repeat was still not stored as a new copy %s after the duplicate window was cut to %s (the stream now reports %s): the last answer was %d, duplicate %t, %s; want a 200 that is no duplicate once the stream forgets the id",
			time.Since(cutAt).Round(time.Millisecond), forgottenIdWindow, window, fresh.status, fresh.Duplicate, fresh.raw)
	}
	if fresh.envelope.EventID == first.envelope.EventID {
		t.Fatalf("the repeat after the stream forgot the id answered the first copy's event %s, want its own", fresh.envelope.EventID)
	}
	return fresh
}

func cutTheDuplicateWindow(js natsgo.JetStreamContext, config natsgo.StreamConfig, window time.Duration) error {
	for _, step := range []time.Duration{window + time.Second, window} {
		config.Duplicates = step
		if _, err := js.UpdateStream(&config); err != nil {
			return fmt.Errorf("cut the stream's duplicate window to %s: %w", step, err)
		}
	}
	return nil
}

func TestAStoredDuplicateRefusesForgedFrames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, subject, data string }{
		{"agent_names_role", "notifications.agent.INFRA.ses_duplicate", `{"topic":"notifications.role.INFRA.reviewer","dedupe_key":"duplicate"}`},
		{"team_unreadable_role", "notifications.team.a", `{"topic":"notifications.team.b","role":7,"dedupe_key":"duplicate"}`},
		{"team_doubled_topic", "notifications.team.a", `{"topic":"notifications.team.a","Topic":"notifications.role.INFRA.reviewer","dedupe_key":"duplicate"}`},
		{"team_doubled_dedupe_key", "notifications.team.a", `{"topic":"notifications.team.a","dedupe_key":"another","dedupe_key":"duplicate"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			reader := &standInReader{stored: &bus.StoredMessage{Subject: row.subject, Sequence: 7, Data: []byte(row.data)}}
			held, _, err := storedCopy(t.Context(), reader, row.subject, contracts.Envelope{DedupeKey: "duplicate"}, 7)
			if !errors.Is(err, errStoredCopyUnread) || !strings.Contains(err.Error(), "forged_topic") || held.DedupeKey != "" {
				t.Fatalf("stored duplicate door: got %+v, %v; want errStoredCopyUnread naming forged_topic and no envelope", held, err)
			}
		})
	}
}
