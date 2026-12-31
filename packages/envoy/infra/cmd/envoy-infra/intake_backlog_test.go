package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
)

func TestIntakeResendCountsOnlyItsWorkPublish(t *testing.T) {
	for _, row := range []struct {
		name       string
		publishErr error
		correct    bool
	}{
		{name: "written before failed queue acknowledgement refused"},
		{name: "definite rejection", publishErr: queue.ErrTooLarge, correct: true},
		{name: "unknown outcome", publishErr: errors.New("transport lost the reply")},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := resendFixture(t, "push", time.Now().Add(-time.Hour))
			item.confirmErr = errors.New("failed queue acknowledgement refused")
			fixture := newResendInvocation(t)
			fixture.queues[0].batch = []queue.Taken{item}
			fixture.queues[2].put = func(delivery.Message) error {
				lines := resendBacklogRecords(t, fixture.stdout.String())
				if len(lines) != 1 || lines[0]["operation"] != "store_started" {
					t.Errorf("records before work publish = %v, want one start", lines)
				}
				return row.publishErr
			}
			if code := fixture.run(); code != 1 || item.confirmed || item.pause != 10*time.Minute {
				t.Fatalf("resend exited %d, confirmed %t, gave back for %v", code, item.confirmed, item.pause)
			}
			lines := resendBacklogRecords(t, fixture.stdout.String())
			if row.correct {
				if len(lines) != 2 || lines[1]["operation"] != "not_stored" || lines[1]["time"] != lines[0]["time"] {
					t.Fatalf("records = %v, want one correction at the start time", lines)
				}
			} else if len(lines) != 1 {
				t.Fatalf("records = %v, want only one start", lines)
			}
			for _, line := range lines {
				if len(line) != 5 || line["lane"] != "other" || line["producer"] != "resend" {
					t.Errorf("record has wrong producer, lane or attributes: %v", line)
				}
				if _, err := time.Parse(time.RFC3339Nano, line["time"]); err != nil || !strings.HasSuffix(line["time"], "Z") {
					t.Errorf("record needs a UTC timestamp: %v", line)
				}
			}
		})
	}
}

func TestIntakeResendCanAcknowledgeAfterALateWorkPublish(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		item := resendFixture(t, "push", time.Now())
		failed := &resendTestQueue{t: t, batch: []queue.Taken{resendDelayedAcknowledgement{item}}}
		work := &resendTestQueue{t: t, put: func(delivery.Message) error { return nil }}
		var stderr bytes.Buffer
		exit := resendBatch(t.Context(), failed, map[delivery.Lane]queue.Queue{
			delivery.LaneOther: resendLatePublish{work},
		}, 1, io.Discard, &stderr, nil)
		if exit != 0 || !item.confirmed || item.pause != 0 {
			t.Fatalf("confirmed publish lost its acknowledgement budget: exit %d, confirmed %t, pause %v, stderr %q", exit, item.confirmed, item.pause, &stderr)
		}
	})
}

type resendLatePublish struct{ queue.Queue }

func (q resendLatePublish) Put(ctx context.Context, message delivery.Message) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New("test publish has no deadline")
	}
	time.Sleep(time.Until(deadline) - time.Millisecond)
	return q.Queue.Put(ctx, message)
}

type resendDelayedAcknowledgement struct{ queue.Taken }

func (item resendDelayedAcknowledgement) Confirm(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Millisecond):
		return item.Taken.Confirm(ctx)
	}
}

func resendBacklogRecords(t *testing.T, output string) []map[string]string {
	t.Helper()
	var lines []map[string]string
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, `"msg":"intake backlog count"`) {
			continue
		}
		var record map[string]string
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, record)
	}
	return lines
}
