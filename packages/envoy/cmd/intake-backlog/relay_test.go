package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/api/monitoring/v3"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"
)

func TestRelayAcknowledgesRawOnlyAfterEveryOutputBatchIsConfirmed(t *testing.T) {
	const raw = "projects/example-one/subscriptions/raw-counts"
	const output = "projects/example-one/topics/evaluator-batches"
	var requests, acknowledgments atomic.Int32
	original := epoch.Add(2 * time.Second)
	published := epoch.Add(4 * time.Second)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/" + output + ":publish":
			var request pubsub.PublishRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if len(request.Messages) != 2 {
				t.Errorf("21 inputs yielded %d batches instead of two", len(request.Messages))
			}
			var sizes []int
			memberNumber := 0
			for _, message := range request.Messages {
				encoded, err := base64.StdEncoding.DecodeString(message.Data)
				if err != nil {
					t.Error(err)
					continue
				}
				var envelope struct {
					Members []struct {
						At        int64 `json:"at"`
						Published int64 `json:"published"`
						Op        int   `json:"op"`
					} `json:"members"`
				}
				if err := json.Unmarshal(encoded, &envelope); err != nil {
					t.Error(err)
					continue
				}
				sizes = append(sizes, len(envelope.Members))
				for _, member := range envelope.Members {
					if member.At != original.UnixNano() || member.Published != published.UnixNano() || member.Op != memberNumber%3+1 {
						t.Errorf("changed original event time, publication time, or operation: %+v", member)
					}
					memberNumber++
				}
			}
			if !slices.Equal(sizes, []int{20, 1}) {
				t.Errorf("forwarded sizes = %v", sizes)
			}
			if requests.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"messageIds":["only-one-confirmed"]}`)
			} else {
				_, _ = io.WriteString(w, `{"messageIds":["first-batch","second-batch"]}`)
			}
		case "/v1/" + raw + ":acknowledge":
			var request pubsub.AcknowledgeRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.AckIds) != 21 || request.AckIds[20] != "raw-20" || requests.Load() != 2 {
				t.Errorf("acknowledged before complete publication or wrong inputs: %+v, err %v", request, err)
			}
			acknowledgments.Add(1)
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer broker.Close()
	client, err := pubsub.NewService(t.Context(), option.WithEndpoint(broker.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	source := countSubscription{service: client, project: "example-one", name: raw}
	pending := make([]delivery, 0, 21)
	for i := range 21 {
		op := operation(i%3 + 1)
		event := &countEvent{Lane: other, journalEntry: journalEntry{At: original.UnixNano(), ID: identity(fmt.Sprintf("physical-%d", i)), Op: op}}
		pending = append(pending, delivery{ackID: fmt.Sprintf("raw-%d", i), event: event, published: published})
	}
	if err := forwardCounts(t.Context(), source, output, pending, epoch.Add(6*time.Second)); err == nil || acknowledgments.Load() != 0 {
		t.Fatalf("partial provider confirmation acknowledged raw deliveries: %v", err)
	}
	if err := forwardCounts(t.Context(), source, output, pending, epoch.Add(6*time.Second)); err != nil || acknowledgments.Load() != 1 {
		t.Fatalf("complete provider confirmation did not settle original deliveries: %v", err)
	}
}

func TestRelayedCountsDeduplicateAfterDurableRestartAcrossBatchBoundaries(t *testing.T) {
	at := epoch.Add(2 * time.Second).UnixNano()
	published := epoch.Add(3 * time.Second).UnixNano()
	const leader = "AQAAAAAAAAAAAAAAAAAAAA"
	const follower = "AgAAAAAAAAAAAAAAAAAAAA"
	const released = "AwAAAAAAAAAAAAAAAAAAAA"
	member := func(id string, operation int) string {
		return fmt.Sprintf(`{"id":%q,"lane":1,"op":%d,"at":%d,"published":%d}`, id, operation, at, published)
	}
	batch := func(observed time.Time, members ...string) string {
		return fmt.Sprintf(`{"version":1,"observed_at":%d,"members":[%s]}`, observed.UnixNano(), strings.Join(members, ","))
	}
	store := &memoryCheckpoint{generation: 3}
	var afterAck []int64
	newWorker := func(state checkpoint, generation int64) evaluator {
		return evaluator{store: store, generation: generation, state: state,
			emit: func(reading) error { return nil }, ack: func(_ctx context.Context, ids []string) error {
				if len(ids) != 1 || ids[0] == "" {
					t.Errorf("acknowledged %v instead of one downstream batch", ids)
				}
				saved, err := decodeCheckpoint(store.body, epoch)
				if err != nil {
					return err
				}
				afterAck = append(afterAck, saved.Lanes[other].estimate(saved.Last, 20).count)
				return nil
			}}
	}
	now := epoch.Add(10 * time.Second)
	worker := newWorker(newCheckpoint(epoch), 3)
	one := readRelayBatch([]byte(batch(now, member(leader, 1), member(follower, 1))))
	if err := worker.commit(t.Context(), now, []delivery{{ackID: "first-batch", batch: one}}, nil); err != nil {
		t.Fatal(err)
	}
	state, err := decodeCheckpoint(store.body, epoch)
	if err != nil {
		t.Fatal(err)
	}
	worker = newWorker(state, store.generation)
	now = now.Add(10 * time.Second)
	replayed := readRelayBatch([]byte(batch(now, member(leader, 1), member(released, 2))))
	if err := worker.commit(t.Context(), now, []delivery{{ackID: "regrouped-batch", batch: replayed}}, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(afterAck, []int64{2, 1}) || len(worker.state.Lanes[other].Journal) != 3 {
		t.Fatalf("changed batch boundaries produced durable counts %v and %d distinct entries", afterAck, len(worker.state.Lanes[other].Journal))
	}
}

func TestSustainedLateRelayMembersStillOpenBacklog(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delay     time.Duration
		batchHeld bool
	}{
		{"raw 46 seconds", 46 * time.Second, false},
		{"raw 75 seconds", 75 * time.Second, false},
		{"raw 100 seconds", 100 * time.Second, false},
		{"batch 75 seconds", 75 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delay := tc.delay
			crossed := epoch.Add(2 * time.Minute)
			var result reading
			worker := evaluator{
				state: newCheckpoint(epoch), store: &memoryCheckpoint{generation: 1}, generation: 1,
				ack: func(context.Context, []string) error { return nil },
				emit: func(r reading) error {
					if r.Lane == "other" {
						result = r
					} else if r.State != "closed" {
						t.Errorf("other-lane backlog affected CI: %+v", r)
					}
					return nil
				},
			}
			last := crossed.Add(455 * time.Second)
			for now := crossed.Add(delay); !now.After(last); now = now.Add(10 * time.Second) {
				at := now.Add(-delay)
				observed := now
				if tc.batchHeld {
					observed = at
				}
				batch := &countBatch{observed: observed}
				pending := []delivery{{ackID: "progress", batch: batch}}
				if at.Equal(crossed) {
					for index, count := range []int{20, 1} {
						first := &countBatch{observed: observed}
						for i := range count {
							start := event(fmt.Sprintf("waiting-%d-%d", index, i), crossed, storeStarted)
							first.members = append(first.members, countMember{event: &start, published: crossed})
						}
						pending = append(pending, delivery{ackID: fmt.Sprint(index), batch: first})
					}
				}
				id := fmt.Sprint(at.UnixNano())
				start, ack := event(id+"-start", at, storeStarted), event(id+"-ack", at, acknowledged)
				batch.members = append(batch.members, countMember{event: &start, published: at}, countMember{event: &ack, published: at})
				if err := worker.commit(t.Context(), now, pending, nil); err != nil {
					t.Fatal(err)
				}
				if now.Before(crossed.Add(5*time.Minute)) && result.State != "closed" {
					t.Fatalf("opened before five minutes at %s: %+v", now.Sub(crossed), result)
				}
			}
			if result.State != "open" || result.Count != 21 {
				t.Fatalf("no committed lane opening within its budget at %s count lag: %+v", delay, result)
			}
		})
	}
}

func TestLateRelayDipRestartsBacklogDwell(t *testing.T) {
	state := newCheckpoint(epoch)
	first := epoch.Add(10 * time.Second)
	applyAt(t, &state, first, starts(21, first)...)
	dip, second := first.Add(290*time.Second), first.Add(300*time.Second)
	var result reading
	worker := evaluator{
		state: state, store: &memoryCheckpoint{generation: 1}, generation: 1,
		ack: func(context.Context, []string) error { return nil },
		emit: func(r reading) error {
			if r.Lane == "other" {
				result = r
			}
			return nil
		},
	}
	const delay = 75 * time.Second
	for now := first.Add(delay); !now.After(second.Add(455 * time.Second)); now = now.Add(10 * time.Second) {
		at := now.Add(-delay)
		id := fmt.Sprint(at.UnixNano())
		start, correction := event(id+"-start", at, storeStarted), event(id+"-correction", at, notStored)
		batch := &countBatch{observed: now, members: []countMember{
			{event: &start, published: at}, {event: &correction, published: at},
		}}
		switch at {
		case dip:
			ack := event("dip", at, acknowledged)
			batch.members = append(batch.members, countMember{event: &ack, published: at})
		case second:
			rise := event("second-crossing", at, storeStarted)
			batch.members = append(batch.members, countMember{event: &rise, published: at})
		}
		if err := worker.commit(t.Context(), now, []delivery{{ackID: id, batch: batch}}, nil); err != nil {
			t.Fatal(err)
		}
		if result.Transport != "" {
			t.Fatalf("the delayed but complete count stream reported transport loss: %+v", result)
		}
		if now.Before(second.Add(5*time.Minute)) && result.State != "closed" {
			t.Fatalf("unsettled acknowledgment concealed the brief return to threshold at %s: %+v", now.Sub(first), result)
		}
	}
	if result.State != "open" || result.Count != 21 {
		t.Fatalf("the second breach did not open after its own dwell: %+v", result)
	}
}

func TestRejectedRelayMemberReportsUntrustedTransportUntilNativeRecovery(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	var result reading
	store := &memoryCheckpoint{generation: 1}
	worker := evaluator{
		state: state, store: store, generation: 1,
		ack: func(context.Context, []string) error { return nil },
		emit: func(r reading) error {
			if r.Lane == "other" {
				result = r
			}
			return nil
		},
	}
	report := func(now time.Time, members []countMember, native *nativeRead) map[string]any {
		t.Helper()
		pending := []delivery{{ackID: "batch", batch: &countBatch{observed: now, members: members}}}
		if err := worker.commit(t.Context(), now, pending, native); err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(wire, &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}

	beforeReject := epoch.Add(4*time.Minute - time.Second)
	if fields := report(beforeReject, nil, nil); fields["transport"] == "untrusted" || result.State != "closed" || result.Measurement != "unreconciled" {
		t.Fatalf("an ordinary unreconciled lane reported lost transport: %v", fields)
	}
	rejectedAt := epoch.Add(4 * time.Minute)
	batch := readRelayBatch(relayWireBatch(nanos(rejectedAt), fmt.Sprintf(`{"published":%d}`, rejectedAt.UnixNano())))
	if batch == nil || len(batch.members) != 1 || batch.members[0].event != nil {
		t.Fatal("expected exactly one rejected member in a live relay batch")
	}
	if fields := report(rejectedAt, batch.members, nil); fields["transport"] != "untrusted" || result.State != "closed" || result.Count != 21 {
		t.Errorf("rejected member failed to report the loss of measurement for the blind page: %v", fields)
	}
	saved, err := decodeCheckpoint(store.body, epoch)
	if err != nil {
		t.Fatal(err)
	}
	worker.state = saved
	ackAt := epoch.Add(6*time.Minute + time.Second)
	ack := event("drained", ackAt, acknowledged)
	if fields := report(ackAt, []countMember{{event: &ack, published: ackAt}}, nil); fields["transport"] != "untrusted" || result.State != "closed" || result.Count != 20 {
		t.Errorf("restart and a low count hid untrusted transport before a covering native point: %v", fields)
	}
	cut := epoch.Add(7 * time.Minute)
	series := fixture(20, cut, new(int64(0)), new(int64(1)))
	for at := epoch.Add(time.Minute); at.Before(cut); at = at.Add(time.Minute) {
		series.published[at], series.acknowledged[at] = 0, 0
	}
	series.published[epoch.Add(time.Minute)] = 21
	var native nativeRead
	native.samples[other] = series
	if fields := report(cut.Add(3*time.Minute), nil, &native); fields["transport"] == "untrusted" || result.State != "closed" || result.Measurement != "current" {
		t.Errorf("covering native recovery did not restore a trusted, drained lane: %v", fields)
	}
}

func TestEvaluatorPreservesOpenIncidentWhenRelayProgressExpires(t *testing.T) {
	state := newCheckpoint(epoch)
	now := epoch.Add(time.Minute)
	state.Lanes[other].Open = true
	state.Lanes[other].NativeOK = true
	state.Lanes[other].NativeAt = now.UnixNano()
	state.Lanes[other].VerifiedAt = now.UnixNano()
	var otherReading reading
	worker := evaluator{state: state, store: &memoryCheckpoint{generation: 3}, generation: 3,
		ack:     func(context.Context, []string) error { return nil },
		relayAt: epoch, emit: func(got reading) error {
			if got.Lane == "other" {
				otherReading = got
			}
			return nil
		}}
	if err := worker.commit(t.Context(), now, nil, nil); err != nil {
		t.Fatal(err)
	}
	if otherReading.State != "open" || otherReading.Measurement != "unreconciled" {
		t.Fatalf("expired relay progress cleared a known incident: %+v", otherReading)
	}
	restored := now.Add(10 * time.Second)
	progress := []delivery{{ackID: "live-relay", batch: &countBatch{observed: restored}}}
	if err := worker.commit(t.Context(), restored, progress, nil); err != nil {
		t.Fatal(err)
	}
	if otherReading.State != "closed" || otherReading.Measurement != "current" {
		t.Fatalf("restored relay progress did not let the covering native sample close the incident: %+v", otherReading)
	}
}

func TestPartialRelayPublicationCannotCloseKnownBacklog(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(21, epoch.Add(time.Minute), new(int64(21)), new(int64(0))))
	state.Last = now.Add(-time.Second).UnixNano()
	opened := state.evaluate(other, now, countCoverage{})
	if opened.State != "open" || opened.Count != 21 {
		t.Fatalf("expected an existing 21-message backlog: %+v", opened)
	}

	// The relay only delivered the first envelope of a group containing an acknowledgment and a new store.
	opAt := now.Add(-countSettle - time.Second)
	first := readRelayBatch(relayWireBatch(nanos(now), relayWireMember(relayWireID(1), int(other), int(acknowledged), opAt, now)))
	if first == nil {
		t.Fatal("the first envelope did not decode")
	}
	var observed reading
	store := &memoryCheckpoint{generation: 3}
	worker := evaluator{state: state, store: store, generation: 3,
		ack: func(context.Context, []string) error { return nil },
		emit: func(result reading) error {
			if result.Lane == "other" {
				observed = result
			}
			return nil
		}}
	if err := worker.commit(t.Context(), now, []delivery{{ackID: "first-envelope", batch: first}}, nil); err != nil {
		t.Fatal(err)
	}
	if observed.State != "open" || observed.Count != 20 || observed.Measurement != "unreconciled" {
		t.Fatalf("partial publication cleared a known existing backlog: %+v", observed)
	}

	drainedAt := now.Add(10 * time.Second)
	recovered := readRelayBatch(relayWireBatch(nanos(drainedAt),
		relayWireMember(relayWireID(2), int(other), int(storeStarted), opAt, now),
		relayWireMember(relayWireID(3), int(other), int(acknowledged), drainedAt, drainedAt)))
	if recovered == nil {
		t.Fatal("the recovered records did not decode")
	}
	if err := worker.commit(t.Context(), drainedAt, []delivery{{ackID: "restored-work", batch: recovered}}, nil); err != nil {
		t.Fatal(err)
	}
	cut := now.Add(time.Minute)
	checkedAt := cut.Add(minNativeAge)
	if err := worker.commit(t.Context(), checkedAt.Add(-time.Second), nil, nil); err != nil {
		t.Fatal(err)
	}
	restored, err := decodeCheckpoint(store.body, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	worker = evaluator{state: restored, store: store, generation: store.generation, ack: worker.ack, emit: worker.emit}
	native := nativeRead{}
	samples := fixture(21, epoch.Add(time.Minute), new(int64(21)), new(int64(0)))
	for at := epoch.Add(2 * time.Minute); !at.After(cut); at = at.Add(time.Minute) {
		samples.published[at], samples.acknowledged[at] = 0, 0
	}
	samples.gauge[now], samples.published[now], samples.acknowledged[now] = 21, 1, 1
	samples.gauge[cut], samples.acknowledged[cut] = 20, 1
	native.samples[other] = samples
	progress := &countBatch{observed: checkedAt}
	if err := worker.commit(t.Context(), checkedAt, []delivery{{ackID: "healthy-relay", batch: progress}}, &native); err != nil {
		t.Fatal(err)
	}
	if observed.State != "closed" || observed.Count != 20 || observed.Measurement != "current" {
		t.Fatalf("covering native sample did not close the incident: %+v", observed)
	}
}

type countBroker struct {
	t            *testing.T
	pulls        map[string][]*pubsub.ReceivedMessage
	refuseWrites bool

	publishes, acknowledges atomic.Int32
	immediatePulls          atomic.Int32
	mu                      sync.Mutex
	envelopes               [][]byte
	acknowledged            []string
}

func (b *countBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	name := strings.TrimPrefix(r.URL.Path, "/v1/")
	switch {
	case r.URL.Path == "/v3/projects/example-one/timeSeries":
		_, _ = io.WriteString(w, `{}`)
	case strings.HasSuffix(name, ":pull"):
		var request pubsub.PullRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			b.t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.ReturnImmediately {
			b.immediatePulls.Add(1)
		}
		messages, known := b.pulls[strings.TrimSuffix(name, ":pull")]
		if !known {
			b.t.Errorf("unexpected pull %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := json.Marshal(pubsub.PullResponse{ReceivedMessages: messages})
		if err != nil {
			b.t.Error(err)
		}
		_, _ = w.Write(body)
	case strings.HasSuffix(name, ":publish"):
		b.publishes.Add(1)
		if b.refuseWrites {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var request pubsub.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			b.t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ids := make([]string, 0, len(request.Messages))
		b.mu.Lock()
		for _, message := range request.Messages {
			data, err := base64.StdEncoding.DecodeString(message.Data)
			if err != nil {
				b.t.Error(err)
			}
			b.envelopes = append(b.envelopes, data)
			ids = append(ids, fmt.Sprintf("batch-%d", len(b.envelopes)))
		}
		b.mu.Unlock()
		body, err := json.Marshal(pubsub.PublishResponse{MessageIds: ids})
		if err != nil {
			b.t.Error(err)
		}
		_, _ = w.Write(body)
	case strings.HasSuffix(name, ":acknowledge"):
		b.acknowledges.Add(1)
		if b.refuseWrites {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var request pubsub.AcknowledgeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			b.t.Error(err)
		}
		b.mu.Lock()
		b.acknowledged = append(b.acknowledged, request.AckIds...)
		b.mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	default:
		b.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (b *countBroker) start(t *testing.T) (*pubsub.Service, string) {
	t.Helper()
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	client, err := pubsub.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	return client, server.URL
}

func (b *countBroker) written() ([][]byte, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.envelopes), slices.Clone(b.acknowledged)
}

func received(ackID string, data []byte, published time.Time) *pubsub.ReceivedMessage {
	message := &pubsub.PubsubMessage{MessageId: "transport-" + ackID, Data: base64.StdEncoding.EncodeToString(data)}
	if !published.IsZero() {
		message.PublishTime = published.Format(time.RFC3339Nano)
	}
	return &pubsub.ReceivedMessage{AckId: ackID, Message: message}
}

func relayWireID(n byte) string {
	var id logID
	id[0] = n
	return base64.RawStdEncoding.EncodeToString(id[:])
}

func relayWireMember(id string, l, op int, at, published time.Time) string {
	return fmt.Sprintf(`{"id":%q,"lane":%d,"op":%d,"at":%d,"published":%d}`, id, l, op, at.UnixNano(), published.UnixNano())
}

func relayWireBatch(observed string, members ...string) []byte {
	return fmt.Appendf(nil, `{"version":1,"observed_at":%s,"members":[%s]}`, observed, strings.Join(members, ","))
}

func nanos(at time.Time) string {
	return fmt.Sprint(at.UnixNano())
}

func TestCountPullFailsWholePullOnOppositeTransportOnly(t *testing.T) {
	published := epoch.Add(3 * time.Second)
	member := relayWireMember(relayWireID(1), 1, 1, epoch.Add(time.Second), published)
	envelope := relayWireBatch(nanos(epoch.Add(4*time.Second)), member)
	foreign := strings.Replace(receiverEntry, `"project_id":"example-one"`, `"project_id":"example-else"`, 1)
	broker := &countBroker{t: t, pulls: map[string][]*pubsub.ReceivedMessage{
		"projects/example-one/subscriptions/raw-with-batch": {
			received("raw-0", []byte(receiverEntry), published), received("raw-1", envelope, published)},
		"projects/example-one/subscriptions/raw-with-malformed-clock": {
			received("raw-0", []byte(receiverEntry), published),
			received("raw-1", relayWireBatch(`"unsynchronized"`, member), published)},
		"projects/example-one/subscriptions/raw-with-missing-clock": {
			received("raw-0", []byte(receiverEntry), published),
			received("raw-1", []byte(fmt.Sprintf(`{"version":1,"members":[%s]}`, member)), published)},
		"projects/example-one/subscriptions/raw-with-malformed": {
			received("raw-0", []byte(receiverEntry), published),
			received("raw-1", []byte(`{"version":1,"members":[]}`), published),
			received("raw-2", []byte(`{"version":2,"observed_at":1,"members":[]}`), published),
			received("raw-3", []byte(`{"version":1,"observed_at":1}`), published)},
		"projects/example-one/subscriptions/batches-with-raw": {
			received("batch-0", envelope, published), received("batch-1", []byte(receiverEntry), published)},
		"projects/example-one/subscriptions/batches-with-foreign": {
			received("batch-0", envelope, published),
			received("batch-1", []byte(foreign), published),
			received("batch-2", []byte(`{"version":1`), published)},
	}}
	client, _ := broker.start(t)
	open := func(name string) countSubscription {
		return countSubscription{service: client, project: "example-one", name: "projects/example-one/subscriptions/" + name}
	}
	for _, name := range []string{"raw-with-batch", "raw-with-malformed-clock", "raw-with-missing-clock"} {
		if got, err := open(name).pull(t.Context()); err == nil || got != nil {
			t.Errorf("raw reader accepted %s: %d deliveries, error %v", name, len(got), err)
		}
	}
	if got, err := open("batches-with-raw").pullBatches(t.Context()); err == nil || got != nil {
		t.Errorf("batch reader accepted a pull holding a valid raw count: %d deliveries, error %v", len(got), err)
	}
	got, err := open("raw-with-malformed").pull(t.Context())
	if err != nil || len(got) != 4 || got[0].event == nil || got[1].event != nil || got[2].event != nil || got[3].event != nil {
		t.Errorf("raw reader treated malformed envelopes as a transport mismatch: %d deliveries, error %v", len(got), err)
	}
	got, err = open("batches-with-foreign").pullBatches(t.Context())
	if err != nil || len(got) != 3 || got[0].batch == nil || got[1].batch != nil || got[2].batch != nil {
		t.Errorf("batch reader treated a foreign or malformed record as a transport mismatch: %d deliveries, error %v", len(got), err)
	}
	if broker.acknowledges.Load() != 0 {
		t.Errorf("pulls sent %d acknowledgments", broker.acknowledges.Load())
	}
}

func TestBatchedEvaluatorStopsBeforeCheckpointWhenItReadsRawCounts(t *testing.T) {
	const raw = "projects/example-one/subscriptions/raw-counts"
	broker := &countBroker{t: t, pulls: map[string][]*pubsub.ReceivedMessage{raw: {
		received("raw-0", []byte(receiverEntry), epoch.Add(3*time.Second)),
	}}}
	client, url := broker.start(t)
	source := countSubscription{service: client, project: "example-one", name: raw}
	metrics, err := monitoring.NewService(t.Context(), option.WithEndpoint(url+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryCheckpoint{generation: 3}
	worker := evaluator{store: store, generation: 3, state: newCheckpoint(epoch), ack: source.ack,
		emit: func(reading) error { return nil }, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err = worker.run(ctx, source, monitorReader{service: metrics, project: "example-one"}, &serviceHealth{})
	store.mu.Lock()
	written := store.body != nil
	store.mu.Unlock()
	if err == nil || errors.Is(err, context.DeadlineExceeded) || written || broker.acknowledges.Load() != 0 {
		t.Fatalf("batched evaluator reading raw counts returned %v, wrote checkpoint %t, sent %d acknowledgments", err, written, broker.acknowledges.Load())
	}
}

func TestRelayMembersKeepValidSiblingsAndRequireExplicitLaneAndOperation(t *testing.T) {
	at := epoch.Add(2 * time.Second)
	published := epoch.Add(3 * time.Second)
	refused := epoch.Add(4 * time.Second)
	unlaned := epoch.Add(5 * time.Second)
	marked := epoch.Add(6 * time.Second)
	now := epoch.Add(10 * time.Second)
	lanes := readRelayBatch(relayWireBatch(nanos(now),
		relayWireMember(relayWireID(3), 0, 1, at, published),
		fmt.Sprintf(`{"id":%q,"op":1,"at":%d,"published":%d}`, relayWireID(4), at.UnixNano(), unlaned.UnixNano()),
		fmt.Sprintf(`{"id":%q,"lane":null,"op":1,"at":%d,"published":%d}`, relayWireID(5), at.UnixNano(), published.UnixNano()),
		fmt.Sprintf(`{"id":%q,"lane":0,"at":%d,"published":%d}`, relayWireID(6), at.UnixNano(), published.UnixNano()),
		`null`,
		fmt.Sprintf(`{"published":%d}`, marked.UnixNano())))
	textOperation := readRelayBatch(relayWireBatch(nanos(now),
		relayWireMember(relayWireID(1), 1, 1, at, published),
		fmt.Sprintf(`{"id":%q,"lane":1,"op":"acknowledged","at":%d,"published":%d}`, relayWireID(2), at.UnixNano(), refused.UnixNano())))
	if lanes == nil || len(lanes.members) != 6 {
		t.Fatalf("decoded lane envelope = %+v", lanes)
	}
	if e := lanes.members[0].event; e == nil || e.Lane != ci || e.Op != storeStarted || !lanes.members[0].published.Equal(published) {
		t.Errorf("explicit lane zero did not decode as a CI start: %+v", lanes.members[0])
	}
	type rejectedCase struct {
		name      string
		member    countMember
		published time.Time
	}
	checkRejected := func(cases ...rejectedCase) {
		for _, want := range cases {
			if want.member.event != nil || !want.member.published.Equal(want.published) {
				t.Errorf("%s decoded as event %+v published %v; want a rejected member published %v", want.name, want.member.event, want.member.published, want.published)
			}
		}
	}
	checkRejected(
		rejectedCase{"omitted lane", lanes.members[1], unlaned},
		rejectedCase{"null lane", lanes.members[2], published},
		rejectedCase{"omitted operation", lanes.members[3], published},
		rejectedCase{"version 1 null member", lanes.members[4], time.Time{}},
		rejectedCase{"rejected raw record", lanes.members[5], marked},
	)
	if textOperation == nil || len(textOperation.members) != 2 {
		t.Fatalf("one malformed operation discarded its valid sibling: %+v", textOperation)
	}
	checkRejected(rejectedCase{"text operation", textOperation.members[1], refused})
	if e := textOperation.members[0].event; e == nil || e.Lane != other || e.Op != storeStarted || !textOperation.members[0].published.Equal(published) {
		t.Errorf("valid sibling did not decode as an other start: %+v", textOperation.members[0])
	}
	worker := evaluator{store: &memoryCheckpoint{generation: 3}, generation: 3, state: newCheckpoint(epoch),
		emit: func(reading) error { return nil }, ack: func(context.Context, []string) error { return nil }}
	if err := worker.commit(t.Context(), now, []delivery{{ackID: "lanes", batch: lanes}, {ackID: "text-operation", batch: textOperation}}, nil); err != nil {
		t.Fatal(err)
	}
	for l, want := range [laneCount]int64{ci: 1, other: 1} {
		if got := worker.state.Lanes[l].estimate(now.UnixNano(), lane(l).threshold()).count; got != want {
			t.Errorf("%s lane count = %d, want %d", lane(l).name(), got, want)
		}
	}
}

func TestRelayClockSkewKeepsMembersWithoutRefreshingProgress(t *testing.T) {
	at := epoch.Add(30 * time.Second)
	published := epoch.Add(40 * time.Second)
	now := epoch.Add(time.Minute)
	worker := evaluator{store: &memoryCheckpoint{generation: 3}, generation: 3, state: newCheckpoint(epoch),
		emit: func(reading) error { return nil }, ack: func(context.Context, []string) error { return nil }}
	skewed := readRelayBatch(relayWireBatch(nanos(now.Add(time.Hour)),
		relayWireMember(relayWireID(1), 1, 1, at, published), relayWireMember(relayWireID(2), 0, 1, at, published)))
	absent := readRelayBatch(fmt.Appendf(nil, `{"version":1,"members":[%s]}`, relayWireMember(relayWireID(3), 1, 1, at, published)))
	malformed := readRelayBatch(relayWireBatch(`"soon"`, relayWireMember(relayWireID(4), 1, 1, at, published)))
	pending := []delivery{{ackID: "skewed", batch: skewed}, {ackID: "absent", batch: absent}, {ackID: "malformed", batch: malformed}}
	if err := worker.commit(t.Context(), now, pending, nil); err != nil {
		t.Fatal(err)
	}
	for l, want := range [laneCount]int64{ci: 1, other: 3} {
		s := &worker.state.Lanes[l]
		if got := s.estimate(now.UnixNano(), lane(l).threshold()).count; got != want || s.BlindThrough != 0 {
			t.Errorf("%s lane after untrusted relay clocks: count %d (want %d), blind through %d", lane(l).name(), got, want, s.BlindThrough)
		}
	}
	if !worker.relayAt.IsZero() {
		t.Errorf("untrusted relay clock refreshed relay progress to %v", worker.relayAt)
	}
	later := now.Add(10 * time.Second)
	fresh := readRelayBatch(relayWireBatch(nanos(later.Add(-time.Second)), relayWireMember(relayWireID(5), 1, 1, at, published)))
	if err := worker.commit(t.Context(), later, []delivery{{ackID: "fresh", batch: fresh}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := worker.state.Lanes[other].estimate(later.UnixNano(), 20).count; got != 4 || !worker.relayAt.Equal(later.Add(-time.Second)) {
		t.Errorf("trusted relay clock gave other count %d and relay progress %v", got, worker.relayAt)
	}
}

func TestRelayCarriesRawPublicationTimeForRejectedRecords(t *testing.T) {
	const raw = "projects/example-one/subscriptions/raw-counts"
	valid := epoch.Add(3 * time.Second)
	oversized := epoch.Add(4 * time.Second)
	malformed := epoch.Add(5 * time.Second)
	broker := &countBroker{t: t, pulls: map[string][]*pubsub.ReceivedMessage{raw: {
		received("raw-0", []byte(strings.Replace(receiverEntry, "not_stored", "store_started", 1)), valid),
		received("raw-1", []byte(strings.Repeat("x", 2*maxLogBytes)), oversized),
		received("raw-2", []byte(`{"msg":"intake backlog count"`), malformed),
		received("raw-3", []byte(`not a count`), time.Time{}),
	}}}
	client, _ := broker.start(t)
	source := countSubscription{service: client, project: "example-one", name: raw}
	pending, err := source.pull(t.Context())
	if err != nil || len(pending) != 4 {
		t.Fatalf("pulled %d raw deliveries, error %v", len(pending), err)
	}
	for i, want := range []time.Time{valid, oversized, malformed, {}} {
		if !pending[i].published.Equal(want) {
			t.Errorf("raw delivery %d publication time = %v, want %v", i, pending[i].published, want)
		}
	}
	if err := forwardCounts(t.Context(), source, "projects/example-one/topics/evaluator-batches", pending, epoch.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	envelopes, acknowledged := broker.written()
	if len(envelopes) != 1 || !slices.Equal(acknowledged, []string{"raw-0", "raw-1", "raw-2", "raw-3"}) {
		t.Fatalf("forwarded %d envelopes and acknowledged %v", len(envelopes), acknowledged)
	}
	var wire struct {
		Members []json.RawMessage `json:"members"`
	}
	if err := json.Unmarshal(envelopes[0], &wire); err != nil || len(wire.Members) != 4 {
		t.Fatalf("forwarded envelope %s: %v", envelopes[0], err)
	}
	for i, want := range []string{fmt.Sprintf(`{"published":%d}`, oversized.UnixNano()), fmt.Sprintf(`{"published":%d}`, malformed.UnixNano()), `null`} {
		if string(wire.Members[i+1]) != want {
			t.Errorf("rejected raw delivery %d forwarded as %s, want %s", i+1, wire.Members[i+1], want)
		}
	}
	batch := readRelayBatch(envelopes[0])
	if batch == nil || len(batch.members) != 4 {
		t.Fatalf("forwarded envelope did not decode: %+v", batch)
	}
	if batch.members[0].event == nil || !batch.members[0].published.Equal(valid) {
		t.Errorf("valid raw count forwarded as %+v", batch.members[0])
	}
	for i, want := range []time.Time{oversized, malformed, {}} {
		if member := batch.members[i+1]; member.event != nil || !member.published.Equal(want) {
			t.Errorf("rejected member %d decoded as event %+v published %v, want %v", i+1, member.event, member.published, want)
		}
	}
}
