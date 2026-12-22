package api

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciRecordRig writes Dispatch's CI record of a test's server, in the server's own database, as the
// CI-lane intake writes it from GitHub's deliveries (cieventstest), so the results routes, the
// check states settler and the merge bot gate read it as they read production's. A rig made before
// its server writes nothing until attach gives it the server's pool. It keeps the runs it wrote
// into each suite of each head, by id, so a suite it completes counts each run once however often
// it was written.
type ciRecordRig struct {
	t    *testing.T
	mu   sync.Mutex
	seed *cieventstest.Writer
	runs map[ciSuiteKey]map[int64]bool
	done map[ciSuiteKey]cieventstest.Suite
}

// ciSuiteKey is one suite of one head.
type ciSuiteKey struct {
	repo, sha string
	suite     int64
}

func newCIRecordRig(t *testing.T) *ciRecordRig {
	return &ciRecordRig{t: t, runs: map[ciSuiteKey]map[int64]bool{}, done: map[ciSuiteKey]cieventstest.Suite{}}
}

// attach makes the rig write into pool, the database of its test's server.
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

// applyCIEnvelopes applies envelopes, the CI lane's messages, to Dispatch's CI record in pool as the
// CI-lane intake applies a batch it takes off the stream (cieventstest.Apply), on a lane activated
// long before them (cieventstest.ActivateLongAgo): each at the next sequence of seq in the stream
// epoch epoch, published a second after the one before.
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
		raws[index] = cievents.Raw{Subject: item.Topic, Data: data, StreamEpoch: epoch, StreamSeq: seq.Add(1),
			PublishedAt: published.Add(time.Duration(index) * time.Second)}
	}
	cieventstest.Apply(t, pool, raws...)
}

// ciRecordSHA is the head commit of pull request number in a test of the record: each number's own.
func ciRecordSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

// ciWorkflowPath is the workflow file of each GitHub Actions suite the record helpers complete with
// no workflow file of its own: a pull request's run, as the CI of these tests is.
const ciWorkflowPath = ".github/workflows/ci.yaml"

// ciTime is text, a GitHub time, as a time; "" is the zero time.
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

// webhook writes a GitHub Actions run of repo at sha alone in a suite of its own, whose id is the
// run's, with that suite whole: its one attempt, a pull_request run of ciWorkflowPath, and its
// completion counting the run, so the record holds what the selection needs to decide the run.
// observedAt is when it completed, for a completed run, else when it started.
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

// actionsRun writes a GitHub Actions run of repo at sha in suite, with its start and end, "" where
// it has none, and nothing of its suite: until workflowRun completes the suite, the record holds a
// gap of it.
func (r *ciRecordRig) actionsRun(repo, sha, name string, id, suite int64, status, conclusion, startedAt, completedAt string) {
	r.t.Helper()
	r.w().Runs(cieventstest.Run{Repo: repo, SHA: sha, Name: name, ID: id, SuiteID: suite, Status: status, Conclusion: conclusion,
		StartedAt: ciTime(r.t, startedAt), CompletedAt: ciTime(r.t, completedAt)})
	r.counted(ciSuiteKey{repo, sha, suite}, id)
}

// workflowRun completes GitHub Actions suite of repo at sha: attempts 1 to attempt of workflow run
// runID, an event run of path, the newest started at runStartedAt, and the suite's completion,
// counting every run the rig wrote into it.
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

// counted adds run id to key's runs, and where it is new and the rig had completed the suite,
// completes it again, so its completion counts the run.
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

// ciSuiteStartedAt is when the one attempt of each GitHub Actions suite that deliverCIRuns completes
// with no facts of its own started, before every run of the tests.
const ciSuiteStartedAt = "2026-11-12T09:00:00Z"

// ciWorkflowRun is one attempt of a GitHub Actions suite's workflow run, as the workflow_run
// delivery GitHub sends for that attempt carries it: the suite, the workflow file, the event, the
// workflow run's id, the attempt's number and its start.
type ciWorkflowRun struct {
	suite     int64
	path      string
	event     string
	runID     int64
	attempt   int
	startedAt string
}

// deliverCIRuns writes the record of repo at sha as the intake does from GitHub's deliveries: each
// of runs, check runs as GitHub's listing gives them, as its check_run delivery, a run that names no
// suite in a suite of its own whose id is the run's; then each suite of runs completed: a GitHub
// Actions suite with its attempts as workflows give them (each at its own start), or, where
// workflows give none of it, attempt 1 of a `pull_request` run of ciWorkflowPath whose id is the
// suite's, started at ciSuiteStartedAt; another App's suite with its completion alone. A suite whose
// newest attempt n is above 1 places, as GitHub's workflow_job deliveries do, the highest-id run of
// each name in attempt n (a re-run's run, or GitHub's copy of a job it did not re-run, has a higher
// id than the run before it) and each other run in attempt n-1, and counts the runs of attempt n.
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
