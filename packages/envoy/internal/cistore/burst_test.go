package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type writtenState struct {
	revision uint64
	state    State
}

type writeKV struct {
	natsgo.KeyValue
	delay time.Duration

	inFlight sync.WaitGroup

	mu      sync.Mutex
	act     func(call int) error
	calls   int
	getErr  error
	getHold func()
	written map[string][]writtenState

	queueChanged chan struct{}
}

func (k *writeKV) failNextGet(err error) {
	k.mu.Lock()
	k.getErr = err
	k.mu.Unlock()
}

func (k *writeKV) holdNextGet() (entered <-chan struct{}, release func()) {
	reached := make(chan struct{})
	gate := make(chan struct{})
	k.mu.Lock()
	k.getHold = func() {
		close(reached)
		<-gate
	}
	k.mu.Unlock()
	return reached, func() { close(gate) }
}

func (k *writeKV) Get(key string) (natsgo.KeyValueEntry, error) {
	k.inFlight.Add(1)
	defer k.inFlight.Done()
	k.mu.Lock()
	err, hold := k.getErr, k.getHold
	k.getErr, k.getHold = nil, nil
	k.mu.Unlock()
	if hold != nil {
		hold()
	}
	if err != nil {
		return nil, err
	}
	return k.KeyValue.Get(key)
}

func (k *writeKV) Create(key string, value []byte) (uint64, error) {
	return k.write(key, value, func() (uint64, error) { return k.KeyValue.Create(key, value) })
}

func (k *writeKV) Update(key string, value []byte, last uint64) (uint64, error) {
	return k.write(key, value, func() (uint64, error) { return k.KeyValue.Update(key, value, last) })
}

func (k *writeKV) write(key string, value []byte, do func() (uint64, error)) (uint64, error) {
	k.inFlight.Add(1)
	defer k.inFlight.Done()
	time.Sleep(k.delay)
	k.mu.Lock()
	act := k.act
	k.calls++
	call := k.calls
	k.mu.Unlock()
	if act != nil {
		if err := act(call); err != nil {
			return 0, err
		}
	}
	revision, err := do()
	if err == nil {
		var state State
		if json.Unmarshal(value, &state) == nil {
			k.mu.Lock()
			k.written[key] = append(k.written[key], writtenState{revision, state})
			k.mu.Unlock()
		}
	}
	return revision, err
}

func (k *writeKV) onWrite(act func(call int) error) {
	k.mu.Lock()
	k.act = act
	k.calls = 0
	k.mu.Unlock()
}

func (k *writeKV) writeCalls() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls
}

func (k *writeKV) holdNextWrite() (entered <-chan struct{}, release func()) {
	reached := make(chan struct{})
	gate := make(chan struct{})
	k.onWrite(func(call int) error {
		if call == 1 {
			close(reached)
			<-gate
		}
		return nil
	})
	return reached, func() { close(gate) }
}

type storedRecord struct {
	state    State
	revision uint64
}

func getRecord(t *testing.T, s *Store, key string) storedRecord {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("kv get: %v", err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return storedRecord{st, entry.Revision()}
}

func (k *writeKV) states(key string) []State {
	k.mu.Lock()
	written := append([]writtenState(nil), k.written[key]...)
	k.mu.Unlock()
	sort.Slice(written, func(i, j int) bool { return written[i].revision < written[j].revision })
	states := make([]State, len(written))
	for i, w := range written {
		states[i] = w.state
	}
	return states
}

func wrapStore(t testing.TB, conn *natsgo.Conn, delay time.Duration) (*Store, *writeKV) {
	t.Helper()
	s := openStore(t, conn)
	kv := &writeKV{KeyValue: s.watcher.KV().Legacy(), delay: delay, written: map[string][]writtenState{}, queueChanged: make(chan struct{}, 1)}
	useKV(t, s, kv)
	s.queueHook = func(string) {
		select {
		case kv.queueChanged <- struct{}{}:
		default:
		}
	}
	return s, kv
}

func record(s *Store, observation contracts.CIObservation) error {
	key := Key(observation.Owner, observation.Repo, observation.Number, observation.SHA)
	if observation.CheckName == "" {
		return recordFor(fmt.Sprintf("RecordSuite of suite %s (%s) on %s to return", observation.SuiteID, observation.Status, key), func() error {
			return s.RecordSuite(context.Background(), observation)
		})
	}
	return recordFor(fmt.Sprintf("Record of check %s (run %d, %s) on %s to return", observation.CheckName, observation.CheckRunID, observation.Status, key), func() error {
		return s.Record(context.Background(), observation)
	})
}

type head struct{ owner, repo, number, sha string }

func (h head) key() string { return Key(h.owner, h.repo, h.number, h.sha) }

func (h head) check(name string, runID uint64, status, conclusion, observedAt string) contracts.CIObservation {
	return contracts.CIObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		CheckName: name, CheckRunID: runID, URL: fmt.Sprintf("https://example-host/runs/%d", runID),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt,
	}
}

func (h head) suite(id, status, conclusion, observedAt string) contracts.CIObservation {
	return contracts.CIObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: id, AppID: "15368", Status: status, Conclusion: conclusion, ObservedAt: observedAt,
	}
}

func queued(s *Store, key string) int {
	s.combineMu.Lock()
	defer s.combineMu.Unlock()
	if c := s.combiners[key]; c != nil {
		return len(c.queue)
	}
	return 0
}

