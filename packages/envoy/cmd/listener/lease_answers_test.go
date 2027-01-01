package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

type leaseAnswerEntry struct {
	boot     string
	value    []byte
	revision uint64
	created  time.Time
}

func (e leaseAnswerEntry) Bucket() string                  { return bus.ListenerStateBucket }
func (e leaseAnswerEntry) Key() string                     { return leaseTestKey }
func (e leaseAnswerEntry) Value() []byte                   { return e.value }
func (e leaseAnswerEntry) Revision() uint64                { return e.revision }
func (e leaseAnswerEntry) Created() time.Time              { return e.created }
func (e leaseAnswerEntry) Delta() uint64                   { return 0 }
func (e leaseAnswerEntry) Operation() jetstream.KeyValueOp { return jetstream.KeyValuePut }

type leaseAnswer struct {
	entry    jetstream.KeyValueEntry
	revision uint64
	err      error
}

type leaseAnswerStore struct {
	t        *testing.T
	clock    *fakeLeaseClock
	entries  []leaseAnswerEntry
	sequence uint64
	taken    map[string]bool
	created  time.Time
	gone     leaseAnswerEntry
}

func (s *leaseAnswerStore) latest() leaseAnswerEntry {
	if len(s.entries) == 0 {
		return leaseAnswerEntry{}
	}
	return s.entries[len(s.entries)-1]
}

func (s *leaseAnswerStore) lagging(boot string) leaseAnswer {
	for older := len(s.entries) - 2; older >= 0; older-- {
		if s.entries[older].boot != boot {
			return leaseAnswer{entry: s.entries[older]}
		}
	}
	return leaseAnswer{err: jetstream.ErrKeyNotFound}
}

func (s *leaseAnswerStore) record() leaseRecord {
	s.t.Helper()
	if len(s.entries) == 0 {
		s.t.Fatal("the bucket holds no lease record")
	}
	return s.decode(s.latest().value)
}

func (s *leaseAnswerStore) decode(value []byte) leaseRecord {
	s.t.Helper()
	record, err := decodeLeaseRecord(value)
	if err != nil {
		s.t.Fatalf("decode the lease record %s: %v", value, err)
	}
	return record
}

func (s *leaseAnswerStore) put(fields leaseFields) {
	s.t.Helper()
	value, err := leaseRecord{leaseFields: fields}.encode()
	if err != nil {
		s.t.Fatalf("encode the lease record: %v", err)
	}
	s.add(fields.Boot, value)
}

func (s *leaseAnswerStore) add(boot string, value []byte) uint64 {
	s.sequence++
	s.entries = append(s.entries, leaseAnswerEntry{boot: boot, value: value, revision: s.sequence, created: s.clock.now()})
	return s.sequence
}

func (s *leaseAnswerStore) remake() {
	if len(s.entries) > 0 {
		s.gone = s.latest()
	}
	s.entries, s.sequence = nil, 0
	s.created = s.created.Add(time.Nanosecond)
}

func (s *leaseAnswerStore) write(value []byte, last uint64) leaseAnswer {
	s.t.Helper()
	current := s.latest()
	if last != current.revision {
		if last == 0 {
			return leaseAnswer{err: jetstream.ErrKeyExists}
		}
		return leaseAnswer{err: jetstream.ErrKeyRevisionMismatch}
	}
	record := s.decode(value)
	take := !record.Released
	if take && current.revision != 0 {
		previous, _ := decodeLeaseRecord(current.value)
		take = previous.Released || previous.id() != record.id()
	}
	if take {
		if s.taken[record.id()] {
			s.t.Errorf("a take reused the acquisition identity %s", record.id())
		}
		s.taken[record.id()] = true
	}
	return leaseAnswer{revision: s.add(record.Boot, append([]byte(nil), value...))}
}

type leaseAnswerCall struct {
	write  bool
	within time.Duration
}

func isLeaseWrite(call leaseAnswerCall) bool { return call.write }

func isLeaseRead(call leaseAnswerCall) bool { return !call.write }

type leaseAnswerLink struct {
	jetstream.KeyValue
	store *leaseAnswerStore
	fault func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer
}

type leaseAnswerStreams struct {
	jetstream.JetStream
	link *leaseAnswerLink
}

func (s leaseAnswerStreams) Conn() *natsgo.Conn { return nil }

