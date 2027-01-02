//go:build testhooks

package cistore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func wrapStore(t testing.TB, conn *natsgo.Conn, delay time.Duration) (*Store, *writeKV) {
	t.Helper()
	s := openStore(t, conn)
	kv := &writeKV{KeyValue: s.watcher.KV().Legacy(), delay: delay, written: map[string][]writtenState{}, queueChanged: make(chan struct{}, 1)}
	useKV(t, s, kv)
	s.testHooks.queueHook = func(string) {
		select {
		case kv.queueChanged <- struct{}{}:
		default:
		}
	}
	return s, kv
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
		return errorOf(s.Record(context.Background(), h.check(fmt.Sprintf("check-%d", i), base+uint64(i), "completed", "success", "2026-09-24T01:00:00Z")))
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

func requireNewGeneration(t *testing.T, before, after State) {
	t.Helper()
	if after.Hash() == before.Hash() || after.Generation <= before.Generation {
		t.Fatalf("the record went from generation %d and snapshot %s to %d and %s, want a new snapshot in a new generation",
			before.Generation, before.Hash(), after.Generation, after.Hash())
	}
}

func TestBatchedObservationsSettleAsSerialWritesInArrivalOrder(t *testing.T) {
	t.Parallel()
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
			errs[i] = errorOf(s.Record(context.Background(), burstCheck(h, i)))
		}()
	}
	close(start)
	waitAll(t, &wg, "the burst")
	return errs
}

