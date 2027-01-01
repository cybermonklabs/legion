package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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
	answers func(call int) error
	calls   int
	getErr  error
	getHold func()
	written map[string][]writtenState

	queueChanged chan struct{}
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
	act, answers := k.act, k.answers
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
		if answers != nil {
			if err := answers(call); err != nil {
				return 0, err
			}
		}
	}
	return revision, err
}

func (k *writeKV) onAnswer(answers func(call int) error) {
	k.mu.Lock()
	k.answers = answers
	k.mu.Unlock()
}

func (k *writeKV) onWrite(act func(call int) error) {
	k.mu.Lock()
	k.act = act
	k.calls = 0
	k.mu.Unlock()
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

func record(s *Store, observation contracts.CIObservation) error {
	key := Key(observation.Owner, observation.Repo, observation.Number, observation.SHA)
	if observation.CheckName == "" {
		return recordFor(fmt.Sprintf("RecordSuite of suite %s (%s) on %s to return", observation.SuiteID, observation.Status, key), func() error {
			return errorOf(s.RecordSuite(context.Background(), observation))
		})
	}
	return recordFor(fmt.Sprintf("Record of check %s (run %d, %s) on %s to return", observation.CheckName, observation.CheckRunID, observation.Status, key), func() error {
		return errorOf(s.Record(context.Background(), observation))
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
		SuiteID: id, AppID: "15368", Status: status, Conclusion: conclusion, ObservedAt: observedAt, SuiteNoRuns: status == "completed",
	}
}

func evidenceHead(h head) contracts.CIHead {
	return contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
}

func droppedRun(h head, number string, id uint64) contracts.CIObservation {
	return contracts.CIObservation{Owner: h.owner, Repo: h.repo, Number: number, SHA: h.sha, AppID: contracts.GithubActionsAppID,
		CheckName: "tester", CheckRunID: id, SuiteID: "9000", Status: "completed", Conclusion: "success"}
}

func queued(s *Store, key string) int {
	s.combineMu.Lock()
	defer s.combineMu.Unlock()
	if c := s.combiners[key]; c != nil {
		return len(c.queue)
	}
	return 0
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
