package main

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
)

// readBarrierMarkerKey is the key a kvwatch read writes its barrier under (bus.BarrierKey), named
// here by its value so that this file builds against a release that names no such key, and tells
// what that release makes of the marker.
const readBarrierMarkerKey = "_kvwatch-barrier"

// publishReadBarrierMarker stores in bucket, through js, a delete marker on readBarrierMarkerKey,
// the message a kvwatch read's barrier is (bus.KeyValue.WriteBarrier): a raw publish carrying the
// KV-Operation DEL header, since a KeyValue refuses the key. It returns the marker's stream
// sequence.
func publishReadBarrierMarker(t *testing.T, js jetstream.JetStream, bucket string) uint64 {
	t.Helper()
	msg := natsgo.NewMsg("$KV." + bucket + "." + readBarrierMarkerKey)
	msg.Header.Set("KV-Operation", "DEL")
	ack, err := js.PublishMsg(testwait.Context(t), msg, jetstream.WithExpectStream("KV_"+bucket))
	if err != nil {
		t.Fatalf("store a read barrier's marker in %s: %v", bucket, err)
	}
	return ack.Sequence
}

// readFailure is what the WARN of a kvwatch read that could not read its bucket past a barrier
// says (kvwatchtest.RequireNoSettleFailure matches the same text in a recorded log), named here by
// its text so that this file builds against a release whose kvwatchtest has no such helper.
const readFailure = "could not read its bucket past a barrier"

// requireNoReadFailure fails t once written, the JSON lines of the log named name, holds a WARN
// saying a read could not read its bucket past a barrier: that read removes nothing, completes
// nothing and is read again, so no wait for its completion ends on it.
func requireNoReadFailure(t *testing.T, name, written string) {
	t.Helper()
	for line := range strings.SplitSeq(written, "\n") {
		if strings.Contains(line, `"level":"WARN"`) && strings.Contains(line, readFailure) {
			t.Fatalf("%s log holds a read that did not complete: %s", name, line)
		}
	}
}

// scheduledCIRecords is a CI summary loop's observer (cistore.WithSummaryObserver): the revision of
// the last decision the loop made on each key, every key the store's copy held a row of when a pass
// looked at it, and, for the one pass a test waits on (nextPass), the keys that pass looked at.
type scheduledCIRecords struct {
	mu        sync.Mutex
	revisions map[string]uint64
	// pass is the keys the pass under way has looked at so far.
	pass map[string]struct{}
	// ended receives the keys of the next pass to end, once; nil while no test waits on one.
	ended chan map[string]struct{}
}

func (s *scheduledCIRecords) SummaryScheduled(key string, revision uint64, _ string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revisions == nil {
		s.revisions = map[string]uint64{}
	}
	s.revisions[key] = revision
	if s.pass == nil {
		s.pass = map[string]struct{}{}
	}
	s.pass[key] = struct{}{}
}

// SummaryPassEnded hands the keys the pass looked at to the test waiting on it (nextPass), on a
// channel that holds them, so the loop never blocks on it.
func (s *scheduledCIRecords) SummaryPassEnded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended != nil {
		s.ended <- s.pass
		s.ended = nil
	}
	s.pass = nil
}

// nextPass is a channel that receives the keys the next pass to end looked at. It is asked for
// while no loop runs on the store, so that pass is a loop's started after it.
func (s *scheduledCIRecords) nextPass() <-chan map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = make(chan map[string]struct{}, 1)
	s.pass = nil
	return s.ended
}

func (s *scheduledCIRecords) revision(key string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	revision, ok := s.revisions[key]
	return revision, ok
}

// publishedEnvelopes is a CI summary loop's publisher that keeps what it is handed.
type publishedEnvelopes struct {
	mu        sync.Mutex
	envelopes []contracts.Envelope
}

func (p *publishedEnvelopes) Publish(envelope contracts.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.envelopes = append(p.envelopes, envelope)
	return nil
}