func waitQueued(t *testing.T, s *Store, kv *writeKV, key string, n int) {
	t.Helper()
	for {
		got := queued(s, key)
		if got == n {
			return
		}
		testwait.Receive(t, fmt.Sprintf("the callers queued for %s to number %d (%d at the last read)", key, n, got), kv.queueChanged)
	}
}

func waitAll(t testing.TB, wg *sync.WaitGroup, what string) {
	t.Helper()
	testwait.Returns(t, what+": every caller to return", wg.Wait)
}

type backoffClock struct {
	*clocktest.Fake
	steps chan<- writeStep
}

type writeStep struct {
	backoff  time.Time
	returned bool
}

// Sleep is the fake's Sleep, reporting the backoff on steps once its timer is armed. A wait of zero
// or less fires as it is armed, so it leaves nothing to move past and is not reported.
func (c backoffClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := c.Fake.NewTimer(d)
	defer timer.Stop()
	if d > 0 {
		c.steps <- writeStep{backoff: c.Fake.Now().Add(d)}
	}
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var writeStart = time.Date(2026, 9, 24, 1, 0, 0, 0, time.UTC)

func onBackoffFake(s *Store) (*clocktest.Fake, chan writeStep, time.Time) {
	fake := clocktest.New(writeStart)
	steps := make(chan writeStep, 1)
	s.clock = backoffClock{Fake: fake, steps: steps}
	return fake, steps, writeStart
}

func onStandingFake(s *Store) {
	s.clock = standingFake()
}

func driveBackoffs(t *testing.T, fake *clocktest.Fake, steps <-chan writeStep, start time.Time) {
	t.Helper()
	limit := start.Add(recordBudget + recordBackoffCap)
	for {
		step := testwait.Receive(t, "the write to arm its next backoff, or its callers to return", steps)
		if step.returned {
			return
		}
		if step.backoff.After(limit) {
			t.Fatalf("the write armed a backoff due %v after it began, past its %v budget and one %v backoff: it retried past its budget",
				step.backoff.Sub(start), recordBudget, recordBackoffCap)
		}
		fake.Set(step.backoff)
	}
}

func drive(t *testing.T, fake *clocktest.Fake, steps chan writeStep, start time.Time, call func()) {
	t.Helper()
	go func() {
		call()
		steps <- writeStep{returned: true}
	}()
	driveBackoffs(t, fake, steps, start)
}

type calls struct {
	t    *testing.T
	s    *Store
	kv   *writeKV
	key  string
	call func(i int) error
	wg   sync.WaitGroup
	errs []error
}

func newCalls(t *testing.T, s *Store, kv *writeKV, key string, n int, call func(i int) error) *calls {
	return &calls{t: t, s: s, kv: kv, key: key, call: call, errs: make([]error, n)}
}

func (c *calls) start(i int) {
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.errs[i] = c.call(i)
	}()
}

func (c *calls) queue(from, to int) {
	c.t.Helper()
	for i := from; i < to; i++ {
		c.start(i)
		waitQueued(c.t, c.s, c.kv, c.key, i-from+1)
	}
}

func (c *calls) behind(entered <-chan struct{}, to int) {
	c.t.Helper()
	c.start(0)
	testwait.Receive(c.t, "call 0's write", entered)
	c.queue(1, to)
}

func (c *calls) wait(what string) []error {
	c.t.Helper()
	waitAll(c.t, &c.wg, what)
	return c.errs
}

func (c *calls) driven(fake *clocktest.Fake, steps chan writeStep, start time.Time, what string) []error {
	c.t.Helper()
	drive(c.t, fake, steps, start, c.wg.Wait)
	return c.wait(what)
}

func (c *calls) unbacked(steps chan writeStep, start time.Time, what string) []error {
	c.t.Helper()
	go func() {
		c.wg.Wait()
		steps <- writeStep{returned: true}
	}()
	if step := testwait.Receive(c.t, what+": every caller to return, or a write to arm a backoff", steps); !step.returned {
		c.t.Fatalf("%s: a write armed a backoff due %v after it began: it retried where it must fail its callers at once", what, step.backoff.Sub(start))
	}
	return c.wait(what)
}

func checkCall(s *Store, h head, base uint64) func(i int) error {
	return func(i int) error {
		return s.Record(context.Background(), h.check(fmt.Sprintf("check-%d", i), base+uint64(i), "completed", "success", "2026-09-24T01:00:00Z"))
	}
}

func burstCheck(h head, i int) contracts.CIObservation {
	return h.check(fmt.Sprintf("unit-tests (shard %d, ubuntu-latest)", i), uint64(50_000_000_000+i), "completed", "success", "2026-09-24T01:29:00Z")
}

func recordAsOneBatch(t *testing.T, s *Store, kv *writeKV, observations []contracts.CIObservation) []error {
	t.Helper()
	key := Key(observations[0].Owner, observations[0].Repo, observations[0].Number, observations[0].SHA)
	entered, release := kv.holdNextWrite()
	batch := newCalls(t, s, kv, key, len(observations), func(i int) error { return record(s, observations[i]) })
	batch.behind(entered, len(observations))
	release()
	errs := batch.wait("recordAsOneBatch")
	kv.onWrite(nil)
	return errs
}

