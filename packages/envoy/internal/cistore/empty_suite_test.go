package cistore

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	natsgo "github.com/nats-io/nats.go"
)

var emptySuiteApps = []string{"5789269", "5341243", "5447700"}

const actionsApp = "15368"

// If this test fails because it is brittle, delete it.
func TestAQueuedSuiteHoldsAHeadOnlyIfItIsActionsOrOfNoApp(t *testing.T) {
	t.Parallel()
	if contracts.GithubActionsAppID != actionsApp {
		t.Fatalf("contracts.GithubActionsAppID is %q, want GitHub Actions' App id %q", contracts.GithubActionsAppID, actionsApp)
	}
	queued := func(id, app string) Suite {
		return Suite{ID: id, AppID: app, Status: "queued", ObservedAt: "2026-11-22T01:00:00Z"}
	}
	for i, tc := range []struct {
		name string
		edit func(st *State)
		want int
	}{
		{"another App's queued suite beside finished runs", func(st *State) {
			st.Suites["200"] = queued("200", "5789269")
		}, 1},
		{"three Apps' queued suites beside finished runs", func(st *State) {
			for i, app := range emptySuiteApps {
				id := string(rune('a' + i))
				st.Suites[id] = queued(id, app)
			}
		}, 1},
		{"GitHub Actions' queued suite", func(st *State) {
			st.Suites["200"] = queued("200", actionsApp)
		}, 0},
		{"three Apps' queued suites beside GitHub Actions' queued suite", func(st *State) {
			for i, app := range emptySuiteApps {
				id := string(rune('a' + i))
				st.Suites[id] = queued(id, app)
			}
			st.Suites["200"] = queued("200", actionsApp)
		}, 0},
		{"a queued suite the record names no App for", func(st *State) {
			st.Suites["200"] = queued("200", "")
		}, 0},
		{"another App's queued suite beside a run in progress", func(st *State) {
			st.Suites["200"] = queued("200", "5789269")
			st.Checks["review"] = Check{Name: "review", CheckRunID: 803, URL: "https://example-host/runs/803", Status: "in_progress", ObservedAt: "2026-11-22T01:00:00Z"}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, fake := newHeldRigOnFake(t)
			h := head{"example-org", "example-repo", "70", "e3b70000000000000000000000000000000000" + string(rune('a'+i)) + "0"}
			now := fake.Now()
			putRecord(t, r.store, h, func(st *State) {
				st.LastEventAt = now.Add(-time.Hour).UnixMilli()
				tc.edit(st)
			})
			r.pass(now.UnixMilli())
			r.pass(now.Add(time.Second).UnixMilli())
			if got := r.pub.count(); got != tc.want {
				t.Fatalf("the record published %d settlements over two passes, want %d", got, tc.want)
			}
		})
	}
}