func (s leaseAnswerStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	s.link.store.t.Helper()
	if _, ok := ctx.Deadline(); !ok {
		s.link.store.t.Error("the stream metadata read has no deadline")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if name != "KV_"+bus.ListenerStateBucket {
		s.link.store.t.Fatalf("read stream metadata for %q, want the lease bucket", name)
	}
	return leaseAnswerStream{info: jetstream.StreamInfo{
		Config:  jetstream.StreamConfig{Name: name},
		Created: s.link.store.created,
		State:   jetstream.StreamState{LastSeq: s.link.store.sequence},
		Cluster: &jetstream.ClusterInfo{Leader: "lease-answer-server"},
	}}, nil
}

type leaseAnswerStream struct {
	jetstream.Stream
	info jetstream.StreamInfo
}

func (s leaseAnswerStream) CachedInfo() *jetstream.StreamInfo { return &s.info }

func (l *leaseAnswerLink) answer(ctx context.Context, call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
	l.store.t.Helper()
	if err := ctx.Err(); err != nil {
		return leaseAnswer{err: err}
	}
	deadline, bounded := ctx.Deadline()
	if !bounded {
		l.store.t.Error("the lease made a bucket call with no deadline")
	}
	call.within = time.Until(deadline)
	if l.fault == nil {
		return through()
	}
	return l.fault(call, through)
}

func (l *leaseAnswerLink) Get(ctx context.Context, _ string) (jetstream.KeyValueEntry, error) {
	answer := l.answer(ctx, leaseAnswerCall{}, func() leaseAnswer {
		if len(l.store.entries) == 0 {
			return leaseAnswer{err: jetstream.ErrKeyNotFound}
		}
		return leaseAnswer{entry: l.store.latest()}
	})
	return answer.entry, answer.err
}

func (l *leaseAnswerLink) Create(ctx context.Context, key string, value []byte, _ ...jetstream.KVCreateOpt) (uint64, error) {
	return l.Update(ctx, key, value, 0)
}

func (l *leaseAnswerLink) Update(ctx context.Context, _ string, value []byte, last uint64) (uint64, error) {
	answer := l.answer(ctx, leaseAnswerCall{write: true}, func() leaseAnswer { return l.store.write(value, last) })
	return answer.revision, answer.err
}

// RequestWithContext is the bucket's leader, which returns the record also where a fault of the link keeps
// the pod from reading it.
func (l *leaseAnswerLink) RequestWithContext(ctx context.Context, subject string, _ []byte) (*natsgo.Msg, error) {
	l.store.t.Helper()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, latest := testnats.KVSubject(bus.ListenerStateBucket, leaseTestKey), l.store.latest()
	var answer map[string]any
	switch subject {
	case "$JS.API.STREAM.INFO." + leaseStream:
		listed := map[string]int{}
		if latest.revision > 0 {
			listed[key] = 1
		}
		answer = map[string]any{
			"type":    "io.nats.jetstream.api.v1.stream_info_response",
			"total":   len(listed),
			"config":  map[string]any{"name": leaseStream, "num_replicas": 1},
			"state":   map[string]any{"last_seq": l.store.sequence, "subjects": listed},
			"cluster": map[string]any{"leader": "lease-answer-server"},
		}
	case "$JS.API.STREAM.MSG.GET." + leaseStream:
		answer = map[string]any{"message": map[string]any{"subject": key, "seq": latest.revision, "data": latest.value}}
	default:
		l.store.t.Fatalf("the lease asked the server on %s, want its bucket's stream info or message get", subject)
	}
	data, err := json.Marshal(answer)
	return &natsgo.Msg{Data: data}, err
}

type leaseAnswerLegacy struct{ natsgo.KeyValue }

func (leaseAnswerLegacy) Bucket() string { return bus.ListenerStateBucket }

type leaseAnswerPod struct {
	*lease
	link      *leaseAnswerLink
	due       time.Time
	unwaited  int
	heldTerm  uint64
	endedTerm uint64
}

type leaseAnswerRig struct {
	t          *testing.T
	clock      *fakeLeaseClock
	store      *leaseAnswerStore
	a, b       *leaseAnswerPod
	debt       bool
	bound      bool
	clean      bool
	handedOver bool
	forsaken   string
	terms      int
	names      bool
}

func newLeaseAnswerRig(t *testing.T) *leaseAnswerRig {
	t.Helper()
	clock := newFakeLeaseClock()
	r := &leaseAnswerRig{t: t, clock: clock, store: &leaseAnswerStore{t: t, clock: clock, taken: map[string]bool{}, created: clock.now()}}
	r.a, r.b = r.pod("pod-a"), r.pod("pod-b")
	r.a.SetDeliverSubject("deliver-to-pod-a")
	r.b.SetDeliverSubject("deliver-to-pod-b")
	return r
}

func (r *leaseAnswerRig) pod(instance string) *leaseAnswerPod {
	link := &leaseAnswerLink{store: r.store}
	kv := bus.NewKeyValue(leaseAnswerLegacy{}, link, leaseAnswerStreams{link: link})
	l := testLease(kv, instance, productionLeaseConfig(), r.clock.now)
	l.leaderRequests = func(bus.KeyValue) bus.Requester { return link }
	return &leaseAnswerPod{lease: l, link: link}
}

func (r *leaseAnswerRig) check() {
	r.t.Helper()
	if r.a.Holding() && r.b.Holding() {
		r.t.Fatalf("two pods hold the lease: pod-a %+v, pod-b %+v", r.a.Status(), r.b.Status())
	}
	for _, pod := range []*leaseAnswerPod{r.a, r.b} {
		status := pod.Status()
		if !status.Holding {
			pod.endedTerm = status.Term
			continue
		}
		if status.Term <= pod.endedTerm {
			r.t.Fatalf("%s holds term %d again after a gap: %+v", pod.instance, status.Term, status)
		}
		if status.Term == pod.heldTerm {
			continue
		}
		pod.heldTerm = status.Term
		record := r.store.record()
		if r.names {
			r.requireBetween(pod, status)
		}
		if record.Boot != pod.boot || record.Released {
			r.t.Fatalf("%s holds %+v over the record %+v", pod.instance, status, record.leaseFields)
		}
		if pod == r.a && r.forsaken != "" && record.id() == r.forsaken {
			r.t.Fatalf("pod-a resumed the acquisition it had decided to release: %+v", record.leaseFields)
		}
		if status.StaleBinding != r.bound {
			r.t.Fatalf("%s's term says an earlier holder's binding can stand: %v, want %v: %+v", pod.instance, status.StaleBinding, r.bound, record.leaseFields)
		}
		if must := r.debt || r.terms > 0 && !r.handedOver; must && !status.Settle {
			r.t.Fatalf("%s's term does not settle after a holder that can have left messages: %+v", pod.instance, status)
		}
		if r.clean && !r.debt && r.terms == 0 && status.Settle {
			r.t.Fatalf("%s's term settles though no holder came before it: %+v", pod.instance, status)
		}
		r.terms++
	}
}

func (r *leaseAnswerRig) advance(d time.Duration) {
	r.t.Helper()
	r.clock.advance(d)
	r.check()
}

func (r *leaseAnswerRig) step(pod *leaseAnswerPod) time.Duration {
	r.t.Helper()
	wait := pod.lease.step()
	pod.unwaited++
	if wait > 0 {
		pod.unwaited = 0
	}
	if pod.unwaited > 3 {
		r.t.Fatalf("%s polled %d times with no wait", pod.instance, pod.unwaited)
	}
	pod.due = r.clock.now().Add(wait)
	r.check()
	return wait
}

func (r *leaseAnswerRig) run(d time.Duration) {
	r.t.Helper()
	for end := r.clock.now().Add(d); ; {
		pod := r.a
		if r.b.due.Before(r.a.due) {
			pod = r.b
		}
		if !pod.due.Before(end) {
			return
		}
		r.advance(max(pod.due.Sub(r.clock.now()), 0))
		r.step(pod)
	}
}

func (r *leaseAnswerRig) otherTakes() {
	r.t.Helper()
	for range 30 {
		if r.b.Holding() {
			return
		}
		r.step(r.b)
		if !r.b.Holding() {
			r.advance(leaseStandbyPoll)
		}
	}
	r.t.Fatalf("control: pod-b never took the lease: %+v", r.b.Status())
}

func (r *leaseAnswerRig) requireReleased(pod *leaseAnswerPod) {
	r.t.Helper()
	if record := r.store.record(); record.Boot == pod.boot && !record.Released {
		r.t.Fatalf("%s's stop reported success over its own unreleased record %+v", pod.instance, record.leaseFields)
	}
}

func (r *leaseAnswerRig) begin(start string) {
	r.t.Helper()
	r.names = true
	former := leaseFields{Holder: "pod-former", Boot: "former", AcquisitionID: "former-take", DeliverSubject: "deliver-to-former"}
	switch start {
	case "absent":
	case "released":
		former.Released = true
		r.store.put(former)
	case "released with flags":
		former.Released, former.Subscribed, former.Unsettled = true, true, true
		r.debt, r.bound = true, true
		r.store.put(former)
	case "expired waiter", "expired subscriber":
		former.Subscribed = start == "expired subscriber"
		r.debt, r.bound = true, former.Subscribed
		r.store.put(former)
		r.step(r.a)
		r.step(r.b)
		r.advance(leaseTTL)
	case "held":
		r.step(r.b)
		r.step(r.a)
		r.advance(leaseStandbyPoll)
	case "made again":
		r.debt = true
		r.store.put(former)
		r.step(r.a)
		r.step(r.b)
		r.store.remake()
		r.step(r.a)
		r.step(r.b)
		r.advance(leaseTTL)
	default:
		r.t.Fatalf("no start %q", start)
	}
}

func (r *leaseAnswerRig) answerOnce(match func(leaseAnswerCall) bool, answer string, late time.Duration) *bool {
	reached, lagging := false, false
	r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
		if lagging && !call.write {
			return r.store.lagging(r.a.boot)
		}
		if reached || !match(call) {
			return through()
		}
		reached = true
		switch answer {
		case "in time":
			return through()
		case "late":
			answered := through()
			r.advance(late)
			return answered
		case "applied and lost":
			through()
			return leaseAnswer{err: natsgo.ErrTimeout}
		case "unanswered":
			return leaseAnswer{err: natsgo.ErrTimeout}
		case "refused":
			return leaseAnswer{err: natsgo.ErrPermissionViolation}
		case "stale":
			lagging = true
			return r.store.lagging(r.a.boot)
		case "after another pod's take":
			r.otherTakes()
			return through()
		case "after its own write":
			through()
			return through()
		default:
			r.t.Fatalf("no answer %q", answer)
			return leaseAnswer{}
		}
	}
	return &reached
}