func requireNoErrors(t *testing.T, what string, errs []error) {
	t.Helper()
	failed, first := 0, -1
	for i, err := range errs {
		if err != nil {
			failed++
			if first < 0 {
				first = i
			}
		}
	}
	if failed > 0 {
		t.Fatalf("%s: %d of %d calls failed (first, call %d: %v)", what, failed, len(errs), first, errs[first])
	}
}

func requireGenerationFencesSnapshots(t *testing.T, kv *writeKV, key string) {
	t.Helper()
	states := kv.states(key)
	snapshots := map[uint64]string{}
	for i, state := range states {
		hash := state.Hash()
		if seen, ok := snapshots[state.Generation]; ok && seen != hash {
			t.Fatalf("%s: generation %d written with snapshots %s and %s", key, state.Generation, seen, hash)
		}
		snapshots[state.Generation] = hash
		if i == 0 {
			continue
		}
		previous := states[i-1]
		if state.Generation < previous.Generation {
			t.Fatalf("%s: generation fell from %d to %d at write %d", key, previous.Generation, state.Generation, i)
		}
		if hash != previous.Hash() && state.Generation == previous.Generation {
			t.Fatalf("%s: snapshot changed at write %d without a new generation (%d)", key, i, state.Generation)
		}
	}
}

func settle(t *testing.T, s *Store, h head, pub *recPub) []Summary {
	t.Helper()
	before := pub.count()
	setLastEventAt(t, s, h.owner, h.repo, h.number, h.sha, 0)
	runSummaryTick(s, pub, time.Second, logging.New("test"))
	var published []Summary
	for _, envelope := range pub.all()[before:] {
		var summary Summary
		if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
			t.Fatalf("decode settlement: %v", err)
		}
		published = append(published, summary)
	}
	return published
}

// A burst folded into one write leaves the record, and the settlements it publishes, as the same
// observations written one at a time in arrival order do. The waves carry every kind of
// observation a burst mixes: a run superseded by a newer id, an older id arriving late, an
// in_progress arriving after its own completion, two timestamp-less observations of one run whose
// receipt order decides, two same-time completions of one run where the later one wins, exact
// duplicates, and suites. generation counts writes, not observations, so the batched record's
// numbers are lower; within each record it still never decreases, rises with every snapshot
// change, and never carries two snapshots. The store stands on a fake (onStandingFake), so no
// caller's record wait ends while a wave's first write is held.
func TestBatchedObservationsSettleAsSerialWritesInArrivalOrder(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	onStandingFake(s)
	serial := head{"example-org", "example-repo", "41", "1111111111111111111111111111111111111111"}
	batched := head{"example-org", "example-repo", "42", "2222222222222222222222222222222222222222"}
	waves := func(h head) [][]contracts.CIObservation {
		return [][]contracts.CIObservation{
			{
				h.check("build", 100, "in_progress", "", "2026-09-24T01:00:00Z"),
				h.check("build", 100, "completed", "success", "2026-09-24T01:05:00Z"),
				h.check("lint", 101, "completed", "failure", "2026-09-24T01:04:00Z"),
				h.check("test", 102, "completed", "success", "2026-09-24T01:06:00Z"),
				h.check("test", 102, "in_progress", "", "2026-09-24T01:01:00Z"),
				h.check("flaky", 120, "completed", "failure", ""),
				h.check("flaky", 120, "completed", "success", ""),
				h.check("e2e", 130, "completed", "failure", "2026-09-24T01:07:00Z"),
				h.check("e2e", 130, "completed", "success", "2026-09-24T01:07:00Z"),
				h.suite("7001", "in_progress", "", "2026-09-24T01:00:00Z"),
				h.suite("7001", "completed", "failure", "2026-09-24T01:08:00Z"),
			},
			{
				h.check("lint", 110, "in_progress", "", "2026-09-24T02:00:00Z"),
				h.check("lint", 110, "completed", "success", "2026-09-24T02:03:00Z"),
				h.check("lint", 101, "completed", "failure", "2026-09-24T01:04:00Z"),
				h.check("build", 100, "completed", "success", "2026-09-24T01:05:00Z"),
				h.check("docs", 111, "completed", "skipped", "2026-09-24T02:01:00Z"),
				h.suite("7002", "completed", "success", "2026-09-24T02:04:00Z"),
			},
		}
	}
	serialWaves, batchedWaves := waves(serial), waves(batched)
	pub := &recPub{}
	var serialSettlements, batchedSettlements []Summary
	for wave := range serialWaves {
		for i, observation := range serialWaves[wave] {
			if err := record(s, observation); err != nil {
				t.Fatalf("wave %d: serial observation %d: %v", wave, i, err)
			}
		}
		writesBefore := len(kv.states(batched.key()))
		requireNoErrors(t, fmt.Sprintf("wave %d, batched", wave), recordAsOneBatch(t, s, kv, batchedWaves[wave]))
		if writes := len(kv.states(batched.key())) - writesBefore; writes != 2 {
			t.Fatalf("wave %d took %d writes, want 2: the held first observation, then the other %d as one batch", wave, writes, len(batchedWaves[wave])-1)
		}

		serialState := getState(t, s, serial.owner, serial.repo, serial.number, serial.sha)
		batchedState := getState(t, s, batched.owner, batched.repo, batched.number, batched.sha)
		if !reflect.DeepEqual(serialState.Checks, batchedState.Checks) || !reflect.DeepEqual(serialState.Suites, batchedState.Suites) ||
			serialState.Hash() != batchedState.Hash() || serialState.SettledEmitted != batchedState.SettledEmitted ||
			serialState.EmittedCount != batchedState.EmittedCount || (serialState.Claim == nil) != (batchedState.Claim == nil) {
			t.Fatalf("wave %d: batched record differs from serial writes in arrival order:\n serial:  %+v\n batched: %+v", wave, serialState, batchedState)
		}
		serialSettlements = append(serialSettlements, settle(t, s, serial, pub)...)
		batchedSettlements = append(batchedSettlements, settle(t, s, batched, pub)...)
	}

	writesBefore := len(kv.states(serial.key())) + len(kv.states(batched.key()))
	duplicates := []contracts.CIObservation{
		serial.check("build", 100, "completed", "success", "2026-09-24T01:05:00Z"),
		serial.check("lint", 110, "completed", "success", "2026-09-24T02:03:00Z"),
		batched.check("build", 100, "completed", "success", "2026-09-24T01:05:00Z"),
		batched.check("lint", 110, "completed", "success", "2026-09-24T02:03:00Z"),
	}
	var wg sync.WaitGroup
	errs := make([]error, len(duplicates))
	for i, observation := range duplicates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = record(s, observation)
		}()
	}
	waitAll(t, &wg, "duplicate wave")
	requireNoErrors(t, "duplicate wave", errs)
	if writesAfter := len(kv.states(serial.key())) + len(kv.states(batched.key())); writesAfter != writesBefore {
		t.Fatalf("a wave of duplicates wrote %d times, want none", writesAfter-writesBefore)
	}
	runSummaryTick(s, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != len(serialSettlements)+len(batchedSettlements) {
		t.Fatalf("the duplicate wave published %d more settlements, want none", got-len(serialSettlements)-len(batchedSettlements))
	}

	if len(serialSettlements) != 2 || len(batchedSettlements) != 2 {
		t.Fatalf("settlements: %d serial and %d batched, want one per wave for each", len(serialSettlements), len(batchedSettlements))
	}
	for i := range serialSettlements {
		want, got := serialSettlements[i], batchedSettlements[i]
		if !reflect.DeepEqual(want.CheckRuns, got.CheckRuns) || want.Snapshot != got.Snapshot ||
			want.SupersededSettlement != got.SupersededSettlement ||
			!reflect.DeepEqual(want.Failed, got.Failed) || !reflect.DeepEqual(want.Passed, got.Passed) ||
			!reflect.DeepEqual(want.Running, got.Running) || !reflect.DeepEqual(want.Queued, got.Queued) ||
			!reflect.DeepEqual(want.Cancelled, got.Cancelled) || !reflect.DeepEqual(want.Skipped, got.Skipped) {
			t.Fatalf("settlement %d differs:\n serial:  %+v\n batched: %+v", i, want, got)
		}
	}
	for _, sequence := range [][]Summary{serialSettlements, batchedSettlements} {
		if sequence[1].Generation <= sequence[0].Generation {
			t.Fatalf("settlement generations %d then %d, want strictly increasing", sequence[0].Generation, sequence[1].Generation)
		}
	}
	requireGenerationFencesSnapshots(t, kv, serial.key())
	requireGenerationFencesSnapshots(t, kv, batched.key())
	t.Logf("writes: serial %d, batched %d; settlement generations: serial %d,%d, batched %d,%d",
		len(kv.states(serial.key())), len(kv.states(batched.key())),
		serialSettlements[0].Generation, serialSettlements[1].Generation, batchedSettlements[0].Generation, batchedSettlements[1].Generation)
}

