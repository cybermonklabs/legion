package bus

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	keeperGrantRefusedMsg = "envoy nats keeper may not raise a bucket under its grant; it asks again after the backoff"
	keeperGrantCoversMsg  = "envoy nats keeper's grant now covers a bucket the server refused it"
	keeperRaiseFailedMsg  = "envoy nats keeper could not raise a bucket"
	keeperRaisedMsg       = "envoy nats keeper raised a bucket"
)

func keeperTestClock() *steppedClock {
	return &steppedClock{now: time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)}
}

type answeringJetStream struct {
	nats.JetStreamContext
	mu        sync.Mutex
	copies    map[string]int
	readErr   map[string]error
	updateErr map[string]error
	reads     map[string]int
	updates   map[string]int
}

func newAnsweringJetStream() *answeringJetStream {
	return &answeringJetStream{copies: map[string]int{}, readErr: map[string]error{}, updateErr: map[string]error{},
		reads: map[string]int{}, updates: map[string]int{}}
}

func (js *answeringJetStream) info(stream string) *nats.StreamInfo {
	copies, set := js.copies[stream]
	if !set {
		copies = 3
	}
	return &nats.StreamInfo{Config: nats.StreamConfig{Name: stream, Replicas: copies}}
}

func (js *answeringJetStream) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.mu.Lock()
	defer js.mu.Unlock()
	js.reads[stream]++
	if err := js.readErr[stream]; err != nil {
		return nil, err
	}
	return js.info(stream), nil
}

func (js *answeringJetStream) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.mu.Lock()
	defer js.mu.Unlock()
	js.updates[cfg.Name]++
	if err := js.updateErr[cfg.Name]; err != nil {
		return nil, err
	}
	js.copies[cfg.Name] = cfg.Replicas
	return js.info(cfg.Name), nil
}

func (js *answeringJetStream) set(stream string, copies int, readErr, updateErr error) {
	js.mu.Lock()
	defer js.mu.Unlock()
	if copies > 0 {
		js.copies[stream] = copies
	}
	js.readErr[stream] = readErr
	js.updateErr[stream] = updateErr
}

func readRefusal(bucket string) error { return grantRefusalOf(openSubject(bucket)) }

func updateRefusal(bucket string) error { return grantRefusalOf(updateSubject(bucket)) }

func grantRefusalOf(subject string) error {
	return deniedPublishError(subject, fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject))
}

func uncertainRefusalOf(subject string) error {
	return &publishUncertain{subject: subject, violation: fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)}
}

var (
	notEnabledAnswer   = &nats.APIError{Code: 503, ErrorCode: 10039, Description: "jetstream not enabled for account"}
	insufficientAnswer = &nats.APIError{Code: 500, ErrorCode: nats.JSErrCodeInsufficientResourcesErr, Description: "insufficient resources"}
)

type keeperState struct {
	reads, updates                     int
	refusals, failures, covers, raises int
}

type keeperPassRow struct {
	t       *testing.T
	js      *answeringJetStream
	clock   *steppedClock
	logs    *capturedLogs
	stream  string
	buckets []string
	client  *Client
}

func newKeeperPassRow(t *testing.T, bucket string, buckets ...string) *keeperPassRow {
	t.Helper()
	clock, logs := keeperTestClock(), captureLogs()
	return &keeperPassRow{t: t, js: newAnsweringJetStream(), clock: clock, logs: logs, stream: "KV_" + bucket,
		buckets: buckets, client: &Client{name: "keeper-grant-test", stopCh: make(chan struct{}), reconnectErrClock: clock.Now, logger: logs.logger, keptBuckets: buckets}}
}

func (r *keeperPassRow) pass() {
	r.client.keepBuckets(r.t.Context(), r.js, r.buckets, 3)
}

func (r *keeperPassRow) reads(bucket string) int {
	r.js.mu.Lock()
	defer r.js.mu.Unlock()
	return r.js.reads["KV_"+bucket]
}

func (r *keeperPassRow) want(when string, want keeperState) {
	r.t.Helper()
	r.js.mu.Lock()
	got := keeperState{reads: r.js.reads[r.stream], updates: r.js.updates[r.stream]}
	r.js.mu.Unlock()
	count := func(message string) int { return len(r.logs.recordsWithMsg(r.t, message)) }
	got.refusals, got.failures = count(keeperGrantRefusedMsg), count(keeperRaiseFailedMsg)
	got.covers, got.raises = count(keeperGrantCoversMsg), count(keeperRaisedMsg)
	if got != want {
		r.t.Fatalf("%s: %+v, want %+v", when, got, want)
	}
}

