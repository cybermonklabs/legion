package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIntakeResendCountsOnlyItsWorkPublish(t *testing.T) {
	for _, row := range []struct {
		name       string
		reply      codes.Code
		operations []string
		oversized  bool
	}{
		{name: "written before failed queue acknowledgement refused", operations: []string{"store_started"}},
		{name: "definite rejection", reply: codes.PermissionDenied, operations: []string{"store_started", "not_stored"}},
		{name: "unknown outcome", reply: codes.Unavailable, operations: []string{"store_started"}},
		{name: "oversized before the wire call", oversized: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := resendFixture(t, "push", time.Now().Add(-time.Hour))
			item.confirmErr = errors.New("failed queue acknowledgement refused")
			var publishes atomic.Int32
			fixture := queuetest.NewPubSub(t, func(_ context.Context, operation, _ string) error {
				if operation == "Publish" {
					publishes.Add(1)
					return status.Error(row.reply, "publish answer")
				}
				return nil
			})
			ci, _ := fixture.Addresses(t, "ci")
			other, _ := fixture.Addresses(t, "other")
			const failed = "pubsub://intake-test/failed"
			t.Setenv("ENVOY_INTAKE_FAILED", failed)
			t.Setenv("ENVOY_INTAKE_QUEUE_CI", ci)
			t.Setenv("ENVOY_INTAKE_QUEUE_OTHER", other)
			t.Setenv("PUBSUB_EMULATOR_HOST", strings.TrimPrefix(fixture.Env()[0], "PUBSUB_EMULATOR_HOST="))
			if row.oversized {
				item.message.Attributes["extra"] = strings.Repeat("x", 2048)
			}
			source := &resendTestQueue{t: t, batch: []queue.Taken{item}}
			open := func(ctx context.Context, address string) (queue.Queue, error) {
				if address == failed {
					return source, nil
				}
				return queue.Open(ctx, address)
			}
			var stdout, stderr bytes.Buffer
			code := runIntake(t.Context(), []string{"resend"}, &stdout, &stderr, open)
			if code != 1 || item.confirmed || item.pause != 10*time.Minute {
				t.Fatalf("resend exited %d, confirmed %t, gave back for %v", code, item.confirmed, item.pause)
			}
			if row.oversized && !strings.Contains(stderr.String(), "could not verify a write to the other queue") {
				t.Fatalf("the oversized delivery must reach the publisher's local validation: %q", stderr.String())
			}
			lines := resendBacklogRecords(t, stdout.String())
			wantCalls := int32(1)
			if row.oversized {
				wantCalls = 0
			}
			if publishes.Load() != wantCalls || len(lines) != len(row.operations) {
				t.Fatalf("wire publishes = %d, records = %v, want %d publishes and operations %v", publishes.Load(), lines, wantCalls, row.operations)
			}
			for i, line := range lines {
				if line["operation"] != row.operations[i] || line["time"] != lines[0]["time"] {
					t.Errorf("record %d = %v, want operation %s at the start time", i, line, row.operations[i])
				}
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