func recordBurst(t testing.TB, s *Store, h head, n int) []error {
	t.Helper()
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = s.Record(context.Background(), burstCheck(h, i))
		}()
	}
	close(start)
	waitAll(t, &wg, "the burst")
	return errs
}

// A check_run burst on one head is many concurrent webhooks writing one record. Writes that each
// carried one observation would succeed one at a time, and no more of them than the write's time
// divides into the record's 2 s budget fit it (80 at 25 ms a write): every observation past those
// would be refused, and GitHub does not redeliver it. Folding the burst into few writes records
// all 200: here the first observation's write is held, a write slower than the whole burst's
// arrival, while the other 199, released together, all queue behind it, and they are written as
// one batch, two writes in all. The store stands on a fake (onStandingFake), so no budget or
// record wait ends while the write is held, and the count of writes, not a clock, says the burst
// was folded.
func TestABurstOfObservationsOnOneHeadIsRecordedUnderSlowWrites(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	onStandingFake(s)
	const n = 200
	h := head{"example-org", "example-repo", "42", "0123456789abcdef0123456789abcdef01234567"}

	entered, release := kv.holdNextWrite()
	released := make(chan struct{})
	burst := newCalls(t, s, kv, h.key(), n, func(i int) error {
		if i > 0 {
			<-released
		}
		return s.Record(context.Background(), burstCheck(h, i))
	})
	burst.start(0)
	testwait.Receive(t, "the burst's first write", entered)
	for i := 1; i < n; i++ {
		burst.start(i)
	}
	close(released)
	waitQueued(t, s, kv, h.key(), n-1)
	release()
	errs := burst.wait("the burst")
	kv.onWrite(nil)

	writes := len(kv.states(h.key()))
	requireNoErrors(t, fmt.Sprintf("a burst of %d observations in %d writes", n, writes), errs)
	if writes != 2 {
		t.Fatalf("a burst of %d observations took %d writes, want 2: the first, then the %d that queued behind it as one batch", n, writes, n-1)
	}
	if checks := len(getState(t, s, h.owner, h.repo, h.number, h.sha).Checks); checks != n {
		t.Fatalf("record holds %d checks after %d writes, want all %d", checks, writes, n)
	}
}

