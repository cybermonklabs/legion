//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type CiRecordRig struct {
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

func NewCIRecordRig(t *testing.T) *CiRecordRig {
	return &CiRecordRig{t: t, runs: map[ciSuiteKey]map[int64]bool{}, done: map[ciSuiteKey]cieventstest.Suite{}}
}

func (r *CiRecordRig) Attach(pool *store.Pool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seed = cieventstest.New(r.t, pool)
}

func (r *CiRecordRig) W() *cieventstest.Writer {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seed == nil {
		r.t.Fatal("the CI record rig writes into no database: attach it to its server's pool first")
	}
	return r.seed
}

func ApplyCIEnvelopes(t *testing.T, pool *store.Pool, epoch int64, seq *atomic.Uint64, envelopes ...contracts.Envelope) {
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
		return testnatsstream.NotificationsStream
	}
}

func CiRecordSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

const CiWorkflowPath = ".github/workflows/ci.yaml"

func CiTime(t *testing.T, text string) time.Time {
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

func (r *CiRecordRig) Webhook(repo, sha, name string, id int64, status, conclusion, observedAt string) {
	r.t.Helper()
	started, completed := "", ""
	if status == "completed" {
		completed = observedAt
	} else {
		started = observedAt
	}
	r.ActionsRun(repo, sha, name, id, id, status, conclusion, started, completed)
	r.WorkflowRun(repo, sha, id, CiWorkflowPath, "pull_request", id, 1, CiAttemptStartedAt)
}

func (r *CiRecordRig) ActionsRun(repo, sha, name string, id, suite int64, status, conclusion, startedAt, completedAt string) {
	r.t.Helper()
	r.W().Runs(cieventstest.Run{Repo: repo, SHA: sha, Name: name, ID: id, SuiteID: suite, Status: status, Conclusion: conclusion,
		StartedAt: CiTime(r.t, startedAt), CompletedAt: CiTime(r.t, completedAt)})
	r.counted(ciSuiteKey{repo, sha, suite}, id)
}

func (r *CiRecordRig) WorkflowRun(repo, sha string, suite int64, path, event string, runID int64, attempt int, runStartedAt string) {
	r.t.Helper()
	key := ciSuiteKey{repo, sha, suite}
	started := CiTime(r.t, runStartedAt).Add(-time.Duration(max(attempt, 1)-1) * time.Minute)
	s := cieventstest.Suite{Repo: repo, SHA: sha, ID: suite, RunID: runID, Attempt: attempt, Path: path, Event: event, StartedAt: started}
	r.mu.Lock()
	s.Count = len(r.runs[key])
	r.done[key] = s
	r.mu.Unlock()
	r.W().Suite(s)
}

func (r *CiRecordRig) counted(key ciSuiteKey, id int64) {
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
		r.W().Suite(s)
	}
}

const CiSuiteStartedAt = "2026-11-12T09:00:00Z"

type CiWorkflowRun struct {
	Suite     int64
	Path      string
	Event     string
	RunID     int64
	Attempt   int
	StartedAt string
}

func DeliverCIRuns(t *testing.T, rig *CiRecordRig, repo, sha string, runs []map[string]any, workflows ...CiWorkflowRun) {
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
			suite = CiRunIDOf(run)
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
	rig.W().RunObjects(repo, sha, objects...)
	given := map[int64][]CiWorkflowRun{}
	for _, run := range workflows {
		given[run.Suite] = append(given[run.Suite], run)
	}
	for _, s := range order {
		suite := cieventstest.Suite{Repo: repo, SHA: sha, ID: s.id, AppID: s.app, Count: len(members[s.id])}
		if s.app != 0 && s.app != cichecks.GitHubActionsAppID {
			rig.W().Suite(suite)
			continue
		}
		suite.AppID = cichecks.GitHubActionsAppID
		suite.Path, suite.Event, suite.RunID, suite.Attempt = CiWorkflowPath, "pull_request", s.id, 1
		suite.StartedAt = CiTime(t, CiSuiteStartedAt)
		if attempts := given[s.id]; len(attempts) > 0 {
			newest := attempts[0]
			for _, attempt := range attempts {
				if attempt.Attempt > newest.Attempt {
					newest = attempt
				}
			}
			suite.Path, suite.Event, suite.RunID, suite.Attempt = newest.Path, newest.Event, newest.RunID, max(newest.Attempt, 1)
			suite.StartedAt = CiTime(t, newest.StartedAt).Add(-time.Duration(suite.Attempt-1) * time.Minute)
			suite.Starts = make([]time.Time, suite.Attempt)
			for _, attempt := range attempts {
				if attempt.Attempt >= 1 && attempt.Attempt <= suite.Attempt {
					suite.Starts[attempt.Attempt-1] = CiTime(t, attempt.StartedAt)
				}
			}
		}
		if suite.Attempt > 1 {
			newestOfName := map[string]int64{}
			for _, run := range members[s.id] {
				name, _ := run["name"].(string)
				newestOfName[name] = max(newestOfName[name], CiRunIDOf(run))
			}
			var latest, earlier []int64
			for _, run := range members[s.id] {
				name, _ := run["name"].(string)
				if id := CiRunIDOf(run); id == newestOfName[name] {
					latest = append(latest, id)
				} else {
					earlier = append(earlier, id)
				}
			}
			suite.Count = len(latest)
			rig.W().Place(repo, sha, suite.RunID, suite.Attempt, latest...)
			if len(earlier) > 0 {
				rig.W().Place(repo, sha, suite.RunID, suite.Attempt-1, earlier...)
			}
		}
		rig.W().Suite(suite)
	}
}