func TestABurstOfObservationsOnOneHeadIsRecordedUnderSlowWrites(t *testing.T) {
	t.Parallel()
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
		return errorOf(s.Record(context.Background(), burstCheck(h, i)))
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

func TestAFailedBatchWriteReachesEveryCallerAndTheNextBatchIsWritten(t *testing.T) {
	t.Parallel()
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

func TestALostCompareAndSwapRetriesTheWholeBatch(t *testing.T) {
	t.Parallel()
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

// If this test fails because it is brittle, delete it.
func TestAWriteThatRunsOutOfItsBudgetLogsItsHeadAndFailsItsLeaderAlone(t *testing.T) {
	t.Parallel()
	h := failureHead
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	fake, steps, start := onBackoffFake(s)
	var logs logtest.Buffer
	s.logger = logging.NewWithWriter("test", &logs)
	gaveUp := func() []map[string]any { return warnings(&logs, "ci record exceeded its retry budget") }
	entered, release := make(chan struct{}), make(chan struct{})
	attempts := 0
	kv.onWrite(func(call int) error {
		if call == 1 {
			close(entered)
			<-release
			return nil
		}
		if len(gaveUp()) > 0 {
			return nil
		}
		attempts++
		moved := &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 1"}
		return fmt.Errorf("%w: %w", moved, natsgo.ErrKeyRevisionMismatch)
	})
	batch := newCalls(t, s, kv, h.key(), 4, checkCall(s, h, 500))
	batch.behind(entered, 4)
	close(release)
	errs := batch.driven(fake, steps, start, "a write that runs out of its budget")
	if err := errs[1]; err == nil || !strings.Contains(err.Error(), "exceeded CAS budget") {
		t.Fatalf("check-1, which led the write: %v, want its CAS budget error", err)
	}
	errs[1] = nil
	requireNoErrors(t, "the next write, which takes what the failed one carried", errs)
	lines := gaveUp()
	if len(lines) != 1 {
		t.Fatalf("%d budget lines, want one for the batch's write:\n%s", len(lines), logs.String())
	}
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

func TestQueuedCallersReturnPromptlyWhenTheConnectionCloses(t *testing.T) {
	t.Parallel()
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

func TestATransientKVErrorFailsNoCallerInABurst(t *testing.T) {
	t.Parallel()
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

func TestAKVCallInFlightAtAReconnectIsRetriedOnTheNewConnection(t *testing.T) {
	t.Parallel()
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

func TestAWriteThatRunsOutOfItsLeadersTimeFailsNoCallWithTimeLeft(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	fake := clocktest.New(writeStart)
	s.clock, s.gaps = fake, nil
	h := failureHead
	const calls = 5
	var ended [calls]time.Duration
	var returned [calls]chan struct{}
	for i := range returned {
		returned[i] = make(chan struct{})
	}
	record := checkCall(s, h, 500)
	batch := newCalls(t, s, kv, h.key(), calls, func(i int) error {
		err := record(i)
		ended[i] = fake.Now().Sub(writeStart)
		close(returned[i])
		return err
	})
	began := [3]chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	first, third, end := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(end)
	kv.onWrite(func(call int) error {
		if call > len(began) {
			return nil
		}
		close(began[call-1])
		switch call {
		case 1:
			<-first
		case 2:
			<-end
			return natsgo.ErrTimeout
		case 3:
			<-third
		}
		return nil
	})
	at := func(since time.Duration) { fake.Set(writeStart.Add(since)) }
	wait := func(what string, done <-chan struct{}) {
		t.Helper()
		testwait.Receive(t, what, done)
	}

	batch.behind(began[0], 2)
	at(time.Second)
	batch.start(2)
	waitQueued(t, s, kv, h.key(), 2)
	close(first)
	wait("call 1's write, which carries call 2", began[1])
	wait("call 0 to return", returned[0])
	at(3 * time.Second)
	batch.queue(3, 5)
	at(RecordWait)
	wait("the write of the calls with time left", began[2])
	wait("call 1 to return at its end", returned[1])
	at(RecordWait + time.Second)
	wait("call 2 to return at its end", returned[2])
	at(RecordWait + 2*time.Second)
	close(third)
	errs := batch.wait("the write of the calls with time left")

	want := [calls]struct {
		fails  error
		stored bool
		ended  time.Duration
	}{
		{nil, true, time.Second},
		{errKVUnanswered, false, RecordWait},
		{context.DeadlineExceeded, true, RecordWait + time.Second},
		{nil, true, RecordWait + 2*time.Second},
		{nil, true, RecordWait + 2*time.Second},
	}
	checks := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks
	for i, err := range errs {
		if _, stored := checks[fmt.Sprintf("check-%d", i)]; !errors.Is(err, want[i].fails) || stored != want[i].stored || ended[i] != want[i].ended {
			t.Errorf("call %d answered %v after %v and its check is stored %t, want %v after %v and %t", i, err, ended[i], stored, want[i].fails, want[i].ended, want[i].stored)
		}
	}
	if writes := kv.writeCalls(); writes != len(began) {
		t.Errorf("the calls took %d writes, want %d: the one after the failed write lasts past call 2's end", writes, len(began))
	}
}

func carriedByASilentWrite(t *testing.T, n int, queuedAfter time.Duration, call func(s *Store, i int) error) (*Store, *clocktest.Fake, *calls) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, kv := wrapStore(t, conn, 0)
	fake := clocktest.New(writeStart)
	s.clock, s.gaps = fake, nil
	first, silent, answer, end := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(end) })
	kv.onWrite(func(call int) error {
		switch call {
		case 1:
			close(first)
			<-answer
		case 2:
			close(silent)
			<-end
			return natsgo.ErrTimeout
		}
		return nil
	})
	batch := newCalls(t, s, kv, failureHead.key(), n, func(i int) error { return call(s, i) })
	batch.behind(first, 2)
	fake.Set(writeStart.Add(queuedAfter))
	batch.start(2)
	waitQueued(t, s, kv, failureHead.key(), 2)
	close(answer)
	testwait.Receive(t, "call 1's write, which carries call 2", silent)
	return s, fake, batch
}

func TestACallThatEndsWhileAFailingWriteCarriesItKeepsNoLead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		queuedAfter time.Duration
		leaves      bool
	}{
		{"its request ended before the write gave up", time.Second, true},
		{"its time ends with the leader's", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := failureHead
			request, leave := context.WithCancel(context.Background())
			defer leave()
			left := make(chan struct{})
			s, fake, batch := carriedByASilentWrite(t, 3, row.queuedAfter, func(s *Store, i int) error {
				if i != 2 {
					return checkCall(s, h, 500)(i)
				}
				defer close(left)
				return errorOf(s.Record(request, h.check("check-2", 502, "completed", "success", "2026-09-24T01:00:00Z")))
			})
			if row.leaves {
				leave()
				testwait.Receive(t, "call 2 to return once its request ended", left)
			}
			fake.Set(writeStart.Add(RecordWait))
			if errs := batch.wait("the write that gives up"); errs[0] != nil || errs[1] == nil || errs[2] == nil {
				t.Fatalf("the calls answered %v, want the first stored and the two others failed", errs)
			}
			if err := recordFor("a later check of the commit", func() error { return checkCall(s, h, 500)(3) }); err != nil {
				t.Fatalf("a later check of the commit: %v", err)
			}
			if waiting := len(s.combiners); waiting != 0 {
				t.Fatalf("%d records still have a writer or a queue after every call returned", waiting)
			}
		})
	}
}

func TestCallsHandedBackAreWrittenBeforeTheOnesThatCameLater(t *testing.T) {
	t.Parallel()
	decisions := make([]Decision, 4)
	_, fake, batch := carriedByASilentWrite(t, 4, time.Second, func(s *Store, i int) (err error) {
		run := min(i, 2)
		decisions[i], err = s.Record(context.Background(), failureHead.check(fmt.Sprintf("check-%d", run), uint64(500+run), "completed", "success", "2026-09-24T01:00:00Z"))
		return err
	})
	batch.queue(3, 4)
	fake.Set(writeStart.Add(RecordWait))
	errs := batch.wait("the write after the one that gives up")
	if errs[2] != nil || errs[3] != nil || decisions[2] == DecisionRepeat || decisions[3] != DecisionRepeat {
		t.Fatalf("call 2, handed back, answered %q, %v and call 3, which brought the same check later, %q, %v, want the repeat to be call 3's", decisions[2], errs[2], decisions[3], errs[3])
	}
}

func TestTheOldestCallWithAWholeWriteBudgetLeftLeadsNext(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		left  []time.Duration
		leads int
	}{
		{"each has one", []time.Duration{recordBudget, RecordWait, RecordWait}, 0},
		{"the oldest has less", []time.Duration{recordBudget - time.Millisecond, recordBudget, RecordWait}, 1},
		{"none has one", []time.Duration{time.Millisecond, time.Second, time.Second - time.Millisecond}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(writeStart)
			s, c := &Store{clock: fake}, &keyCombiner{}
			for _, left := range row.left {
				c.queue = append(c.queue, &pendingMutation{end: writeStart.Add(left), done: make(chan combineOutcome, 1)})
			}
			s.handOverLocked("a record", c)
			for i, pending := range c.queue {
				if leads := len(pending.done) == 1; leads != (i == row.leads) {
					t.Errorf("the call with %v left leads %t, want call %d of %v to", row.left[i], leads, row.leads, row.left)
				}
			}
		})
	}
}