const (
	pastRenewalValidity = leaseTTL - leaseMargin - leaseRenewEvery + 500*time.Millisecond
	pastTakeValidity    = leaseTTL - leaseMargin + 500*time.Millisecond
)

func crossLeaseAnswer(t *testing.T, call, start, answer string) {
	r := newLeaseAnswerRig(t)
	r.clean = answer == "in time"
	r.begin(start)
	match, late := isLeaseWrite, pastTakeValidity
	switch call {
	case "poll read":
		match = isLeaseRead
	case "read back":
		written := false
		match = func(call leaseAnswerCall) bool {
			written = written || call.write
			return written && !call.write
		}
	case "renewal", "own-record read", "release":
		r.step(r.a)
		if !r.a.Holding() {
			t.Fatalf("control: pod-a does not hold before its %s: %+v", call, r.a.Status())
		}
		r.advance(leaseRenewEvery)
	}
	if call == "renewal" {
		late = pastRenewalValidity
	}
	if call == "own-record read" {
		match, late = isLeaseRead, pastRenewalValidity
		lost := r.answerOnce(isLeaseWrite, "applied and lost", 0)
		r.step(r.a)
		if !*lost {
			t.Fatal("control: pod-a made no renewal to lose")
		}
		r.advance(leaseRenewEvery)
	}
	term := r.a.Status().Term
	reached := r.answerOnce(match, answer, late)
	if call == "release" {
		r.forsaken = r.store.record().id()
		err := r.a.Release(t.Context())
		r.check()
		if err == nil {
			r.requireReleased(r.a)
		}
		r.handedOver = err == nil && r.store.record().Boot == r.a.boot && r.store.record().Released
	} else {
		r.step(r.a)
	}
	if !*reached {
		t.Fatalf("the row never made the %s it answers", call)
	}
	r.a.link.fault = nil
	if status := r.a.Status(); call == "own-record read" && answer == "stale" && (!status.Holding || status.Term != term) {
		t.Fatalf("a read of an older revision ended pod-a's term %d: %+v", term, status)
	}

	r.run(4 * leaseTTL)
	if r.a.Holding() == r.b.Holding() {
		t.Fatalf("%s later pod-a holds %v and pod-b holds %v, want one holder", 4*leaseTTL, r.a.Holding(), r.b.Holding())
	}
	for _, pod := range []*leaseAnswerPod{r.a, r.b} {
		if err := pod.Release(t.Context()); err != nil {
			t.Fatalf("stop %s: %v", pod.instance, err)
		}
		r.requireReleased(pod)
	}
}

