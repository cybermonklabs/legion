package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
)

func TestIntakeResendHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args := []string{"intake", "resend", "--help"}
	if code := run(t.Context(), args, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 0 {
		t.Fatalf("resend --help exited %d, want 0", code)
	}
	if stdout.Len() != 0 || stderr.Len() == 0 {
		t.Errorf("resend --help printed stdout %q and stderr %q", &stdout, &stderr)
	}
}

func TestIntakeResendRequiresQueueSettings(t *testing.T) {
	t.Setenv("ENVOY_INTAKE_FAILED", "")
	t.Setenv("ENVOY_INTAKE_QUEUE_CI", "")
	t.Setenv("ENVOY_INTAKE_QUEUE_OTHER", "")
	var stdout, stderr bytes.Buffer
	args := []string{"intake", "resend"}
	code := run(t.Context(), args, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t))
	if code != 2 || !strings.Contains(stderr.String(), "ENVOY_INTAKE_FAILED is required") {
		t.Fatalf("resend with missing settings returned %d and stderr %q", code, stderr.String())
	}
}

func TestIntakeResendMovesDelivery(t *testing.T) {
	for _, tc := range []struct {
		event string
		lane  int
	}{
		{event: "status", lane: 1},
		{event: "push", lane: 2},
	} {
		t.Run(tc.event, func(t *testing.T) {
			item := resendFixture(t, tc.event, time.Now().Add(-time.Hour))
			originalData := bytes.Clone(item.message.Data)
			originalAttrs := maps.Clone(item.message.Attributes)
			fixture := newResendInvocation(t)
			fixture.queues[0].batch = []queue.Taken{item}
			wrote := false
			fixture.queues[tc.lane].put = func(message delivery.Message) error {
				wrote = true
				if item.confirmed {
					t.Error("confirmed the failed delivery before the work queue accepted it")
				}
				want := maps.Clone(originalAttrs)
				delete(want, "failure")
				generation := message.Attributes["retry_generation"]
				if generation == "" {
					t.Error("the work delivery has no resend retry generation")
				}
				want["retry_generation"] = generation
				if !bytes.Equal(message.Data, originalData) || !maps.Equal(message.Attributes, want) {
					t.Error("the work delivery changed beyond replacing the failure reason with a retry generation")
				}
				return nil
			}

			if code := fixture.run("--limit", "1"); code != 0 {
				t.Fatalf("resend exited %d, stderr %q", code, &fixture.stderr)
			}
			if !wrote || !item.confirmed || item.pause != 0 || !maps.Equal(item.message.Attributes, originalAttrs) {
				t.Error("resend did not publish and confirm without changing the original")
			}
			if fixture.queues[0].limit != 1 {
				t.Errorf("took up to %d deliveries, want 1", fixture.queues[0].limit)
			}
			if out := fixture.stdout.String(); !strings.Contains(out, "delivery-example") || !strings.Contains(out, "http_422") {
				t.Errorf("output omitted delivery ID or reason: %q", out)
			}
			fixture.checkPrivateOutput(t, "private-body-marker")
		})
	}
}

func TestIntakeResendReplacesRetryGeneration(t *testing.T) {
	item := resendFixture(t, "push", time.Now())
	var previous string
	for range 2 {
		fixture := newResendInvocation(t)
		fixture.queues[0].batch = []queue.Taken{item}
		var work delivery.Message
		fixture.queues[2].put = func(message delivery.Message) error {
			work = message
			return nil
		}
		if code := fixture.run(); code != 0 || !item.confirmed {
			t.Fatalf("resend exited %d, confirmed %t, stderr %q", code, item.confirmed, &fixture.stderr)
		}
		generation := work.Attributes["retry_generation"]
		if generation == "" || generation == previous {
			t.Fatalf("resend reused the prior retry generation %q", previous)
		}
		previous = generation
		work.Attributes["failure"] = "retry_time_exceeded"
		item = &resendTaken{message: work}
	}
}

func TestIntakeResendWarnsBeforeSendingOldDelivery(t *testing.T) {
	item := resendFixture(t, "push", time.Now().Add(-73*time.Hour))
	fixture := newResendInvocation(t)
	fixture.queues[0].batch = []queue.Taken{item}
	fixture.queues[2].put = func(delivery.Message) error {
		out := fixture.stderr.String()
		if !strings.Contains(out, "72 hours") || !strings.Contains(out, "an agent may receive it again") {
			t.Errorf("old delivery warning had not been printed at Put: %q", out)
		}
		return nil
	}

	if code := fixture.run(); code != 0 || !item.confirmed {
		t.Fatalf("old delivery was not resent, exit %d, stderr %q", code, &fixture.stderr)
	}
}

