package cistore

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lateFactsRig struct {
	t         *testing.T
	r, writer *missedRig
	conn      *natsgo.Conn
	ahead     atomic.Int64
	unread    bool

	mu   sync.Mutex
	held chan struct{}
}

func newLateFactsRig(t *testing.T) *lateFactsRig {
	t.Helper()
	url := testnats.URL(t)
	fake := clocktest.New(time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC))
	rig := func() (*missedRig, *natsgo.Conn) {
		conn := bustest.Connect(t, url)
		t.Cleanup(conn.Close)
		store, logs := openStore(t, conn, WithClock(fake), WithVerify(false)), &logtest.Buffer{}
		return &missedRig{fake: fake, heldRig: &heldRig{t: t, store: store, z: testSummarizer(store, heldDebounce), pub: &recPub{},
			logs: logs, logger: logging.NewWithWriter("test", logs)}}, conn
	}
	b := &lateFactsRig{t: t}
	b.r, b.conn = rig()
	b.writer, _ = rig()
	s := b.r.store
	base := s.watcher.KV()
	s.watcher.Stop()
	s.watcher = kvwatch.New("cistore", base, ciCache{s}, kvwatch.WithBeforeApply(b.beforeApply), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithNow(func() time.Time { return time.Now().Add(time.Duration(b.ahead.Load())) }))
	s.watcher.Start()
	t.Cleanup(func() { s.StopWatch() })
	t.Cleanup(b.letGo)
	b.follow()
	return b
}

func (b *lateFactsRig) beforeApply(kvwatch.Read) {
	b.mu.Lock()
	held := b.held
	b.mu.Unlock()
	if held != nil {
		<-held
	}
}

func (b *lateFactsRig) letGo() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.held != nil {
		close(b.held)
		b.held = nil
	}
}

func (b *lateFactsRig) follow() {
	b.t.Helper()
	if err := b.r.store.watcher.WaitFollowing(testwait.Context(b.t)); err != nil {
		b.t.Fatalf("wait for the copy to follow: %v", err)
	}
}

func (b *lateFactsRig) fall() {
	b.t.Helper()
	b.mu.Lock()
	b.held = make(chan struct{})
	b.mu.Unlock()
	if err := b.r.store.Rewatch(testwait.Context(b.t), b.conn); err != nil {
		b.t.Fatalf("start a new read: %v", err)
	}
	if b.r.store.watcher.Following() {
		b.t.Fatal("the copy still follows")
	}
}

func (b *lateFactsRig) catchUp() {
	b.t.Helper()
	b.letGo()
	b.ahead.Store(0)
	if b.unread {
		b.r.store.watcher.Start()
	}
	b.follow()
}

type lateFact struct {
	name   string
	before func(t *testing.T, r *missedRig, h head)
	first  string
	late   func(t *testing.T, s *Store, h head)
	want   func(t *testing.T, sum Summary)
}

func unnumberedWorkflow(t *testing.T, s *Store, h head, suite, name string, id int) {
	t.Helper()
	observations := contracts.GithubSuiteEventObservations("workflow_run", map[string]any{
		"repository": map[string]any{"name": h.repo, "owner": map[string]any{"login": h.owner}},
		"workflow":   map[string]any{"name": name},
		"workflow_run": map[string]any{
			"id": id, "name": name, "check_suite_id": suite, "head_sha": h.sha,
			"event": "pull_request", "path": ".github/workflows/" + name + ".yaml",
			"run_attempt": 1, "run_started_at": "2026-11-19T15:39:00Z", "pull_requests": []any{},
		},
	})
	if len(observations) != 1 || observations[0].Number != "" {
		t.Fatalf("the workflow delivery mapped to %+v, want one fact with no pull request", observations)
	}
	if _, err := s.RecordSuiteEventHeld(testwait.Context(t), observations[0]); err != nil {
		t.Errorf("the workflow of run 101 answered %v, want it recorded", err)
	}
}

func eventRunList(sum Summary) string {
	text := ""
	for _, run := range sum.CheckRunDetails {
		text += fmt.Sprintf("%s/%d/%s ", run.Name, run.ID, run.Conclusion)
	}
	return text
}