func TestEveryLeaseAnswerKeepsTheTermRules(t *testing.T) {
	t.Parallel()
	taken := []string{"released", "released with flags", "expired waiter", "expired subscriber"}
	for _, failure := range []string{"redundant release", "read failed", "write failed"} {
		t.Run("review L1, a finished drain keeps its clear owed/"+failure, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.step(r.a)
			r.a.Subscribed(r.a.Status().Term)
			if err := r.a.Release(t.Context()); err != nil {
				t.Fatalf("release: %v", err)
			}
			switch failure {
			case "redundant release":
				if err := r.a.Release(t.Context()); err != nil {
					t.Fatalf("repeat release: %v", err)
				}
			default:
				r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
					if call.write == (failure == "write failed") {
						return leaseAnswer{err: natsgo.ErrTimeout}
					}
					return through()
				}
				if err := r.a.Drained(t.Context(), true); err == nil {
					t.Fatal("the failed clear reported success")
				}
				r.a.link.fault = nil
			}
			if err := r.a.Drained(t.Context(), true); err != nil {
				t.Fatalf("finish clearing the drained subscription: %v", err)
			}
			if record := r.store.record(); !record.Released || record.Subscribed || record.StaleBinding {
				t.Fatalf("the finished drain left binding evidence: %+v", record.leaseFields)
			}
		})
	}

	for _, finish := range []string{"stop while lagging", "adopt the actual take", "adopt after an older own acquisition"} {
		t.Run("review L3, an older released record cannot replace an unresolved take/"+finish, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			var older leaseAnswerEntry
			if finish == "adopt after an older own acquisition" {
				r.step(r.a)
				older = r.store.latest()
				r.a.GiveUp(r.a.Status().Term)
				r.step(r.a)
				if !r.store.record().Released {
					t.Fatal("control: the older own acquisition was not released")
				}
				r.handedOver = true
			} else {
				r.store.put(leaseFields{Holder: "older", Boot: "older", AcquisitionID: "older", Released: true, Subscribed: true})
				older = r.store.latest()
			}
			r.begin("released")
			previous := r.store.latest()
			lost := r.answerOnce(isLeaseWrite, "applied and lost", 0)
			r.step(r.a)
			if !*lost || r.a.Holding() {
				t.Fatal("control: the take was not applied with its answer lost")
			}
			original := r.store.record().id()
			r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
				if !call.write {
					return leaseAnswer{entry: older}
				}
				return through()
			}
			for range 2 {
				r.advance(leaseStandbyPoll)
				r.step(r.a)
			}
			switch finish {
			case "stop while lagging":
				r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
					if !call.write {
						return leaseAnswer{entry: previous}
					}
					return through()
				}
				if err := r.a.Release(t.Context()); err == nil {
					t.Fatalf("stop reported success over its unresolved take: %+v", r.store.record().leaseFields)
				}
				r.a.link.fault = nil
				if err := r.a.Release(t.Context()); err != nil {
					t.Fatalf("release after the copy caught up: %v", err)
				}
				r.requireReleased(r.a)
			case "adopt the actual take", "adopt after an older own acquisition":
				r.a.link.fault = nil
				r.step(r.a)
				if status := r.a.Status(); !status.Holding || status.StaleBinding || r.store.record().id() != original {
					t.Fatalf("adopting the actual take imported another candidate's binding evidence: %+v over %+v", status, r.store.record().leaseFields)
				}
			}
		})
	}

	t.Run("review L3, adopting another own acquisition uses its binding evidence", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		original := r.store.record()
		r.advance(leaseTTL)
		r.store.put(leaseFields{Holder: "former", Boot: "former", AcquisitionID: "former", Released: true, Subscribed: true})
		former := r.store.latest()
		r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
			if call.write {
				value, err := original.encode()
				if err != nil {
					t.Fatalf("encode the original acquisition: %v", err)
				}
				r.store.add(original.Boot, value)
				r.a.link.fault = nil
				return leaseAnswer{err: jetstream.ErrKeyRevisionMismatch}
			}
			return leaseAnswer{entry: former}
		}
		r.step(r.a)
		r.step(r.a)
		r.step(r.a)
		if status := r.a.Status(); !status.Holding || status.StaleBinding || r.store.record().bound() {
			t.Fatalf("the adopted acquisition inherited the failed candidate's binding: %+v over %+v", status, r.store.record().leaseFields)
		}
	})

	t.Run("review L3 metadata, an older released copy does not prove a new incarnation", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.store.put(leaseFields{Holder: "former", Boot: "former", AcquisitionID: "first", Released: true})
		older := r.store.latest()
		r.step(r.a)
		for range 3 {
			r.advance(leaseRenewEvery)
			r.step(r.a)
		}
		r.advance(leaseTTL)
		writes := 0
		r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
			if !call.write {
				return leaseAnswer{entry: older}
			}
			writes++
			return through()
		}
		for range 2 * int(leaseTTL/leaseStandbyPoll) {
			r.step(r.a)
			r.advance(leaseStandbyPoll)
		}
		if r.a.Holding() || writes != 0 {
			t.Fatalf("a lagging older released record caused a take despite current stream metadata: holding %v, writes %d", r.a.Holding(), writes)
		}
		r.a.link.fault = nil
		r.step(r.a)
		if status := r.a.Status(); !status.Holding || !status.Settle {
			t.Fatalf("the actual own record was not resumed once the copy caught up: %+v", status)
		}
	})

	t.Run("review L3 metadata, a lost take in a remade bucket is adopted", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		for range 8 {
			r.advance(leaseRenewEvery)
			r.step(r.a)
		}
		r.advance(leaseTTL)
		r.store.remake()
		r.store.put(leaseFields{Holder: "remade", Boot: "remade", AcquisitionID: "released", Released: true, Unsettled: true})
		released := r.store.latest()
		written, lagged := false, false
		r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
			if call.write && !written {
				written = true
				through()
				return leaseAnswer{err: natsgo.ErrTimeout}
			}
			if !call.write && written && !lagged {
				lagged = true
				return leaseAnswer{entry: released}
			}
			return through()
		}
		for tries := 0; !r.a.Holding() && tries < 30; tries++ {
			r.step(r.a)
			if !r.a.Holding() {
				r.advance(leaseStandbyPoll)
			}
		}
		if !written || !lagged {
			t.Fatalf("control: lost take applied %v, lagging read applied %v", written, lagged)
		}
		if status := r.a.Status(); !status.Holding || !status.Settle {
			t.Fatalf("the sole pod never adopted its take in the remade bucket: %+v", status)
		}
	})

	t.Run("review L3 metadata, a remade bucket keeps the next-poll graceful handover", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		for range 30 {
			r.store.put(leaseFields{Holder: "former", Boot: "former", AcquisitionID: "former"})
		}
		r.step(r.a)
		r.store.remake()
		r.step(r.b)
		for range 6 {
			r.step(r.a)
			r.advance(leaseRenewEvery)
			r.step(r.b)
		}
		r.handedOver = true
		if err := r.b.Release(t.Context()); err != nil {
			t.Fatalf("release the remade bucket's holder: %v", err)
		}
		r.step(r.a)
		if status := r.a.Status(); !status.Holding || status.How != leaseTakenReleased {
			t.Fatalf("the remade bucket's release waited for the former bucket's floor: %+v", status)
		}
	})

	t.Run("review L3 metadata, a stop resolves not-applied takes in a remade bucket", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		for range 8 {
			r.advance(leaseRenewEvery)
			r.step(r.a)
		}
		r.advance(leaseTTL)
		r.store.remake()
		r.store.put(leaseFields{Holder: "remade", Boot: "remade", AcquisitionID: "released", Released: true})
		failed := 0
		r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
			if call.write {
				failed++
				return leaseAnswer{err: natsgo.ErrTimeout}
			}
			return through()
		}
		for tries := 0; failed < 2 && tries < 30; tries++ {
			r.step(r.a)
			r.advance(leaseStandbyPoll)
		}
		if failed != 2 {
			t.Fatalf("control: %d takes failed, want two", failed)
		}
		r.a.link.fault = nil
		if err := r.a.Release(t.Context()); err != nil {
			t.Fatalf("stop could not resolve the failed remade-bucket takes: %v", err)
		}
		r.requireReleased(r.a)
	})

	for _, remade := range []string{"and filled past the known revision", "with its creation time restored", "whose next read gets no answer"} {
		t.Run("a dead holder's record is taken in a bucket made again "+remade, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.step(r.a)
			for range 8 {
				r.advance(leaseRenewEvery)
				r.step(r.a)
			}
			r.advance(leaseTTL)
			known, created := r.store.latest().revision, r.store.created
			r.store.remake()
			r.store.put(leaseFields{Holder: "remade", Boot: "remade", AcquisitionID: "remade"})
			switch remade {
			case "and filled past the known revision":
				r.store.sequence = known + 1
			case "with its creation time restored":
				r.store.created = created
			case "whose next read gets no answer":
				reads := 0
				r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
					if !call.write {
						reads++
					}
					if reads == 2 {
						return leaseAnswer{err: natsgo.ErrTimeout}
					}
					return through()
				}
				r.step(r.a)
				if reads != 2 {
					t.Fatalf("control: the poll made %d reads, want its second one unanswered", reads)
				}
				r.a.link.fault = nil
			}
			for tries := 0; !r.a.Holding() && tries < 2*int(leaseTTL/leaseStandbyPoll); tries++ {
				r.step(r.a)
				if !r.a.Holding() {
					r.advance(leaseStandbyPoll)
				}
			}
			if status := r.a.Status(); !status.Holding || status.How != leaseTakenExpired {
				t.Fatalf("pod-a judges the remade bucket's record by revision %d of the former bucket: %+v over %+v", known, status, r.store.record().leaseFields)
			}
		})
	}

	for _, transferred := range []bool{false, true} {
		t.Run(fmt.Sprintf("review S4, receive loss logs only an actual release, transferred %v", transferred), func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.step(r.a)
			logs := &cmdtest.LockedBuffer{}
			r.a.logger = logging.NewWithWriter("release-evidence", logs)
			if transferred {
				r.store.put(leaseFields{Holder: "pod-b", Boot: r.b.boot, AcquisitionID: "next"})
			}
			r.a.releaseReceiveLost(leaseReceiveLost)
			const line = "listener lease released: the receive connection is down"
			if got := strings.Contains(logs.String(), line); got == transferred {
				t.Fatalf("release logged %v with transferred %v: %s", got, transferred, logs.String())
			}
			if strings.Contains(logs.String(), `"revision":0`) {
				t.Fatalf("a successful release log names revision zero: %s", logs.String())
			}
		})
	}

	created := []string{"absent", "made again"}
	every := append(append([]string{}, created...), taken...)
	reads := []string{"in time", "late", "unanswered", "refused", "stale", "after another pod's take"}
	writes := []string{"in time", "late", "applied and lost", "unanswered", "refused", "after another pod's take", "after its own write"}
	for _, row := range []struct {
		call            string
		starts, answers []string
	}{
		{call: "poll read", starts: append([]string{"held"}, every...), answers: reads},
		{call: "create", starts: created, answers: writes},
		{call: "take", starts: taken, answers: writes},
		{call: "read back", starts: every, answers: reads},
		{call: "renewal", starts: every, answers: writes},
		{call: "own-record read", starts: every, answers: reads},
		{call: "release", starts: every, answers: writes},
	} {
		for _, start := range row.starts {
			for _, answer := range row.answers {
				if answer == "in time" && (row.call == "create" || row.call == "take" || row.call == "read back") {
					continue
				}
				t.Run(row.call+"/"+start+"/"+answer, func(t *testing.T) {
					t.Parallel()
					crossLeaseAnswer(t, row.call, start, answer)
				})
			}
		}
	}

	for _, start := range []string{"absent", "released"} {
		t.Run("finding 4, a take whose answer is lost/"+start, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.begin(start)
			reached := r.answerOnce(isLeaseWrite, "applied and lost", 0)
			r.step(r.a)
			r.advance(leaseStandbyPoll)
			r.step(r.a)
			if status := r.a.Status(); !*reached || !status.Holding || status.How == leaseTakenExpired || status.Settle {
				t.Fatalf("one poll after the lost answer: %+v, want pod-a holding what it took, not an expired record", status)
			}
		})

		t.Run("finding 4, a take whose read back lags past its polls/"+start, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.begin(start)
			written, lagging := false, true
			r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
				if written && lagging && !call.write {
					return r.store.lagging(r.a.boot)
				}
				written = written || call.write
				return through()
			}
			for poll := range 3 {
				if wait := r.step(r.a); wait != leaseStandbyPoll || r.a.Holding() {
					t.Fatalf("poll %d on the lagging copy waits %s, holding %v; want the standby poll and no hold", poll+1, wait, r.a.Holding())
				}
				r.advance(leaseStandbyPoll)
			}
			lagging = false
			r.step(r.a)
			if status := r.a.Status(); !status.Holding || status.How == leaseTakenExpired || status.Settle {
				t.Fatalf("at the first poll after the copy caught up: %+v, want pod-a holding what it took", status)
			}
		})

		t.Run("also a stop after a take whose answer was lost/"+start, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.begin(start)
			reached := r.answerOnce(isLeaseWrite, "applied and lost", 0)
			r.step(r.a)
			if !*reached || r.a.Holding() {
				t.Fatalf("control: the take was answered %v, pod-a holds %v", !*reached, r.a.Holding())
			}
			if err := r.a.Release(t.Context()); err != nil {
				t.Fatalf("release: %v", err)
			}
			r.requireReleased(r.a)
		})
	}

	t.Run("finding 5, a stop over its own unconfirmed renewal", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		r.advance(leaseRenewEvery)
		reached := r.answerOnce(isLeaseWrite, "applied and lost", 0)
		r.step(r.a)
		if err := r.a.Release(t.Context()); err != nil || !*reached {
			t.Fatalf("release after the lost renewal (reached %v): %v", *reached, err)
		}
		r.requireReleased(r.a)
	})

	t.Run("finding 6, a renewal answered past the validity before it", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		before := r.a.Status()
		r.advance(leaseRenewEvery)
		reached := r.answerOnce(isLeaseWrite, "late", pastRenewalValidity)
		r.step(r.a)
		if !*reached || r.a.Holding() {
			t.Fatalf("after the late answer (reached %v): %+v, want no hold", *reached, r.a.Status())
		}
		r.step(r.a)
		if after := r.a.Status(); !after.Holding || after.Term <= before.Term || !after.Settle || !r.store.record().Unsettled {
			t.Fatalf("after the gap: %+v over %+v, want a new settling term", after, r.store.record().leaseFields)
		}
	})

	t.Run("also the same process at the revision another pod remembers, in a bucket made again", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		r.step(r.b)
		remembered := r.store.latest().revision
		r.advance(leaseRenewEvery)
		r.store.remake()
		r.step(r.a)
		r.advance(leaseTTL)
		for range 30 {
			if r.a.Holding() {
				break
			}
			r.advance(leaseStandbyPoll)
			r.step(r.a)
		}
		if revision := r.store.latest().revision; !r.a.Holding() || revision != remembered {
			t.Fatalf("control: pod-a holds %v at revision %d, want it holding at the remembered revision %d", r.a.Holding(), revision, remembered)
		}
		r.step(r.b)
		if r.b.Holding() || !r.a.Holding() {
			t.Fatalf("pod-b counted a live record as unchanged since it last read: pod-a %+v, pod-b %+v", r.a.Status(), r.b.Status())
		}
		r.run(2 * leaseTTL)
	})

	for _, act := range []string{"its next poll", "its stop", "its drain"} {
		t.Run("also a former holder at another pod's revision, in a bucket made again/"+act, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.step(r.a)
			if act == "its drain" {
				r.a.Subscribed(r.a.Status().Term)
				if err := r.a.Release(t.Context()); err != nil {
					t.Fatalf("release: %v", err)
				}
			}
			remembered := r.store.latest().revision
			r.advance(2 * leaseTTL)
			r.store.remake()
			r.handedOver = true
			r.step(r.b)
			for tries := 0; r.store.latest().revision < remembered && tries < 30; tries++ {
				r.advance(leaseRenewEvery)
				r.step(r.b)
			}
			if revision := r.store.latest().revision; !r.b.Holding() || revision != remembered {
				t.Fatalf("control: pod-b holds %v at revision %d, want it holding at pod-a's revision %d", r.b.Holding(), revision, remembered)
			}
			switch act {
			case "its next poll":
				r.step(r.a)
			case "its stop":
				if err := r.a.Release(t.Context()); err != nil {
					t.Fatalf("release beside another pod's record: %v", err)
				}
			case "its drain":
				if err := r.a.Drained(t.Context(), true); err != nil {
					t.Fatalf("drained beside another pod's record: %v", err)
				}
			}
			if record := r.store.record(); r.a.Holding() || record.Boot != r.b.boot || record.Released || r.store.latest().revision != remembered {
				t.Fatalf("pod-a wrote over pod-b's record: pod-a %+v, record %+v at revision %d", r.a.Status(), record.leaseFields, r.store.latest().revision)
			}
		})
	}

	t.Run("a stop beside another pod's lower revision, in a bucket made again", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		for range 3 {
			r.advance(leaseRenewEvery)
			r.step(r.a)
		}
		known := r.store.latest().revision
		r.advance(2 * leaseTTL)
		r.store.remake()
		r.handedOver = true
		r.step(r.b)
		r.step(r.a)
		revision := r.store.latest().revision
		if err := r.a.Release(t.Context()); err != nil || revision >= known {
			t.Fatalf("release at revision %d, below the former bucket's known %d = %v, want the new incarnation accepted", revision, known, err)
		}
		if record := r.store.record(); record.Boot != r.b.boot || record.Released || r.store.latest().revision != revision {
			t.Fatalf("pod-a wrote over pod-b's record: %+v", record.leaseFields)
		}
		for tries := 0; r.store.latest().revision < known && tries < 30; tries++ {
			r.advance(leaseRenewEvery)
			r.step(r.b)
		}
		if revision := r.store.latest().revision; revision < known {
			t.Fatalf("pod-b's renewals never reached revision %d: stopped at %d", known, revision)
		}
		if err := r.a.Release(t.Context()); err != nil || !r.b.Holding() {
			t.Fatalf("release once pod-b's revision passed pod-a's: %v, pod-b holds %v", err, r.b.Holding())
		}
	})

	for _, start := range []string{"absent", "released", "expired waiter"} {
		for _, answer := range []string{"applied and lost", "after its own write"} {
			lagAfterWrite := func(r *leaseAnswerRig) *bool {
				reached := r.answerOnce(isLeaseWrite, answer, 0)
				once, written := r.a.link.fault, false
				r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
					if written && !call.write {
						return r.store.lagging(r.a.boot)
					}
					written = written || call.write
					return once(call, through)
				}
				return reached
			}
			stopOnceCaughtUp := func(t *testing.T, r *leaseAnswerRig) {
				t.Helper()
				for try := range 2 {
					if err := r.a.Release(t.Context()); err == nil {
						t.Fatalf("release %d on the lagging copy reported success over %+v", try+1, r.store.record().leaseFields)
					}
				}
				r.a.link.fault = nil
				if err := r.a.Release(t.Context()); err != nil {
					t.Fatalf("release once the copy caught up: %v", err)
				}
				if record := r.store.record(); record.Boot != r.a.boot || !record.Released {
					t.Fatalf("record after the release = %+v, want pod-a's, released", record.leaseFields)
				}
			}
			row := "a copy that lags past every retry/" + start + "/" + answer

			t.Run(row+"/a renewal keeps the hold", func(t *testing.T) {
				t.Parallel()
				r := newLeaseAnswerRig(t)
				r.begin(start)
				r.step(r.a)
				term := r.a.Status().Term
				reached := lagAfterWrite(r)
				for range 3 {
					r.advance(leaseRenewEvery)
					r.step(r.a)
					if status := r.a.Status(); !status.Holding || status.Term != term {
						t.Fatalf("a lagging copy ended pod-a's term %d inside its validity: %+v", term, status)
					}
				}
				if !*reached {
					t.Fatal("the renewal fault was never applied")
				}
				r.a.link.fault = nil
				r.advance(leaseRenewEvery / 2)
				r.step(r.a)
				r.run(2 * leaseTTL)
				if status := r.a.Status(); !status.Holding || status.Term != term {
					t.Fatalf("once the copy caught up: %+v, want pod-a still in term %d", status, term)
				}
			})

			t.Run(row+"/a stop after a renewal", func(t *testing.T) {
				t.Parallel()
				r := newLeaseAnswerRig(t)
				r.begin(start)
				r.step(r.a)
				r.advance(leaseRenewEvery)
				reached := lagAfterWrite(r)
				r.step(r.a)
				stopOnceCaughtUp(t, r)
				if !*reached {
					t.Fatal("the renewal fault before stop was never applied")
				}
			})

			t.Run(row+"/a stop's own write", func(t *testing.T) {
				t.Parallel()
				r := newLeaseAnswerRig(t)
				r.begin(start)
				r.step(r.a)
				reached := lagAfterWrite(r)
				stopOnceCaughtUp(t, r)
				if !*reached {
					t.Fatal("the release fault was never applied")
				}
			})
		}
	}

	t.Run("a copy that shows the record from before a take of an absent one", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.begin("expired waiter")
		former := r.store.latest()
		r.store.entries = nil
		r.step(r.a)
		r.advance(leaseTTL)
		written := false
		r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
			switch {
			case call.write && !written:
				written = true
				through()
				return leaseAnswer{err: natsgo.ErrTimeout}
			case !call.write && written:
				return leaseAnswer{entry: former}
			default:
				return through()
			}
		}
		r.step(r.a)
		r.step(r.a)
		if err := r.a.Release(t.Context()); err == nil || !written {
			t.Fatalf("release judged by the record from before the take (written %v) = %v, want an error", written, err)
		}
		r.a.link.fault = nil
		if err := r.a.Release(t.Context()); err != nil {
			t.Fatalf("release once the copy caught up: %v", err)
		}
		if record := r.store.record(); record.Boot != r.a.boot || !record.Released {
			t.Fatalf("record after the release = %+v, want pod-a's, released", record.leaseFields)
		}
	})

	t.Run("also a stop after an earlier release that failed", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		reached := r.answerOnce(isLeaseWrite, "unanswered", 0)
		if err := r.a.Release(t.Context()); err == nil || !*reached {
			t.Fatalf("a release that never landed (reached %v) = %v, want an error", *reached, err)
		}
		if err := r.a.Release(t.Context()); err != nil {
			t.Fatalf("the next release: %v", err)
		}
		r.requireReleased(r.a)
	})

	for _, older := range []string{"the record it replaced", "a record from before that one"} {
		t.Run("also a stop whose read answers an older revision/"+older, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.store.put(leaseFields{Holder: "older", Boot: "older", AcquisitionID: "older", Released: true})
			answer := r.store.latest()
			r.begin("released")
			if older == "the record it replaced" {
				answer = r.store.latest()
			}
			r.step(r.a)
			r.advance(leaseRenewEvery)
			reached := r.answerOnce(isLeaseWrite, "applied and lost", 0)
			r.step(r.a)
			r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
				if call.write {
					return through()
				}
				return leaseAnswer{entry: answer}
			}
			if err := r.a.Release(t.Context()); err == nil || !*reached {
				t.Fatalf("a release judged by an older record (reached %v) = %v, want an error", *reached, err)
			}
			r.a.link.fault = nil
			if err := r.a.Release(t.Context()); err != nil {
				t.Fatalf("the release once the copy caught up: %v", err)
			}
			r.requireReleased(r.a)
		})
	}

	t.Run("a stop whose copy catches up inside its budget", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		r.advance(leaseRenewEvery)
		reached := r.answerOnce(isLeaseWrite, "applied and lost", 0)
		r.step(r.a)
		missed := 0
		r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
			if call.write || missed == leaseReadBackTries {
				return through()
			}
			missed++
			return leaseAnswer{err: jetstream.ErrKeyNotFound}
		}
		if err := r.a.Release(t.Context()); err != nil || !*reached || missed != leaseReadBackTries {
			t.Fatalf("release after %d reads of a copy that then caught up (reached %v): %v", missed, *reached, err)
		}
		r.requireReleased(r.a)
	})

	t.Run("a stop that finds no record writes it released", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		r.store.entries = nil
		r.handedOver = true
		if err := r.a.Release(t.Context()); err != nil {
			t.Fatalf("release with no record in the bucket: %v", err)
		}
		r.step(r.b)
		if status := r.b.Status(); !status.Holding || status.How != leaseTakenReleased {
			t.Fatalf("pod-b's first poll after the stop: %+v, want it holding from a released record", status)
		}
	})

	t.Run("also a pod that decided to release finishes it", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		r.forsaken = r.store.record().id()
		r.a.GiveUp(r.a.Status().Term)
		reached := r.answerOnce(isLeaseWrite, "unanswered", 0)
		r.step(r.a)
		if !*reached || r.a.Holding() || r.store.record().Released {
			t.Fatalf("control: reached %v, holding %v, record %+v", *reached, r.a.Holding(), r.store.record().leaseFields)
		}
		r.advance(leaseStandbyPoll)
		r.step(r.a)
		if r.a.Holding() || !r.store.record().Released {
			t.Fatalf("pod-a's next poll: holding %v, record %+v; want the release finished", r.a.Holding(), r.store.record().leaseFields)
		}
	})

	t.Run("also a pod that decided to release holds again only in a new settling term", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		term := r.a.Status().Term
		r.forsaken = r.store.record().id()
		r.a.GiveUp(term)
		r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
			if call.write {
				return leaseAnswer{err: natsgo.ErrTimeout}
			}
			return through()
		}
		for range 2 * int(leaseTTL/leaseStandbyPoll) {
			r.step(r.a)
			if r.a.Holding() {
				t.Fatalf("pod-a holds though no write of it landed: %+v", r.a.Status())
			}
			r.advance(leaseStandbyPoll)
		}
		r.a.link.fault = nil
		for range 10 {
			if r.a.Holding() {
				break
			}
			r.step(r.a)
			if !r.a.Holding() {
				r.advance(leaseStandbyPoll)
			}
		}
		if status := r.a.Status(); !status.Holding || status.Term <= term || !status.Settle {
			t.Fatalf("pod-a once its writes land again: %+v, want a new settling term", status)
		}
	})

	t.Run("also a release decided over an earlier take's record", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		lost := r.answerOnce(isLeaseWrite, "applied and lost", 0)
		r.step(r.a)
		if !*lost {
			t.Fatal("the take's lost answer was never applied")
		}
		r.forsaken = r.store.record().id()
		r.advance(leaseStandbyPoll)
		reached := r.answerOnce(isLeaseRead, "stale", 0)
		r.step(r.a)
		unanswered := r.answerOnce(isLeaseWrite, "unanswered", 0)
		if err := r.a.Release(t.Context()); err == nil || !*unanswered || !*reached {
			t.Fatalf("control: release = %v (write reached %v, lagging read reached %v), want an unanswered write", err, *unanswered, *reached)
		}
		r.a.link.fault = nil
		r.advance(leaseStandbyPoll)
		r.step(r.a)
		if r.a.Holding() || !r.store.record().Released {
			t.Fatalf("pod-a's next poll: holding %v, record %+v; want the release finished", r.a.Holding(), r.store.record().leaseFields)
		}
	})

	for _, subscribed := range []bool{false, true} {
		for _, end := range []string{
			"a lapse", "a kill", "a release", "a lost receive connection",
			"a lost bucket", "a bucket lost past the validity", "a lost bucket whose record a standby had read",
		} {
			t.Run(fmt.Sprintf("binding evidence after %s, subscribed %v", end, subscribed), func(t *testing.T) {
				t.Parallel()
				r := newLeaseAnswerRig(t)
				r.step(r.a)
				if subscribed {
					r.a.Subscribed(r.a.Status().Term)
					r.step(r.a)
				}
				if record := r.store.record(); record.Subscribed != subscribed {
					t.Fatalf("control: record %+v, want subscribed %v", record.leaseFields, subscribed)
				}
				r.bound = subscribed
				next := r.b
				switch end {
				case "a lapse":
					next = r.a
					r.advance(leaseTTL)
				case "a kill":
					r.step(r.b)
					r.advance(leaseTTL)
				case "a release":
					r.handedOver = true
					if err := r.a.Release(t.Context()); err != nil {
						t.Fatalf("release: %v", err)
					}
				case "a lost receive connection":
					setReceiveSignal(r.a.lease, func() bool { return false })
					r.step(r.a)
					r.advance(leaseReceiveLost)
					r.step(r.a)
				case "a lost bucket":
					next = r.a
					r.advance(leaseRenewEvery)
					r.store.remake()
					r.step(r.a)
					r.advance(leaseTTL)
					r.step(r.a)
					r.advance(leaseTTL)
				case "a bucket lost past the validity":
					next = r.a
					r.advance(leaseTTL)
					r.store.remake()
					r.step(r.a)
					r.advance(leaseTTL)
				case "a lost bucket whose record a standby had read":
					r.step(r.b)
					r.store.remake()
					r.step(r.b)
					r.advance(leaseTTL)
				}
				r.step(next)
				if status := next.Status(); !status.Holding || status.StaleBinding != subscribed || r.store.record().Subscribed {
					t.Fatalf("the next term = %+v over %+v, want a stale binding %v and no subscription yet", status, r.store.record().leaseFields, subscribed)
				}
			})
		}
	}

	for _, row := range []struct {
		name, start    string
		lost, unbound  bool
		staleAfterward bool
	}{
		{name: "after a clean term", start: "absent"},
		{name: "beside a binding that stands", start: "expired subscriber", staleAfterward: true},
		{name: "with the durable unbound", start: "expired subscriber", unbound: true},
		{name: "after a release whose answer was lost", start: "expired subscriber", lost: true, unbound: true},
	} {
		t.Run("a finished drain clears its evidence "+row.name, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.begin(row.start)
			r.step(r.a)
			r.a.Subscribed(r.a.Status().Term)
			var lost *bool
			if row.lost {
				lost = r.answerOnce(isLeaseWrite, "applied and lost", 0)
			}
			if err := r.a.Release(t.Context()); err != nil {
				t.Fatalf("release: %v", err)
			}
			if lost != nil && !*lost {
				t.Fatal("the release's lost answer was never applied")
			}
			if record := r.store.record(); !record.Released || !record.Subscribed {
				t.Fatalf("control: record before the drain = %+v, want released with its subscription", record.leaseFields)
			}
			if err := r.a.Drained(t.Context(), row.unbound); err != nil {
				t.Fatalf("drained: %v", err)
			}
			if record := r.store.record(); !record.Released || record.Subscribed || record.StaleBinding != row.staleAfterward {
				t.Fatalf("record after the drain = %+v, want released, no subscription, stale binding %v", record.leaseFields, row.staleAfterward)
			}
		})
	}

	t.Run("a finished drain leaves the next holder's record alone", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		r.a.Subscribed(r.a.Status().Term)
		r.handedOver, r.bound = true, true
		if err := r.a.Release(t.Context()); err != nil {
			t.Fatalf("release: %v", err)
		}
		r.step(r.b)
		revision := r.store.latest().revision
		if err := r.a.Drained(t.Context(), true); err != nil {
			t.Fatalf("drained: %v", err)
		}
		if !r.b.Holding() || r.store.latest().revision != revision || !r.store.record().StaleBinding {
			t.Fatalf("after pod-a's drain: pod-b holds %v, revision %d, record %+v; want pod-b's record at revision %d",
				r.b.Holding(), r.store.latest().revision, r.store.record().leaseFields, revision)
		}
	})

	t.Run("each call ends at its own deadline", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		within := func(what string, limit time.Duration, calls int, act func()) {
			t.Helper()
			var made []leaseAnswerCall
			r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
				made = append(made, call)
				return through()
			}
			act()
			if len(made) < calls {
				t.Fatalf("%s made %d calls, want at least %d", what, len(made), calls)
			}
			for _, call := range made {
				if call.within <= 0 || call.within > limit {
					t.Fatalf("%s made a call (write %v) that ends in %s, want within %s", what, call.write, call.within, limit)
				}
			}
		}
		within("a take", leaseTTL-leaseMargin, 3, func() { r.step(r.a) })
		r.advance(leaseRenewEvery)
		lost := r.answerOnce(isLeaseWrite, "applied and lost", 0)
		r.step(r.a)
		if !*lost {
			t.Fatal("the renewal's lost answer was never applied")
		}
		r.advance(2 * leaseRenewEvery)
		within("a renewal and its own-record read", leaseTTL-leaseMargin-3*leaseRenewEvery, 2, func() { r.step(r.a) })
		r.advance(leaseTTL)
		within("a try after a lapse", listenerStateRequestWait, 2, func() { r.step(r.a) })
		within("a release", time.Second, 1, func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := r.a.Release(ctx); err != nil {
				t.Fatalf("release: %v", err)
			}
		})
	})

	t.Run("a pod whose own take was lost with the bucket waits out the TTL", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		r.step(r.a)
		r.advance(leaseRenewEvery)
		r.store.remake()
		r.step(r.a)
		if !r.a.Holding() {
			t.Fatalf("an absent read ended pod-a's hold inside its validity: %+v", r.a.Status())
		}
		r.advance(leaseTTL)
		for range int(leaseTTL / leaseStandbyPoll) {
			r.step(r.a)
			if r.a.Holding() {
				t.Fatalf("pod-a took the absent record before its TTL: %+v", r.a.Status())
			}
			r.advance(leaseStandbyPoll)
		}
		r.step(r.a)
		if status := r.a.Status(); !status.Holding || !status.Settle || status.How != leaseTakenAbsent {
			t.Fatalf("after the TTL: %+v, want a new settling term from the absent record", status)
		}
	})

	t.Run("ready needs a held term or progress of one other acquisition", func(t *testing.T) {
		t.Parallel()
		r := newLeaseAnswerRig(t)
		for _, seen := range []struct {
			acquisition string
			ready       bool
		}{{"first", false}, {"second", false}, {"second", true}} {
			r.store.put(leaseFields{Holder: "pod-other", Boot: "other", AcquisitionID: seen.acquisition})
			r.step(r.a)
			if status := r.a.Status(); status.Ready != seen.ready || status.ActiveInstance != "pod-other" {
				t.Fatalf("status over the %s acquisition = %+v, want ready %v, naming pod-other", seen.acquisition, status, seen.ready)
			}
		}
		r.advance(leaseTTL)
		if active := r.a.Status().ActiveInstance; active != "" {
			t.Fatalf("a record with no progress for the TTL still names %q", active)
		}
	})
}

