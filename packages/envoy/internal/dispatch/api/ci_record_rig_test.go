package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type ciRecordRig struct {
	t    *testing.T
	mu   sync.Mutex
	seed *cieventstest.Writer
	runs map[ciSuiteKey]map[int64]bool
	done map[ciSuiteKey]cieventstest.Suite
}

type ciSuiteKey struct {
	repo, sha string
	suite     int64
}

func newCIRecordRig(t *testing.T) *ciRecordRig {
	return &ciRecordRig{t: t, runs: map[ciSuiteKey]map[int64]bool{}, done: map[ciSuiteKey]cieventstest.Suite{}}
}

func (r *ciRecordRig) attach(pool *store.Pool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seed = cieventstest.New(r.t, pool)
}

func (r *ciRecordRig) w() *cieventstest.Writer {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seed == nil {
		r.t.Fatal("the CI record rig writes into no database: attach it to its server's pool first")
	}
	return r.seed
}

func applyCIEnvelopes(t *testing.T, pool *store.Pool, epoch int64, seq *atomic.Uint64, envelopes ...contracts.Envelope) {
	t.Helper()
	cieventstest.ActivateLongAgo(t, pool)
	published := time.Now().UTC().Truncate(time.Second)
	raws := make([]cievents.Raw, len(envelopes))
	for index, item := range envelopes {
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("encode the message on %s: %v", item.Topic, err)
		}
		raws[index] = cievents.Raw{Stream: ciStreamOf(item.Topic), Subject: item.Topic, Data: data, StreamEpoch: epoch,
			StreamSeq: seq.Add(1), PublishedAt: published.Add(time.Duration(index) * time.Second)}
	}
	cieventstest.Apply(t, pool, raws...)
}

// ciStreamOf names the stream a CI message is published on: the intake takes a subject only from
// its own stream (cievents' subjectKind).
func ciStreamOf(subject string) string {
	switch {
	case strings.HasPrefix(subject, cievidence.CopiesSubjectPrefix):
		return cievidence.CopiesStream
	case strings.HasPrefix(subject, cievidence.ReceiptsSubjectPrefix):
		return cievidence.ReceiptsStream
	default:
		return bus.Stream
	}
}

func ciRecordSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

const ciWorkflowPath = ".github/workflows/ci.yaml"

func ciTime(t *testing.T, text string) time.Time {
	t.Helper()
	if text == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatalf("parse the time %q: %v", text, err)
	}
	return parsed
}

func (r *ciRecordRig) webhook(repo, sha, name string, id int64, status, conclusion, observedAt string) {
	r.t.Helper()
	started, completed := "", ""
	if status == "completed" {
		completed = observedAt
	} else {
		started = observedAt
	}
	r.actionsRun(repo, sha, name, id, id, status, conclusion, started, completed)
	r.workflowRun(repo, sha, id, ciWorkflowPath, "pull_request", id, 1, ciAttemptStartedAt)
}

func (r *ciRecordRig) actionsRun(repo, sha, name string, id, suite int64, status, conclusion, startedAt, completedAt string) {
	r.t.Helper()
	r.w().Runs(cieventstest.Run{Repo: repo, SHA: sha, Name: name, ID: id, SuiteID: suite, Status: status, Conclusion: conclusion,
		StartedAt: ciTime(r.t, startedAt), CompletedAt: ciTime(r.t, completedAt)})
	r.counted(ciSuiteKey{repo, sha, suite}, id)
}

func (r *ciRecordRig) workflowRun(repo, sha string, suite int64, path, event string, runID int64, attempt int, runStartedAt string) {
	r.t.Helper()
	key := ciSuiteKey{repo, sha, suite}
	started := ciTime(r.t, runStartedAt).Add(-time.Duration(max(attempt, 1)-1) * time.Minute)
	s := cieventstest.Suite{Repo: repo, SHA: sha, ID: suite, RunID: runID, Attempt: attempt, Path: path, Event: event, StartedAt: started}
	r.mu.Lock()
	s.Count = len(r.runs[key])
	r.done[key] = s
	r.mu.Unlock()
	r.w().Suite(s)
}