var failureHead = head{"example-org", "example-repo", "42", "3333333333333333333333333333333333333333"}

// A batch's write that fails for good reaches every caller in the batch as that failure, the
// writer's role passes to the callers that queued meanwhile, and their write goes through: a failed
// write leaves nobody waiting and the record accepting writes. A write that panics fails its batch
// instead of stranding it. Each store stands on a fake (onStandingFake), so no caller's record wait
// ends while a write is held.
func TestAFailedBatchWriteReachesEveryCallerAndTheNextBatchIsWritten(t *testing.T) {
	h := failureHead
	t.Run("a KV failure", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s, kv := wrapStore(t, conn, 0)
		onStandingFake(s)
		injected := natsgo.ErrMaxPayload
		enteredFirst, enteredSecond := make(chan struct{}), make(chan struct{})
		releaseFirst, releaseSecond := make(chan struct{}), make(chan struct{})
		kv.onWrite(func(call int) error {
			switch call {
			case 1:
				close(enteredFirst)
				<-releaseFirst
			case 2:
				close(enteredSecond)
				<-releaseSecond
				return injected
			}
			return nil
		})
		batch := newCalls(t, s, kv, h.key(), 7, checkCall(s, h, 500))
		batch.behind(enteredFirst, 5)
		close(releaseFirst)
		testwait.Receive(t, "the write of check-1..4's batch", enteredSecond)
		batch.queue(5, 7)
		close(releaseSecond)
		errs := batch.wait("a KV failure")

		for i, err := range errs {
			want := error(nil)
			if i >= 1 && i <= 4 {
				want = injected
			}
			if !errors.Is(err, want) {
				t.Fatalf("caller %d returned %v; want the injected failure for callers 1-4 and success for the rest", i, err)
			}
		}
		checks := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks
		for _, name := range []string{"check-0", "check-5", "check-6"} {
			if _, ok := checks[name]; !ok {
				t.Fatalf("record lacks %s: %v", name, checks)
			}
		}
		if len(checks) != 3 {
			t.Fatalf("record holds %d checks, want only the 3 whose writes succeeded", len(checks))
		}
		if waiting := len(s.combiners); waiting != 0 {
			t.Fatalf("%d records still have a writer or a queue after every caller returned", waiting)
		}
	})

	t.Run("a write that panics", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s, kv := wrapStore(t, conn, 0)
		onStandingFake(s)
		entered, release := make(chan struct{}), make(chan struct{})
		kv.onWrite(func(call int) error {
			if call == 1 {
				close(entered)
				<-release
				panic("injected panic")
			}
			return nil
		})
		var recovered any
		batch := newCalls(t, s, kv, h.key(), 4, func(i int) error {
			if i == 0 {
				defer func() { recovered = recover() }()
			}
			return checkCall(s, h, 500)(i)
		})
		batch.behind(entered, 4)
		close(release)
		errs := batch.wait("a write that panics")
		if recovered != "injected panic" {
			t.Fatalf("the writer's panic = %v, want it re-raised to the writer", recovered)
		}
		requireNoErrors(t, "the batch after a panicked write", errs[1:])
		if checks := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks; len(checks) != 3 {
			t.Fatalf("record holds %d checks, want the 3 queued behind the panicked write", len(checks))
		}
	})
}