type legacyLeaseEntry struct{ natsgo.KeyValueEntry }

func (e legacyLeaseEntry) Operation() jetstream.KeyValueOp {
	return jetstream.KeyValueOp(e.KeyValueEntry.Operation())
}

type legacyLeaseWatch struct {
	jetstream.KeyValue
	legacy natsgo.KeyValue
}

func (k legacyLeaseWatch) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entry, err := k.legacy.Get(key)
	if err != nil {
		return nil, err
	}
	return legacyLeaseEntry{entry}, nil
}

func (k legacyLeaseWatch) Create(ctx context.Context, key string, value []byte, _ ...jetstream.KVCreateOpt) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return k.legacy.Create(key, value)
}

func (k legacyLeaseWatch) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return k.legacy.Update(key, value, last)
}

func boundedLegacyLeaseKV(kv bus.KeyValue, legacy natsgo.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(legacy, legacyLeaseWatch{KeyValue: kv.WatchHandle(), legacy: legacy}, kv.Streams())
}

func (r *leaseAnswerRig) requireBetween(pod *leaseAnswerPod, status leaseStatus) {
	r.t.Helper()
	var want *leaseBetween
	previous := r.store.gone
	for _, entry := range r.store.entries {
		if entry.boot == pod.boot && previous.boot != "" && previous.boot != pod.boot {
			want = &leaseBetween{deliverSubject: r.store.decode(previous.value).DeliverSubject, readAt: entry.created}
		}
		previous = entry
	}
	got := status.Between
	if got != nil && got.unread {
		got = nil
	}
	switch {
	case want == nil && got != nil:
		r.t.Errorf("%s's term %d names a holder between, %+v, and its bucket shows none", pod.instance, status.Term, *got)
	case want != nil && got == nil:
		r.t.Errorf("%s's term %d names no holder between, want %+v", pod.instance, status.Term, *want)
	case want != nil && got.deliverSubject != want.deliverSubject:
		r.t.Errorf("%s's term %d names the holder between by subject %q, want %q", pod.instance, status.Term, got.deliverSubject, want.deliverSubject)
	case want != nil && !got.readAt.Equal(want.readAt):
		r.t.Errorf("%s's term %d gives the holder between the time %s, want the write that replaced it, %s", pod.instance, status.Term, got.readAt, want.readAt)
	}
}