// A read barrier is a delete marker on readBarrierMarkerKey in the bucket the read reads. Every
// bucket a listener opens (bus.ListenerBuckets) and the task bucket get one, stored by a raw
// publish as a read of another process stores it, while each of the listener's caches follows its
// bucket: the interest and role claim copies (store.Registry), the session copy
// (session.SessionRegistry), the known-session copy (session.KnownSessions), the CI copy
// (cistore.Store) with its summary loop, and the task relay. Each marker is followed by a record
// written to its bucket past every store, so a cache holding that record has applied the marker
// before it.
//
// Each of the five copies of the stores then reads its bucket whole again (Rewatch), over the
// marker its bucket holds, and completes: a read that listed the marker's key among the keys the
// bucket's stream holds would read that key from the stream's leader, which refuses it
// (bus.ErrReservedKey), and fail, logging at WARN that it could not read its bucket past a
// barrier, which fails the row there. The record stored after each marker is first purged from
// its bucket by its subject, which no watch delivers, so each copy keeps that row until a whole
// read completes and sweeps it: the sweep is how the row knows each read completed, the CI
// copy's through a summary loop started on the store afresh, whose first pass looks at every
// record the copy holds.
//
// No cache then holds a row of the marker's key: no interest, session or known session under it,
// no role or holder named by it, no CI record the summary loop looked at under it, and no record
// of it in the task relay, which would relay it to the session holding a role of its name. None
// of them logged an ERROR. Every wait ends on its fact, bounded by the test binary's deadline alone
// (testwait).
func TestEveryCacheOfTheListenerTakesNoRowFromAReadBarrierMarker(t *testing.T) {
	t.Parallel()
	rig := newTaskRig(t)
	conn := rig.harness.client.Conn
	js, tasks := createTaskBucket(t, rig.url)
	ctx := testwait.Context(t)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("barrier-marker", logs)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the caches' log:\n%s\nthe task relay's log:\n%s", logs.String(), rig.harness.logs.String())
		}
	})

	registry, err := store.Open(ctx, conn, store.WithReplicas(1), store.WithLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("open the interest and role claim registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(ctx, conn, session.WithSessionReplicas(1), session.WithSessionLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	known, err := session.OpenKnownSessions(ctx, conn, session.WithKnownSessionReplicas(1), session.WithKnownSessionLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	scheduled := &scheduledCIRecords{}
	ci, err := cistore.Open(ctx, conn, logger, cistore.WithReplicas(1), cistore.WithTTL(7*24*time.Hour), cistore.WithSummaryObserver(scheduled))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ci.StopWatch)
	published := &publishedEnvelopes{}
	backlog := metrics.New().NewGauge("barrier_marker_ci_held", "test")
	// startSummary starts a CI summary loop on the store, as the listener starts its own, and
	// returns what stops it: its context's cancel, then the wait for the loop to return. A store
	// feeds one loop at a time, so the next is started only once the one before has returned.
	startSummary := func() (stop func()) {
		summaryCtx, cancel := context.WithCancel(context.Background())
		done := cistore.StartSummaryLoop(summaryCtx, ci, published, time.Second, 50*time.Millisecond, backlog, logger)
		return func() {
			cancel()
			<-done
		}
	}
	stopSummary := startSummary()
	t.Cleanup(func() { stopSummary() })
	// The two buckets of the listener's that no cache reads, opened as the listener opens them, so
	// that each holds a marker too.
	if _, err := legionagents.Open(ctx, conn, legionagents.WithReplicas(1)); err != nil {
		t.Fatalf("open the legion agent registry's bucket: %v", err)
	}
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open the listener's JetStream: %v", err)
	}
	if _, err := ensureSpentProofBucket(ctx, conn, legacy, 1); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	for name, ready := range map[string]func(context.Context) error{
		"interest": registry.WaitForCacheReady, "session": sessions.WaitForCacheReady,
		"known session": known.WaitForCacheReady, "CI": ci.WaitForCacheReady,
	} {
		if err := ready(ctx); err != nil {
			t.Fatalf("the %s cache did not become ready: %v", name, err)
		}
	}
	relay := rig.tasks
	testwait.Until(t, "the task relay to follow the task bucket", func() (bool, bool) {
		relay.mu.Lock()
		watcher := relay.watcher
		relay.mu.Unlock()
		following := watcher != nil && watcher.Following()
		return following, following
	})

	for _, bucket := range append(bus.ListenerBuckets(), legiontasks.Bucket) {
		publishReadBarrierMarker(t, js, bucket)
	}
	now := time.Now()
	const after, role = "ses_after_the_marker", "after-the-marker"
	put := func(bucket, key string, value any) uint64 {
		t.Helper()
		kv, err := js.KeyValue(ctx, bucket)
		if err != nil {
			t.Fatalf("open %s: %v", bucket, err)
		}
		data, ok := value.([]byte)
		if !ok {
			if data, err = json.Marshal(value); err != nil {
				t.Fatalf("encode %s's record of %s: %v", bucket, key, err)
			}
		}
		revision, err := kv.Put(ctx, key, data)
		if err != nil {
			t.Fatalf("store %s's record of %s: %v", bucket, key, err)
		}
		return revision
	}
	put(bus.InterestBucket, after, store.Interest{SessionID: after, MachineID: "barrier-marker", Topics: []string{contracts.LegacyAgentSubject(after)}, UpdatedAt: now.UnixMilli()})
	put(bus.RoleClaimBucket, role, store.RoleClaim{HolderSessionID: after, ClaimedAt: now.UnixMilli()})
	put(bus.SessionBucket, after, session.SessionEntry{MachineID: "barrier-marker", UpdatedAt: now.UnixMilli()})
	put(bus.KnownSessionBucket, after, session.KnownSession{SessionID: after, Topics: []string{contracts.LegacyAgentSubject(after)}, LastSeen: now.UnixMilli()})
	sha := strings.Repeat("e", 40)
	ciKey := cistore.Key("acme", "widgets", "7", sha)
	ciRevision := put(bus.CIStateBucket, ciKey, []byte(`{"owner":"acme","repo":"widgets","number":"7","sha":"`+sha+`",`+
		`"checks":{"build":{"name":"build","check_run_id":42,"url":"https://github.com/acme/widgets/runs/42","status":"completed","conclusion":"success","observed_at":"2026-09-28T13:00:00Z"}},`+
		`"suites":{},"last_event_at":`+strconv.FormatInt(now.Add(-time.Minute).UnixMilli(), 10)+`,`+
		`"generation":1,"emitted_count":0,"settled_emitted":false,"schema":1}`))
	const claim = "legion-infra-barrier-marker-implementer"
	taskRevision := putTask(t, tasks, claim, 1)

	interestIDs := func() []string {
		listed, err := registry.List()
		if err != nil {
			t.Fatalf("list the interests: %v", err)
		}
		var ids []string
		for _, interest := range listed {
			ids = append(ids, interest.SessionID)
		}
		return ids
	}
	held := func() map[string][]string {
		roles, err := registry.RolesBySession()
		if err != nil {
			t.Fatalf("read the role claims: %v", err)
		}
		return roles
	}
	sessionIDs := func() []string {
		listed, err := sessions.List()
		if err != nil {
			t.Fatalf("list the sessions: %v", err)
		}
		var ids []string
		for _, entry := range listed {
			ids = append(ids, entry.SessionID)
		}
		return ids
	}
	relayed := func(key string) (taskRecord, bool) {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		record, ok := relay.records[key]
		return record, ok
	}
	testwait.Until(t, "the interest copy to hold the interest stored after its marker", func() ([]string, bool) {
		ids := interestIDs()
		return ids, slices.Contains(ids, after)
	})
	testwait.Until(t, "the role claim copy to hold the claim stored after its marker", func() (map[string][]string, bool) {
		roles := held()
		return roles, slices.Contains(roles[after], role)
	})
	testwait.Until(t, "the session copy to hold the session stored after its marker", func() ([]string, bool) {
		ids := sessionIDs()
		return ids, slices.Contains(ids, after)
	})
	testwait.Until(t, "the known-session copy to hold the record stored after its marker", func() (bool, bool) {
		_, ok := known.Get(after)
		return ok, ok
	})
	testwait.Until(t, "the CI summary loop to look at the record stored after its marker", func() (uint64, bool) {
		revision, ok := scheduled.revision(ciKey)
		return revision, ok && revision >= ciRevision
	})
	testwait.Until(t, "the task relay to hold the task stored after its marker", func() (uint64, bool) {
		record, ok := relayed(claim)
		return record.revision, ok && record.revision == taskRevision
	})

	for bucket, key := range map[string]string{
		bus.InterestBucket: after, bus.RoleClaimBucket: role, bus.SessionBucket: after,
		bus.KnownSessionBucket: after, bus.CIStateBucket: ciKey,
	} {
		stream, err := js.Stream(ctx, "KV_"+bucket)
		if err != nil {
			t.Fatalf("read %s's stream: %v", bucket, err)
		}
		if err := stream.Purge(ctx, jetstream.WithPurgeSubject("$KV."+bucket+"."+key)); err != nil {
			t.Fatalf("purge %s's record of %s: %v", bucket, key, err)
		}
	}
	for name, rewatch := range map[string]func(context.Context, *natsgo.Conn) error{
		"interest and role claim": registry.Rewatch, "session": sessions.Rewatch,
		"known-session": known.Rewatch, "CI": ci.Rewatch,
	} {
		if err := rewatch(ctx, conn); err != nil {
			t.Fatalf("read the %s buckets again: %v", name, err)
		}
	}
	// ciRows is the keys the CI copy holds a row of: the summary loop is stopped and another
	// started in its place, whose first pass looks at every record the copy holds
	// (cistore.StartSummaryLoop), and the keys that pass looked at are returned once it has ended.
	ciRows := func() map[string]struct{} {
		t.Helper()
		stopSummary()
		ended := scheduled.nextPass()
		stopSummary = startSummary()
		return testwait.Receive(t, "the first pass of a CI summary loop started on the store", ended)
	}
	testwait.Until(t, "each copy's read after its marker to complete, sweeping the record purged before it", func() ([]string, bool) {
		requireNoReadFailure(t, "the caches'", logs.String())
		var holding []string
		if slices.Contains(interestIDs(), after) {
			holding = append(holding, "the interest copy")
		}
		if slices.Contains(held()[after], role) {
			holding = append(holding, "the role claim copy")
		}
		if slices.Contains(sessionIDs(), after) {
			holding = append(holding, "the session copy")
		}
		if _, ok := known.Get(after); ok {
			holding = append(holding, "the known-session copy")
		}
		if _, ok := ciRows()[ciKey]; ok {
			holding = append(holding, "the CI copy")
		}
		return holding, len(holding) == 0
	})

	if ids := interestIDs(); slices.Contains(ids, readBarrierMarkerKey) {
		t.Errorf("the interest copy holds a row of the marker's key: %v", ids)
	}
	for holder, roles := range held() {
		if holder == readBarrierMarkerKey || slices.Contains(roles, readBarrierMarkerKey) {
			t.Errorf("the role claim copy holds a row of the marker's key: %s holds %v", holder, roles)
		}
	}
	if ids := sessionIDs(); slices.Contains(ids, readBarrierMarkerKey) {
		t.Errorf("the session copy holds a row of the marker's key: %v", ids)
	}
	if record, ok := known.Get(readBarrierMarkerKey); ok {
		t.Errorf("the known-session copy holds a row of the marker's key: %+v", record)
	}
	if revision, ok := scheduled.revision(readBarrierMarkerKey); ok {
		t.Errorf("the CI summary loop looked at a row of the marker's key, at revision %d", revision)
	}
	if record, ok := relayed(readBarrierMarkerKey); ok {
		t.Errorf("the task relay holds a record of the marker's key: op %q at revision %d", record.op, record.revision)
	}
	for name, written := range map[string]string{"the caches'": logs.String(), "the task relay's": rig.harness.logs.String()} {
		for line := range strings.SplitSeq(written, "\n") {
			if errorLine.MatchString(line) {
				t.Errorf("%s log holds an ERROR: %s", name, line)
			}
		}
	}
}
