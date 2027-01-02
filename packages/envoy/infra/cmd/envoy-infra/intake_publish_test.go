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

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/queue/queuetest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIntakeResendUsesTheNativeWorkPublishResult(t *testing.T) {
	for _, row := range []struct {
		name            string
		reply           codes.Code
		oversized       bool
		wantPublishes   int32
		wantAckAttempts int
	}{
		{name: "written before failed queue acknowledgement refused", wantPublishes: 1, wantAckAttempts: 1},
		{name: "definite rejection", reply: codes.PermissionDenied, wantPublishes: 1, wantAckAttempts: 0},
		{name: "unknown outcome", reply: codes.Unavailable, wantPublishes: 1, wantAckAttempts: 0},
		{name: "oversized before the wire call", oversized: true, wantPublishes: 0, wantAckAttempts: 0},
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
			work := &resendObservedPublish{}
			taken := &resendObservedAcknowledgement{Taken: item, work: work}
			source := &resendTestQueue{t: t, batch: []queue.Taken{taken}}
			open := func(ctx context.Context, address string) (queue.Queue, error) {
				if address == failed {
					return source, nil
				}
				q, err := queue.Open(ctx, address)
				if err != nil || address != other {
					return q, err
				}
				work.Queue = q
				work.Closer = q.(io.Closer)
				return work, nil
			}
			var stdout, stderr bytes.Buffer
			code := runIntake(t.Context(), []string{"resend"}, &stdout, &stderr, open)
			if code != 1 || item.confirmed || item.pause != 10*time.Minute {
				t.Fatalf("resend exited %d, confirmed %t, gave back for %v", code, item.confirmed, item.pause)
			}
			if taken.attempts != row.wantAckAttempts {
				t.Fatalf("failed-queue acknowledgment attempts = %d, want %d", taken.attempts, row.wantAckAttempts)
			}
			if taken.beforeWorkWrite {
				t.Error("attempted failed-queue acknowledgment before the work publish was confirmed")
			}
			if got := publishes.Load(); got != row.wantPublishes {
				t.Errorf("wire publishes = %d, want %d", got, row.wantPublishes)
			}
			if !strings.Contains(stderr.String(), `"delivery-example"`) {
				t.Errorf("stderr = %q, want delivery ID %q", &stderr, "delivery-example")
			}
			if !strings.Contains(stdout.String(), " http_422)") {
				t.Errorf("stdout = %q, want failure reason %q", &stdout, "http_422")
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

type resendObservedPublish struct {
	queue.Queue
	io.Closer
	written bool
}

func (q *resendObservedPublish) Put(ctx context.Context, message delivery.Message) error {
	err := q.Queue.Put(ctx, message)
	if err == nil {
		q.written = true
	}
	return err
}

type resendObservedAcknowledgement struct {
	queue.Taken
	work            *resendObservedPublish
	attempts        int
	beforeWorkWrite bool
}

func (item *resendObservedAcknowledgement) Confirm(ctx context.Context) error {
	item.attempts++
	if !item.work.written {
		item.beforeWorkWrite = true
	}
	return item.Taken.Confirm(ctx)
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