func TestALeaseNamesTheHolderBetweenAcrossAnOutage(t *testing.T) {
	t.Parallel()
	for _, start := range []string{"released", "released with flags", "expired waiter", "expired subscriber"} {
		for _, down := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, receive connection down %t", start, down), func(t *testing.T) {
				t.Parallel()
				r := newLeaseAnswerRig(t)
				r.begin(start)
				up := true
				setReceiveSignal(r.a.lease, func() bool { return up })
				writes := 0
				r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
					if call.write && writes == 0 {
						writes++
						through()
					}
					if writes > 0 {
						return leaseAnswer{err: natsgo.ErrTimeout}
					}
					return through()
				}
				r.step(r.a)
				if writes != 1 || r.a.Holding() {
					t.Fatal("control: the take was not applied with its answer lost")
				}
				up = !down
				for range 8 {
					r.advance(leaseStandbyPoll)
					r.step(r.a)
				}
				r.a.link.fault = nil
				r.step(r.a)
				up = true
				for range 30 {
					if r.a.Holding() {
						return
					}
					r.advance(leaseStandbyPoll)
					r.step(r.a)
				}
				t.Fatalf("pod-a never held again: %+v", r.a.Status())
			})
		}
	}
}

func TestAMarkMadeOnceTheLeaseKnowsItsTakeStands(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_marked_after_the_take"
	for _, row := range []struct {
		knownBy string
		take    func(through func() leaseAnswer) leaseAnswer
	}{
		{knownBy: "the take's answer", take: func(through func() leaseAnswer) leaseAnswer { return through() }},
		{knownBy: "the read after the take's conflict", take: func(through func() leaseAnswer) leaseAnswer {
			through()
			return through()
		}},
		{knownBy: "a poll after the take's lost answer", take: func(through func() leaseAnswer) leaseAnswer {
			through()
			return leaseAnswer{err: natsgo.ErrTimeout}
		}},
	} {
		t.Run(row.knownBy, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.begin("released")
			holder, met := &bindEvidenceHolder{}, metrics.New()
			marks := &relayMoveMarks{epoch: holder.holderEpoch}
			gaps := &gapNotices{epoch: holder.holderEpoch, delivery: &sessionDelivery{outcomes: newDeliveryOutcomes(met)}}
			r.a.heldBetween = holder.heldBetween
			known := func() bool {
				r.a.mu.Lock()
				defer r.a.mu.Unlock()
				return r.a.claim != nil && r.a.claim.landed
			}
			taken, marked := false, false
			r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
				if !marked && known() {
					marked = true
					if r.a.Holding() {
						t.Error("UNKNOWN: the lease is held before the first call that follows its take")
					}
					marks.cacheChanged(sessionID)
					gaps.registrationBegins(sessionID)
					gaps.registrationEnds(sessionID, true, 1)
				}
				if call.write && !taken {
					taken = true
					return row.take(through)
				}
				return through()
			}
			for range 30 {
				if r.step(r.a); r.a.Holding() {
					break
				}
				r.advance(leaseStandbyPoll)
			}
			if status := r.a.Status(); !marked || !status.Holding || status.Between == nil || status.Between.deliverSubject != "deliver-to-former" {
				t.Fatalf("the lease = %+v (a mark made: %t), want it held after the former pod, with a mark made on the way", status, marked)
			}
			if epoch := holder.holderEpoch(); epoch != 1 {
				t.Errorf("one take advanced the bind epoch %d times, want once", epoch)
			}
			if !marks.take(sessionID, holder.holderEpoch()) {
				t.Error("the mark of a session that came once the take was known no longer stands")
			}
			gaps.frameSent(sessionID, true)
			if got := seriesValue(t, met, gapSeries); got != 1 {
				t.Errorf("a gap answered once the take was known, and told by the next frame, counts %g notices, want 1", got)
			}
		})
	}
}

func TestALeaseNamesTheWriteThatReplacedTheHolder(t *testing.T) {
	t.Parallel()
	for _, start := range []string{"released", "expired subscriber"} {
		t.Run(start, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			r.begin(start)
			lost := 0
			r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
				if call.write && lost < 2 {
					lost++
					through()
					return leaseAnswer{err: natsgo.ErrTimeout}
				}
				return through()
			}
			for range 30 {
				r.step(r.a)
				if r.a.Holding() {
					if lost != 2 {
						t.Fatalf("control: %d answers were lost, want the take's and the first renewal's", lost)
					}
					return
				}
				r.advance(leaseStandbyPoll)
			}
			t.Fatalf("pod-a never held: %+v", r.a.Status())
		})
	}
}

func TestALeaseReadsNoHolderInARecordItCannotDecode(t *testing.T) {
	t.Parallel()
	r := newLeaseAnswerRig(t)
	r.names = true
	r.store.add("", []byte("not a record"))
	for range 30 {
		r.step(r.a)
		if r.a.Holding() {
			return
		}
		r.advance(leaseStandbyPoll)
	}
	t.Fatalf("pod-a never took the unreadable record: %+v", r.a.Status())
}