// A batch whose write loses its compare-and-swap to another listener task retries over that
// task's write with every observation in the batch, not only the first. Here check-0's write is
// held until check-1..3 queue behind it, and the other task writes the record between the read and
// the update of the three-observation batch's first attempt. The store's clock is a fake the test
// moves to each backoff the batch's write arms (onBackoffFake, driveBackoffs), so the retry is
// within the write's budget on that clock, not on how long a loaded machine takes.
func TestALostCompareAndSwapRetriesTheWholeBatch(t *testing.T) {
	h := failureHead
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	fake, steps, start := onBackoffFake(s)
	other, ctx := s.watcher.KV().WatchHandle(), testnats.Context(t)
	if err := record(s, h.check("seed", 400, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
		t.Fatalf("seed the record: %v", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	kv.onWrite(func(call int) error {
		switch call {
		case 1:
			close(entered)
			<-release
		case 2:
			entry, err := other.Get(ctx, h.key())
			if err != nil {
				return err
			}
			var state State
			if err := json.Unmarshal(entry.Value(), &state); err != nil {
				return err
			}
			state.Checks["from-the-other-task"] = Check{Name: "from-the-other-task", CheckRunID: 450, Status: "completed", Conclusion: "success"}
			state.Generation++
			raw, err := json.Marshal(state)
			if err != nil {
				return err
			}
			if _, err := other.Update(ctx, h.key(), raw, entry.Revision()); err != nil {
				return err
			}
		}
		return nil
	})
	batch := newCalls(t, s, kv, h.key(), 4, checkCall(s, h, 500))
	batch.behind(entered, 4)
	close(release)
	requireNoErrors(t, "a lost compare-and-swap", batch.driven(fake, steps, start, "a lost compare-and-swap"))
	if attempts := kv.writeCalls(); attempts < 3 {
		t.Fatalf("%d write attempts, want the batch's lost one and its retry after check-0's", attempts)
	}
	checks := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks
	for _, name := range []string{"seed", "from-the-other-task", "check-0", "check-1", "check-2", "check-3"} {
		if _, ok := checks[name]; !ok {
			t.Fatalf("record lacks %s after the batch's retried write: %v", name, checks)
		}
	}
}

// A batch whose write loses its compare-and-swap until its budget runs out fails every caller in
// it, and the store logs one JSON line for that write naming the head, the checks the record would
// have held, the attempts the write made and the observations it carried, each of which the
// webhook answers 503. Here check-0's write is held until check-1..3 queue behind it, and every
// write after it loses. The store's clock is a fake the test moves past each backoff the batch's
// write arms, until the write's budget is spent on it.
func TestAWriteThatRunsOutOfItsBudgetLogsTheHeadAndItsAttempts(t *testing.T) {
	h := failureHead
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	fake, steps, start := onBackoffFake(s)
	var logs logtest.Buffer
	s.logger = logging.NewWithWriter("test", &logs)
	entered, release := make(chan struct{}), make(chan struct{})
	kv.onWrite(func(call int) error {
		if call == 1 {
			close(entered)
			<-release
			return nil
		}
		moved := &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 1"}
		return fmt.Errorf("%w: %w", moved, natsgo.ErrKeyRevisionMismatch)
	})
	batch := newCalls(t, s, kv, h.key(), 4, checkCall(s, h, 500))
	batch.behind(entered, 4)
	close(release)
	errs := batch.driven(fake, steps, start, "a write that runs out of its budget")
	if errs[0] != nil {
		t.Fatalf("check-0's write failed: %v", errs[0])
	}
	for i, err := range errs[1:] {
		if err == nil || !strings.Contains(err.Error(), "exceeded CAS budget") {
			t.Fatalf("check-%d: %v, want the batch's CAS budget error", i+1, err)
		}
	}
	lines := warnings(&logs, "ci record exceeded its retry budget")
	if len(lines) != 1 {
		t.Fatalf("%d budget lines, want one for the batch's write:\n%s", len(lines), logs.String())
	}
	attempts := kv.writeCalls() - 1
	want := map[string]any{
		"level": "ERROR", "owner": h.owner, "repo": h.repo, "number": h.number, "sha": h.sha,
		"checks": 4.0, "attempts": float64(attempts), "observations": 3.0,
		"error": "cistore: record exceeded CAS budget",
	}
	for field, value := range want {
		if lines[0][field] != value {
			t.Fatalf("the budget line's %s is %v, want %v:\n%s", field, lines[0][field], value, logs.String())
		}
	}
	if attempts < 2 {
		t.Fatalf("the batch's write made %d attempts, want it to have retried", attempts)
	}
}

// A listener shutting down closes its NATS connection with callers still queued behind a write.
// Each queued batch then fails at once on the closed connection, so every caller returns promptly
// with that error rather than waiting on a write that can no longer happen. The store's clock is
// a fake that nothing moves and that reports each backoff a write arms (onBackoffFake): a caller
// that waited on the write's budget, a backoff or its record wait would never return on it, and
// the wait for the callers (unbacked) gives up naming them, or names the backoff the write armed.
func TestQueuedCallersReturnPromptlyWhenTheConnectionCloses(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	_, steps, start := onBackoffFake(s)
	h := head{"example-org", "example-repo", "42", "4444444444444444444444444444444444444444"}
	entered, release := kv.holdNextWrite()
	batch := newCalls(t, s, kv, h.key(), 10, checkCall(s, h, 600))
	batch.behind(entered, 10)
	conn.Close()
	release()
	errs := batch.unbacked(steps, start, "closed connection")
	for i, err := range errs {
		if err == nil {
			t.Fatalf("caller %d returned success on a closed connection", i)
		}
	}
}

// A transient KV error during a burst is retried within the write's budget as a lost
// compare-and-swap is, so it fails none of the batch's callers: GitHub does not redeliver a
// delivery the listener refused, and one error must not lose a batch. The errors the retry can
// outlast are the ones a server restart produces, each injected here into the batch's read: a
// request refused while NATS reconnects, a JetStream 503, and no responders, which is what a
// request gets while the server it names is away. (A timeout arrives only after the JetStream
// MaxWait, past the whole budget, so no retry within it can rescue one.) The store's clock is a
// fake the test moves to each backoff the batch's write arms (onBackoffFake, driveBackoffs), so the
// retry is within the write's budget on that clock, not on how long a loaded machine takes.
func TestATransientKVErrorFailsNoCallerInABurst(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"a request refused while NATS reconnects", natsgo.ErrReconnectBufExceeded},
		{"a JetStream 503", &natsgo.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}},
		{"no responders while the server restarts", natsgo.ErrNoResponders},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			fake, steps, start := onBackoffFake(s)
			h := head{"example-org", "example-repo", "42", "5555555555555555555555555555555555555555"}
			const n = 80
			entered, release := kv.holdNextWrite()
			batch := newCalls(t, s, kv, h.key(), n, checkCall(s, h, 700))
			batch.behind(entered, n)
			kv.failNextGet(tc.err)
			release()
			requireNoErrors(t, "a burst with one transient KV error", batch.driven(fake, steps, start, "a burst with one transient KV error"))
			if checks := len(getState(t, s, h.owner, h.repo, h.number, h.sha).Checks); checks != n {
				t.Fatalf("record holds %d checks, want all %d", checks, n)
			}
		})
	}
}

