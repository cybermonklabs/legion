package main

import (
	"bytes"
	"context"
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

func TestIntakeResendUsesTheNativeWorkPublishResult(t *testing.T) {
	for _, row := range []struct {
		name      string
		reply     codes.Code
		oversized bool
	}{
		{name: "written before failed queue acknowledgement refused"},
		{name: "definite rejection", reply: codes.PermissionDenied},
		{name: "unknown outcome", reply: codes.Unavailable},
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
			wantError := "could not verify a write to the other queue"
			if row.reply == codes.OK && !row.oversized {
				wantError = "written to the other queue but could not confirm it in the failed queue"
			}
			if !strings.Contains(stderr.String(), wantError) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), wantError)
			}
			wantCalls := int32(1)
			if row.oversized {
				wantCalls = 0
			}
			if publishes.Load() != wantCalls {
				t.Fatalf("wire publishes = %d, want %d", publishes.Load(), wantCalls)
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
		}, 1, io.Discard, &stderr)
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