func (r *ciRecordRig) counted(key ciSuiteKey, id int64) {
	r.t.Helper()
	r.mu.Lock()
	if r.runs[key] == nil {
		r.runs[key] = map[int64]bool{}
	}
	added := !r.runs[key][id]
	r.runs[key][id] = true
	s, done := r.done[key]
	s.Count = len(r.runs[key])
	if done && added {
		r.done[key] = s
	}
	r.mu.Unlock()
	if done && added {
		r.w().Suite(s)
	}
}

const ciSuiteStartedAt = "2026-11-12T09:00:00Z"

type ciWorkflowRun struct {
	suite     int64
	path      string
	event     string
	runID     int64
	attempt   int
	startedAt string
}

func deliverCIRuns(t *testing.T, rig *ciRecordRig, repo, sha string, runs []map[string]any, workflows ...ciWorkflowRun) {
	t.Helper()
	objects := make([]map[string]any, 0, len(runs))
	type suiteOf struct {
		id, app int64
	}
	var order []suiteOf
	members := map[int64][]map[string]any{}
	for _, run := range runs {
		object := run
		suite := ciRunSuiteOf(run)
		if suite == 0 {
			suite = ciRunIDOf(run)
			object = make(map[string]any, len(run)+1)
			for key, value := range run {
				object[key] = value
			}
			object["check_suite"] = map[string]any{"id": suite}
		}
		objects = append(objects, object)
		if len(members[suite]) == 0 {
			order = append(order, suiteOf{suite, ciRunAppOf(run)})
		}
		members[suite] = append(members[suite], object)
	}
	rig.w().RunObjects(repo, sha, objects...)
	given := map[int64][]ciWorkflowRun{}
	for _, run := range workflows {
		given[run.suite] = append(given[run.suite], run)
	}
	for _, s := range order {
		suite := cieventstest.Suite{Repo: repo, SHA: sha, ID: s.id, AppID: s.app, Count: len(members[s.id])}
		if s.app != 0 && s.app != cichecks.GitHubActionsAppID {
			rig.w().Suite(suite)
			continue
		}
		suite.AppID = cichecks.GitHubActionsAppID
		suite.Path, suite.Event, suite.RunID, suite.Attempt = ciWorkflowPath, "pull_request", s.id, 1
		suite.StartedAt = ciTime(t, ciSuiteStartedAt)
		if attempts := given[s.id]; len(attempts) > 0 {
			newest := attempts[0]
			for _, attempt := range attempts {
				if attempt.attempt > newest.attempt {
					newest = attempt
				}
			}
			suite.Path, suite.Event, suite.RunID, suite.Attempt = newest.path, newest.event, newest.runID, max(newest.attempt, 1)
			suite.StartedAt = ciTime(t, newest.startedAt).Add(-time.Duration(suite.Attempt-1) * time.Minute)
			suite.Starts = make([]time.Time, suite.Attempt)
			for _, attempt := range attempts {
				if attempt.attempt >= 1 && attempt.attempt <= suite.Attempt {
					suite.Starts[attempt.attempt-1] = ciTime(t, attempt.startedAt)
				}
			}
		}
		if suite.Attempt > 1 {
			newestOfName := map[string]int64{}
			for _, run := range members[s.id] {
				name, _ := run["name"].(string)
				newestOfName[name] = max(newestOfName[name], ciRunIDOf(run))
			}
			var latest, earlier []int64
			for _, run := range members[s.id] {
				name, _ := run["name"].(string)
				if id := ciRunIDOf(run); id == newestOfName[name] {
					latest = append(latest, id)
				} else {
					earlier = append(earlier, id)
				}
			}
			suite.Count = len(latest)
			rig.w().Place(repo, sha, suite.RunID, suite.Attempt, latest...)
			if len(earlier) > 0 {
				rig.w().Place(repo, sha, suite.RunID, suite.Attempt-1, earlier...)
			}
		}
		rig.w().Suite(suite)
	}
}