func TestACallHandedBackToAVacantRecordLeadsItAlone(t *testing.T) {
	t.Parallel()
	s := &Store{clock: clocktest.New(writeStart), combiners: map[string]*keyCombiner{}}
	handedBack := &pendingMutation{end: writeStart.Add(RecordWait), done: make(chan combineOutcome, 1)}
	c := &keyCombiner{vacant: true, out: 1, queue: []*pendingMutation{handedBack}}
	s.combiners["a record"] = c
	s.handOverLocked("a record", c)
	if len(handedBack.done) != 1 || c.vacant {
		t.Fatalf("the hand-over gave the handed-back call the lead %t and left the record vacant %t, want the lead given and the record held, so the next call waits its turn and does not write beside it",
			len(handedBack.done) == 1, c.vacant)
	}
}

func TestACallWhoseCreateLandedWithoutAnAnswerIsARepeatAtItsNextTry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		handedBack bool
	}{
		{"in the same write", false},
		{"in the next write, once its leader's time is over", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			fake := clocktest.New(writeStart)
			s.clock, s.gaps = fake, nil
			h := failureHead
			noteBeforeRecord(t, s, h, 502)
			first, landed, answer, end := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			defer close(end)
			kv.onWrite(func(call int) error {
				if call == 1 {
					close(first)
					<-answer
					return natsgo.ErrMaxPayload
				}
				return nil
			})
			kv.onAnswer(func(call int) error {
				if call != 2 {
					return nil
				}
				close(landed)
				if row.handedBack {
					<-end
				}
				return natsgo.ErrNoResponders
			})
			decisions := make([]Decision, 3)
			batch := newCalls(t, s, kv, h.key(), 3, func(i int) (err error) {
				decisions[i], err = s.Record(context.Background(), pendingRun(h, fmt.Sprintf("check-%d", i), uint64(500+i)))
				return err
			})
			batch.behind(first, 2)
			fake.Set(writeStart.Add(time.Second))
			batch.start(2)
			waitQueued(t, s, kv, h.key(), 2)
			close(answer)
			testwait.Receive(t, "the create that carries calls 1 and 2 to land", landed)
			if row.handedBack {
				fake.Set(writeStart.Add(RecordWait))
			} else {
				fake.AwaitArmed(t, "the ends of both calls and the pause before the next try", 3)
				fake.Advance(time.Second)
			}
			errs := batch.wait("the create that landed without an answer")
			if !errors.Is(errs[0], natsgo.ErrMaxPayload) || errors.Is(errs[1], errKVUnanswered) != row.handedBack {
				t.Errorf("calls 0 and 1 answered %v, want the first refused and the second out of time %t", errs[:2], row.handedBack)
			}
			if errs[2] != nil || decisions[2] != DecisionRepeat {
				t.Errorf("call 2 answered %q, %v at its next try, want a repeat", decisions[2], errs[2])
			}
			after := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if len(after.Checks) != 2 || after.JobAttempts[502] != 2 {
				t.Errorf("the record holds %d checks and job 502 in attempt %d, want 2 checks and attempt 2 from the pending entry", len(after.Checks), after.JobAttempts[502])
			}
		})
	}
}