func TestIntakeResendKeepsDeliveryWhenWriteFails(t *testing.T) {
	item := resendFixture(t, "status", time.Now())
	item.message.Attributes["failure"] = "private-marker"
	fixture := newResendInvocation(t)
	fixture.queues[0].batch = []queue.Taken{item}
	fixture.queues[1].put = func(delivery.Message) error { return errors.New("SDK: private-marker") }

	if code := fixture.run(); code != 1 || item.confirmed || item.pause != 10*time.Minute {
		t.Fatalf("failed write returned %d, confirmed %t, gave back for %v", code, item.confirmed, item.pause)
	}
	if item.message.Attributes["failure"] != "private-marker" {
		t.Error("failed write changed the original failure attribute")
	}
	if out := fixture.stdout.String(); !strings.Contains(out, "delivery-example") || !strings.Contains(out, "(failure unknown)") {
		t.Errorf("output omitted the delivery ID or the unknown reason: %q", out)
	}
	fixture.checkPrivateOutput(t, "private-marker")
}

func TestIntakeResendReportsAnUnconfirmedWrite(t *testing.T) {
	item := resendFixture(t, "push", time.Now())
	item.confirmErr = errors.New("SDK: private-marker")
	fixture := newResendInvocation(t)
	fixture.queues[0].batch = []queue.Taken{item}
	fixture.queues[2].put = func(delivery.Message) error { return nil }

	if code := fixture.run(); code != 1 || item.confirmed || item.pause != 10*time.Minute {
		t.Fatalf("failed confirmation returned %d, confirmed %t, gave back for %v", code, item.confirmed, item.pause)
	}
	if !strings.Contains(fixture.stderr.String(), "could not confirm") {
		t.Errorf("output omitted the confirmation failure: %q", &fixture.stderr)
	}
	fixture.checkPrivateOutput(t, "private-marker")
}

func TestIntakeResendKeepsUnreadableDeliveryWhileSendingNext(t *testing.T) {
	bad := &resendTaken{message: delivery.Message{
		Data:       []byte("private-body-marker"),
		Attributes: map[string]string{"id": "private-metadata-marker", "failure": "private-metadata-marker", "route": "github", "received": time.Now().Format(time.RFC3339Nano)},
	}}
	good := resendFixture(t, "push", time.Now())
	fixture := newResendInvocation(t)
	fixture.queues[0].batch = []queue.Taken{bad, good}
	fixture.queues[2].put = func(delivery.Message) error {
		if bad.pause != 10*time.Minute {
			t.Error("unreadable delivery was not delayed before sending the next one")
		}
		return nil
	}

	if code := fixture.run(); code != 1 || bad.confirmed || !good.confirmed {
		t.Fatalf("resend exited %d, confirmed unreadable %t and readable %t", code, bad.confirmed, good.confirmed)
	}
	if !strings.Contains(fixture.stderr.String(), "unreadable delivery") {
		t.Errorf("unreadable delivery was not reported: %q", &fixture.stderr)
	}
	fixture.checkPrivateOutput(t, "private-body-marker", "private-metadata-marker")
}

func TestIntakeResendKeepsDeliveriesOnReadError(t *testing.T) {
	item := resendFixture(t, "status", time.Now())
	fixture := newResendInvocation(t)
	fixture.queues[0].batch = []queue.Taken{item}
	fixture.queues[0].takeErr = errors.New("SDK: private-marker")

	if code := fixture.run(); code != 1 || item.confirmed || item.pause != 10*time.Minute {
		t.Fatalf("failed pull returned %d, confirmed %t, gave back for %v", code, item.confirmed, item.pause)
	}
	fixture.checkPrivateOutput(t, "private-marker")
}