// A KV call sent just before the NATS server went away never gets an answer, and would wait
// JetStream's MaxWait (10 s), five times the write's budget, with every caller queued behind the
// write waiting too. The listener rewatches the store on every reconnect, and the write gives up
// on the call then and retries it on the new connection, so every caller is written within the
// budget. Here check-0's read, or its write, never answers while nine callers queue behind it, and
// then the store is rewatched as the listener's reconnect hook does. The call given up on ends once
// it is let through, and a write it carried lands nowhere: it conflicts with the retry's. The
// store's clock is a fake the test moves only to each backoff the write arms (onBackoffFake,
// driveBackoffs): a write that waited for the call it gave up on, or a caller that waited on its
// record wait, would never return, and the fake's moment once the callers returned is how far the
// write's retries took it on that clock.
func TestAKVCallInFlightAtAReconnectIsRetriedOnTheNewConnection(t *testing.T) {
	for _, tc := range []struct {
		name string
		hang func(*writeKV) (<-chan struct{}, func())
	}{
		{"a read that never answers", (*writeKV).holdNextGet},
		{"a write that never answers", (*writeKV).holdNextWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			fake, steps, start := onBackoffFake(s)
			h := head{"example-org", "example-repo", "42", "7777777777777777777777777777777777777777"}
			const n = 10
			entered, release := tc.hang(kv)
			released := false
			defer func() {
				if !released {
					release()
				}
			}()
			batch := newCalls(t, s, kv, h.key(), n, checkCall(s, h, 900))
			batch.behind(entered, n)
			if err := s.Rewatch(context.Background(), conn); err != nil {
				t.Fatalf("rewatch: %v", err)
			}
			requireNoErrors(t, "a burst with a KV call in flight at a reconnect", batch.driven(fake, steps, start, "a KV call in flight at a reconnect"))
			if took := fake.Now().Sub(start); took > recordBudget {
				t.Fatalf("the callers returned %s after the reconnect on the store's clock, want within the %s budget", took, recordBudget)
			}
			before := getRecord(t, s, h.key())
			if len(before.state.Checks) != n {
				t.Fatalf("record holds %d checks, want all %d", len(before.state.Checks), n)
			}

			release()
			released = true
			waitAll(t, &kv.inFlight, "the KV call given up on")
			if written := kv.states(h.key()); len(written) != 0 {
				t.Fatalf("the KV call given up on wrote the record %d times, want none", len(written))
			}
			if after := getRecord(t, s, h.key()); after.revision != before.revision {
				t.Fatalf("the record moved from revision %d to %d after the call given up on ended", before.revision, after.revision)
			}
		})
	}
}

// A KV call is waited for until the store is rewatched, even past the write's budget, so a server
// that stalls and then answers loses nothing of the attempt that spanned the stall. Here check-0's
// write is held while the store's clock, a fake, is moved past the write's budget, short of the
// callers' record wait (RecordWait) armed on the same fake, and then let through. What the wait
// alone does not save is an attempt whose compare-and-swap loses after the stall: its budget has
// run out by then and it returns rather than reading again (write), which is the residual the PR
// body states.
func TestASlowKVCallOnALiveConnectionIsWaitedFor(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	start := writeStart
	fake := clocktest.New(start)
	s.clock = fake
	h := head{"example-org", "example-repo", "42", "8888888888888888888888888888888888888888"}
	const n = 10
	entered, release := kv.holdNextWrite()
	batch := newCalls(t, s, kv, h.key(), n, checkCall(s, h, 950))
	batch.behind(entered, n)
	fake.AwaitArmedCountAt(t, "each caller's record wait", start.Add(RecordWait), n)
	fake.Advance(recordBudget + 500*time.Millisecond)
	release()
	requireNoErrors(t, "a burst behind a slow KV call", batch.wait("a slow KV call"))
	if checks := len(getState(t, s, h.owner, h.repo, h.number, h.sha).Checks); checks != n {
		t.Fatalf("record holds %d checks, want all %d", checks, n)
	}
}

// A caller queued behind a write waits only while its context lasts (update): once it ends, the
// caller returns the context's error and leaves the queue, so the next batch neither carries its
// observation nor waits on it, and the caller queued after it still writes. Here check-0's write
// is held, check-1 queues under a context that is then cancelled and check-2 under none, and
// check-0's write is let through once check-1 has left. The store stands on a fake
// (onStandingFake), so check-1's context ends by its cancel alone and no caller's record wait ends
// while the write is held.
func TestAQueuedCallerWhoseContextEndsLeavesTheQueue(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	onStandingFake(s)
	h := head{"example-org", "example-repo", "42", "7777777777777777777777777777777777777777"}
	entered, release := kv.holdNextWrite()
	leaving, leave := context.WithCancel(context.Background())
	defer leave()
	batch := newCalls(t, s, kv, h.key(), 3, func(i int) error {
		ctx := context.Background()
		if i == 1 {
			ctx = leaving
		}
		return s.Record(ctx, h.check(fmt.Sprintf("check-%d", i), uint64(700+i), "completed", "success", "2026-10-26T01:00:00Z"))
	})
	batch.behind(entered, 3)
	leave()
	waitQueued(t, s, kv, h.key(), 1)
	release()
	errs := batch.wait("a queued caller whose context ended")
	if errs[0] != nil || errs[2] != nil {
		t.Fatalf("check-0: %v, check-2: %v; want both written", errs[0], errs[2])
	}
	if !errors.Is(errs[1], context.Canceled) {
		t.Fatalf("check-1: %v, want its context's end", errs[1])
	}
	checks := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks
	if _, ok := checks["check-1"]; ok || len(checks) != 2 {
		t.Fatalf("record holds %v, want check-0 and check-2 and not check-1, whose caller left", checks)
	}
}