func TestASettledHeadIsNotPublishedAgainUntilALaterRun(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	before := openStore(t, conn, WithClock(fake))
	held := head{"example-org", "example-repo", "64", "e3b7000000000000000000000000000000000064"}
	settled := head{"example-org", "example-repo", "65", "e3b7000000000000000000000000000000000065"}
	putRecord(t, before, held, heldBeforeTheChange(fake.Now()))
	putRecord(t, before, settled, func(st *State) {
		heldBeforeTheChange(fake.Now())(st)
		st.SettledEmitted, st.EmittedCount = true, 1
	})

	r := startedRig(t, conn, WithClock(fake))
	first := fake.Now().UnixMilli()
	r.pass(first)
	wantTopics(t, r.pub, "the first pass", checksTopic(held))
	second := first + time.Minute.Milliseconds()
	r.pass(second)
	wantTopics(t, r.pub, "the first pass and a pass a minute later", checksTopic(held))

	fake.Set(time.UnixMilli(second))
	r.record(settled.check("deploy", 804, "completed", "success", "2026-11-22T04:00:00Z"))
	third := cachedAsStored(t, r.store, settled).LastEventAt + time.Minute.Milliseconds()
	r.pass(third)
	wantTopics(t, r.pub, "the passes up to the first after the later run", checksTopic(held), checksTopic(settled))
	var sum Summary
	if err := json.Unmarshal([]byte(r.pub.last().Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	if sum.SupersededSettlement != "true" {
		t.Fatalf("the later run's settlement has superseded_settlement %q, want \"true\"", sum.SupersededSettlement)
	}
	r.pass(third + time.Minute.Milliseconds())
	wantTopics(t, r.pub, "the passes up to a minute after the later run's settlement", checksTopic(held), checksTopic(settled))
}

func TestAHeadReArmedByASuiteRequestSettlesOnceItsRunsFinish(t *testing.T) {
	t.Parallel()
	r, fake := newHeldRigOnFake(t)
	h := head{"example-org", "example-repo", "67", "e3b7000000000000000000000000000000000067"}
	putRecord(t, r.store, h, func(st *State) {
		heldBeforeTheChange(fake.Now())(st)
		st.LastEventAt = fake.Now().Add(-time.Hour).UnixMilli()
		st.Generation, st.EmittedCount = 2, 1
		st.Checks["review"] = Check{Name: "review", CheckRunID: 805, URL: "https://example-host/runs/805", Status: "queued", ObservedAt: "2026-11-22T01:00:00Z"}
	})
	r.pass(fake.Now().UnixMilli())
	if got := r.pub.count(); got != 0 {
		t.Fatalf("the re-armed head published %d settlements while its run is queued, want none", got)
	}

	r.record(h.check("review", 805, "completed", "success", "2026-11-22T04:00:00Z"))
	st := cachedAsStored(t, r.store, h)
	r.pass(st.LastEventAt + heldDebounce.Milliseconds())
	if got := r.pub.count(); got != 1 {
		t.Fatalf("the re-armed head published %d settlements once its run finished, want 1", got)
	}
	var sum Summary
	if err := json.Unmarshal([]byte(r.pub.last().Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	if sum.SupersededSettlement != "true" {
		t.Fatalf("the settlement has superseded_settlement %q, want \"true\"", sum.SupersededSettlement)
	}
}

func checksTopic(h head) string {
	return contracts.GithubSubject(h.owner, h.repo, "pr."+h.number+".checks")
}

func heldBeforeTheChange(now time.Time) func(st *State) {
	return func(st *State) {
		st.LastEventAt = now.Add(-2 * time.Hour).UnixMilli()
		st.Suites["6200"] = Suite{ID: "6200", AppID: "5789269", Status: "queued", ObservedAt: "2026-11-22T01:00:00Z"}
	}
}

func putRecord(t *testing.T, s *Store, h head, edit func(st *State)) {
	t.Helper()
	st := State{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Checks: map[string]Check{
			"build": {Name: "build", CheckRunID: 801, URL: "https://example-host/runs/801", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
			"test":  {Name: "test", CheckRunID: 802, URL: "https://example-host/runs/802", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
		},
		Suites: map[string]Suite{
			"100": {ID: "100", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z", LatestRuns: countedNoRuns},
		},
		Generation: 1,
		Schema:     recordSchema,
	}
	edit(&st)
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	for id, suite := range st.Suites {
		if suite.Status != "completed" {
			wire["suites"].(map[string]any)[id].(map[string]any)["run_count"] = 0
		}
	}
	if raw, err = json.Marshal(wire); err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
		t.Fatalf("store the record: %v", err)
	}
	waitCached(t, s, h.key(), func(cached State) bool {
		return cached.LastEventAt == st.LastEventAt && cached.SettledEmitted == st.SettledEmitted && len(cached.Checks) == len(st.Checks)
	})
}

func startedRig(t *testing.T, conn *natsgo.Conn, options ...Option) *heldRig {
	t.Helper()
	store := openStore(t, conn, options...)
	logs := &logtest.Buffer{}
	return &heldRig{
		t:      t,
		store:  store,
		z:      testSummarizer(store, heldDebounce),
		pub:    &recPub{},
		logs:   logs,
		logger: logging.NewWithWriter("test", logs),
	}
}

func wantTopics(t *testing.T, pub *recPub, what string, topics ...string) {
	t.Helper()
	got := make([]string, 0, len(topics))
	for _, published := range pub.all() {
		got = append(got, published.Topic)
	}
	if !slices.Equal(got, topics) {
		t.Fatalf("%s: settlements published on %q, want %q", what, got, topics)
	}
}