func TestIntakeResendDistinguishesEmptyQueueFromReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		cancel bool
		want   string
	}{
		{name: "empty"},
		{name: "timeout", err: errors.Join(errors.New("SDK: private-marker"), context.DeadlineExceeded), want: "timed out"},
		{name: "canceled", cancel: true, want: "canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			fixture := newResendInvocation(t)
			fixture.queues[0].batch = []queue.Taken{}
			fixture.queues[0].takeErr = tc.err
			code := resendBatch(ctx, fixture.queues[0], nil, 1, &fixture.stdout, &fixture.stderr, nil)
			if tc.want == "" {
				if code != 0 || fixture.stdout.String() != "Resent 0 of 0 failed deliveries.\n" || fixture.stderr.Len() != 0 {
					t.Fatalf("empty queue: exit %d, stdout %q, stderr %q", code, &fixture.stdout, &fixture.stderr)
				}
			} else if code != 1 || fixture.stdout.Len() != 0 || !strings.Contains(fixture.stderr.String(), tc.want) {
				t.Fatalf("failed queue read: exit %d, stdout %q, stderr %q", code, &fixture.stdout, &fixture.stderr)
			}
			fixture.checkPrivateOutput(t, "private-marker")
		})
	}
}

func resendFixture(t *testing.T, event string, received time.Time) *resendTaken {
	t.Helper()
	body := []byte("{\"text\":\"private-body-marker\"}\n")
	stored := delivery.Stored{
		Route:    delivery.GitHub,
		Header:   http.Header{"X-Github-Event": {event}, "X-Github-Delivery": {"delivery-example"}},
		Body:     body,
		Received: received,
	}
	message := stored.Message()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	writer.ModTime = time.Unix(123, 0)
	if _, err := writer.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	message.Data = compressed.Bytes()
	message.Attributes["failure"] = "http_422"
	return &resendTaken{message: message}
}

type resendInvocation struct {
	t      *testing.T
	stdout bytes.Buffer
	stderr bytes.Buffer
	queues [3]*resendTestQueue
}

func newResendInvocation(t *testing.T) *resendInvocation {
	t.Helper()
	t.Setenv("ENVOY_INTAKE_FAILED", "pubsub://test-project/failed")
	t.Setenv("ENVOY_INTAKE_QUEUE_CI", "pubsub://test-project/ci")
	t.Setenv("ENVOY_INTAKE_QUEUE_OTHER", "pubsub://test-project/other")
	return &resendInvocation{t: t, queues: [3]*resendTestQueue{{t: t}, {t: t}, {t: t}}}
}

func (f *resendInvocation) run(args ...string) int {
	opener := func(_ context.Context, address string) (queue.Queue, error) {
		switch address {
		case "pubsub://test-project/failed":
			return f.queues[0], nil
		case "pubsub://test-project/ci":
			return f.queues[1], nil
		case "pubsub://test-project/other":
			return f.queues[2], nil
		default:
			f.t.Fatalf("opened unexpected queue %q", address)
			return nil, nil
		}
	}
	code := runIntake(f.t.Context(), append([]string{"resend"}, args...), &f.stdout, &f.stderr, opener)
	for i, q := range f.queues {
		if !q.closed {
			f.t.Errorf("queue %d was not closed", i)
		}
	}
	return code
}

func (f *resendInvocation) checkPrivateOutput(t *testing.T, markers ...string) {
	t.Helper()
	for _, marker := range markers {
		if strings.Contains(f.stdout.String(), marker) || strings.Contains(f.stderr.String(), marker) {
			t.Error("resend printed private data")
		}
	}
}

type resendTestQueue struct {
	t       *testing.T
	batch   []queue.Taken
	put     func(delivery.Message) error
	takeErr error
	limit   int
	closed  bool
}

func (q *resendTestQueue) Put(_ context.Context, message delivery.Message) error {
	q.t.Helper()
	if q.put == nil {
		q.t.Fatal("published to an unexpected queue")
	}
	return q.put(message)
}

func (q *resendTestQueue) Take(_ context.Context, limit int) ([]queue.Taken, error) {
	q.t.Helper()
	if q.batch == nil || q.limit != 0 {
		q.t.Fatal("unexpected queue pull")
	}
	q.limit = limit
	return q.batch, q.takeErr
}

func (q *resendTestQueue) Close() error {
	q.closed = true
	return nil
}

type resendTaken struct {
	message    delivery.Message
	confirmErr error
	confirmed  bool
	pause      time.Duration
}

func (item *resendTaken) Message() delivery.Message  { return item.message }
func (item *resendTaken) Keep(context.Context) error { return nil }
func (item *resendTaken) Confirm(context.Context) error {
	item.confirmed = item.confirmErr == nil
	return item.confirmErr
}
func (item *resendTaken) GiveBack(_ context.Context, pause time.Duration) error {
	item.pause = pause
	return nil
}