// A KV error that retrying cannot fix fails the write at once rather than after the budget: each
// error the store classifies as lasting, injected into the write's read. The store's clock is a
// fake that nothing moves and that reports each backoff a write arms (onBackoffFake): a write that
// retried the error would arm a backoff, which the wait for the write (unbacked) names, or, with a
// backoff of zero, read again and succeed; one that waited on its budget or its record wait would
// never return on the fake.
func TestALastingKVErrorFailsAWriteAtOnce(t *testing.T) {
	for _, lasting := range []error{
		natsgo.ErrInvalidConnection, natsgo.ErrAuthorization, natsgo.ErrAuthExpired,
		natsgo.ErrPermissionViolation, natsgo.ErrJetStreamNotEnabled, natsgo.ErrJetStreamNotEnabledForAccount,
	} {
		t.Run(lasting.Error(), func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			_, steps, start := onBackoffFake(s)
			kv.failNextGet(lasting)
			h := head{"example-org", "example-repo", "42", "6666666666666666666666666666666666666666"}
			write := newCalls(t, s, kv, h.key(), 1, func(int) error {
				return s.Record(context.Background(), h.check("check-0", 800, "completed", "success", "2026-09-24T01:00:00Z"))
			})
			write.start(0)
			if err := write.unbacked(steps, start, "a write whose read meets "+lasting.Error())[0]; !errors.Is(err, lasting) {
				t.Fatalf("the write returned %v, want %v", err, lasting)
			}
		})
	}
}

// A bucket deleted under a live handle answers no responders, which a request also gets while the
// server it names is restarting, so the store retries it rather than failing the batch (write).
// The write therefore spends its budget before it fails, and what matters is that it does fail, at
// its budget and with that answer, rather than waiting on JetStream's MaxWait or on its record
// wait. The store's clock is a fake the test moves only to each backoff the write arms, so the
// write fails at its first look at the budget past it: after start + recordBudget on that clock,
// which the row checks, and within one backoff (recordBackoffCap) of it, which driveBackoffs holds:
// it fails the row on a backoff armed past start + recordBudget + recordBackoffCap before it moves
// the fake there, and nothing else moves the fake.
func TestADeletedBucketFailsAWriteWithinTheBudget(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, _ := wrapStore(t, conn, 0)
	fake, steps, start := onBackoffFake(s)
	var logs logtest.Buffer
	s.logger = logging.NewWithWriter("test", &logs)
	if err := s.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	h := head{"example-org", "example-repo", "42", "6666666666666666666666666666666666666666"}
	var writeErr error
	drive(t, fake, steps, start, func() {
		writeErr = s.Record(context.Background(), h.check("check-0", 800, "completed", "success", "2026-09-24T01:00:00Z"))
	})
	failedAt := fake.Now()
	if writeErr == nil {
		t.Fatal("the write succeeded against a deleted bucket, want an error")
	}
	if !errors.Is(writeErr, natsgo.ErrNoResponders) {
		t.Fatalf("the write failed with %v, want the no responders of its last attempt at its budget", writeErr)
	}
	lines := warnings(&logs, "ci record exceeded its retry budget")
	if len(lines) != 1 || lines[0]["error"] != writeErr.Error() {
		t.Fatalf("budget lines %v, want one naming the write's error %q:\n%s", lines, writeErr, logs.String())
	}
	if !failedAt.After(start.Add(recordBudget)) {
		t.Fatalf("the write failed %v after it began on the store's clock (%v), before its %v budget ran out", failedAt.Sub(start), writeErr, recordBudget)
	}
}

// BenchmarkRecordBurst records a burst of concurrent observations on one fresh head per
// iteration, against the shared real NATS, with each write taking the given time (writeKV's delay,
// the stand-in for a slow KV). The store stands on a fake (onStandingFake), so no record's budget
// or record wait ends on that time, and a record fails the benchmark only for what NATS answered.
func BenchmarkRecordBurst(b *testing.B) {
	for _, bc := range []struct {
		n     int
		delay time.Duration
	}{{200, 0}, {400, 0}, {200, 2 * time.Millisecond}} {
		b.Run(fmt.Sprintf("n=%d,write=%s", bc.n, bc.delay), func(b *testing.B) {
			conn, cleanup := connectNATS(b)
			defer cleanup()
			s, kv := wrapStore(b, conn, bc.delay)
			onStandingFake(s)
			writes := 0
			b.ResetTimer()
			for i := range b.N {
				h := head{"example-org", "example-repo", "42", fmt.Sprintf("%040x", i+1)}
				for _, err := range recordBurst(b, s, h, bc.n) {
					if err != nil {
						b.Fatalf("record: %v", err)
					}
				}
				writes += len(kv.states(h.key()))
			}
			b.ReportMetric(float64(writes)/float64(b.N), "writes/burst")
		})
	}
}