func TestASlowKVCallOnALiveConnectionIsWaitedFor(t *testing.T) {
	t.Parallel()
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

func TestAQueuedCallerWhoseContextEndsLeavesTheQueue(t *testing.T) {
	t.Parallel()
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
		return errorOf(s.Record(ctx, h.check(fmt.Sprintf("check-%d", i), uint64(700+i), "completed", "success", "2026-10-26T01:00:00Z")))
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

func TestALastingKVErrorFailsAWriteAtOnce(t *testing.T) {
	t.Parallel()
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
				return errorOf(s.Record(context.Background(), h.check("check-0", 800, "completed", "success", "2026-09-24T01:00:00Z")))
			})
			write.start(0)
			if err := write.unbacked(steps, start, "a write whose read meets "+lasting.Error())[0]; !errors.Is(err, lasting) {
				t.Fatalf("the write returned %v, want %v", err, lasting)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestADeletedBucketFailsAWriteWithinTheBudget(t *testing.T) {
	t.Parallel()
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
		writeErr = errorOf(s.Record(context.Background(), h.check("check-0", 800, "completed", "success", "2026-09-24T01:00:00Z")))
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

func onStandingFake(s *Store) {
	s.clock = standingFake()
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

const wonTry = 100 * time.Millisecond

type noBackoffClock struct{ *clocktest.Fake }

func (noBackoffClock) Sleep(context.Context, time.Duration) error { return nil }

type endsAt struct {
	context.Context
	at time.Time
}

func (c endsAt) Deadline() (time.Time, bool) { return c.at, true }

type slowPutJS struct {
	jetstream.KeyValue
	put func()
}

func (kv slowPutJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	written, err := kv.KeyValue.Update(ctx, key, value, revision)
	kv.put()
	return written, err
}

type gapRig struct {
	t     *testing.T
	s     *Store
	kv    *writeKV
	fake  *clocktest.Fake
	h     head
	waits chan struct{}
}

func newGapRig(t *testing.T, took time.Duration) *gapRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, kv := wrapStore(t, conn, 0)
	r := &gapRig{t: t, s: s, kv: kv, fake: standingFake(), waits: make(chan struct{}, 8),
		h: head{"example-org", "example-repo", "42", "8888888888888888888888888888888888888888"}}
	s.clock = noBackoffClock{r.fake}
	s.testHooks.gapHook = func(string) { r.waits <- struct{}{} }
	r.takes(took)
	if err := record(s, r.h.check("seed", 400, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
		t.Fatalf("seed the record: %v", err)
	}
	r.takes(0)
	return r
}

func (r *gapRig) takes(took time.Duration) {
	r.kv.onWrite(func(int) error {
		r.fake.Advance(took)
		return nil
	})
}

func (r *gapRig) check(ctx context.Context, name string, id uint64) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- errorOf(r.s.Record(ctx, r.h.check(name, id, "completed", "success", "2026-09-24T01:00:00Z")))
	}()
	return done
}

func (r *gapRig) waitsNotWrites(write <-chan error) error {
	select {
	case <-r.waits:
		return nil
	case err := <-write:
		return fmt.Errorf("the write returned %v right after the store's won write, want it to wait until another writer could have its turn", err)
	case <-testwait.Context(r.t).Done():
		return errors.New("the write neither waited nor returned")
	}
}

func (r *gapRig) mustWait(write <-chan error) {
	r.t.Helper()
	if err := r.waitsNotWrites(write); err != nil {
		r.t.Fatal(err)
	}
}

func (r *gapRig) gaps() int {
	r.s.combineMu.Lock()
	defer r.s.combineMu.Unlock()
	return len(r.s.gaps)
}

func (r *gapRig) gap() chan struct{} {
	r.s.combineMu.Lock()
	defer r.s.combineMu.Unlock()
	return r.s.gaps[r.h.key()]
}

func (r *gapRig) endsAfter(d time.Duration) {
	r.t.Helper()
	gap := r.gap()
	r.fake.Advance(d - 1)
	if gap == nil || r.gap() != gap {
		r.t.Fatalf("the store left the record to other writers for less than %s after its won write", d)
	}
	r.fake.Advance(1)
	if r.gap() == gap {
		r.t.Fatalf("the store still leaves the record to other writers %s after its won write", d)
	}
}

func (r *gapRig) returns(what string, write <-chan error) error {
	r.t.Helper()
	return testwait.Receive(r.t, what+" to return", write)
}

func (r *gapRig) wantChecks(names ...string) {
	r.t.Helper()
	checks := getState(r.t, r.s, r.h.owner, r.h.repo, r.h.number, r.h.sha).Checks
	if got := slices.Sorted(maps.Keys(checks)); !slices.Equal(got, names) {
		r.t.Fatalf("the record holds the checks %v, want %v", got, names)
	}
}

// A try wins only where no other writer puts the record between its read and its put. A store that
// writes a record again as soon as a write of it won leaves a store with a longer try no turn, and
// that one's deliveries fail.
func TestAStoreLeavesOtherWritersATurnAfterAWonWrite(t *testing.T) {
	t.Parallel()
	t.Run("the next batch waits, and takes the deliveries that come meanwhile", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, wonTry)
		writes := []<-chan error{r.check(t.Context(), "check-0", 500)}
		r.mustWait(writes[0])
		for i := 1; i < 3; i++ {
			writes = append(writes, r.check(t.Context(), fmt.Sprintf("check-%d", i), uint64(500+i)))
			waitQueued(t, r.s, r.kv, r.h.key(), i+1)
		}
		r.endsAfter(gapFactor * wonTry)
		for i, write := range writes {
			if err := r.returns("a delivery after the gap", write); err != nil {
				t.Fatalf("check-%d: %v", i, err)
			}
		}
		if n := len(r.kv.states(r.h.key())); n != 2 {
			t.Fatalf("the record was written %d times, want once before the gap and once after it", n)
		}
		r.wantChecks("check-0", "check-1", "check-2", "seed")
	})

	t.Run("another commit does not wait", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, wonTry)
		other := r.h
		other.sha = "9999999999999999999999999999999999999999"
		if err := record(r.s, other.check("build", 501, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
			t.Fatalf("write another commit in the gap: %v", err)
		}
		r.endsAfter(gapFactor * wonTry)
		if n := r.gaps(); n != 0 {
			t.Fatalf("the store keeps %d gaps after the last of them ended", n)
		}
	})

	t.Run("a caller that ends in the gap hands the lead on", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, wonTry)
		leaving, leave := context.WithCancel(t.Context())
		defer leave()
		first := r.check(leaving, "check-0", 500)
		r.mustWait(first)
		second := r.check(t.Context(), "check-1", 501)
		waitQueued(t, r.s, r.kv, r.h.key(), 2)
		leave()
		if err := r.returns("the caller that ended", first); !errors.Is(err, context.Canceled) {
			t.Fatalf("the caller that ended in the gap got %v, want its context's end", err)
		}
		r.mustWait(second)
		r.endsAfter(gapFactor * wonTry)
		if err := r.returns("the next caller", second); err != nil {
			t.Fatalf("the caller behind the one that ended: %v", err)
		}
		r.wantChecks("check-1", "seed")
	})

	t.Run("a caller with less time than the leader is written with it, or ends alone", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, wonTry)
		leader := r.check(t.Context(), "check-0", 500)
		r.mustWait(leader)
		joins := func(name string, id uint64, left time.Duration, queued int) <-chan error {
			t.Helper()
			ctx, cancel := r.fake.WithTimeout(t.Context(), left)
			t.Cleanup(cancel)
			write := r.check(ctx, name, id)
			waitQueued(t, r.s, r.kv, r.h.key(), queued)
			return write
		}
		const gap = gapFactor * wonTry
		ends := joins("check-1", 501, gap-1, 2)
		lasts := joins("check-2", 502, gap+recordBudget/2, 3)
		r.fake.Advance(gap - 1)
		if err := r.returns("the caller whose time ends in the gap", ends); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the caller whose time ended in the gap got %v, want its deadline", err)
		}
		r.fake.Advance(1)
		if err := errors.Join(r.returns("the leader", leader), r.returns("the caller whose time outlasts the gap", lasts)); err != nil {
			t.Fatalf("the leader and the caller whose time outlasts the gap: %v", err)
		}
		r.wantChecks("check-0", "check-2", "seed")
	})

	t.Run("Dispatch's writer, whose writes of a head end by themselves, leaves none", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, 0)
		conn, cleanup := connectNATS(t)
		defer cleanup()
		writer := dispatchWriter(t, conn, WithWriterClock(r.fake), WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(kv.Legacy(), slowPutJS{kv.WatchHandle(), func() { r.fake.Advance(wonTry) }}, kv.Streams())
		}))
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		writer.store.testHooks.gapHook = func(string) { leave() }
		for _, name := range []string{"check-0", "check-1"} {
			if _, err := writer.RecordRuns(ctx, []contracts.CIObservation{r.h.check(name, 500, "completed", "success", "2026-09-24T01:00:00Z")}); err != nil {
				t.Fatalf("%s: %v, want it written with no wait", name, err)
			}
		}
		r.wantChecks("check-0", "check-1", "seed")
	})

	t.Run("a request that ends soon waits only while it keeps the time of its own write", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, wonTry)
		r.fake.StepWall(time.Since(r.fake.Now()) + time.Hour)
		write := r.check(endsAt{t.Context(), r.fake.Now().Add(recordBudget + wonTry)}, "check-0", 500)
		r.mustWait(write)
		r.fake.Advance(wonTry)
		if err := r.returns("the write of a request that ends soon", write); err != nil {
			t.Fatalf("the write of a request that ends soon: %v", err)
		}
	})

	t.Run("a long won try holds the next write for half its retry budget, and leaves it the whole of it", func(t *testing.T) {
		t.Parallel()
		const half = recordBudget / 2
		r := newGapRig(t, RecordWait/gapFactor+time.Millisecond)
		write := r.check(t.Context(), "check-0", 500)
		r.mustWait(write)
		other, ctx := r.s.watcher.KV().WatchHandle(), testnats.Context(t)
		r.kv.onWrite(func(call int) error {
			if call > 1 {
				r.fake.Advance(wonTry)
				return nil
			}
			r.fake.Advance(half + time.Millisecond)
			entry, err := other.Get(ctx, r.h.key())
			if err != nil {
				return err
			}
			_, err = other.Update(ctx, r.h.key(), entry.Value(), entry.Revision())
			return err
		})
		r.endsAfter(half)
		if err := r.returns("a write that loses one race after a long won try", write); err != nil {
			t.Fatalf("the write lost its budget to the gap: %v", err)
		}
		if n := r.kv.writeCalls(); n != 3 {
			t.Fatalf("the record was put %d times, want the lost try, the other writer's and the won try", n)
		}
		r.endsAfter(gapFactor * wonTry)
	})

	for _, tc := range []struct {
		name                 string
		stall, younger, wait time.Duration
	}{
		{"a delivery behind a stalled put keeps the time of its own write", 3 * time.Second, 0, 0},
		{"a delivery behind a stalled put keeps the time of its own write where a younger one leads it", 3400 * time.Millisecond, 400 * time.Millisecond, 0},
		{"a delivery behind a slow put waits only while it keeps the time of its own write", 1500 * time.Millisecond, 0, 500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, 0)
			entered, release := r.kv.holdNextWrite()
			slow := r.check(t.Context(), "check-0", 500)
			testwait.Receive(t, "the slow put", entered)
			behind := r.check(t.Context(), "check-1", 501)
			waitQueued(t, r.s, r.kv, r.h.key(), 1)
			r.fake.Advance(tc.stall - tc.younger)
			want := []string{"check-0", "check-1", "seed"}
			var younger <-chan error
			if tc.younger > 0 {
				younger = r.check(t.Context(), "check-2", 502)
				waitQueued(t, r.s, r.kv, r.h.key(), 2)
				r.fake.Advance(tc.younger)
				want = []string{"check-0", "check-1", "check-2", "seed"}
			}
			release()
			if err := r.returns("the slow put", slow); err != nil {
				t.Fatalf("the slow put: %v", err)
			}
			if tc.wait > 0 {
				r.mustWait(behind)
				r.fake.Advance(tc.wait)
			}
			select {
			case <-r.waits:
				t.Fatalf("%s after it came the delivery still waits for other writers, want it written", tc.stall+tc.wait)
			case err := <-behind:
				if err != nil {
					t.Fatalf("the delivery behind the slow put: %v", err)
				}
			case <-testwait.Context(t).Done():
				t.Fatalf("%s after it came the delivery is not written", tc.stall+tc.wait)
			}
			if younger != nil {
				if err := r.returns("the younger delivery", younger); err != nil {
					t.Fatalf("the younger delivery: %v", err)
				}
			}
			r.wantChecks(want...)
		})
	}

	t.Run("a write that fails leaves no gap", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, 0)
		r.kv.onWrite(func(int) error {
			r.fake.Advance(wonTry)
			return natsgo.ErrMaxPayload
		})
		if err := r.returns("a refused write", r.check(t.Context(), "check-0", 500)); err == nil {
			t.Fatal("the refused write returned no error")
		}
		if n := r.gaps(); n != 0 {
			t.Fatalf("a write that did not land left %d gaps", n)
		}
	})

	t.Run("a second store's write lands at its first try", func(t *testing.T) {
		t.Parallel()
		r := newGapRig(t, wonTry)
		conn, cleanup := connectNATS(t)
		defer cleanup()
		second := openStore(t, conn)
		second.clock = noBackoffClock{standingFake()}
		var write <-chan error
		var waited error
		tries := 0
		second.testHooks.casHook = func(string) {
			if tries++; tries == 1 {
				write = r.check(context.Background(), "check-0", 500)
				waited = r.waitsNotWrites(write)
			}
		}
		if err := record(second, r.h.check("from-the-second-store", 600, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
			t.Fatalf("the second store's write: %v", err)
		}
		if waited != nil || tries != 1 {
			t.Fatalf("the second store needed %d tries, want one: %v", tries, waited)
		}
		r.endsAfter(gapFactor * wonTry)
		if err := r.returns("the first store's next write", write); err != nil {
			t.Fatalf("the first store's next write: %v", err)
		}
		r.wantChecks("check-0", "from-the-second-store", "seed")
	})
}

func TestTheRowOfAWriteIsKeptBeforeTheWriteIsSent(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, _ := wrapStore(t, conn, 0)
	h := failureHead
	sending, kept := "", 0
	s.testHooks.casHook = func(key string) {
		s.written.mu.Lock()
		record := s.written.keys[key]
		s.written.mu.Unlock()
		if record == nil || !bytes.Contains(record.buf, []byte(sending)) {
			return
		}
		if row, held := s.written.rowOf(key, 77, record.buf); held && row.Revision == 77 && row.SHA == h.sha {
			kept++
		}
		if _, _, held := s.written.take(key, record.revision, record.buf); held {
			t.Error("a write that is not answered yet gives its state to another write")
		}
	}
	for i := range 3 {
		sending = fmt.Sprintf("check-%d", i)
		if err := record(s, h.check(sending, uint64(500+i), "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
			t.Fatal(err)
		}
	}
	if kept != 3 {
		t.Fatalf("%d of 3 writes had kept their row when they were sent, so the store's copy decodes the others", kept)
	}
}