func TestTheKeeperAsksABucketItsGrantRefusesOncePerBackoff(t *testing.T) {
	t.Parallel()
	const granted, refused = "envoy_granted", "envoy_refused"
	r := newKeeperPassRow(t, refused, granted, refused)
	r.js.set(r.stream, 0, readRefusal(refused), nil)

	for range 4 {
		r.pass()
	}
	r.want("over four passes", keeperState{reads: 1, refusals: 1})
	if got := r.reads(granted); got != 4 {
		t.Fatalf("reads of the granted bucket over four passes = %d, want 4: a refusal holds only its own bucket", got)
	}
	r.clock.Advance(CopiedBucketNoGrantBackoff - time.Nanosecond)
	r.pass()
	r.want("a nanosecond before the backoff passed", keeperState{reads: 1, refusals: 1})
	r.clock.Advance(time.Nanosecond)
	r.pass()
	r.want("once the backoff passed", keeperState{reads: 2, refusals: 1})
	r.pass()
	r.want("on the pass after the second refusal, which holds the bucket again", keeperState{reads: 2, refusals: 1})

	warning := r.logs.recordsWithMsg(t, keeperGrantRefusedMsg)[0]
	if warning["bucket"] != refused || warning["probe_again_in"] != CopiedBucketNoGrantBackoff.String() {
		t.Fatalf("the keeper's refusal line = %v, want it for %s, naming the next ask in %s", warning, refused, CopiedBucketNoGrantBackoff)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheKeeperLogsTheAskThatEndsABucketsBackoff(t *testing.T) {
	t.Parallel()
	const granted, refused = "envoy_granted", "envoy_refused"
	r := newKeeperPassRow(t, refused, granted, refused)

	r.js.set(r.stream, 0, readRefusal(refused), nil)
	r.pass()
	r.want("after the refusal", keeperState{reads: 1, refusals: 1})

	r.js.set(r.stream, 0, errors.New("nats: connection closed"), nil)
	r.clock.Advance(CopiedBucketNoGrantBackoff)
	r.pass()
	r.want("after a failure that is no answer, at the end of the backoff", keeperState{reads: 2, refusals: 1, failures: 1})
	if failure := r.logs.recordsWithMsg(t, keeperRaiseFailedMsg)[0]; failure["bucket"] != refused {
		t.Fatalf("the failure line = %v, want it for %s", failure, refused)
	}
	r.pass()
	r.want("on the pass after that failure", keeperState{reads: 3, refusals: 1, failures: 2})

	r.js.set(r.stream, 0, nil, nil)
	r.pass()
	r.want("after the answer", keeperState{reads: 4, refusals: 1, failures: 2, covers: 1})
	if covered := r.logs.recordsWithMsg(t, keeperGrantCoversMsg)[0]; covered["bucket"] != refused {
		t.Fatalf("the grant line = %v, want it for %s", covered, refused)
	}
	r.pass()
	r.want("on the pass after the answer", keeperState{reads: 5, refusals: 1, failures: 2, covers: 1})

	r.js.set(r.stream, 0, readRefusal(refused), nil)
	r.pass()
	r.want("after a refusal once more", keeperState{reads: 6, refusals: 2, failures: 2, covers: 1})
	r.pass()
	r.want("on the pass after that refusal", keeperState{reads: 6, refusals: 2, failures: 2, covers: 1})
	if got := r.reads(granted); got != 7 {
		t.Fatalf("reads of the granted bucket over seven passes = %d, want 7", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusalEndsAtAnyAnswerTheServerGivesTheRefusedRequest(t *testing.T) {
	t.Parallel()
	const refused = "envoy_refused"
	r := newKeeperPassRow(t, refused, refused)

	r.js.set(r.stream, 0, readRefusal(refused), nil)
	r.pass()
	r.want("after the read's refusal", keeperState{reads: 1, refusals: 1})
	r.js.set(r.stream, 0, nats.ErrStreamNotFound, nil)
	r.clock.Advance(CopiedBucketNoGrantBackoff)
	r.pass()
	r.want("after the answer that the bucket is not there", keeperState{reads: 2, refusals: 1, covers: 1})

	r.js.set(r.stream, 0, readRefusal(refused), nil)
	r.pass()
	r.want("after the read's refusal again", keeperState{reads: 3, refusals: 2, covers: 1})
	r.js.set(r.stream, 0, notEnabledAnswer, nil)
	r.clock.Advance(CopiedBucketNoGrantBackoff)
	r.pass()
	r.want("after an API error to the read", keeperState{reads: 4, refusals: 2, failures: 1, covers: 2})

	r.js.set(r.stream, 1, nil, updateRefusal(refused))
	r.pass()
	r.want("after the update's refusal", keeperState{reads: 5, updates: 1, refusals: 3, failures: 1, covers: 2})
	if text, _ := r.logs.recordsWithMsg(t, keeperGrantRefusedMsg)[2]["error"].(string); !strings.Contains(text, updateSubject(refused)) {
		t.Fatalf("the third refusal line names %q, want the update %s", text, updateSubject(refused))
	}
	r.js.set(r.stream, 0, nil, insufficientAnswer)
	r.clock.Advance(CopiedBucketNoGrantBackoff)
	r.pass()
	r.want("after an API error to the update", keeperState{reads: 6, updates: 2, refusals: 3, failures: 2, covers: 3})

	r.js.set(r.stream, 0, nil, updateRefusal(refused))
	r.pass()
	r.want("after the update's refusal again", keeperState{reads: 7, updates: 3, refusals: 4, failures: 2, covers: 3})
	r.js.set(r.stream, 0, readRefusal(refused), updateRefusal(refused))
	r.clock.Advance(CopiedBucketNoGrantBackoff)
	r.pass()
	r.want("after the read's refusal while the update's episode runs", keeperState{reads: 8, updates: 3, refusals: 5, failures: 2, covers: 3})
	if text, _ := r.logs.recordsWithMsg(t, keeperGrantRefusedMsg)[4]["error"].(string); !strings.Contains(text, openSubject(refused)) {
		t.Fatalf("the fifth refusal line names %q, want the read %s", text, openSubject(refused))
	}
}

func TestAnUpdateRefusalEndsOnlyAtAnAnsweredUpdate(t *testing.T) {
	t.Parallel()
	const granted, refused = "envoy_granted", "envoy_refused"
	r := newKeeperPassRow(t, refused, granted, refused)

	r.js.set(r.stream, 1, nil, updateRefusal(refused))
	r.pass()
	r.want("after the update's refusal", keeperState{reads: 1, updates: 1, refusals: 1})
	r.pass()
	r.want("on the pass after it, inside the backoff", keeperState{reads: 1, updates: 1, refusals: 1})

	r.js.set(r.stream, 3, nil, updateRefusal(refused))
	r.clock.Advance(CopiedBucketNoGrantBackoff)
	r.pass()
	r.want("after the operator's raise", keeperState{reads: 2, updates: 1, refusals: 1})
	r.pass()
	r.want("on the pass after the operator's raise", keeperState{reads: 3, updates: 1, refusals: 1})

	r.js.set(r.stream, 0, nats.ErrStreamNotFound, updateRefusal(refused))
	r.pass()
	r.want("after an answer that the bucket is not there", keeperState{reads: 4, updates: 1, refusals: 1})

	r.js.set(r.stream, 1, nil, updateRefusal(refused))
	r.pass()
	r.want("after the bucket was lowered again", keeperState{reads: 5, updates: 2, refusals: 1})
	r.pass()
	r.want("on the pass after that refusal", keeperState{reads: 5, updates: 2, refusals: 1})

	r.js.set(r.stream, 0, nil, nil)
	r.clock.Advance(CopiedBucketNoGrantBackoff)
	r.pass()
	r.want("after the update the server answered", keeperState{reads: 6, updates: 3, refusals: 1, covers: 1, raises: 1})
	if raised := r.logs.recordsWithMsg(t, keeperRaisedMsg)[0]; raised["bucket"] != refused || raised["replicas"] != "1 -> 3" {
		t.Fatalf("the raise line = %v, want %s raised 1 -> 3", raised, refused)
	}
	r.pass()
	r.want("on the pass after the raise", keeperState{reads: 7, updates: 3, refusals: 1, covers: 1, raises: 1})
	if got := r.reads(granted); got != 9 {
		t.Fatalf("reads of the granted bucket over nine passes = %d, want 9", got)
	}
}

func TestAnUncertainRefusalOfABucketsReadStartsNoKeeperBackoff(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_uncertain"
	for _, row := range []struct {
		name      string
		refusal   error
		want      keeperState
		backedOff bool
	}{
		{"control: a refusal only the read could have drawn", readRefusal(bucket), keeperState{reads: 1, refusals: 1}, true},
		{"a refusal another send could have drawn as well", uncertainRefusalOf(openSubject(bucket)), keeperState{reads: 4, failures: 4}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newKeeperPassRow(t, bucket, bucket)
			r.js.set(r.stream, 0, row.refusal, nil)
			for range 4 {
				r.pass()
			}
			r.want("over four passes", row.want)
			if wait := r.client.bucketGrantWait(bucketRequestKey{bucket, bucketStreamInfo}); (wait > 0) != row.backedOff {
				t.Fatalf("the backoff of the bucket's read after four passes = %s, want one: %t", wait, row.backedOff)
			}
		})
	}
}