func lateFacts() []lateFact {
	unnumbered := func(t *testing.T, s *Store, observation contracts.CIObservation) {
		t.Helper()
		observation.Number = ""
		if _, err := s.RecordHeld(testwait.Context(t), observation); err != nil {
			t.Errorf("a late CI event answered %v, want it recorded", err)
		}
	}
	replaced := func(name, started, ended string) lateFact {
		return lateFact{
			name,
			func(t *testing.T, r *missedRig, h head) {
				for i, at := range []string{"00", "10", "20"} {
					if _, err := r.store.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
						SuiteID: "501", Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "9501", Attempt: i + 1,
						RunStartedAt: "2026-11-19T15:" + at + ":00Z", RunEndedAt: "2026-11-19T15:" + at[:1] + "6:00Z"}); err != nil {
						t.Fatal(err)
					}
				}
				failed := actionsRun(h, "test", 101, "501", started, ended)
				failed.Conclusion = "failure"
				r.record(failed, actionsRun(h, "test", 201, "501", "2026-11-19T15:21:00Z", "2026-11-19T15:25:00Z"))
				awaitRowAtStored(t, r.store, h)
				r.job(h, 201, 3)
				r.record(completedSuite(h, "501", 1, "2026-11-19T15:26:00Z"))
			},
			"test/101/failure test/201/success ",
			func(t *testing.T, s *Store, h head) {
				if _, err := s.NoteJobAttempt(testwait.Context(t), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 101, Attempt: 2}); err != nil {
					t.Errorf("the late attempt of job 101 answered %v, want it recorded", err)
				}
			},
			func(t *testing.T, sum Summary) {
				if got := eventRunList(sum); got != "test/201/success " || *sum.RunCounts != (RunCounts{Passed: 1}) || fmt.Sprint(sum.SupersededRunIDs) != "[101]" {
					t.Errorf("the event lists %q, replaces %v and counts %+v; want run 201 alone, with run 101 replaced", got, sum.SupersededRunIDs, *sum.RunCounts)
				}
			},
		}
	}
	return []lateFact{
		{
			"a failed run after a pass",
			func(t *testing.T, r *missedRig, h head) {
				recordRunDelivery(t, r, h, actionsRun(h, "test", 102, "502", "2026-11-19T15:40:00Z", "2026-11-19T15:46:00Z"))
				recordWorkflowDelivery(t, r, h, "502", "grade-tests", 702, 1)
				r.record(completedSuite(h, "502", 1, "2026-11-19T15:50:00Z"))
			},
			"test/102/success ",
			func(t *testing.T, s *Store, h head) {
				run := actionsRun(h, "test", 101, "501", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z")
				run.Conclusion = "failure"
				unnumbered(t, s, run)
				unnumberedWorkflow(t, s, h, "501", "experiment-tests", 701)
				unnumbered(t, s, completedSuite(h, "501", 1, "2026-11-19T15:50:00Z"))
			},
			func(t *testing.T, sum Summary) {
				if got := eventRunList(sum); got != "test/101/failure test/102/success " || *sum.RunCounts != (RunCounts{Failed: 1, Passed: 1}) {
					t.Errorf("the event lists %q and counts %+v; want run 101 failed beside run 102 passed", got, *sum.RunCounts)
				}
			},
		},
		replaced("the attempt of a replaced failure with no start", "", "2026-11-19T15:20:05Z"),
		replaced("the attempt of a replaced failure with a late start", "2026-11-19T15:20:05Z", "2026-11-19T15:20:09Z"),
	}
}

func eventsOfHead(t *testing.T, pub *recPub, h head) []string {
	t.Helper()
	var events []string
	for _, env := range pub.all() {
		var of struct {
			Number string `json:"number"`
			SHA    string `json:"sha"`
		}
		if err := json.Unmarshal([]byte(env.Payload), &of); err != nil {
			t.Fatal(err)
		}
		if of.Number == h.number && of.SHA == h.sha {
			events = append(events, env.Payload)
		}
	}
	return events
}

func TestALateFactReportsAgainWhileTheCopyIsBehind(t *testing.T) {
	modes := []struct {
		name string
		set  func(b *lateFactsRig)
	}{
		{"the copy follows", nil},
		{"the copy stopped following", (*lateFactsRig).fall},
		{"the copy is past its stale bound", func(b *lateFactsRig) {
			b.fall()
			b.ahead.Store(int64(3 * time.Minute))
			if err := b.r.store.watcher.Servable(); err == nil {
				b.t.Fatal("three minutes on the copy is still servable")
			}
		}},
		{"the copy has not read yet", func(b *lateFactsRig) {
			unread(b.t, b.r.store)
			b.unread = true
		}},
	}
	for i, facts := range lateFacts() {
		t.Run(facts.name, func(t *testing.T) {
			var following []string
			for _, mode := range modes {
				t.Run(mode.name, func(t *testing.T) {
					b := newLateFactsRig(t)
					known := missedHead(9100 + i)
					missed := known
					missed.number += "1"
					facts.before(t, b.r, known)
					if got := b.r.settle(known); got != 1 {
						t.Fatalf("before the late fact the first pull request got %d events, want 1", got)
					}
					if got := eventRunList(b.r.settled()); got != facts.first {
						t.Fatalf("before the late fact the event lists %q and replaces %v, want %q", got, b.r.settled().SupersededRunIDs, facts.first)
					}
					if mode.set != nil {
						mode.set(b)
					}
					facts.before(t, b.writer, missed)
					b.writer.settle(missed)
					if got := eventsOfHead(t, b.writer.pub, missed); len(got) != 1 {
						t.Fatalf("before the late fact the second pull request got %d events, want 1", len(got))
					}
					if mode.set == nil {
						awaitRowAtStored(t, b.r.store, missed)
					} else if b.r.store.watcher.Following() {
						t.Fatal("the copy follows again before the late fact")
					}
					facts.late(t, b.r.store, known)
					if mode.set != nil {
						if b.r.store.watcher.Following() {
							t.Fatal("the copy follows again before the late fact is written")
						}
						b.catchUp()
					}
					b.r.settle(known)
					b.r.settle(missed)
					first, second := eventsOfHead(t, b.r.pub, known), eventsOfHead(t, b.r.pub, missed)
					t.Logf("BEHIND %s | %s | events %d and %d", facts.name, mode.name, len(first)-1, len(second))
					if len(first) != 2 || len(second) != 1 {
						t.Fatalf("the late fact brought %d and %d events, want one for each of the two pull requests", len(first)-1, len(second))
					}
					got := []string{first[1], second[0]}
					for _, payload := range got {
						var sum Summary
						if err := json.Unmarshal([]byte(payload), &sum); err != nil {
							t.Fatal(err)
						}
						facts.want(t, sum)
					}
					if mode.set == nil {
						following = got
						t.Logf("BEHIND payload %s", got[1])
					} else if !slices.Equal(got, following) {
						t.Errorf("the events differ from those of a copy that follows:\n%s\n%s", got, following)
					}
				})
			}
		})
	}
}
