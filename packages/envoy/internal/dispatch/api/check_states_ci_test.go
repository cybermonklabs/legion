package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// ciRecordRig is a NATS server whose CI bucket the listener's own store opened, with a bucket of
// an hour's MaxAge (ttl), which no case waits out: a case whose record expires removes it where its
// story says (expire). It holds that store, which writes each record as a webhook does
// (cistore.Store.Record), and the reader the check states settler reads CI through
// (cistore.WithSettlerLookup). It holds no GitHub client, and neither does checkStatesCIAt.
type ciRecordRig struct {
	t      *testing.T
	uri    string
	conn   *natsgo.Conn
	store  *cistore.Store
	reader *cistore.Reader
	ttl    time.Duration
}

func newCIRecordRig(t *testing.T) *ciRecordRig {
	t.Helper()
	return newCIRecordRigOf(t, false)
}

// newCIRecordRigOf is newCIRecordRig whose listener's store asks Dispatch to verify a settlement
// where verify holds (cistore.WithVerify), as a listener with ENVOY_CI_VERIFY on does. The bucket
// keeps an hour, so no record leaves it on its own while a case writes and reads it, however slow
// the machine.
func newCIRecordRigOf(t *testing.T, verify bool) *ciRecordRig {
	t.Helper()
	const ttl = time.Hour
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	testcleanup.Add(t, conn.Close)
	store, err := cistore.Open(t.Context(), bustest.Fixture(conn), logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(ttl), cistore.WithVerify(verify))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	testcleanup.Add(t, store.StopWatch)
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	rig := &ciRecordRig{t: t, uri: uri, conn: conn, store: store, ttl: ttl}
	rig.reader = rig.open(conn)
	return rig
}

// open opens the settler's reader of the bucket on conn.
func (r *ciRecordRig) open(conn *natsgo.Conn) *cistore.Reader {
	r.t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	reader, err := cistore.OpenReader(conn, js, cistore.WithSettlerLookup())
	if err != nil {
		r.t.Fatalf("open the settler's CI reader: %v", err)
	}
	return reader
}

// ciRecordSHA is the commit of pull request number in these rows: each row's own.
func ciRecordSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

// ciWorkflowPath is the workflow file of the GitHub Actions suites the record helpers fold.
const ciWorkflowPath = ".github/workflows/ci.yaml"

// webhook records a run of pull request number of owner/repo at sha as the listener's webhook
// route does: a GitHub Actions run alone in a suite of its own, whose id is the run's, and whose
// workflow_run delivery it folds too, a pull_request run of ciWorkflowPath (workflowRun), so the
// record holds what the selection needs to decide the run.
func (r *ciRecordRig) webhook(owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) {
	r.t.Helper()
	completedAt := ""
	if status == "completed" {
		completedAt = observedAt
	}
	r.recordRun(contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		CheckName: contracts.CheckNameKey(name), CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt, CompletedAt: completedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(id, 10)})
	r.workflowRun(owner, repo, number, sha, id, ciWorkflowPath, "pull_request", id, 1, ciAttemptStartedAt)
}

// actionsRun records a run of pull request number of owner/repo at sha as the listener's webhook
// route does: a GitHub Actions run in suite, with its start and end, "" where it has none. It
// folds no workflow_run delivery.
func (r *ciRecordRig) actionsRun(owner, repo string, number int, sha, name string, id, suite uint64, status, conclusion, startedAt, completedAt string) {
	r.t.Helper()
	r.recordRun(contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		CheckName: contracts.CheckNameKey(name), CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: cmp.Or(completedAt, startedAt), StartedAt: startedAt, CompletedAt: completedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(suite, 10)})
}

// recordRun records observation through the listener's store (cistore.Store.Record).
func (r *ciRecordRig) recordRun(observation contracts.CIObservation) {
	r.t.Helper()
	if err := r.store.Record(testnats.Context(r.t), observation); err != nil {
		r.t.Fatalf("record %s/%s#%s's run %d: %v", observation.Owner, observation.Repo, observation.Number, observation.CheckRunID, err)
	}
}

// workflowRun folds one workflow_run delivery of suite, one attempt of workflow run runID, into the
// record of pull request number of owner/repo at sha, as the listener's webhook handler does
// (cistore.Store.RecordSuiteEvent).
func (r *ciRecordRig) workflowRun(owner, repo string, number int, sha string, suite uint64, path, event string, runID uint64, attempt int, runStartedAt string) {
	r.t.Helper()
	if err := r.store.RecordSuiteEvent(testnats.Context(r.t), contracts.SuiteEventObservation{Owner: owner, Repo: repo,
		Number: strconv.Itoa(number), SHA: sha, SuiteID: strconv.FormatUint(suite, 10), Event: event, Path: path,
		RunID: strconv.FormatUint(runID, 10), Attempt: attempt, RunStartedAt: runStartedAt}); err != nil {
		r.t.Fatalf("fold %s/%s#%d's workflow run %d: %v", owner, repo, number, runID, err)
	}
}

// overflow writes runs of pull request number of owner/repo at sha through the listener's store
// until the store refuses one past the record's bound and writes the record overflowed.
func (r *ciRecordRig) overflow(owner, repo string, number int, sha string) {
	r.t.Helper()
	for i := range 200 {
		err := r.store.Record(testnats.Context(r.t), contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
			CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(1000 + i),
			Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"})
		if errors.Is(err, bus.ErrTooLarge) {
			return
		}
		if err != nil {
			r.t.Fatalf("record a run of %s/%s#%d: %v", owner, repo, number, err)
		}
	}
	r.t.Fatalf("200 runs of %s/%s#%d fit the record, want one refused past its bound", owner, repo, number)
}

// bucket is the CI bucket through jetstream, for a put no writer of this module makes and for the
// time each key was put.
func (r *ciRecordRig) bucket() jetstream.KeyValue {
	r.t.Helper()
	js, err := jetstream.New(r.conn)
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(r.t), bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

// put writes value under the key of pull request number of owner/repo at sha.
func (r *ciRecordRig) put(owner, repo string, number int, sha, value string) {
	r.t.Helper()
	if _, err := r.bucket().Put(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha), []byte(value)); err != nil {
		r.t.Fatalf("put a record of %s/%s#%d: %v", owner, repo, number, err)
	}
}

// expiresAt is when the key of pull request number of owner/repo at sha leaves the bucket: its
// last put and the bucket's MaxAge.
func (r *ciRecordRig) expiresAt(owner, repo string, number int, sha string) time.Time {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.t.Fatalf("read the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	return entry.Created().Add(r.ttl)
}

// expire removes the record of pull request number of owner/repo at sha from the bucket as the
// bucket's MaxAge does: every message of its key leaves the stream with no marker, so no watch and
// no reader is told, and a read of the key finds nothing. A case whose record expires calls it
// where its story says, in place of a bucket of seconds, whose MaxAge a slow machine reaches
// before the case has made the writes and the reads that need the record.
func (r *ciRecordRig) expire(owner, repo string, number int, sha string) {
	r.t.Helper()
	js, err := jetstream.New(r.conn)
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(r.t), "KV_"+bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("bind the CI bucket's stream: %v", err)
	}
	subject := "$KV." + bus.CIStateBucket + "." + cistore.Key(owner, repo, strconv.Itoa(number), sha)
	if err := stream.Purge(testnats.Context(r.t), jetstream.WithPurgeSubject(subject)); err != nil {
		r.t.Fatalf("expire the record of %s/%s#%d: %v", owner, repo, number, err)
	}
}

// stateCheckBlock is a `before_merge` check of ACME-1 that CI proves where its `ci_check`, as given,
// names a run, and that holds results.
func stateCheckBlock(id, ciCheck string, results ...displaymodel.CheckResult) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{BlockID: id, IssueKey: "ACME-1", ArtifactID: "verification", Text: "The unit tests pass.",
		When: docs.CheckWhenBeforeMerge, NegativeControl: "Break a unit test.", CICheck: ciCheck, Version: 1, Results: results}
}

// placedResult is a result a role recorded against check id at sha, placed at the head's basis
// as the results route places one that stands there.
func placedResult(id, role, verdict, sha string) displaymodel.CheckResult {
	moved := false
	return displaymodel.CheckResult{ID: "result-" + id + "-" + role, IssueKey: "ACME-1", CheckIssueKey: "ACME-1", CheckArtifactID: "verification",
		CheckBlockID: id, CheckVersion: 1, Role: role, CommitSHA: sha, Verdict: verdict, CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		CommitStands: &model.ResultCommitStands{Answer: model.CommitAtBasis}, CheckWordsMoved: &moved}
}

// ciStateWant is what a check's state at the subject is: its answer, its reason and its roles, as
// the event carries them, and the CI case, "" for a check CI does not prove. proved says
// checkStatesCIAt answers the check.
type ciStateWant struct {
	state, reason, ciCase string
	roles                 []string
	proved                bool
}

// stateOfCheck is check's state at head from the read checkStatesCIAt answered for it, by the
// results route's own rule for one subject (subjectState), the read's derived result placed at
// the head as the route places it (deriveCIResults) and the check's recorded results as they are.
// A check the read answered nothing for is an ordinary one, whose recorded results alone decide it.
func stateOfCheck(check displaymodel.CheckBlock, head checkStateHead, answer checkStateCI, proved bool) ciStateWant {
	placed := check
	placed.Results = slices.Clone(check.Results)
	var ci *model.CheckCI
	if proved {
		ci = answer.ci
		if answer.result != nil {
			derived := *answer.result
			moved := false
			derived.CommitStands, derived.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
			placed.Results = append(placed.Results, derived)
		}
	}
	number := head.pullRequests[0].number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: head.repo, Commit: head.sha, PullRequest: &number}
	subject := subjectState(placed, basis, passAndFailCommits(placed), ci)
	want := ciStateWant{state: subject.Answer, reason: subject.Reason, roles: subject.Roles, proved: proved}
	if ci != nil {
		want.ciCase = ci.Case
	}
	return want
}

// fixtureCheckRuns are the check runs packages/contracts/fixtures/checks-settlement/listener-rules.json
// lists, by id, each with its name built as the fixture writes a long one ({repeat, times, then}).
func fixtureCheckRuns(t *testing.T) map[uint64]map[string]any {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "checks-settlement", "listener-rules.json"))
	if err != nil {
		t.Fatalf("read the listener's rules fixture: %v", err)
	}
	var fixture struct {
		CheckRuns []map[string]any `json:"checkRuns"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the listener's rules fixture: %v", err)
	}
	runs := map[uint64]map[string]any{}
	for _, run := range fixture.CheckRuns {
		if built, ok := run["name"].(map[string]any); ok {
			times, _ := built["times"].(float64)
			repeat, _ := built["repeat"].(string)
			then, _ := built["then"].(string)
			run["name"] = strings.Repeat(repeat, int(times)) + then
		}
		id, _ := run["id"].(float64)
		runs[uint64(id)] = run
	}
	return runs
}

// Each case of what the listener's record holds of a check CI proves at a head gives its
// state there, read through the settler's one read of CI (checkStatesCIAt) and a real reader of
// the listener's bucket (cistore.WithSettlerLookup), with each record the listener's own store
// wrote, but the two that no writer of this module writes, which are put under the head's key: a
// read that failed (the bus closed, a record that does not decode, one that names another head)
// and an overflowed record are unknown for read_failed, and only the overflow settles; no record,
// at a current head and at a former one, is unknown for read_failed, its detail saying the bucket
// holds no record; a record without the job's run is no for absent; a run queued or in progress,
// and a rerun in progress after a success, no for not_completed; success yes of the role ci, also
// at a former head whose record holds no facts of the run's one suite, which cannot change the
// answer there; neutral, skipped and cancelled no for no_result; each failing conclusion no for
// fail, under its own word, and a conclusion the event's cases do not list under failure. The
// expiry of every record a read found comes back by pull request, the overflow's included, which
// carries the expiry of each key it matched. Then: one run copied
// onto two pull requests at one commit with no time, completed in one and in progress in the
// other, either way round and read in either order, is yes once; the two names of the listener's
// rules fixture past 2,048 runes are found under the key the listener cut them to; a `ci_check`
// padded with blanks is the run it names, and one of blanks alone is no check of CI's; of two
// blocks that name one job, the one holding a recorded result is an ordinary check, decided by
// that result, while the other is CI's; and a `ci_check` naming the merge bot's run or the merge
// window's is an ordinary check, never proved by that run, beside a check of the same head that is.
//
// What the settle does with its marks in each case (the overflow settles them; a read that failed
// deletes the marks it read and inserts a retry mark with failures 1, due 30 s on) is the
// settler's, and the subtest at the test's end holds it (ciRecordCasesSettle); the rows hold the
// answer the settle reads to choose (ciReadSettles). The settle's subtest fails at a settler that
// appends no check.state_changed: the state it waits for never comes.
func TestEachCIRecordCaseGivesItsState(t *testing.T) {
	t.Parallel()
	r := newCIRecordRig(t)
	const owner, repo = "acme", "widgets"
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	unit := func(results ...displaymodel.CheckResult) []displaymodel.CheckBlock {
		return []displaymodel.CheckBlock{stateCheckBlock("k3", "acme-unit", results...)}
	}
	readFailed := ciStateWant{state: model.PassStandsUnknown, reason: model.PassSubjectReasonReadFailed, ciCase: "read_failed", proved: true}
	no := func(reason, ciCase string) ciStateWant {
		return ciStateWant{state: model.PassStandsNo, reason: reason, ciCase: ciCase, proved: true}
	}
	yes := ciStateWant{state: model.PassStandsYes, ciCase: "success", roles: []string{ciResultRole}, proved: true}
	current := func(numbers ...int) []checkStatePullRequest {
		prs := make([]checkStatePullRequest, len(numbers))
		for index, number := range numbers {
			prs[index] = checkStatePullRequest{number: number}
		}
		return prs
	}
	type expiryWant func(sha string) map[checkStatePRRow]prExpiry
	none := func(string) map[checkStatePRRow]prExpiry { return nil }
	type row struct {
		name    string
		sha     string
		prs     []checkStatePullRequest
		checks  []displaymodel.CheckBlock
		write   func(sha string)
		reader  *cistore.Reader
		want    map[string]ciStateWant
		failed  bool
		settles bool
		expiry  expiryWant
		// detail, where not empty, is words k3's detail holds.
		detail string
	}
	down := testnats.Connect(t, r.uri)
	closed := r.open(down)
	rows := []row{
		{name: "the bus does not answer", prs: current(1), write: func(string) {}, reader: closed,
			want: map[string]ciStateWant{"k3": readFailed}, failed: true, expiry: none},
		{name: "a record that does not decode", prs: current(2), write: func(sha string) { r.put(owner, repo, 2, sha, "not a record") },
			want: map[string]ciStateWant{"k3": readFailed}, failed: true, expiry: none},
		{name: "a record that names another head", prs: current(3), write: func(sha string) {
			r.put(owner, repo, 3, sha, `{"owner":"acme","repo":"widgets","number":"4","sha":"`+sha+`","checks":{},"suites":{}}`)
		}, want: map[string]ciStateWant{"k3": readFailed}, failed: true, expiry: none},
		{name: "an overflowed record shared by a current and former head",
			prs:   []checkStatePullRequest{{number: 5}, {number: 5, rowRepo: "upstream/widgets", isFormer: true}},
			write: func(sha string) { r.overflow(owner, repo, 5, sha) },
			want:  map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
				expires := r.expiresAt(owner, repo, 5, sha)
				return map[checkStatePRRow]prExpiry{
					{number: 5}:                           {earliest: expires, latest: expires},
					{repo: "upstream/widgets", number: 5}: {earliest: expires, latest: expires, isFormer: true},
				}
			}},
		{name: "an overflowed record beside a later success under another spelling", prs: current(6), write: func(sha string) {
			r.overflow("Acme", "Widgets", 6, sha)
			r.webhook(owner, repo, 6, sha, "acme-unit", 60, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			return map[checkStatePRRow]prExpiry{{number: 6}: {earliest: r.expiresAt("Acme", "Widgets", 6, sha), latest: r.expiresAt(owner, repo, 6, sha), multiKey: true}}
		}},
		{name: "no record at a current head", prs: current(7), write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none, detail: "holds no record of"},
		{name: "no record at a former head", prs: []checkStatePullRequest{{number: 8, isFormer: true}}, write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none, detail: "holds no record of"},
		{name: "a success at a former head", prs: []checkStatePullRequest{{number: 9, isFormer: true}}, write: func(sha string) {
			r.webhook(owner, repo, 9, sha, "acme-unit", 90, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			expires := r.expiresAt(owner, repo, 9, sha)
			return map[checkStatePRRow]prExpiry{{number: 9}: {earliest: expires, latest: expires, isFormer: true}}
		}},
		{name: "a success at a former head whose record holds no facts of its suite", prs: []checkStatePullRequest{{number: 13, isFormer: true}},
			write: func(sha string) {
				r.actionsRun(owner, repo, 13, sha, "acme-unit", 130, 1300, "completed", "success", at, at)
			},
			want: map[string]ciStateWant{"k3": yes}, settles: true},
		{name: "a record without the job's run", prs: current(10), write: func(sha string) {
			r.webhook(owner, repo, 10, sha, "acme-lint", 100, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "absent")}, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			expires := r.expiresAt(owner, repo, 10, sha)
			return map[checkStatePRRow]prExpiry{{number: 10}: {earliest: expires, latest: expires}}
		}},
		{name: "a rerun in progress after a success", prs: current(11), write: func(sha string) {
			r.webhook(owner, repo, 11, sha, "acme-unit", 110, "completed", "success", at)
			r.webhook(owner, repo, 11, sha, "acme-unit", 111, "in_progress", "", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "not_completed")}, settles: true},
		{name: "a conclusion the event's cases do not list", prs: current(12), write: func(sha string) {
			r.webhook(owner, repo, 12, sha, "acme-unit", 120, "completed", "a_conclusion_github_adds_later", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonFail, "failure")}, settles: true},
	}
	for index, run := range []struct{ status, conclusion string }{
		{"queued", ""}, {"in_progress", ""}, {"completed", "success"},
		{"completed", "neutral"}, {"completed", "skipped"}, {"completed", "cancelled"},
		{"completed", "failure"}, {"completed", "timed_out"}, {"completed", "action_required"}, {"completed", "startup_failure"}, {"completed", "stale"},
	} {
		number := 20 + index
		want := no(model.PassSubjectReasonFail, run.conclusion)
		switch run.conclusion {
		case "":
			want = no(model.PassSubjectReasonNoResult, "not_completed")
		case "success":
			want = yes
		case "neutral", "skipped", "cancelled":
			want = no(model.PassSubjectReasonNoResult, run.conclusion)
		}
		rows = append(rows, row{name: "a run " + run.status + " " + run.conclusion, prs: current(number), write: func(sha string) {
			r.webhook(owner, repo, number, sha, "acme-unit", uint64(number), run.status, run.conclusion, at)
		}, want: map[string]ciStateWant{"k3": want}, settles: true})
	}
	for index, order := range []struct {
		name      string
		completed int
		prs       []checkStatePullRequest
	}{
		{"#41 completed, read #40 first", 41, []checkStatePullRequest{{number: 40, isFormer: true}, {number: 41}}},
		{"#41 completed, read #41 first", 41, []checkStatePullRequest{{number: 41}, {number: 40, isFormer: true}}},
		{"#40 completed, read #40 first", 40, []checkStatePullRequest{{number: 40, isFormer: true}, {number: 41}}},
		{"#40 completed, read #41 first", 40, []checkStatePullRequest{{number: 41}, {number: 40, isFormer: true}}},
	} {
		sha := fmt.Sprintf("%040d", 400+index)
		rows = append(rows, row{name: "one run with no time at a commit two pull requests share, " + order.name, sha: sha, prs: order.prs, write: func(sha string) {
			for _, number := range []int{40, 41} {
				if number == order.completed {
					r.webhook(owner, repo, number, sha, "acme-unit", 4000, "completed", "success", "")
				} else {
					r.webhook(owner, repo, number, sha, "acme-unit", 4000, "in_progress", "", "")
				}
			}
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			return map[checkStatePRRow]prExpiry{
				{number: 40}: {earliest: r.expiresAt(owner, repo, 40, sha), latest: r.expiresAt(owner, repo, 40, sha), isFormer: true},
				{number: 41}: {earliest: r.expiresAt(owner, repo, 41, sha), latest: r.expiresAt(owner, repo, 41, sha)},
			}
		}})
	}
	long := fixtureCheckRuns(t)
	failedName, passedName := long[130]["name"].(string), long[131]["name"].(string)
	if !strings.HasPrefix(passedName, failedName[:2048]) || contracts.CheckNameKey(failedName) == failedName {
		t.Fatalf("the fixture's runs 130 and 131 are not two names past 2,048 runes that share their first 2,048")
	}
	rows = append(rows,
		row{name: "two names past 2,048 runes that share their first 2,048", prs: current(50),
			checks: []displaymodel.CheckBlock{stateCheckBlock("k-long-a", failedName), stateCheckBlock("k-long-b", passedName)},
			write: func(sha string) {
				for _, id := range []uint64{130, 131} {
					object := long[id]
					object["head_sha"] = sha
					object["check_suite"] = map[string]any{"id": float64(id)}
					observation, ok := contracts.GithubCIObservation("check_run", object, owner, repo, "50")
					if !ok {
						t.Fatalf("the fixture's run %d maps to no observation", id)
					}
					r.recordRun(observation)
					r.workflowRun(owner, repo, 50, sha, id, ciWorkflowPath, "pull_request", id, 1, ciAttemptStartedAt)
				}
			},
			want: map[string]ciStateWant{"k-long-a": no(model.PassSubjectReasonFail, "failure"), "k-long-b": yes}, settles: true},
		row{name: "a ci_check padded with blanks, and one of blanks alone", prs: current(51),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k-padded", "  acme-unit  "),
				stateCheckBlock("k-blank", "   ", placedResult("k-blank", "tester", "pass", ciRecordSHA(51))),
			},
			write: func(sha string) { r.webhook(owner, repo, 51, sha, "acme-unit", 510, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-padded": yes, "k-blank": {state: model.PassStandsYes, roles: []string{"tester"}}}, settles: true},
		row{name: "two blocks that name one job, one holding a recorded result", prs: current(52),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k-recorded", "acme-unit", placedResult("k-recorded", "tester", "fail", ciRecordSHA(52))),
				stateCheckBlock("k-sibling", "acme-unit"),
			},
			write: func(sha string) { r.webhook(owner, repo, 52, sha, "acme-unit", 520, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-recorded": {state: model.PassStandsNo, reason: model.PassSubjectReasonFail}, "k-sibling": yes}, settles: true},
		row{name: "a ci_check naming the merge bot's run or the window's", prs: current(53),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k3", "acme-unit"),
				stateCheckBlock("k-bot", checknames.MergeBotCheck),
				stateCheckBlock("k-window", checknames.MergeWindowCheck),
			},
			write: func(sha string) {
				r.webhook(owner, repo, 53, sha, "acme-unit", 530, "completed", "success", at)
				r.webhook(owner, repo, 53, sha, checknames.MergeBotCheck, 531, "completed", "success", at)
				r.webhook(owner, repo, 53, sha, checknames.MergeWindowCheck, 532, "completed", "failure", at)
			},
			want: map[string]ciStateWant{"k3": yes, "k-bot": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult},
				"k-window": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult}}, settles: true},
	)
	// The reader of the row whose bus does not answer is bound on a connection closed before any
	// row runs, so every read through it fails.
	down.Close()

	// The rows write through the rig, whose helpers fail this test, so they run in this test's
	// own goroutine, one after another, each failure naming its row.
	for _, row := range rows {
		sha := row.sha
		if sha == "" {
			sha = ciRecordSHA(row.prs[0].number)
		}
		row.write(sha)
		checks := row.checks
		if checks == nil {
			checks = unit()
		}
		reader := row.reader
		if reader == nil {
			reader = r.reader
		}
		head := checkStateHead{repo: owner + "/" + repo, sha: sha, checks: checks, pullRequests: row.prs}
		answers, expiry, _, err := checkStatesCIAt(t.Context(), reader, head)
		if failed := err != nil; failed != row.failed || ciReadSettles(err) != row.settles {
			t.Fatalf("%s: the read answered %v, want failed %t and settled %t", row.name, err, row.failed, row.settles)
		}
		if row.settles && row.failed {
			var overflow *cistore.OverflowError
			if !errors.As(err, &overflow) {
				t.Fatalf("%s: the read answered %v, want a *cistore.OverflowError", row.name, err)
			}
			for _, pr := range row.prs {
				key := checkStatePRRow{repo: pr.rowRepo, number: pr.number}
				want := prExpiry{earliest: overflow.ExpiresAt, latest: overflow.LastExpiresAt, multiKey: overflow.MultiKey, isFormer: pr.isFormer}
				if got, held := expiry.byPR[key]; !held || got != want {
					t.Fatalf("%s: the read's expiry of %s#%d is %+v (held %t), want the overflow's %+v", row.name, pr.rowRepo, pr.number, got, held, want)
				}
			}
		}
		if row.expiry != nil {
			if want := row.expiry(sha); !sameExpiry(expiry.byPR, want) {
				t.Fatalf("%s: the read's expiry is %+v, want %+v", row.name, expiry.byPR, want)
			}
		}
		for _, check := range checks {
			answer, proved := answers[check.BlockID]
			got := stateOfCheck(check, head, answer, proved)
			want := row.want[check.BlockID]
			if got.state != want.state || got.reason != want.reason || got.ciCase != want.ciCase || got.proved != want.proved || !slices.Equal(got.roles, want.roles) {
				t.Fatalf("%s: %s is %+v, want %+v (the read: %+v)", row.name, check.BlockID, got, want, answer.ci)
			}
		}
		if row.detail != "" {
			if answer := answers["k3"]; answer.ci == nil || !strings.Contains(answer.ci.Detail, row.detail) {
				t.Fatalf("%s: k3 reads %+v, want a detail holding %q", row.name, answer.ci, row.detail)
			}
		}
		if len(answers) != countProved(row.want) {
			t.Fatalf("%s: the read answered %d checks, want %d", row.name, len(answers), countProved(row.want))
		}
	}
	t.Run("what a settle does with the marks it read", ciRecordCasesSettle)
}

// sameExpiry compares all stored row keys and compares each time as an instant.
func sameExpiry(got, want map[checkStatePRRow]prExpiry) bool {
	if len(got) != len(want) {
		return false
	}
	for key, w := range want {
		g, held := got[key]
		if !held || !g.earliest.Equal(w.earliest) || !g.latest.Equal(w.latest) || g.multiKey != w.multiKey || g.isFormer != w.isFormer {
			return false
		}
	}
	return true
}

// countProved is how many checks of want CI proves.
func countProved(want map[string]ciStateWant) int {
	count := 0
	for _, w := range want {
		if w.proved {
			count++
		}
	}
	return count
}

// TestCarriesHeadAndSettlerUseLatestCreatedAcrossSpellings is the settler's half of cistore's
// test of the same name: #90 is open at H1 under acme/widgets, and the record of its run is under
// acme/widgets, put first, and under Acme/Widgets, put later. The first settle stores the later
// key's expiry, its put and the bucket's hour, as the pull request's ci_record_expires_at, and,
// the head's records being under two keys, of which the first can go while the second stays,
// leaves one mark due a second after the first key's expiry. It fails at a settler that appends no
// check.state_changed: the states it waits for never come.
func TestCarriesHeadAndSettlerUseLatestCreatedAcrossSpellings(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	rig.ci.webhook("acme", "widgets", 90, eachHeadH1, checkStatesJob, 7, "completed", "success", "2026-12-01T09:00:00Z")
	time.Sleep(20 * time.Millisecond)
	rig.ci.webhook("Acme", "Widgets", 90, eachHeadH1, "lint", 9, "completed", "success", "2026-12-01T09:00:00Z")
	earliest, latest := rig.ci.expiresAt("acme", "widgets", 90, eachHeadH1), rig.ci.expiresAt("Acme", "Widgets", 90, eachHeadH1)
	if !earliest.Before(latest) {
		t.Fatalf("the two keys expire at %s and %s, want the first before the second", earliest, latest)
	}
	writeHead(t, rig.database, "acme/widgets", 90, eachHeadH1, "open", rig.issue)
	wantEventSet(t, "#90 at H1", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"}, stateWant{"k3", eachHeadH1, "yes", ""})
	var stored time.Time
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select ci_record_expires_at from pull_request_heads where repo = 'acme/widgets' and number = 90`).Scan(&stored); err != nil || !stored.Equal(latest.Truncate(time.Microsecond)) {
		t.Fatalf("#90's ci_record_expires_at is %s (%v), want %s, the later key's expiry", stored, err, latest)
	}
	var due time.Time
	var marks int
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select count(*), coalesce(max(due_at), 'epoch') from check_states_owed where issue_key = $1`, rig.issue).Scan(&marks, &due); err != nil {
		t.Fatalf("read the marks of %s: %v", rig.issue, err)
	}
	// Postgres keeps microseconds, the bucket's times nanoseconds.
	if want := earliest.Add(time.Second); marks != 1 || due.Sub(want).Abs() > time.Microsecond {
		t.Fatalf("%s holds %d marks, the last due at %s; want one, due at %s, a second after the first key expires", rig.issue, marks, due, want)
	}
}

// ciRecordCasesSettle is the settler's half of TestEachCIRecordCaseGivesItsState: what a settle
// does with the marks it read in the two cases a read answers an error. Where the record
// overflowed, which no read mends, the settle publishes k3 unknown for read_failed and deletes the
// marks it read, leaving none. Where a record names another head, a read a later one may mend, it
// publishes the same state, deletes the marks it read and leaves one new mark, counting one
// failure, due 30 s on.
func ciRecordCasesSettle(t *testing.T) {
	t.Parallel()
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	for _, row := range []struct {
		name  string
		write func(rig *checkStatesRig)
		retry bool
	}{
		{"an overflowed record", func(rig *checkStatesRig) { rig.ci.overflow(owner, name, 70, eachHeadH1) }, false},
		{"a record that names another head", func(rig *checkStatesRig) {
			rig.ci.put(owner, name, 70, eachHeadH1, `{"owner":"`+owner+`","repo":"`+name+`","number":"71","sha":"`+eachHeadH1+`","checks":{},"suites":{}}`)
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesWithCI)
			row.write(rig)
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			read := markIDs(marksHeld(t, rig.database, rig.issue))
			began := databaseNow(t, rig.database.Pool)
			wantEvents(t, row.name, eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
			ended := databaseNow(t, rig.database.Pool)
			left := marksHeld(t, rig.database, rig.issue)
			for _, mark := range left {
				if slices.Contains(read, mark.id) {
					t.Fatalf("%s: the settle kept the mark %d it read, want each mark it read deleted", row.name, mark.id)
				}
			}
			switch {
			case !row.retry && len(left) != 0:
				t.Fatalf("%s: the settle left the marks %+v, want none", row.name, left)
			case row.retry:
				wantRetryDuring(t, left, began, ended, rig.settler.schedule.retry)
			}
		})
	}
}

// TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead: ACME-1 holds acme/widgets#70 and
// acme/gadgets#70, open at one commit S. A subject's own run decides it, and another repository's
// result at S counts there only where a pass and a fail meet: with a success in acme/widgets and a
// run in progress in acme/gadgets, the settler publishes k3 yes in acme/widgets and no for
// not_completed in acme/gadgets, while the results route, which counts every repository's derived
// result at S, answers yes at both; with a success beside a failure both answer unknown for
// pass_and_fail at both; with a failure beside a run in progress, the settler publishes no for
// fail and no for not_completed, and the route no for fail at both. The settler's stand-in is asked
// nothing. It fails where no settler stores a state: it compares the states stored, not their
// events, so a settler that appends no check.state_changed passes it.
func TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	completed := func(id int64, conclusion string) map[string]any { return completedRun(id, checkStatesJob, conclusion) }
	for _, row := range []struct {
		name                     string
		widgetsRun, gadgetsRun   map[string]any
		settlerWidgets, settlerG stateAt
		routeWidgets, routeG     stateAt
	}{
		{
			name:       "a success beside a run in progress",
			widgetsRun: completed(910, "success"), gadgetsRun: pendingRun(911, checkStatesJob, "in_progress"),
			settlerWidgets: stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted},
			routeWidgets:   stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}},
			routeG:         stateAt{state: "yes", ciCase: ciCaseNotCompleted, roles: []string{ciResultRole}},
		},
		{
			name:       "a success beside a failure",
			widgetsRun: completed(912, "success"), gadgetsRun: completed(913, "failure"),
			settlerWidgets: stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			settlerG:       stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
			routeWidgets:   stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			routeG:         stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
		},
		{
			name:       "a failure beside a run in progress",
			widgetsRun: completed(914, "failure"), gadgetsRun: pendingRun(915, checkStatesJob, "in_progress"),
			settlerWidgets: stateAt{state: "no", reason: "fail", ciCase: "failure"},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted},
			routeWidgets:   stateAt{state: "no", reason: "fail", ciCase: "failure"},
			routeG:         stateAt{state: "no", reason: "fail", ciCase: ciCaseNotCompleted},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesWithCI)
			rig.exec(t, `update projects set default_repo = $1 where key = $2`, widgets, ciJobProject)
			route, github := newRouteServer(t, rig)
			for _, at := range []struct {
				repo string
				run  map[string]any
			}{{widgets, row.widgetsRun}, {gadgets, row.gadgetsRun}} {
				writeHead(t, rig.database, at.repo, 70, eachHeadH1, "open", rig.issue)
				owner, name, _ := strings.Cut(at.repo, "/")
				status, _ := at.run["status"].(string)
				conclusion, _ := at.run["conclusion"].(string)
				observed := ""
				if status == "completed" {
					observed = ciRunCompletedAt
				}
				rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, uint64(at.run["id"].(int64)), status, conclusion, observed)
				github.set(at.repo, eachHeadH1, at.run)
			}
			settleOwed(t, rig)
			wantPublished(t, row.name, rig, "k3", widgets, eachHeadH1, row.settlerWidgets)
			wantPublished(t, row.name, rig, "k3", gadgets, eachHeadH1, row.settlerG)
			subjects := routeSubjects(t, route, rig.issue, "k3", widgets)
			for repo, want := range map[string]stateAt{widgets: row.routeWidgets, gadgets: row.routeG} {
				subject, held := subjects[repo+"@"+eachHeadH1]
				if got := (stateAt{subject.state, subject.reason, subject.ciCase, subject.roles}); !held || !got.same(want) {
					t.Fatalf("%s: the results route answers k3 at %s %s (held %v), want %s", row.name, repo, got, held, want)
				}
			}
		})
	}
}

// The heads of the settlement cases, beside eachHeadH1 to eachHeadH4: whole commits, each a case's
// own.
const (
	settledH5 = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	settledH6 = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	settledH7 = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	settledH8 = "b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8"
)

// checkStatesJobB is the CI job k4 names in checkStatesWithTwoJobs, beside k3's checkStatesJob.
const checkStatesJobB = "acme-integration"

// checkStatesWithTwoJobs is checkStatesWithCI with k4, a check CI proves through job B.
var checkStatesWithTwoJobs = checkStatesWithCI + "\n" +
	checkStatesBlock("k4", ciCheckOrdinary+` ci_check="`+checkStatesJobB+`"`, "CI runs the integration tests at the head.")

// ciSettlementRig is the check states rig with what a server process and the listener run beside
// it on the CI rig's NATS server: the listener's summary loop (cistore.StartSummaryLoop), which
// publishes each settlement of the record on the notification stream, and, once a case has
// written what stands before the start, Dispatch's delivery intake (delivery.StartIntakes, with
// the settler's server's GitHub client, a stand-in that answers every request 500 and fails the
// test on any), which marks the issues of a settled pull request and runs the CI record watch.
type ciSettlementRig struct {
	*checkStatesRig
	publisher   *bus.Client
	stopSummary func()
}

func newCISettlementRig(t *testing.T, verification string) *ciSettlementRig {
	t.Helper()
	return newCISettlementRigWith(t, verification, checkStatesRigOptions{})
}

// newCISettlementRigWith is newCISettlementRig with the check states rig's options.
func newCISettlementRigWith(t *testing.T, verification string, options checkStatesRigOptions) *ciSettlementRig {
	t.Helper()
	rig := newCheckStatesRigWith(t, verification, options)
	publisher, err := bus.ConnectOwningStream([]string{rig.ci.uri}, bus.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	settlement := &ciSettlementRig{checkStatesRig: rig, publisher: publisher}
	if !options.noSummaryLoop {
		settlement.startSummaryLoop(t)
	}
	return settlement
}

// startSummaryLoop starts the listener's summary loop (cistore.StartSummaryLoop) on the rig's store
// and publisher until the test ends, or until stopSummary stops it sooner.
func (r *ciSettlementRig) startSummaryLoop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := cistore.StartSummaryLoop(ctx, r.ci.store, r.publisher, 20*time.Millisecond, 20*time.Millisecond,
		metrics.New().NewGauge("ci_legacy_held", "held"), logging.New("listener"))
	r.stopSummary = sync.OnceFunc(func() {
		cancel()
		testwait.Receive(t, "the listener's summary loop to stop", done)
	})
	testcleanup.Add(t, r.stopSummary)
}

// awaitDueMark waits until issue holds a due mark.
func (r *ciSettlementRig) awaitDueMark(t *testing.T, issue string) {
	t.Helper()
	testwait.Until(t, "a due mark of "+issue, func() (int, bool) {
		marks := dueMarksHeld(t, r.database, issue)
		return marks, marks > 0
	})
}

// awaitDueMarks waits until issue holds at least want due marks.
func (r *ciSettlementRig) awaitDueMarks(t *testing.T, issue string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d due marks of %s", want, issue), func() (int, bool) {
		marks := dueMarksHeld(t, r.database, issue)
		return marks, marks >= want
	})
}

// ciSettlementRepo is the repository of the settlement cases' pull requests: the rig's issues
// resolve to it.
var ciSettlementOwner, ciSettlementName, _ = strings.Cut(ciJobRepository, "/")

// record writes a run of k3's job (or name) of pull request number at sha as the listener's
// webhook route does.
func (r *ciSettlementRig) record(number int, sha, name string, id uint64, status, conclusion string) {
	r.t().Helper()
	observed := ""
	if status == "completed" {
		observed = ciRunCompletedAt
	}
	r.ci.webhook(ciSettlementOwner, ciSettlementName, number, sha, name, id, status, conclusion, observed)
}

func (r *ciSettlementRig) t() *testing.T { return r.ci.t }

// startIntake settles every mark the case's writes left, starts the delivery intake as a server
// process does, waits for the two marks every issue with an open head gets at the start -- the
// take-over's, before it binds the durable, and the record watch's, once it has attached -- and
// settles them, failing unless they change no state and leave no mark: a write after this is
// marked by its own path alone. holder is an issue holding an open head.
func (r *ciSettlementRig) startIntake(t *testing.T, holder string) {
	t.Helper()
	settleOwed(t, r.checkStatesRig)
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left before the intake starts, want none", left)
	}
	r.runIntake(t)
	testwait.Until(t, "the take-over's mark and the record watch's mark of "+holder, func() (int, bool) {
		marks := dueMarksHeld(t, r.database, holder)
		return marks, marks >= 2
	})
	if events := settleOwed(t, r.checkStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the startup marks published %v, want nothing: no state changed", eventLines(events))
	}
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left once the startup marks are settled, want none", left)
	}
}

// runIntake starts the delivery intakes on the rig's database and the CI rig's NATS server until
// the test ends, on a reservation of the rig's lease pool, with the settler's server's GitHub
// client, event broker and attributor, as cmd/dispatch starts them.
func (r *ciSettlementRig) runIntake(t *testing.T) {
	t.Helper()
	leases, err := delivery.ReserveIntakeLeases(r.callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{r.ci.uri}, bus.WithName(name))
	}, r.database.Pool, leases, r.served.deps.GitHub, r.served.deps.Events, nil, nil, r.served.deps.Attributor, nil, nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
}

// dueMarks is how many due marks of any issue there are: a mark the settler scheduled for a
// record's expiry (due later) is no write's.
func dueMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	return dueCheckStateMarks(t, database)
}

// dueMarksHeld is how many due marks issue holds.
func dueMarksHeld(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where issue_key = $1 and due_at <= now()`, issue).Scan(&count); err != nil {
		t.Fatalf("count the due marks of %s: %v", issue, err)
	}
	return count
}

// awaitSettlement waits until the listener has published count settlements of pull request
// number on the notification stream, and the delivery durable has acknowledged every message the
// stream holds then: the intake marks before it acknowledges, so what the settlement caused is in
// place by then.
func (r *ciSettlementRig) awaitSettlement(t *testing.T, number int, count uint64) {
	t.Helper()
	subject := contracts.GithubSubject(ciSettlementOwner, ciSettlementName, fmt.Sprintf("pr.%d.checks", number))
	last := testwait.Until(t, fmt.Sprintf("%d settlements of #%d on %s", count, number, subject), func() (uint64, bool) {
		info, err := r.publisher.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			return 0, false
		}
		return info.State.LastSeq, info.State.Subjects[subject] >= count
	})
	r.awaitAcked(t, last, fmt.Sprintf("the delivery intake acknowledging the settlement of #%d", number))
}

// awaitAcked waits until the delivery durable has acknowledged every message up to stream
// sequence last, and holds none outstanding.
func (r *ciSettlementRig) awaitAcked(t *testing.T, last uint64, what string) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return true, err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0
	})
}

// pushed publishes the listener's `pull_request` envelope of a push to pull request number of
// ciJobRepository, from before to head at at, its title naming issue, and answers the stream
// sequence it was stored at.
func (r *ciSettlementRig) pushed(t *testing.T, number int, before, head, issue string, at time.Time) uint64 {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "synchronize", "repo": ciJobRepository, "number": strconv.Itoa(number), "author": "octocat",
		"state": "open", "before": before, "head_sha": head, "head_ref": "legion/work", "base_ref": "main",
		"title": issue + ": a change", "url": fmt.Sprintf("https://github.com/%s/pull/%d", ciJobRepository, number),
		"updated_at": at.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("encode the push of #%d: %v", number, err)
	}
	id := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
	stored, err := r.publisher.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id,
		Topic:   contracts.GithubResourceSubject(ciSettlementOwner, ciSettlementName, "pr", strconv.Itoa(number)),
		Payload: string(payload), TraceID: id, IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("publish the push of #%d: %v", number, err)
	}
	return stored.Sequence
}

// holderBefore binds the delivery durable to a subscriber that acknowledges every message and
// marks nothing, as a build before the settlements' marks and the former heads delivers from it,
// and answers what lets it go and waits until the durable is unbound.
func (r *ciSettlementRig) holderBefore(t *testing.T) (letGo func()) {
	t.Helper()
	inbox := natsgo.NewInbox()
	before, err := r.publisher.Conn.Subscribe(inbox, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if err != nil {
		t.Fatalf("subscribe the holder before: %v", err)
	}
	if _, err := r.publisher.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: bus.DispatchDeliveryDurable, DeliverSubject: inbox, FilterSubject: "notifications.github.>",
		AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the durable the holder before delivers from: %v", err)
	}
	return func() {
		t.Helper()
		if err := before.Unsubscribe(); err != nil {
			t.Fatalf("the holder before letting go: %v", err)
		}
		testwait.Until(t, "the holder before letting the durable go", func() (bool, bool) {
			info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
			return true, err == nil && !info.PushBound
		})
	}
}

// formerHeads is the former heads of pull request number of ciJobRepository, in order.
func (r *ciSettlementRig) formerHeads(t *testing.T, number int) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(),
		`select head_sha from pull_request_former_heads where lower(repo) = lower($1) and number = $2 order by head_sha`, ciJobRepository, number)
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	return heads
}

// wantCISuccess fails the test unless events are exactly one event of k3 at head, yes, from ci,
// with the CI case success.
func wantCISuccess(t *testing.T, what string, events []checkStatesEvent, head string) {
	t.Helper()
	wantEvents(t, what, events, stateWant{"k3", head, "yes", ""})
	if !slices.Equal(events[0].Payload.Roles, []string{ciResultRole}) || events[0].Payload.CICase != "success" {
		t.Fatalf("%s: k3 at %.6s has roles %v and ci_case %q, want [ci] and success", what, head, events[0].Payload.Roles, events[0].Payload.CICase)
	}
}

// TestASettledCIRunPublishesTheStateOfItsCheck: #70 is open at H1 and attributed to ACME-1, whose
// k3 CI proves, while the run of k3's job goes on, and the settler publishes k3 at H1 no for
// not_completed. Dispatch's delivery intake runs on the NATS server of the listener's record, and
// the marks it makes at its start are settled first. The run concludes with success in the
// listener's record, the listener's summary loop publishes its settlement of #70, and the intake
// leaves exactly one mark of ACME-1 (handleChecksEnvelope): the record watch leaves a write that
// brings a settlement to it. The settle that follows publishes k3 at H1 yes, from ci, with the CI
// case success, and leaves no mark; a settle whose transaction fails keeps the mark. A settlement of
// a pull request no issue holds, or of one that is not open, leaves no mark. The server's GitHub
// stand-in logs no request. Its cases that publish a state fail at a settler that appends no
// check.state_changed; with handleChecksEnvelope marking nothing, it fails at the settlement's mark.
func TestASettledCIRunPublishesTheStateOfItsCheck(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *ciSettlementRig {
		t.Helper()
		rig := newCISettlementRig(t, checkStatesWithCI)
		rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		wantEvents(t, "k3 at H1 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "no_result"})
		rig.startIntake(t, rig.issue)
		return rig
	}
	settled := func(t *testing.T, rig *ciSettlementRig) {
		t.Helper()
		rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		// Every put of the run's end, the claim and the settled mark applied by the record watch,
		// so the count below holds the watch's marks as well as the settlement's.
		rig.awaitSettled(t, 70, eachHeadH1)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 1 {
			t.Fatalf("the settlement of #70 left %d marks of %s, want 1", marks, rig.issue)
		}
	}
	t.Run("the run concluded", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		wantCISuccess(t, "k3's run concluded", settleOwed(t, rig.checkStatesRig), eachHeadH1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 0 {
			t.Fatalf("the settle left %d marks of %s, want none", marks, rig.issue)
		}
	})
	t.Run("the settle's transaction failed", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		before := markIDs(marksHeld(t, rig.database, rig.issue))
		after := lastEventID(t, rig.database)
		ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
		defer cancel()
		rig.settler.hooks.afterCompute = func(string) { cancel() }
		rig.settler.pass(ctx)
		rig.settler.hooks.afterCompute = nil
		if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
			t.Fatalf("a settle whose transaction failed published %v, want nothing", eventLines(events))
		}
		if kept := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(kept, before) {
			t.Fatalf("after a settle whose transaction failed %s holds the marks %v, want them as they were: %v", rig.issue, kept, before)
		}
		wantCISuccess(t, "the kept mark's next settle", settleOwed(t, rig.checkStatesRig), eachHeadH1)
	})
	t.Run("a pull request that no issue holds, or that is not open", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithCI)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, ciJobRepository, 99, eachHeadH2, "open", "")
		writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "closed", rig.issue)
		rig.startIntake(t, rig.issue)
		rig.record(99, eachHeadH2, checkStatesJob, 991, "completed", "success")
		rig.record(71, eachHeadH3, checkStatesJob, 711, "completed", "success")
		rig.awaitSettlement(t, 99, 1)
		rig.awaitSettlement(t, 71, 1)
		rig.awaitSettled(t, 99, eachHeadH2)
		rig.awaitSettled(t, 71, eachHeadH3)
		// A later put of #99, which no issue holds, is the record watch's barrier: the watch applies
		// puts in order, so once it has kept #99's deadline for this put, every put of #71 and #99
		// before it has been applied, and any mark those owed is in.
		rig.record(99, eachHeadH2, "barrier-job", 992, "in_progress", "")
		rig.awaitRecordProcessed(t, 99, eachHeadH2)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the settlements of #99, which no issue holds, and of #71, which is closed, left %d marks, want none", marks)
		}
	})
}

// TestASettlementTheHolderBeforeAcknowledgedIsPublishedAfterTheTakeOver: during a rolling release
// the previous build's intake holds the delivery durable until this build's takes it over, and a
// build before the settlements' marks acknowledges a settlement of a pull request's checks with no
// mark. #70 is attributed to ACME-1 at H1 while the run of k3's job goes on. The holder before --
// a subscriber bound to the durable that acknowledges every message and marks nothing --
// acknowledges the listener's settlement of #70 once the run passed, and no mark of ACME-1 is
// left. Once it lets go, this build's intake takes the durable over, which marks ACME-1 before it
// binds the durable (markOpenHeadsOwed), and the settle publishes k3 at H1 yes, with roles [ci]
// and ci_case success. It fails at a settler that appends no check.state_changed, and where the
// intake makes no such mark.
func TestASettlementTheHolderBeforeAcknowledgedIsPublishedAfterTheTakeOver(t *testing.T) {
	t.Parallel()
	rig := newCISettlementRig(t, checkStatesWithCI)
	rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "k3 at H1 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "no", "no_result"})

	letGo := rig.holderBefore(t)
	rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
	rig.awaitSettlement(t, 70, 1)
	if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 0 {
		t.Fatalf("the holder before left %d marks of %s, want none: it marks nothing", marks, rig.issue)
	}
	letGo()

	rig.runIntake(t)
	testwait.Until(t, "the take-over's mark of "+rig.issue, func() (int, bool) {
		marks := dueMarksHeld(t, rig.database, rig.issue)
		return marks, marks >= 1
	})
	wantCISuccess(t, "the settle after the take-over", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
}

// TestOneJobsResultIsPublishedWhileAnotherJobRuns: k3 and k4 are checks CI proves, k3 naming job
// A and k4 job B, and #70 is open at H1, attributed to ACME-1, with the intake and the listener
// running and the startup marks settled. While job B still runs, job A's terminal success brings
// no settlement, so nothing but the record watch marks ACME-1 for it: at the current head, one
// settle publishes k3 yes while k4 stays no for not_completed; at a former head, once
// synchronize(before=H1, head=H2) has moved #70, A's late success at H1 beside B still running is
// published yes at H1 the same way. No mark is made by hand, and the server's GitHub stand-in logs
// no request. It fails at a settler that appends no check.state_changed; with the record watch's
// mark off, k3 stays no in both rows.
func TestOneJobsResultIsPublishedWhileAnotherJobRuns(t *testing.T) {
	t.Parallel()
	const jobB = checkStatesJobB
	verification := checkStatesWithTwoJobs
	for _, former := range []bool{false, true} {
		name := "at the current head"
		if former {
			name = "at a former head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRig(t, verification)
			rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
			rig.record(70, eachHeadH1, jobB, 902, "in_progress", "")
			pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
			if former {
				pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
			}
			settleOwed(t, rig.checkStatesRig)
			rig.startIntake(t, rig.issue)
			rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
			testwait.Until(t, "the record watch's mark of "+rig.issue+" for job A's success", func() (int, bool) {
				marks := dueMarksHeld(t, rig.database, rig.issue)
				return marks, marks >= 1
			})
			events := settleOwed(t, rig.checkStatesRig)
			wantCISuccess(t, "job A's success at H1 beside job B running", eventsOfCheck(events, "k3", eachHeadH1), eachHeadH1)
			if k4 := eventsOfCheck(events, "k4", eachHeadH1); len(k4) != 0 {
				t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", eventLines(k4))
			}
			if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state != "no" || row.ciCase != ciCaseNotCompleted {
				t.Fatalf("k4 at H1 is published %+v (held %v), want no for not_completed", row, held)
			}
		})
	}
}

// reconcileStandIn is the CI reconcile's GitHub: it answers the App's installation, its token and
// the repository's identity for ciJobRepository, each head's check runs as the test set them (an
// empty listing where it set none, as GitHub answers a commit no run ran on), the head's workflow
// runs (one for the suite of each check run the test set there, checkRunAnswer's), no check suite
// and no status (the installation holds no Commit statuses), and logs
// every request it took. A test can make a head's check-runs read answer a status of its choice
// (answer) or wait until it lets the read go (hold). The settler's server has a stand-in of its
// own, which answers nothing.
type reconcileStandIn struct {
	mu       sync.Mutex
	runs     map[string][]map[string]any
	statuses map[string]int
	holds    map[string]chan struct{}
	arrived  map[string]chan struct{}
	requests []string
}

func newReconcileStandIn(t *testing.T) (*reconcileStandIn, *githubapp.Client) {
	t.Helper()
	g := &reconcileStandIn{runs: map[string][]map[string]any{}, statuses: map[string]int{},
		holds: map[string]chan struct{}{}, arrived: map[string]chan struct{}{}}
	granted := map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
	mux := http.NewServeMux()
	encode := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("encode the reconcile stand-in's answer: %v", err)
		}
	}
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"id": 1, "app_slug": "check-states-reconcile", "permissions": granted})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{"token": "ghs_check_states_reconcile",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339Nano), "permissions": granted}); err != nil {
			t.Errorf("encode the reconcile stand-in's token: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"full_name": r.PathValue("owner") + "/" + r.PathValue("repo"), "id": 4242})
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			encode(w, []any{})
			return
		}
		encode(w, []any{map[string]any{"id": 1, "app_id": 1, "app_slug": "check-states-reconcile",
			"account": map[string]any{"login": ciSettlementOwner}, "permissions": granted}})
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		repositories := []any{map[string]any{"full_name": ciJobRepository}}
		if r.URL.Query().Get("page") != "1" {
			repositories = nil
		}
		encode(w, map[string]any{"total_count": len(repositories), "repositories": repositories})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		g.mu.Lock()
		runs, status, hold, arrived := g.runs[sha], g.statuses[sha], g.holds[sha], g.arrived[sha]
		delete(g.arrived, sha)
		g.mu.Unlock()
		if arrived != nil {
			close(arrived)
		}
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
			}
		}
		if status != 0 {
			http.Error(w, fmt.Sprintf(`{"message":%q}`, http.StatusText(status)), status)
			return
		}
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			runs = nil
		}
		encode(w, map[string]any{"total_count": len(runs), "check_runs": runs})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"total_count": 0, "check_suites": []any{}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		checkRuns := g.runs[r.URL.Query().Get("head_sha")]
		g.mu.Unlock()
		runs := []any{}
		listed := map[any]bool{}
		for _, run := range checkRuns {
			suite := run["check_suite"].(map[string]any)["id"]
			if page := r.URL.Query().Get("page"); listed[suite] || (page != "" && page != "1") {
				continue
			}
			listed[suite] = true
			runs = append(runs, map[string]any{"id": suite, "check_suite_id": suite, "event": "pull_request",
				"path": ciWorkflowPath, "run_attempt": 1, "run_started_at": ciAttemptStartedAt})
		}
		encode(w, map[string]any{"total_count": len(runs), "workflow_runs": runs})
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.requests = append(g.requests, r.Method+" "+r.URL.Path)
		g.mu.Unlock()
		if _, pattern := mux.Handler(r); pattern == "" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, g.releaseAll)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: fixtureAppPEM(t)}, server.URL)
	if err != nil {
		t.Fatalf("the reconcile's GitHub client: %v", err)
	}
	return g, client
}

// runsRead is how many reads of the check runs at sha the stand-in took.
func (g *reconcileStandIn) runsRead(sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := 0
	for _, request := range g.requests {
		if strings.HasSuffix(request, "/commits/"+sha+"/check-runs") {
			reads++
		}
	}
	return reads
}

// concluded sets k3's job's run at sha, completed with conclusion, as GitHub answers it.
func (g *reconcileStandIn) concluded(sha string, id int64, conclusion string) {
	g.set(sha, checkRunAnswer(sha, checkStatesJob, id, "completed", conclusion))
}

// running sets k3's job's run at sha as GitHub answers a run still going.
func (g *reconcileStandIn) running(sha string, id int64) {
	g.set(sha, checkRunAnswer(sha, checkStatesJob, id, "in_progress", ""))
}

// set sets the check runs GitHub answers at sha, and answers them with no status of the test's.
func (g *reconcileStandIn) set(sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[sha] = runs
	delete(g.statuses, sha)
}

// answer makes every read of the check runs at sha answer status.
func (g *reconcileStandIn) answer(sha string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses[sha] = status
}

// hold makes the next read of the check runs at sha wait until the release it answers, and answers
// a channel closed when that read arrives.
func (g *reconcileStandIn) hold(sha string) (arrived <-chan struct{}, release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, reached := make(chan struct{}), make(chan struct{})
	g.holds[sha], g.arrived[sha] = held, reached
	return reached, sync.OnceFunc(func() {
		g.mu.Lock()
		delete(g.holds, sha)
		g.mu.Unlock()
		close(held)
	})
}

// releaseAll lets every held read go, so the stand-in's server closes.
func (g *reconcileStandIn) releaseAll() {
	g.mu.Lock()
	holds := g.holds
	g.holds = map[string]chan struct{}{}
	g.mu.Unlock()
	for _, held := range holds {
		close(held)
	}
}

// checkRunAnswer is one check run of name at sha as GitHub's listing answers it: a GitHub Actions
// run alone in a suite of its own, whose id is the run's, as the record helpers write one
// (ciRecordRig.webhook), a pull_request run of ciWorkflowPath that the stand-in lists.
func checkRunAnswer(sha, name string, id int64, status, conclusion string) map[string]any {
	completed := any(nil)
	if status == "completed" {
		completed = ciRunCompletedAt
	}
	return map[string]any{
		"id": id, "name": name, "status": status, "conclusion": conclusion, "head_sha": sha,
		"started_at": ciRunCompletedAt, "completed_at": completed,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", ciJobRepository, id),
		"app":      map[string]any{"id": 15368}, "check_suite": map[string]any{"id": id, "head_branch": "legion/work"},
	}
}

// reconciler is a CI reconcile (cireconcile.Reconciler) over the rig's database and CI bucket,
// writing through the listener's own writer, which wrap may wrap (nil keeps it), and reading
// GitHub through client. One Reconciler keeps what its passes remember of the heads they wait on,
// so a case that runs passes on one shares that memory, as a process's passes do.
func (r *checkStatesRig) reconciler(t *testing.T, client *githubapp.Client, wrap func(cireconcile.Writer) cireconcile.Writer) *cireconcile.Reconciler {
	t.Helper()
	js, err := r.ci.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("reconcile")
	requests := cistore.NewVerifyWatch(logger)
	testcleanup.Add(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	return &cireconcile.Reconciler{
		Pool: r.database.Pool, GitHub: client,
		Open: func() (cireconcile.Writer, error) {
			writer, err := cistore.OpenWriter(r.ci.conn, js, logger, requests)
			if err != nil {
				return nil, err
			}
			if wrap != nil {
				return wrap(writer), nil
			}
			return writer, nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// reconcilePass runs one pass of a CI reconcile of its own (reconciler) over the rig.
func (r *ciSettlementRig) reconcilePass(t *testing.T, client *githubapp.Client) {
	t.Helper()
	r.reconciler(t, client, nil).Pass(t.Context())
}

// writeUnmarked writes a run of k3's job of pull request number at sha as the CI reconcile's
// writer does from a whole read of the head (unmarked): a record no webhook marked.
func (r *ciSettlementRig) writeUnmarked(t *testing.T, number int, sha string, id uint64, status, conclusion string) {
	t.Helper()
	r.ci.unmarked(ciSettlementOwner, ciSettlementName, number, sha, checkStatesJob, id, status, conclusion)
}

// writer is a writer of the CI record as the CI reconcile binds one (cistore.OpenWriter).
func (r *ciRecordRig) writer() *cistore.Writer {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("reconcile")
	requests := cistore.NewVerifyWatch(logger)
	testcleanup.Add(r.t, func() { requests.End(testwait.Context(r.t)) })
	writer, err := cistore.OpenWriter(r.conn, js, logger, requests)
	if err != nil {
		r.t.Fatalf("open the reconcile's writer: %v", err)
	}
	return writer
}

// unmarked writes a run of name of pull request number of owner/repo at sha as the CI reconcile's
// writer does from a whole read of the head (cistore.Writer.RecordHeadRuns and
// RecordWorkflowRuns): a record no webhook marked, whose run is a GitHub Actions run alone in a
// suite of its own, whose id is the run's, a pull_request run of ciWorkflowPath.
func (r *ciRecordRig) unmarked(owner, repo string, number int, sha, name string, id uint64, status, conclusion string) {
	r.t.Helper()
	observed := ""
	if status == "completed" {
		observed = ciRunCompletedAt
	}
	head := contracts.CIHead{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha}
	suite := strconv.FormatUint(id, 10)
	writer := r.writer()
	if _, err := writer.RecordHeadRuns(testnats.Context(r.t), head, []contracts.CIObservation{{Owner: owner, Repo: repo,
		Number: head.Number, SHA: sha, CheckName: contracts.CheckNameKey(name), CheckRunID: id,
		Status: status, Conclusion: conclusion, ObservedAt: observed, CompletedAt: observed,
		AppID: contracts.GithubActionsAppID, SuiteID: suite}}); err != nil {
		r.t.Fatalf("write the unmarked record of %s/%s#%d: %v", owner, repo, number, err)
	}
	if _, err := writer.RecordWorkflowRuns(testnats.Context(r.t), head, []contracts.SuiteEventObservation{{Owner: owner, Repo: repo,
		Number: head.Number, SHA: sha, SuiteID: suite, Event: "pull_request", Path: ciWorkflowPath, RunID: suite, Attempt: 1,
		RunStartedAt: ciAttemptStartedAt}}, []string{suite}); err != nil {
		r.t.Fatalf("write the unmarked record's suite of %s/%s#%d: %v", owner, repo, number, err)
	}
}

// status writes a commit status of pull request number of owner/repo at sha as the CI reconcile's
// writer does (cistore.Writer.RecordStatus): a record of statuses alone, no webhook's.
func (r *ciRecordRig) status(owner, repo string, number int, sha, context, state string) {
	r.t.Helper()
	if _, err := r.writer().RecordStatus(testnats.Context(r.t), contracts.StatusObservation{Owner: owner, Repo: repo,
		Number: strconv.Itoa(number), SHA: sha, Context: context, State: state, CreatedAt: ciRunCompletedAt,
		URL: "https://example.test/status"}); err != nil {
		r.t.Fatalf("write the status of %s/%s#%d: %v", owner, repo, number, err)
	}
}

// state is the record of pull request number of owner/repo at sha as the bucket holds it.
func (r *ciRecordRig) state(owner, repo string, number int, sha string) cistore.State {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.t.Fatalf("read the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		r.t.Fatalf("decode the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	return st
}

// settleRecord claims and marks settled the record of pull request number of owner/repo at sha, as
// the listener's summary loop does once it has published its settlement (ClaimSettlement,
// MarkSettled): a write of the record that changes none of its runs.
func (r *ciRecordRig) settleRecord(owner, repo string, number int, sha string) {
	r.t.Helper()
	key := cistore.Key(owner, repo, strconv.Itoa(number), sha)
	st := r.state(owner, repo, number, sha)
	claimed, ok, err := r.store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
	if err != nil || !ok {
		r.t.Fatalf("claim the settlement of %s/%s#%d = %t, %v; want it claimed", owner, repo, number, ok, err)
	}
	if marked, err := r.store.MarkSettled(key, claimed); err != nil || !marked {
		r.t.Fatalf("mark the settlement of %s/%s#%d = %t, %v; want it marked", owner, repo, number, marked, err)
	}
}

// TestTheSettlerTakesCIResultsFromTheListenersRecordAlone: the settler reads each CI job's result
// from the listener's record of the head (cistore.Reader), with Dispatch's delivery intake on the
// record's NATS server and the server's GitHub client a stand-in that logs every request, answers
// 500 and fails the test on any; the CI reconcile, where a case runs it, has a stand-in of its own.
//
//  1. The record of H1 holds the run of k3's job concluded with success before the settler's first
//     settle, as at the deploy: that settle publishes k3 at H1 yes, from ci, with CI case success.
//  2. #70 at H4 holds k3's run in progress and its terminal event is withheld: k3 is no for
//     not_completed, and a later settle publishes no yes. The listener then records the terminal
//     success, its settlement reaches the intake, and the settle that follows publishes yes.
//  3. #70 at H5 holds k3's run in progress in a record no webhook marked, and its terminal event
//     never comes: one CI reconcile pass reads the concluded run from its stand-in and writes it
//     into the record, the listener settles the head, the intake marks the issue, and the settle
//     publishes yes.
//  4. (4a) #70 at H6 holds k3's run in progress in a record a webhook marked: a reconcile pass
//     stamps the head, which the record carries, and keeps when the record expires; the key then
//     expires with no other write, and once its deadline has passed one pass finds the record
//     gone, reads H6 again and writes the concluded run, the listener settles it, the intake marks
//     the issue, and the settle publishes yes. The rows after it hold every other way a record
//     that is gone, or that the listener will not settle, reaches the settler: the recovered record
//     expiring again (4a(i)-(iv)), a webhook's published yes expiring (4b, 4c), one key of a head
//     expiring beside another (4d), an overflowed key (4e), an App-wide rate limit in force before
//     the pass (4f), a process with no GitHub App key, where the record watch alone marks (4g), a
//     head GitHub refused for good (4h), and two pull requests sharing a head, each with its own
//     deadline (4i). The bucket keeps its hour in each of them, so no record leaves it on its own
//     however slow the machine, and each key expires where the row's story says, as the hour
//     would leave it (expireRecord, expireKey).
//  5. Case 5 is TestAFormerHeadOfAnOpenPullRequestKeepsItsStates's 5a and 5b.
//  6. A run of job B GitHub never delivered, on a head a webhook of job A carries, is no read
//     trigger of its own: beside a listener that marks records, with verification off (a) or with
//     job B's run created after the verify read (b), k4 stays no, absent; beside the older
//     listener, whose pass reads every open head, the pass recovers it and k4 is yes (c).
//
// In every case the server's stand-in logs no request. Its cases that publish a state fail at a
// settler that appends no check.state_changed; with handleChecksEnvelope marking nothing, cases 2
// to 4a fail at their settlement's mark.
func TestTheSettlerTakesCIResultsFromTheListenersRecordAlone(t *testing.T) {
	t.Parallel()
	t.Run("1 a result the record holds before the first settle", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithCI)
		rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		after := lastEventID(t, rig.database)
		passed := make(chan struct{})
		waits := 0
		rig.served.checkStatesHooks.waiting = func(time.Time, bool) {
			waits++
			if waits == 2 {
				close(passed)
			}
		}
		leases, err := rig.callers.For("startup check states")
		if err != nil {
			t.Fatalf("reserve the startup loop's lease connection: %v", err)
		}
		background := rig.served.background()
		stop := runCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) {
			background.RunCheckStates(ctx, leases, wake)
		}, nil)
		testwait.Receive(t, "the initial background pass to end with no wake", passed)
		stop()
		wantCISuccess(t, "the initial background pass", eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k3", eachHeadH1), eachHeadH1)
	})
	t.Run("1a two keys of one head under the row's lower-cased name", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			write  func(rig *checkStatesRig)
			want   stateWant
			ciCase string
		}{
			{
				name: "an unmarked status-only record beside a webhook's success under GitHub's case",
				write: func(rig *checkStatesRig) {
					rig.ci.status("acme", "widgets", 70, eachHeadH1, "lint", "success")
					rig.ci.webhook("Acme", "Widgets", 70, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
				},
				want: stateWant{"k3", eachHeadH1, "yes", ""}, ciCase: "success",
			},
			{
				name: "an unmarked status-only record beside an unmarked success the reconcile recovered under GitHub's case",
				write: func(rig *checkStatesRig) {
					rig.ci.status("acme", "widgets", 70, eachHeadH1, "lint", "success")
					rig.ci.unmarked("Acme", "Widgets", 70, eachHeadH1, checkStatesJob, 701, "completed", "success")
				},
				want: stateWant{"k3", eachHeadH1, "yes", ""}, ciCase: "success",
			},
			{
				name: "a webhook's success settled after a newer run's webhook failure under GitHub's case",
				write: func(rig *checkStatesRig) {
					rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 701, "completed", "success", "2026-12-01T09:00:00Z")
					rig.ci.webhook("Acme", "Widgets", 70, eachHeadH1, checkStatesJob, 702, "completed", "failure", "2026-12-01T09:05:00Z")
					rig.ci.settleRecord("acme", "widgets", 70, eachHeadH1)
					if lower, upper := rig.ci.revision("acme", "widgets", 70, eachHeadH1), rig.ci.revision("Acme", "Widgets", 70, eachHeadH1); lower <= upper {
						t.Fatalf("the settled success's key is at revision %d and the failure's at %d, want the success's later", lower, upper)
					}
				},
				want: stateWant{"k3", eachHeadH1, "no", "fail"}, ciCase: "failure",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newCheckStatesRig(t, checkStatesWithCI)
				row.write(rig)
				writeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", rig.issue)
				events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
				wantEvents(t, row.name, events, row.want)
				if events[0].Payload.CICase != row.ciCase {
					t.Fatalf("%s: k3 at H1 has ci_case %q, want %q", row.name, events[0].Payload.CICase, row.ciCase)
				}
			})
		}
	})
	t.Run("1b no former head from before the deploy", func(t *testing.T) {
		t.Parallel()
		const formerH0 = "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"
		rig := newCISettlementRig(t, checkStatesWithCI)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", formerH0, "")
		storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", eachHeadH1, "")
		// The push that made H1 the head came before the deploy, and a build with no former heads
		// acknowledged it: it stays on the stream, behind the delivery durable's ack floor.
		letGo := rig.holderBefore(t)
		before := rig.pushed(t, 70, formerH0, eachHeadH1, rig.issue, time.Now().Add(-time.Hour))
		rig.awaitAcked(t, before, "the holder before acknowledging the pre-deploy push")
		letGo()
		rig.startIntake(t, rig.issue)
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "yes" {
			t.Fatalf("k1 at H1 after the first start is %+v (held %v), want yes", row, held)
		}
		if formers := rig.formerHeads(t, 70); len(formers) != 0 {
			t.Fatalf("#70 has the former heads %v after the first start, want none: no push of this deploy named one", formers)
		}
		if at := eventsAt(checkStateEventsAfter(t, rig.database, 0), ciJobRepository, formerH0); len(at) != 0 {
			t.Fatalf("the first start published %v at H0, want nothing", eventLines(at))
		}
		after := rig.pushed(t, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now().Add(time.Minute))
		rig.awaitAcked(t, after, "the intake acknowledging the push after the deploy")
		if formers := rig.formerHeads(t, 70); !slices.Equal(formers, []string{eachHeadH1}) {
			t.Fatalf("#70 has the former heads %v after a push of this deploy, want H1", formers)
		}
		events := settleOwed(t, rig.checkStatesRig)
		if at := eventsAt(events, ciJobRepository, eachHeadH1); len(at) != 0 {
			t.Fatalf("the push published %v at H1, want nothing: its states stay published", eventLines(at))
		}
		if at := eventsAt(events, ciJobRepository, eachHeadH2); len(at) == 0 {
			t.Fatal("the push published nothing at H2")
		}
	})
	t.Run("2 a late terminal event", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithCI)
		rig.record(70, eachHeadH4, checkStatesJob, 941, "in_progress", "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH4, "open", rig.issue)
		wantEvents(t, "k3 at H4 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH4),
			stateWant{"k3", eachHeadH4, "no", "no_result"})
		rig.startIntake(t, rig.issue)
		rig.owe(t, rig.issue)
		if events := settleOwed(t, rig.checkStatesRig); len(events) != 0 {
			t.Fatalf("a settle while the terminal event is withheld published %v, want nothing", eventLines(events))
		}
		rig.record(70, eachHeadH4, checkStatesJob, 941, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 1 {
			t.Fatalf("the settlement of #70 at H4 left %d marks of %s, want 1", marks, rig.issue)
		}
		wantCISuccess(t, "the settle after the late event", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH4), eachHeadH4)
	})
	t.Run("3 a terminal event that never comes, written by the reconcile pass", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithCI)
		standIn, client := newReconcileStandIn(t)
		rig.writeUnmarked(t, 70, settledH5, 951, "in_progress", "")
		writeHead(t, rig.database, ciJobRepository, 70, settledH5, "open", rig.issue)
		rig.ageHead(t, 70)
		wantEvents(t, "k3 at H5 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH5),
			stateWant{"k3", settledH5, "no", "no_result"})
		rig.startIntake(t, rig.issue)
		standIn.concluded(settledH5, 951, "success")
		rig.reconcilePass(t, client)
		if reads := standIn.runsRead(settledH5); reads == 0 {
			t.Fatal("the reconcile pass read nothing of H5 from GitHub")
		}
		rig.awaitSettlement(t, 70, 1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 1 {
			t.Fatalf("the settlement of #70 at H5 the reconcile's write brought left %d marks of %s, want 1", marks, rig.issue)
		}
		wantCISuccess(t, "the settle after the reconcile pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH5), settledH5)
	})
	t.Run("4a an expired current head, written again by the reconcile pass", func(t *testing.T) {
		t.Parallel()
		expiredAndRecovered(t)
	})
	// The four second expiries of the record 4a's pass wrote, which no webhook marked.
	t.Run("4a(i) the recovered record expires again with a rerun in progress", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun the pass wrote", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
	})
	t.Run("4a(ii) the recovered record expires again and GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.answer(settledH6, http.StatusInternalServerError)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass whose read failed, with no record left", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4a(iii) the recovered record expires again and GitHub answers no run", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.set(settledH6)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass GitHub answered with nothing", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4a(iii) a stamped head's record expires and GitHub answers no run", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		standIn.set(settledH6)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass GitHub answered with nothing, its stamp cleared", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4a(iv) the recovered record expires during the head's wait", func(t *testing.T) {
		t.Parallel()
		// The same Reconciler as the recovery's: its pass left H6, whose record no webhook marked,
		// waiting UnrecordedRetry before it reads it again.
		rig, standIn, _, reconciler := expiredAndRecovered(t)
		reads := standIn.runsRead(settledH6)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		reconciler.Pass(t.Context())
		if standIn.runsRead(settledH6) == reads {
			t.Fatal("the pass after the record expired during the head's wait read nothing of H6: the wait held it back")
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun the pass wrote at once", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
	})
	t.Run("4b a webhook's published yes expires and the pass writes a rerun in progress", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun the pass wrote", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
	})
	t.Run("4c(i) a webhook's published yes expires and GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		standIn.answer(settledH6, http.StatusInternalServerError)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass whose read failed", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4c(ii) a stamped head's probe of its expired record fails", func(t *testing.T) {
		t.Parallel()
		rig, _, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		probes := &writerProbes{carriesErr: errors.New("the CI bucket answered no probe")}
		rig.reconciler(t, client, probes.wrap).Pass(t.Context())
		if probes.carried("70") == 0 {
			t.Fatal("the pass probed nothing of #70's expired record")
		}
		rig.awaitDueMark(t, rig.issue)
		if moved := rig.deadlinePassed(t, 70); moved {
			t.Fatal("#70's deadline is still passed after a probe that failed, want it moved on")
		}
		wantEvents(t, "a probe that failed", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4c(iii) a stamped head's deadline passes while the bucket cannot be bound", func(t *testing.T) {
		t.Parallel()
		rig, _, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		unbound := rig.reconciler(t, client, nil)
		unbound.Open = func() (cireconcile.Writer, error) { return nil, errors.New("the CI bucket is not there") }
		unbound.Pass(t.Context())
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass that could not bind the bucket", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4d one key of a current head expires while the other survives", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		upper, upperName := strings.ToUpper(ciSettlementOwner[:1])+ciSettlementOwner[1:], strings.ToUpper(ciSettlementName[:1])+ciSettlementName[1:]
		rig.ci.webhook(upper, upperName, 70, settledH6, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		rig.ci.webhook(ciSettlementOwner, ciSettlementName, 70, settledH6, "other-job", 962, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		wantCISuccess(t, "k3 at H6 from the key under GitHub's case", eventsOfCheck(settleOwed(t, rig), "k3", settledH6), settledH6)
		first, last := rig.ci.expiresAt(upper, upperName, 70, settledH6), rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6)
		// The key under GitHub's case is put first, so its hour ends first: the deadline below is
		// the later key's, and the mark the earlier key's.
		wantExpiresBefore(t, "#70's key under GitHub's case", first, "its key in the repository's case", last)
		if stored := rig.storedExpiry(t, 70); !stored.Equal(last.Truncate(time.Microsecond)) {
			t.Fatalf("#70's ci_record_expires_at is %s, want the later key's expiry %s", stored, last)
		}
		wantFutureMark(t, rig, first.Add(time.Second))
		rig.expireKey(t, upper, upperName, 70, settledH6)
		wantEvents(t, "k3 at H6 once the key that held its run expired", eventsOfCheck(settleWhenDue(t, rig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
		if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, settledH6, "k3"); row.ciCase != "absent" {
			t.Fatalf("k3 at H6 has ci_case %q, want absent", row.ciCase)
		}
	})
	t.Run("4e an overflowed key expires beside a key that holds the success", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		upper, upperName := strings.ToUpper(ciSettlementOwner[:1])+ciSettlementOwner[1:], strings.ToUpper(ciSettlementName[:1])+ciSettlementName[1:]
		rig.ci.overflow(upper, upperName, 70, settledH6)
		rig.ci.webhook(ciSettlementOwner, ciSettlementName, 70, settledH6, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		wantEvents(t, "k3 at H6 beside the overflowed key", eventsOfCheck(settleOwed(t, rig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		overflowed := rig.ci.expiresAt(upper, upperName, 70, settledH6)
		wantExpiresBefore(t, "the overflowed key", overflowed, "the success's", rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6))
		wantFutureMark(t, rig, overflowed.Add(time.Second))
		rig.expireKey(t, upper, upperName, 70, settledH6)
		wantCISuccess(t, "k3 at H6 once the overflowed key expired", eventsOfCheck(settleWhenDue(t, rig), "k3", settledH6), settledH6)
	})
	t.Run("4e the same overflow at a former head schedules the same mark", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		upper, upperName := strings.ToUpper(ciSettlementOwner[:1])+ciSettlementOwner[1:], strings.ToUpper(ciSettlementName[:1])+ciSettlementName[1:]
		rig.ci.overflow(upper, upperName, 70, settledH6)
		rig.ci.webhook(ciSettlementOwner, ciSettlementName, 70, settledH6, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		pushHead(t, rig.database, ciJobRepository, 70, "", settledH6, rig.issue, formerSecond(0))
		pushHead(t, rig.database, ciJobRepository, 70, settledH6, eachHeadH1, rig.issue, formerSecond(10))
		wantEvents(t, "k3 at the former head H6 beside the overflowed key", eventsOfCheck(settleOwed(t, rig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		overflowed := rig.ci.expiresAt(upper, upperName, 70, settledH6)
		wantExpiresBefore(t, "the overflowed key", overflowed, "the success's", rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6))
		wantFutureMark(t, rig, overflowed.Add(time.Second))
		rig.expireKey(t, upper, upperName, 70, settledH6)
		wantCISuccess(t, "k3 at the former head H6 once the overflowed key expired", eventsOfCheck(settleWhenDue(t, rig), "k3", settledH6), settledH6)
	})
	// 4f: an App-wide rate limit in force before the pass starts, so the pass asks GitHub nothing.
	t.Run("4f(i) a stamped head's expired record under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		asked := standIn.requestCount()
		limited := rig.limitedReconciler(t, client, nil)
		limited.Pass(t.Context())
		if stamped := rig.stampedAt(t, 70); stamped != "" {
			t.Fatalf("the limited pass left #70 stamped at %q, want its stamp cleared", stamped)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a limited pass over an expired stamped head", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		limited.Pass(t.Context())
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("a second limited pass left %d marks, want none", marks)
		}
		if after := standIn.requestCount(); after != asked {
			t.Fatalf("the limited passes asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4f(ii) 500 healthy heads before an expired one under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		// Ordered before #70 by repository, each with a deadline an hour off: none is due.
		rig.exec(t, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, ci_record_expires_at)
			select 'example-org/healthy', n, lpad(to_hex(n), 40, '0'), 'legion/work', 'main', 'open',
				now() - interval '1 hour', now(), now() + interval '1 hour'
			from generate_series(1001, 1500) as n`)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		asked := standIn.requestCount()
		probes := &writerProbes{}
		rig.limitedReconciler(t, client, probes.wrap).Pass(t.Context())
		if others := probes.total() - probes.had("70") - probes.carried("70"); others != 0 {
			t.Fatalf("the limited pass probed %d records of the 500 healthy heads, want none", others)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the 501st head, expired, in one limited pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		if after := standIn.requestCount(); after != asked {
			t.Fatalf("the limited pass asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4f(iii) one repository's failure expires beside another's success under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		const widgets, gadgets = ciJobRepository, "example-org/gadgets"
		rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
		standIn, client := newReconcileStandIn(t)
		writeHead(t, rig.database, widgets, 70, settledH6, "open", rig.issue)
		writeHead(t, rig.database, gadgets, 80, settledH6, "open", rig.issue)
		rig.ci.webhook("example-org", "gadgets", 80, settledH6, checkStatesJob, 962, "completed", "failure", ciRunCompletedAt)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		settleOwed(t, rig.checkStatesRig)
		wantStateIn(t, "a success beside a failure", rig.checkStatesRig, widgets, settledH6, "unknown", "pass_and_fail")
		wantStateIn(t, "a failure beside a success", rig.checkStatesRig, gadgets, settledH6, "unknown", "pass_and_fail")
		rig.expireRecord(t, gadgets, 80, settledH6)
		rig.limitedReconciler(t, client, nil).Pass(t.Context())
		rig.awaitDueMark(t, rig.issue)
		settleOwed(t, rig.checkStatesRig)
		wantStateIn(t, "the success once the failure expired", rig.checkStatesRig, widgets, settledH6, "yes", "")
		wantStateIn(t, "the expired failure", rig.checkStatesRig, gadgets, settledH6, "unknown", "read_failed")
		if asked := standIn.requestCount(); asked != 0 {
			t.Fatalf("the limited pass asked GitHub %d times, want none", asked)
		}
	})
	t.Run("4f(iv) 500 refreshed keys before an expired one under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		// The bucket keeps its hour, so no record of the 500 leaves it while they are written,
		// claimed and marked, however long the machine takes over them: in a bucket of seconds the
		// first of them can expire before the loops reach their marks. #70's record
		// expires where the row says, once the 500 deadlines have moved (ciRecordRig.expire), and
		// its deadline, set a second past the last of the 500's first deadlines, is waited out.
		// No summary loop: the test holds each claim the listener would make.
		rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
		standIn, client := newReconcileStandIn(t)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		rig.ageHead(t, 70)
		wantCISuccess(t, "the webhook's success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
		rig.startIntake(t, rig.issue)
		const first, count = 1001, 500
		rig.exec(t, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
			select 'example-org/refreshed', n, lpad(to_hex(n), 40, '0'), 'legion/work', 'main', 'open', now() - interval '1 hour', now()
			from generate_series($1::int, $2::int) as n`, first, first+count-1)
		claims := make(map[int]cistore.State, count)
		for n := first; n < first+count; n++ {
			sha := fmt.Sprintf("%040x", n)
			rig.ci.webhook("example-org", "refreshed", n, sha, checkStatesJob, uint64(n), "completed", "success", ciRunCompletedAt)
			key := cistore.Key("example-org", "refreshed", strconv.Itoa(n), sha)
			st := rig.ci.state("example-org", "refreshed", n, sha)
			claimed, ok, err := rig.ci.store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
			if err != nil || !ok {
				t.Fatalf("claim the settlement of #%d = %t, %v; want it claimed", n, ok, err)
			}
			claims[n] = claimed
		}
		// #70's deadline passes, and the first deadlines of the 500, written once the claims are out,
		// fall before it: a pass that read them unmoved would take them up first, and reach no
		// further head. The record watch moves a deadline only for a put before it
		// (delivery.recordWatchWrite), so each of the 500 is set refreshMargin on right before its
		// settlement is marked, and #70's a second past the last of them. The watch has applied
		// #70's last write first, so no later write of the watch's moves its deadline.
		const refreshMargin = 5 * time.Second
		testwait.Until(t, "the record watch to write the 500 first deadlines", func() (int, bool) {
			written := rig.countRows(t, `select count(*) from pull_request_heads where repo = 'example-org/refreshed' and ci_record_expires_at is not null`)
			return written, written == count
		})
		rig.awaitRecordProcessed(t, 70, settledH6)
		var last time.Time
		for n := first; n < first+count; n++ {
			sha := fmt.Sprintf("%040x", n)
			if err := rig.database.Pool.QueryRow(t.Context(), `update pull_request_heads set ci_record_expires_at = now() + make_interval(secs => $2)
				where repo = 'example-org/refreshed' and number = $1 returning ci_record_expires_at`, n, refreshMargin.Seconds()).Scan(&last); err != nil {
				t.Fatalf("set the first deadline of #%d: %v", n, err)
			}
			before := rig.ci.revision("example-org", "refreshed", n, sha)
			marked, err := rig.ci.store.MarkSettled(cistore.Key("example-org", "refreshed", strconv.Itoa(n), sha), claims[n])
			if err != nil || !marked {
				t.Fatalf("mark the settlement of #%d = %t, %v; want it marked", n, marked, err)
			}
			if after := rig.ci.revision("example-org", "refreshed", n, sha); after <= before {
				t.Fatalf("the settlement of #%d left its key at revision %d, want past %d", n, after, before)
			}
			if put := rig.ci.expiresAt("example-org", "refreshed", n, sha).Add(-rig.ci.ttl); !put.Before(last) {
				t.Fatalf("the settlement of #%d was put at %s, not before the deadline %s set %s before it", n, put, last, refreshMargin)
			}
		}
		rig.exec(t, `update pull_request_heads set ci_record_expires_at = $2 where repo = $1 and number = 70`, ciJobRepository, last.Add(time.Second))
		testwait.Until(t, "the record watch to move the 500 deadlines past #70's", func() (int, bool) {
			moved := rig.countRows(t, `select count(*) from pull_request_heads h where h.repo = 'example-org/refreshed'
				and h.ci_record_expires_at > (select ci_record_expires_at from pull_request_heads where repo = $1 and number = 70)`, ciJobRepository)
			return moved, moved == count
		})
		rig.ci.expire(ciSettlementOwner, ciSettlementName, 70, settledH6)
		rig.awaitExpired(t, 70, settledH6)
		if due := rig.countRows(t, `select count(*) from pull_request_heads where repo = 'example-org/refreshed' and ci_record_expires_at <= now()`); due != 0 {
			t.Fatalf("%d of the refreshed heads are due once #70's record expired, want none", due)
		}
		asked := standIn.requestCount()
		probes := &writerProbes{}
		rig.limitedReconciler(t, client, probes.wrap).Pass(t.Context())
		if others := probes.total() - probes.had("70") - probes.carried("70"); others != 0 {
			t.Fatalf("the limited pass probed %d records of the 500 refreshed heads, want none", others)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the expired head behind 500 refreshed ones, in one limited pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		if after := standIn.requestCount(); after != asked {
			t.Fatalf("the limited pass asked GitHub %d times, want none", after-asked)
		}
	})
	// 4g: a process with no GitHub App key, so no CI reconcile, runs the CI record watch alone
	// (delivery.StartIntakes with github nil), and the listener holds its claims as the test makes
	// them.
	t.Run("4g(i) a success after the start, then its quiet expiry", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{currentHeadExpiry: true, noSummaryLoop: true})
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		settleOwed(t, rig.checkStatesRig)
		if marks := rig.countRows(t, `select count(*) from check_states_owed`); marks != 0 {
			t.Fatalf("%d marks are left with no CI record, want none: no expiry is scheduled", marks)
		}
		rig.runWatchOnly(t, rig.ci.uri)
		rig.settleAttach(t)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		// The webhook writes the run and then its suite's facts, and the watch marks each put, so the
		// settle below waits for the second put's statement and takes both marks.
		rig.awaitRecordProcessed(t, 70, settledH6)
		rig.awaitDueMark(t, rig.issue)
		wantCISuccess(t, "the success after the start", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
		wantFutureMark(t, rig.checkStatesRig, rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6).Add(time.Second))
		rig.expireKey(t, ciSettlementOwner, ciSettlementName, 70, settledH6)
		wantEvents(t, "k3 at H6 once its record expired", eventsOfCheck(settleWhenDue(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4g(ii) an overflow after the settlement", func(t *testing.T) {
		t.Parallel()
		rig := rig4g(t)
		rig.ci.settleRecord(ciSettlementOwner, ciSettlementName, 70, settledH6)
		rig.awaitRecordProcessed(t, 70, settledH6)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the claim and the settlement of #70 left %d marks, want none", marks)
		}
		// The write past the record's bound keeps the settlement it overflows (cistore's write):
		// the settled record, overflowed.
		overflowed := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, settledH6)
		if !overflowed.SettledEmitted {
			t.Fatalf("the record of #70 is not settled before its overflow: %+v", overflowed)
		}
		var runs []contracts.CIObservation
		longName := strings.Repeat("<", 2044)
		for i := range 60 {
			runs = append(runs, contracts.CIObservation{Owner: ciSettlementOwner, Repo: ciSettlementName,
				Number: "70", SHA: settledH6, CheckName: fmt.Sprintf("%s%04d", longName, i),
				CheckRunID: uint64(1000 + i), Status: "completed", Conclusion: "success", ObservedAt: ciRunCompletedAt})
		}
		head := contracts.CIHead{Owner: ciSettlementOwner, Repo: ciSettlementName, Number: "70", SHA: settledH6}
		if _, err := rig.ci.writer().RecordHeadRuns(testwait.Context(t), head, runs); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("write an oversized batch into the settled record: %v, want ErrTooLarge", err)
		}
		if st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, settledH6); !st.Overflowed || !st.SettledEmitted {
			t.Fatalf("the refused batch left %+v, want the settled snapshot kept and marked overflowed", st)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the overflow after the settlement", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4g(iv) a rerun while the claim of the published settlement is attached", func(t *testing.T) {
		t.Parallel()
		rig := rig4g(t)
		key := cistore.Key(ciSettlementOwner, ciSettlementName, "70", settledH6)
		st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, settledH6)
		claimed, ok, err := rig.ci.store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
		if err != nil || !ok {
			t.Fatalf("claim the settlement of #70 = %t, %v; want it claimed", ok, err)
		}
		rig.awaitRecordProcessed(t, 70, settledH6)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the claim of the current generation left %d marks, want none", marks)
		}
		rig.record(70, settledH6, checkStatesJob, 962, "in_progress", "")
		if rerun := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, settledH6); rerun.Claim == nil || rerun.Claim.Generation != claimed.Generation || rerun.Generation == claimed.Generation {
			t.Fatalf("the rerun left the record at generation %d with the claim %+v, want the claim of generation %d attached", rerun.Generation, rerun.Claim, claimed.Generation)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun under the old claim", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
		if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, settledH6, "k3"); row.ciCase != ciCaseNotCompleted {
			t.Fatalf("k3 at H6 has ci_case %q, want %s", row.ciCase, ciCaseNotCompleted)
		}
	})
	// 4h: a head the reconcile gave up for good (ci_gave_up_sha), whose record a webhook writes.
	t.Run("4h(i) the refusal before the webhook's success", func(t *testing.T) {
		t.Parallel()
		refusedThenExpired(t, false)
	})
	t.Run("4h(ii) the webhook's success settles while the refused read is in flight", func(t *testing.T) {
		t.Parallel()
		refusedThenExpired(t, true)
	})
	for _, order := range []struct {
		name     string
		inFlight bool
	}{{"4h(iii) after (i)", false}, {"4h(iii) after (ii)", true}} {
		for _, marked := range []bool{true, false} {
			mode := "beside a listener that marks records"
			if !marked {
				mode = "beside the older listener"
			}
			t.Run(order.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				rig, standIn, client := refusedThenExpired(t, order.inFlight)
				refused, stamped := standIn.runsRead(settledH6), standIn.runsRead(settledH7)
				standIn.concluded(settledH7, 971, "success")
				if marked {
					rig.expireRecord(t, ciJobRepository, 71, settledH7)
					// A live record a webhook marked keeps the pass beside a listener that marks.
					rig.ci.webhook(ciSettlementOwner, ciSettlementName, 72, settledH8, checkStatesJob, 981, "in_progress", "", "")
				} else {
					// Keep a carried, stamped and unexpired head: the bucket drops the record that
					// holds the marking listener's mark before the row's deadline passes, and an old
					// webhook makes it again with puts before that deadline, which the record watch
					// moves on (a put at or after a passed deadline leaves it). The old mark makes the
					// successful ReadMarks select it only through openHeadsQuery, not expiry recovery.
					rig.ci.expire(ciSettlementOwner, ciSettlementName, 71, settledH7)
					rig.oldWebhook(t, 71, settledH7, 971, "in_progress", "")
					rig.awaitRecordProcessed(t, 71, settledH7)
					rig.wantFallbackOnly(t, 71, settledH7)
				}
				rig.reconcilePass(t, client)
				if reads := standIn.runsRead(settledH6); reads != refused {
					t.Fatalf("the pass read the refused H6 %d more times, want none", reads-refused)
				}
				if reads := standIn.runsRead(settledH7); reads == stamped {
					t.Fatal("the pass did not read the stamped H7 whose record expired")
				}
				if st := rig.ci.state(ciSettlementOwner, ciSettlementName, 71, settledH7); len(st.Checks) == 0 {
					t.Fatalf("the pass wrote H7 no record: %+v", st)
				}
			})
		}
	}
	// 4i: two pull requests share one head, each with its own key and its own deadline.
	for _, stamped71 := range []bool{true, false} {
		name := "4i(i) both stamped, the earlier key expires"
		if !stamped71 {
			name = "4i(ii) the healthy key's head unstamped, the earlier key expires"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
			standIn, client := newReconcileStandIn(t)
			rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
			rig.record(71, eachHeadH1, checkStatesJob, 902, "completed", "success")
			// #70's key is put first, so its hour ends first, and the two deadlines below tell the
			// keys apart.
			wantExpiresBefore(t, "#70's key", rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, eachHeadH1),
				"#71's", rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 71, eachHeadH1))
			for _, number := range []int{70, 71} {
				writeHead(t, rig.database, ciJobRepository, number, eachHeadH1, "open", rig.issue)
				rig.ageHead(t, number)
			}
			settleOwed(t, rig.checkStatesRig)
			for _, number := range []int{70, 71} {
				if stored, want := rig.storedExpiry(t, number), rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, number, eachHeadH1); !stored.Equal(want.Truncate(time.Microsecond)) {
					t.Fatalf("#%d's ci_record_expires_at is %s, want its own key's expiry %s", number, stored, want)
				}
			}
			rig.reconcilePass(t, client)
			for _, number := range []int{70, 71} {
				if stamped := rig.stampedAt(t, number); stamped != eachHeadH1 {
					t.Fatalf("the pass stamped #%d at %q, want H1", number, stamped)
				}
			}
			if !stamped71 {
				rig.exec(t, `update pull_request_heads set ci_read_sha = null where repo = $1 and number = 71`, ciJobRepository)
			}
			healthy := rig.storedExpiry(t, 71)
			rig.expireRecord(t, ciJobRepository, 70, eachHeadH1)
			standIn.concluded(eachHeadH1, 901, "success")
			probes := &writerProbes{}
			rig.reconciler(t, client, probes.wrap).Pass(t.Context())
			if stamped71 && probes.carried("71")+probes.had("71") != 0 {
				t.Fatalf("the pass probed the stamped, healthy #71 %d times, want none", probes.carried("71")+probes.had("71"))
			}
			if !stamped71 {
				if had := probes.had("71"); had != 0 {
					t.Fatalf("the check of expired heads probed the healthy #71 %d times, want none", had)
				}
				if probes.carried("71") == 0 {
					t.Fatal("the pass did not take up the unstamped #71")
				}
			}
			if after := rig.storedExpiry(t, 71); !after.Equal(healthy) {
				t.Fatalf("#71's deadline moved from %s to %s, want it untouched", healthy, after)
			}
			if reads := standIn.runsRead(eachHeadH1); reads == 0 {
				t.Fatal("the pass did not read #70's expired head from GitHub")
			}
			if st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); len(st.Checks) == 0 {
				t.Fatalf("the pass wrote #70 no record: %+v", st)
			}
		})
	}
	// 6: a run of job B GitHub never delivered, on a head a webhook of job A carries.
	t.Run("6(a) beside a listener that marks records, with verification off", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := jobBNeverDelivered(t, false)
		revision := rig.ci.revision(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
		rig.reconcilePass(t, client)
		if reads := standIn.runsRead(eachHeadH1); reads != 0 {
			t.Fatalf("the pass read H1 %d times, want none: its record carries it", reads)
		}
		if after := rig.ci.revision(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); after != revision {
			t.Fatalf("the pass wrote H1's record (revision %d to %d), want it unchanged", revision, after)
		}
		rig.owe(t, rig.issue)
		if events := settleOwed(t, rig.checkStatesRig); len(events) != 0 {
			t.Fatalf("a settle after the pass published %v, want nothing", eventLines(events))
		}
		wantJobBAbsent(t, rig)
	})
	t.Run("6(b) with verification on, job B's run created after the verify read", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := jobBNeverDelivered(t, true)
		reads := standIn.runsRead(eachHeadH1)
		if reads == 0 {
			t.Fatal("the verify pass read nothing of H1")
		}
		reconciler := rig.reconciler(t, client, nil)
		reconciler.Pass(t.Context())
		reconciler.Verify(t.Context())
		if after := standIn.runsRead(eachHeadH1); after != reads {
			t.Fatalf("the passes after the verify read H1 %d more times, want none", after-reads)
		}
		wantJobBAbsent(t, rig)
	})
	t.Run("6(c) beside the older listener, the pass reads the carried head", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithTwoJobs)
		standIn, client := newReconcileStandIn(t)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		rig.ageHead(t, 70)
		rig.startIntake(t, rig.issue)
		// A carried record whose last webhook mark predates MarkWindow models the marking
		// listener having been rolled back. A successful ReadMarks establishes the last hour.
		rig.oldWebhook(t, 70, eachHeadH1, 901, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		wantCISuccess(t, "job A's success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
		rig.exec(t, `update pull_request_heads set ci_read_sha = head_sha where repo = $1 and number = 70`, ciJobRepository)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		rig.wantFallbackOnly(t, 70, eachHeadH1)
		standIn.set(eachHeadH1, checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success"),
			checkRunAnswer(eachHeadH1, checkStatesJobB, 902, "completed", "success"))
		rig.reconcilePass(t, client)
		if reads := standIn.runsRead(eachHeadH1); reads == 0 {
			t.Fatal("the pass beside the older listener read nothing of H1")
		}
		rig.awaitSettlement(t, 70, 2)
		events := settleOwed(t, rig.checkStatesRig)
		wantEvents(t, "job B's run the pass recovered", eventsOfCheck(events, "k4", eachHeadH1), stateWant{"k4", eachHeadH1, "yes", ""})
	})
}

// TestAWriteWhileTheCIRecordWatchsConnectionIsReplacedSettles is case 4g(iii) of
// TestTheSettlerTakesCIResultsFromTheListenersRecordAlone: in a process with no GitHub App key,
// where the record watch alone marks, a record written while the watch's NATS connection is cut and
// replaced still marks the issue, and the settle publishes k3 at H6 yes; the watch keeps the shared
// hold it took once, across both connections, with no new take-over.
//
//nolint:paralleltest // it counts the watch's take-overs in the process's default logger (logtest.SetDefault).
func TestAWriteWhileTheCIRecordWatchsConnectionIsReplacedSettles(t *testing.T) {
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	proxy := testnats.StartProxy(t, rig.ci.uri)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	settleOwed(t, rig.checkStatesRig)
	clients := rig.runWatchOnly(t, proxy.URL())
	rig.settleAttach(t)
	holder := rig.watchHolder(t)
	proxy.Cut()
	for _, client := range clients() {
		client.Connection().Close()
	}
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	proxy.Restore()
	rig.awaitDueMark(t, rig.issue)
	wantCISuccess(t, "the write in the gap", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	if again := rig.watchHolder(t); again != holder {
		t.Fatalf("the CI record watch's hold is %q after the replaced connection, want %q still: no new take-over", again, holder)
	}
	takes := 0
	for _, record := range logs.Records() {
		if record.Message == "dispatch delivery: took the CI record watch's hold" {
			takes++
		}
	}
	if takes != 1 {
		t.Fatalf("the watch took its shared hold %d times, want one across both connections", takes)
	}
}

// TestARecordMadeAgainAfterItsDeadlineIsReadWholeAtTheNextPass: with no CI record watch running,
// as in a process whose watch is detached, #70 of ACME-1 is open at H6 and stamped read, the record
// of k3's job's success that the settler published yes has expired with the deadline the row
// holds, and a webhook of job B makes the record again, whole and holding job B's run alone with
// its suite's facts. The settle reads k3 no, its CI case absent, and leaves the passed deadline as
// it is; the next reconcile pass, though that record carries the head, reads the head whole from
// GitHub, which lists both jobs' runs, and writes k3's job's run; and the settle after it
// publishes k3 yes. It fails where the settle moves a passed deadline on, where the pass moves on
// the deadline of a record still there with no read, and where the pass stamps a carried head
// whose deadline had passed with no read.
func TestARecordMadeAgainAfterItsDeadlineIsReadWholeAtTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	wantCISuccess(t, "the record before it expired", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	rig.exec(t, `update pull_request_heads set ci_read_sha = head_sha, ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = 70`, ciJobRepository)
	rig.ci.expire(ciSettlementOwner, ciSettlementName, 70, settledH6)
	rig.record(70, settledH6, checkStatesJobB, 962, "completed", "success")
	if again := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, settledH6); !again.RunsWhole || len(again.Checks) != 1 || len(again.Runs) != 0 {
		t.Fatalf("the record made again is %+v, want it whole and holding job B's run alone", again)
	}
	standIn.set(settledH6, checkRunAnswer(settledH6, checkStatesJob, 961, "completed", "success"),
		checkRunAnswer(settledH6, checkStatesJobB, 962, "completed", "success"))

	rig.owe(t, rig.issue)
	wantEvents(t, "k3 at H6 in the record made again", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
		stateWant{"k3", settledH6, "no", "no_result"})
	if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, settledH6, "k3"); row.ciCase != ciCaseAbsent {
		t.Fatalf("k3 at H6 has ci_case %q in the record made again, want %s", row.ciCase, ciCaseAbsent)
	}
	if !rig.deadlinePassed(t, 70) {
		t.Fatal("the settle moved #70's passed deadline on, so no pass finds the record made again")
	}

	rig.reconcilePass(t, client)
	if reads := standIn.runsRead(settledH6); reads != 1 {
		t.Fatalf("the pass read H6's check runs %d times, want once: a record that carries its head past the row's deadline is read whole", reads)
	}
	if run := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, settledH6).Checks[contracts.CheckNameKey(checkStatesJob)]; run.CheckRunID != 961 {
		t.Fatalf("the record after the pass holds k3's job's run %+v, want run 961", run)
	}

	rig.owe(t, rig.issue)
	wantCISuccess(t, "the settle after the pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
}

// expiredAndRecovered is case 4a: #70 of ACME-1 is open at H6, whose record a webhook marked and
// holds k3's run in progress; a reconcile pass stamps the head, which the record carries, and keeps
// when the record expires; the key expires with no other write (expireRecord), and marks nothing;
// once its deadline has passed, a pass of the Reconciler it answers finds the record gone, reads
// H6 again and writes the concluded run and its suite's facts with no webhook mark, which the
// record watch marks for the suite the write adds, the listener settles it once that pass has
// returned, the intake marks the issue, and the settle publishes k3 at H6 yes.
func expiredAndRecovered(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client, *cireconcile.Reconciler) {
	t.Helper()
	// The listener's summary loop starts once the recovering pass has returned (startSummaryLoop).
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	// Written once the intake runs, so the record is seconds old when the first pass reads it: the
	// record watch marks the issue for a run still going.
	rig.record(70, settledH6, checkStatesJob, 961, "in_progress", "")
	rig.awaitDueMark(t, rig.issue)
	wantEvents(t, "k3 at H6 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
		stateWant{"k3", settledH6, "no", "no_result"})
	reconciler := rig.reconciler(t, client, nil)
	reconciler.Pass(t.Context())
	if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
		t.Fatalf("the first pass stamped #70 at %q, want H6, which the webhook's record carries", stamped)
	}
	// The record watch made its mark above in the statement that kept the deadline of the record's
	// only put, so no write of the record is left to move back the deadline the expiry moves.
	rig.expireRecord(t, ciJobRepository, 70, settledH6)
	if left := dueMarks(t, rig.database); left != 0 {
		t.Fatalf("the record's expiry left %d marks, want none: no write marks it", left)
	}
	standIn.concluded(settledH6, 961, "success")
	reconciler.Pass(t.Context())
	// The listener settles the recovered record only now, so no read of the pass's saw the
	// listener's writes of it (its claim and MarkSettled), and the pass kept no deadline of theirs:
	// the deadline holds the listener's last write (awaitRecordProcessed) only by the record watch's
	// statement for that write, before any settle reads the record. A case that expires the
	// recovered record (expireRecord) then moves the deadline of its last write, and no write of the
	// watch's is left to move it back.
	rig.startSummaryLoop(t)
	rig.awaitSettlement(t, 70, 1)
	// The record watch marks the suite the write added from its own watch of the bucket, which can
	// land after the settlement.
	rig.awaitDueMarks(t, rig.issue, 2)
	if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 2 {
		t.Fatalf("the settlement of #70 at H6 the reconcile's write brought left %d marks of %s, want 2: the record watch's for the suite the write added, and the settlement's", marks, rig.issue)
	}
	rig.awaitSettled(t, 70, settledH6)
	rig.awaitRecordProcessed(t, 70, settledH6)
	wantCISuccess(t, "the settle after the reconcile pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	return rig, standIn, client, reconciler
}

// publishedWebhookYes is the start of cases 4b and 4c: #70 of ACME-1 is open at H6, the intake
// runs, and a webhook's success of k3's job settles and is published yes.
func publishedWebhookYes(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRig(t, checkStatesWithCI)
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	rig.awaitSettlement(t, 70, 1)
	// The listener's settlement writes the record last (MarkSettled), and the record watch keeps
	// that write's deadline before any settle or pass reads the record: no write of the record is
	// left to move back the deadline a case moves when it expires the record (expireRecord).
	rig.awaitSettled(t, 70, settledH6)
	rig.awaitRecordProcessed(t, 70, settledH6)
	wantCISuccess(t, "the webhook's success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	return rig, standIn, client
}

// writerProbes counts the CI reconcile's probes of a head's record by pull request number, across
// every writer it wraps (wrap), and makes CarriesHead answer carriesErr where it is set.
type writerProbes struct {
	mu         sync.Mutex
	carries    map[string]int
	has        map[string]int
	carriesErr error
}

func (p *writerProbes) wrap(writer cireconcile.Writer) cireconcile.Writer {
	return &probedWriter{Writer: writer, probes: p}
}

// carried and had are how often the reconcile probed pull request number by CarriesHead and by
// HasRecord.
func (p *writerProbes) carried(number string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.carries[number]
}

func (p *writerProbes) had(number string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.has[number]
}

// probedWriter is the reconcile's writer with its probes counted (writerProbes).
type probedWriter struct {
	cireconcile.Writer
	probes *writerProbes
}

func (w *probedWriter) CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error) {
	w.probes.mu.Lock()
	if w.probes.carries == nil {
		w.probes.carries = map[string]int{}
	}
	w.probes.carries[number]++
	err := w.probes.carriesErr
	w.probes.mu.Unlock()
	if err != nil {
		return cistore.Carriage{}, err
	}
	return w.Writer.CarriesHead(owner, repo, number, sha)
}

func (w *probedWriter) HasRecord(ctx context.Context, owner, repo, number, sha string) (bool, time.Time, error) {
	w.probes.mu.Lock()
	if w.probes.has == nil {
		w.probes.has = map[string]int{}
	}
	w.probes.has[number]++
	w.probes.mu.Unlock()
	return w.Writer.HasRecord(ctx, owner, repo, number, sha)
}

// deadlinePassed reports whether pull request number's ci_record_expires_at has passed.
func (r *ciSettlementRig) deadlinePassed(t *testing.T, number int) bool {
	t.Helper()
	var passed bool
	if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(ci_record_expires_at <= now(), false) from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&passed); err != nil {
		t.Fatalf("read the deadline of #%d: %v", number, err)
	}
	return passed
}

// storedExpiry is pull request number's ci_record_expires_at.
func (r *checkStatesRig) storedExpiry(t *testing.T, number int) time.Time {
	t.Helper()
	var at time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&at); err != nil {
		t.Fatalf("read the expiry of #%d: %v", number, err)
	}
	return at
}

// expireKey expires the key of pull request number of owner/repo at sha where the case says
// (ciRecordRig.expire), and brings due now the mark the settler left for a second after that key's
// expiry (wantFutureMark), as the bucket's hour and that second would: the bucket keeps its hour,
// so no key of the case leaves it on its own before the case's settles have read it, however slow
// the machine. A case whose reconcile pass reads the row's deadline expires a record by
// expireRecord instead.
func (r *checkStatesRig) expireKey(t *testing.T, owner, repo string, number int, sha string) {
	t.Helper()
	r.ci.expire(owner, repo, number, sha)
	r.exec(t, `update check_states_owed set due_at = now() where issue_key = $1 and due_at > now()`, r.issue)
}

// wantExpiresBefore fails the test unless the key put first, first, expires before the key put
// after it, later: in the bucket's hour each key expires a put's time and the hour on, so the key put
// first ends first, and a case's deadlines and marks tell the two keys apart only while it does.
func wantExpiresBefore(t *testing.T, firstName string, first time.Time, laterName string, later time.Time) {
	t.Helper()
	if !first.Before(later) {
		t.Fatalf("%s expires at %s and %s at %s, want %s first: it is put first", firstName, first, laterName, later, firstName)
	}
}

// wantFutureMark fails the test unless the rig's issue holds one mark, due at due (to Postgres's
// microsecond), and no mark that is due now.
func wantFutureMark(t *testing.T, rig *checkStatesRig, due time.Time) {
	t.Helper()
	var marks, dueNow int
	var at time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where due_at <= now()), coalesce(max(due_at), 'epoch')
		from check_states_owed where issue_key = $1`, rig.issue).Scan(&marks, &dueNow, &at); err != nil {
		t.Fatalf("read the marks of %s: %v", rig.issue, err)
	}
	if marks != 1 || dueNow != 0 || at.Sub(due).Abs() > time.Microsecond {
		t.Fatalf("%s holds %d marks, %d due now, the last due at %s; want one, due at %s", rig.issue, marks, dueNow, at, due)
	}
}

// settleWhenDue waits until a mark of the rig is due and settles every due mark (settleOwed),
// answering the events of the settles.
func settleWhenDue(t *testing.T, rig *checkStatesRig) []checkStatesEvent {
	t.Helper()
	testwait.Until(t, "a mark of "+rig.issue+" to fall due", func() (int, bool) {
		due := dueCheckStateMarks(t, rig.database)
		return due, due > 0
	})
	return settleOwed(t, rig)
}

// ageHead moves the event of pull request number's row an hour back: the CI reconcile takes up a
// head only once its event is UnreadGrace old (cireconcile), so its own webhooks reach the listener
// first, and a head the rig has just written is younger.
func (r *ciSettlementRig) ageHead(t *testing.T, number int) {
	t.Helper()
	r.exec(t, `update pull_request_heads set event_at = now() - interval '1 hour' where repo = $1 and number = $2`, ciJobRepository, number)
}

// stampedAt is the head a reconcile pass stamped on pull request number's row (ci_read_sha), "" for
// none.
func (r *ciSettlementRig) stampedAt(t *testing.T, number int) string {
	t.Helper()
	var stamped *string
	if err := r.database.Pool.QueryRow(t.Context(), `select ci_read_sha from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&stamped); err != nil {
		t.Fatalf("read the stamp of #%d: %v", number, err)
	}
	if stamped == nil {
		return ""
	}
	return *stamped
}

// expireRecord expires the record of pull request number of repo at sha where the case says, for
// a case whose reconcile pass reads the row's deadline (ci_record_expires_at), the record's last
// put and the bucket's hour: once the deadline holds that put (awaitRecordProcessedOf), it removes
// the record from the bucket (ciRecordRig.expire) and moves the deadline to the past, as the hour's
// wait would leave both. Every writer of the deadline -- the record watch, the settler, a reconcile
// pass -- moves it later only, to a put's time and the hour, so the deadline must hold the last put
// before it moves: a put still to be applied, made before the moved deadline, would move it back to
// the future. It returns once the record is gone and the deadline has passed (awaitExpiredOf).
func (r *ciSettlementRig) expireRecord(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	r.awaitRecordProcessedOf(t, repo, number, sha)
	r.ci.expire(owner, name, number, sha)
	r.exec(t, `update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = $2`, repo, number)
	r.awaitExpiredOf(t, repo, number, sha)
}

// awaitExpired waits until the record of pull request number at sha is gone from the bucket and
// the row's deadline (ci_record_expires_at) has passed, as expireRecord leaves them.
func (r *ciSettlementRig) awaitExpired(t *testing.T, number int, sha string) {
	t.Helper()
	r.awaitExpiredOf(t, ciJobRepository, number, sha)
}

// awaitExpiredOf is awaitExpired for pull request number of repo.
func (r *ciSettlementRig) awaitExpiredOf(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	key := cistore.Key(owner, name, strconv.Itoa(number), sha)
	bucket := r.ci.bucket()
	testwait.Until(t, fmt.Sprintf("the record of %s#%d at %.6s to expire and its deadline to pass", repo, number, sha), func() (bool, bool) {
		_, err := bucket.Get(t.Context(), key)
		if !errors.Is(err, jetstream.ErrKeyNotFound) {
			return false, false
		}
		passed := r.countRows(t, `select count(*) from pull_request_heads where repo = $1 and number = $2 and ci_record_expires_at <= now()`, repo, number) == 1
		return passed, passed
	})
}

// countRows answers a query of one count on the rig's database.
func (r *checkStatesRig) countRows(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return count
}

// requestCount is how many requests the stand-in took.
func (g *reconcileStandIn) requestCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

// total is how many probes of any pull request's record the reconcile made.
func (p *writerProbes) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, count := range p.carries {
		total += count
	}
	for _, count := range p.has {
		total += count
	}
	return total
}

// limitedReconciler is reconciler with an App-wide GitHub rate limit in force for an hour in the
// ledger every Dispatch process shares (ratelimit.Store), as another process records the limit
// GitHub answered it, so a pass of it asks GitHub nothing.
func (r *ciSettlementRig) limitedReconciler(t *testing.T, client *githubapp.Client, wrap func(cireconcile.Writer) cireconcile.Writer) *cireconcile.Reconciler {
	t.Helper()
	reconciler := r.reconciler(t, client, wrap)
	reconciler.Limits = ratelimit.New(r.database.Pool)
	if _, err := reconciler.Limits.Record(t.Context(), githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record an App-wide rate limit: %v", err)
	}
	return reconciler
}

// wantStateIn fails the test unless the settler published k3 at head of repo in state for reason.
func wantStateIn(t *testing.T, what string, rig *checkStatesRig, repo, head, state, reason string) {
	t.Helper()
	row, held := publishedRow(t, rig.database, rig.issue, repo, head, "k3")
	if !held || row.state != state || row.reason != reason {
		t.Fatalf("%s: k3 at %s@%.7s is published %+v (held %v), want %s for %q", what, repo, head, row, held, state, reason)
	}
}

// awaitSettled waits until the listener has marked the record of pull request number at sha
// settled (cistore's MarkSettled), the last write of its settlement, so a settle after it reads the
// record's last put.
func (r *ciSettlementRig) awaitSettled(t *testing.T, number int, sha string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener marking the record of #%d at %.7s settled", number, sha), func() (bool, bool) {
		settled := r.ci.state(ciSettlementOwner, ciSettlementName, number, sha).SettledEmitted
		return settled, settled
	})
}

// runWatchOnly starts the delivery intakes as a server process with no GitHub App key does
// (delivery.StartIntakes with github nil), which runs the CI record watch alone, under a hold of
// its own, connecting through url until the test ends. It answers the clients StartIntakes has
// connected so far.
func (r *ciSettlementRig) runWatchOnly(t *testing.T, url string) (clients func() []*bus.Client) {
	t.Helper()
	leases, err := delivery.ReserveIntakeLeases(r.callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	var mu sync.Mutex
	var connected []*bus.Client
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		client, err := bus.Connect([]string{url}, bus.WithName(name))
		if err == nil {
			mu.Lock()
			connected = append(connected, client)
			mu.Unlock()
		}
		return client, err
	}, r.database.Pool, leases, nil, r.served.deps.Events, nil, nil, r.served.deps.Attributor, nil, nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes with no GitHub App key: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
	return func() []*bus.Client {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(connected)
	}
}

// settleAttach waits for the mark the CI record watch makes of the rig's issue once it has
// attached (the issue holds an open head), and settles it, failing unless it changes no state and
// leaves no mark: a write after this is marked by its own path alone.
func (r *ciSettlementRig) settleAttach(t *testing.T) {
	t.Helper()
	r.awaitDueMark(t, r.issue)
	if events := settleOwed(t, r.checkStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the watch's attach mark published %v, want nothing: no state changed", eventLines(events))
	}
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left once the attach mark is settled, want none", left)
	}
}

// watchHolder is the holder of the CI record watch's own hold (dispatch-ci-record-watch).
func (r *ciSettlementRig) watchHolder(t *testing.T) string {
	t.Helper()
	var holder string
	if err := r.database.Pool.QueryRow(t.Context(),
		`select holder::text from duty_holds where name = 'dispatch-ci-record-watch' and expires_at > now()`).Scan(&holder); errors.Is(err, pgx.ErrNoRows) {
		return ""
	} else if err != nil {
		t.Fatalf("read the CI record watch's hold: %v", err)
	}
	return holder
}

// rig4g is the start of cases 4g(ii) and (iv): a process with no GitHub App key runs the CI record
// watch alone, #70 of ACME-1 is open at H6, and the webhook's success of k3's job, written after
// the start, is marked by the watch and published yes. The listener runs no summary loop, so the
// record is neither claimed nor settled until the case does it.
func rig4g(t *testing.T) *ciSettlementRig {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	settleOwed(t, rig.checkStatesRig)
	rig.runWatchOnly(t, rig.ci.uri)
	rig.settleAttach(t)
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	rig.awaitDueMark(t, rig.issue)
	wantCISuccess(t, "the success after the start", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	return rig
}

// refusedThenExpired is cases 4h(i) and (ii): #70 of ACME-1 is open at H6 with no record, beside
// #71, open at H7 and of no issue, whose record a webhook wrote. A reconcile pass reads H6, which
// GitHub refuses for good (404), so the pass gives it up (ci_gave_up_sha) and marks ACME-1, and it
// stamps H7, which its record carries. The webhook's success at H6 then settles and is published
// yes: after the pass (i), or while the pass's read of H6 waits (ii), in which the settle before
// the refusal schedules no mark and the refusal's own mark publishes nothing. Either way the
// settler, at a head given up, schedules one mark at the key's expiry plus a second, and once the
// record expires with no other write (expireKey, with the row's deadline moved to the past, as the
// hour's wait would leave it) publishes k3 at H6 unknown for read_failed, with no request at the
// server's stand-in.
func refusedThenExpired(t *testing.T, inFlight bool) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRig(t, checkStatesWithCI)
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, settledH7, "open", "")
	rig.ageHead(t, 70)
	rig.ageHead(t, 71)
	rig.startIntake(t, rig.issue)
	rig.record(71, settledH7, checkStatesJob, 971, "completed", "success")
	rig.awaitSettlement(t, 71, 1)
	// The listener's settlement writes #71's record last (MarkSettled), and the record watch keeps
	// that write's deadline before the pass reads the record (no settle reads it: no issue holds
	// #71): no write of the record is left to move back the deadline 4h(iii) moves when it expires
	// the record (expireRecord).
	rig.awaitSettled(t, 71, settledH7)
	rig.awaitRecordProcessed(t, 71, settledH7)
	standIn.answer(settledH6, http.StatusNotFound)
	settle := func() {
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, settledH6)
		wantCISuccess(t, "the webhook's success at H6", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	}
	gaveUp := func() {
		t.Helper()
		if given := rig.countRows(t, `select count(*) from pull_request_heads where repo = $1 and number = 70 and ci_gave_up_sha = head_sha`, ciJobRepository); given != 1 {
			t.Fatal("the pass did not give up #70 at H6, which GitHub refused")
		}
		if stamped := rig.stampedAt(t, 71); stamped != settledH7 {
			t.Fatalf("the pass stamped #71 at %q, want H7", stamped)
		}
	}
	if !inFlight {
		rig.reconcilePass(t, client)
		gaveUp()
		rig.awaitDueMark(t, rig.issue)
		settleOwed(t, rig.checkStatesRig)
		settle()
	} else {
		arrived, release := standIn.hold(settledH6)
		passed := make(chan struct{})
		go func() {
			defer close(passed)
			rig.reconcilePass(t, client)
		}()
		testwait.Until(t, "the pass's read of H6", func() (bool, bool) {
			select {
			case <-arrived:
				return true, true
			default:
				return false, false
			}
		})
		settle()
		rig.awaitRecordProcessed(t, 70, settledH6)
		if marks := rig.countRows(t, `select count(*) from check_states_owed where issue_key = $1`, rig.issue); marks != 0 {
			t.Fatalf("the settle before the refusal left %d marks of %s, want none: the head was not given up then", marks, rig.issue)
		}
		release()
		testwait.Until(t, "the pass to end", func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
				return false, false
			}
		})
		gaveUp()
		rig.awaitDueMark(t, rig.issue)
		if events := settleOwed(t, rig.checkStatesRig); len(events) != 0 {
			t.Fatalf("the settle of the refusal's mark published %v, want nothing: k3 at H6 stays yes", eventLines(events))
		}
	}
	wantFutureMark(t, rig.checkStatesRig, rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6).Add(time.Second))
	// The deadline goes to the past with the key: 4h(iii)'s pass reads it (dueHeadsQuery), and one
	// an hour ahead would keep the given-up #70 out of that pass by itself, so the pass's rule for a
	// head given up for good (ci_gave_up_sha) would hold nothing. The settler reads no deadline, so
	// 4h(i) and (ii) do not change. The record watch has applied #70's last put first, so no later
	// write moves the deadline back.
	rig.awaitRecordProcessed(t, 70, settledH6)
	rig.expireKey(t, ciSettlementOwner, ciSettlementName, 70, settledH6)
	rig.exec(t, `update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = 70`, ciJobRepository)
	wantEvents(t, "k3 at the given-up H6 once its record expired", eventsOfCheck(settleWhenDue(t, rig.checkStatesRig), "k3", settledH6),
		stateWant{"k3", settledH6, "unknown", "read_failed"})
	return rig, standIn, client
}

// jobBNeverDelivered is the start of case 6: k3 names job A and k4 job B, and #70 of ACME-1 is
// open at H1, with the intake running. H1's record holds job A's run in progress and no run of job
// B, whose completed success the reconcile's stand-in holds while its webhook never arrives. Job
// A's late success makes H1 ready: with verification off the listener settles H1; with it on the
// listener asks Dispatch to verify H1 first, a verify pass reads H1 while GitHub holds job A's run
// alone, job B's run being created after that read, and the listener then settles H1. The settle
// that follows publishes k3 at H1 yes and k4 no, its CI case absent.
func jobBNeverDelivered(t *testing.T, verify bool) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithTwoJobs, checkStatesRigOptions{ciVerify: verify})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
	rig.awaitDueMark(t, rig.issue)
	settleOwed(t, rig.checkStatesRig)
	jobA := checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success")
	jobB := checkRunAnswer(eachHeadH1, checkStatesJobB, 902, "completed", "success")
	if verify {
		standIn.set(eachHeadH1, jobA)
	} else {
		standIn.set(eachHeadH1, jobA, jobB)
	}
	rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
	if verify {
		verifyRead(t, rig.reconciler(t, client, nil), standIn, eachHeadH1, 0)
		standIn.set(eachHeadH1, jobA, jobB)
	}
	rig.awaitSettlement(t, 70, 1)
	wantCISuccess(t, "job A's late success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
	wantJobBAbsent(t, rig)
	return rig, standIn, client
}

// wantJobBAbsent fails the test unless k4 at H1 is published no with CI case absent: job B's run
// was never recovered from GitHub.
func wantJobBAbsent(t *testing.T, rig *ciSettlementRig) {
	t.Helper()
	row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4")
	if !held || row.state != "no" || row.ciCase != "absent" {
		t.Fatalf("k4 at H1 is published %+v (held %v), want no with CI case absent: job B's run was never recovered", row, held)
	}
}

// TestAnUnsuccessfulVerificationAtACurrentHeadPublishesTheRecordState: with the listener's
// verification on (ENVOY_CI_VERIFY), #70 of ACME-1 is open at H1, whose success of k3's job a verify
// pass read, the listener settled and the settler published yes. A rerun starts in a suite of its
// own: its workflow_run delivery lands first, and the mark the record watch leaves for the suite's
// facts is settled with nothing to publish (suiteRequested). The rerun's first check-run webhook is
// its terminal failure: the record stays settlement-ready, and the record watch marks ACME-1 once
// for that write, which moves the success into the record's other runs (cistore.State.Runs) that
// the selection reads; the listener asks Dispatch to verify the new snapshot.
//
//   - (a) GitHub refuses the read for good (404): the verify pass marks ACME-1 before it deletes
//     the request, a mark beside the rerun's, and never marks the record verified, and the settle
//     publishes k3 no for fail.
//   - (b) GitHub answers 500 to every read, the request is then deleted unanswered, as Dispatch
//     deletes one whose read it gives up, and the listener gives the episode up at the request's
//     next timeout: its record holds the give-up (VerifyStopped, the snapshot's hash, with no
//     claim) and no settlement. The record watch marks ACME-1 for that write, beside the rerun's
//     mark, and the settle publishes k3 no for fail while GitHub still answers 500.
//   - (c) GitHub answers the failure: the verify pass marks the record verified and the listener
//     settles it. Neither the verify pass nor the record watch marks beyond the rerun's write, so
//     ACME-1's two marks are the rerun's and the settlement's (handleChecksEnvelope), and the
//     settle publishes k3 no for fail.
//
// The server's stand-in logs no request. It fails at a settler that appends no
// check.state_changed; with the verify pass's mark of a refusal off, (a) publishes nothing.
func TestAnUnsuccessfulVerificationAtACurrentHeadPublishesTheRecordState(t *testing.T) {
	t.Parallel()
	t.Run("(a) GitHub refuses the read for good", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, eachHeadH1, 902)
		before := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
		standIn.answer(eachHeadH1, http.StatusNotFound)
		reads := standIn.runsRead(eachHeadH1)
		rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
		verifyRead(t, reconciler, standIn, eachHeadH1, reads)
		rig.awaitDueMarks(t, rig.issue, 2)
		if after := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); after.VerifiedRev != before.VerifiedRev {
			t.Fatalf("the refused verify marked the record verified (revision %d to %d), want it left", before.VerifiedRev, after.VerifiedRev)
		}
		wantEvents(t, "the refused rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "fail"})
	})
	t.Run("(b) the listener gives the episode up while GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, eachHeadH1, 902)
		rig.stopSummary()
		fake, passes := rig.summaryOnFakeClock(t)
		standIn.answer(eachHeadH1, http.StatusInternalServerError)
		reads := standIn.runsRead(eachHeadH1)
		rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
		passes.awaitRecord(t, fake, rig.ci, 70, eachHeadH1)
		writer := rig.ci.writer()
		request := testwait.Until(t, "the listener's first verify request for the rerun", func() (contracts.CIVerifyRequest, bool) {
			fake.Advance(20 * time.Millisecond)
			requests, err := writer.VerifyRequests(testwait.Context(t))
			if err != nil {
				t.Fatalf("read verify requests: %v", err)
			}
			if len(requests) == 1 {
				return requests[0], true
			}
			return contracts.CIVerifyRequest{}, false
		})
		verifyRead(t, reconciler, standIn, eachHeadH1, reads)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		if marks := dueMarks(t, rig.database); marks != 1 {
			t.Fatalf("the rerun and a verify read that failed left %d marks, want the rerun's alone", marks)
		}
		// The listener writes the claim's one request once and never again: it gives the episode
		// up only once the bucket no longer holds that request unanswered, or once the head's last
		// observation is the bucket's TTL old. Dispatch never gives up a read GitHub answers 500,
		// which it retries after a backoff (permanentVerifyFailure), and the bucket's TTL is an
		// hour of claim refreshes away, so the test gives that read up for Dispatch: it deletes the
		// unanswered request at its listed revision through the writer Dispatch deletes it with
		// (cistore.Writer.DoneVerifying). Unlike cireconcile's give-up it marks no issue first
		// (markGivenUp), so ACME-1's mark below is the record watch's alone. At the request's next
		// verifyTimeout the listener finds it gone and no answer on its fresh read of the record,
		// and gives the episode up through cistore's giveUp and stopVerify, not a raw KV put.
		if err := writer.DoneVerifying(testwait.Context(t), request.Head, request.Revision); err != nil {
			t.Fatalf("delete the unanswered verify request as Dispatch does when it gives its read up: %v", err)
		}
		passes.awaitRecord(t, fake, rig.ci, 70, eachHeadH1)
		passes.advance(t, fake, 2*time.Minute+20*time.Millisecond)
		stopped := testwait.Until(t, "the listener giving the episode up", func() (cistore.State, bool) {
			fake.Advance(20 * time.Millisecond)
			st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
			return st, st.VerifyStops > 0
		})
		if stopped.Claim != nil || stopped.VerifyStopped != stopped.Hash() || stopped.VerifyStops != 1 || stopped.SettledEmitted {
			t.Fatalf("the listener's give-up of its deleted request left %+v, want the episode stopped once without a claim or settlement", stopped)
		}
		rig.awaitDueMarks(t, rig.issue, 2)
		wantEvents(t, "the given-up rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "fail"})
	})
	t.Run("(c) GitHub answers the failure", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, eachHeadH1, 902)
		standIn.set(eachHeadH1, checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success"),
			checkRunAnswer(eachHeadH1, checkStatesJob, 902, "completed", "failure"))
		reads := standIn.runsRead(eachHeadH1)
		rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
		verifyRead(t, reconciler, standIn, eachHeadH1, reads)
		rig.awaitSettlement(t, 70, 2)
		rig.awaitSettled(t, 70, eachHeadH1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 2 {
			t.Fatalf("the verified failure left %d marks of %s, want 2: the rerun's and the settlement's", marks, rig.issue)
		}
		wantEvents(t, "the verified rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "fail"})
	})
}

// suiteRequested folds the workflow_run delivery of suite id, the suite record writes k3's job's
// run id in at sha of pull request number, which GitHub sends as the suite starts, before the
// run's check-run webhook, and settles the mark the record watch leaves for the suite's facts.
// The record watch runs (startIntake).
func (r *ciSettlementRig) suiteRequested(t *testing.T, number int, sha string, id uint64) {
	t.Helper()
	r.ci.workflowRun(ciSettlementOwner, ciSettlementName, number, sha, id, ciWorkflowPath, "pull_request", id, 1, ciAttemptStartedAt)
	r.awaitRecordProcessed(t, number, sha)
	settleOwed(t, r.checkStatesRig)
}

func TestAReadWithoutAnAppKeepsTheWebhookRunApp(t *testing.T) {
	t.Parallel()
	rig, standIn, reconciler := verifiedYes(t)
	failed := checkRunAnswer(eachHeadH1, checkStatesJob, 902, "completed", "failure")
	failed["app"] = nil // GitHub's list check runs endpoint permits a null App.
	standIn.set(eachHeadH1, checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success"), failed)
	reads := standIn.runsRead(eachHeadH1)
	rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
	verifyRead(t, reconciler, standIn, eachHeadH1, reads)
	st := rig.ci.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
	if got := st.Checks[checkStatesJob]; got.CheckRunID != 902 || got.AppID != contracts.GithubActionsAppID {
		t.Fatalf("the verify read left check %+v, want run 902 from App %s", got, contracts.GithubActionsAppID)
	}
	rig.awaitSettlement(t, 70, 2)
	rig.awaitSettled(t, 70, eachHeadH1)
	wantEvents(t, "the verified rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "no", "fail"})
}

// verifiedYes is the start of TestAnUnsuccessfulVerificationAtACurrentHeadPublishesTheRecordState:
// the listener verifies before it settles, #70 of ACME-1 is open at H1 with the intake running, and
// a webhook's success of k3's job is read by a verify pass of the Reconciler it answers, settled by
// the listener and published yes.
func verifiedYes(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *cireconcile.Reconciler) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{ciVerify: true})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.startIntake(t, rig.issue)
	standIn.concluded(eachHeadH1, 901, "success")
	rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
	reconciler := rig.reconciler(t, client, nil)
	verifyRead(t, reconciler, standIn, eachHeadH1, 0)
	rig.awaitSettlement(t, 70, 1)
	rig.awaitSettled(t, 70, eachHeadH1)
	wantCISuccess(t, "the verified success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
	return rig, standIn, reconciler
}

// verifyRead runs verify passes of reconciler until one has read the check runs at sha more than
// reads times in all.
func verifyRead(t *testing.T, reconciler *cireconcile.Reconciler, standIn *reconcileStandIn, sha string, reads int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a verify pass reading %.7s", sha), func() (int, bool) {
		reconciler.Verify(t.Context())
		read := standIn.runsRead(sha)
		return read, read > reads
	})
}

// formerHeadsRig is the start of the rows of TestAFormerHeadOfAnOpenPullRequestKeepsItsStates that
// run the CI reconcile beside the intake: #70 of ACME-1 is open at H1 with no record, its event an
// hour old, the intake runs, and the reconcile's stand-in holds k3's job's success at H1.
func formerHeadsRig(t *testing.T, options checkStatesRigOptions) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithCI, options)
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	standIn.concluded(eachHeadH1, 701, "success")
	return rig, standIn, client
}

// goPass runs one pass of reconciler on a goroutine of its own, and answers a channel closed once
// it has ended.
func goPass(t *testing.T, reconciler *cireconcile.Reconciler) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		reconciler.Pass(t.Context())
	}()
	testcleanup.Add(t, func() { testwait.Receive(t, "the reconcile pass to stop", done) })
	return done
}

// goVerify runs verify passes of reconciler on a goroutine of its own until one of them has made
// the read arrived names, and answers a channel closed once that pass has ended.
func goVerify(t *testing.T, reconciler *cireconcile.Reconciler, arrived <-chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			reconciler.Verify(t.Context())
			select {
			case <-arrived:
				return
			case <-t.Context().Done():
				return
			default:
			}
			if _, reached := testwait.Within(arrived, 20*time.Millisecond); reached {
				return
			}
		}
	}()
	testcleanup.Add(t, func() { testwait.Receive(t, "the verify pass to stop", done) })
	return done
}

// awaitClosed waits until closed is closed.
func awaitClosed(t *testing.T, what string, closed <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, what, closed)
}

// wantNoRecord fails the test unless the bucket holds no record of pull request number at sha.
func wantNoRecord(t *testing.T, rig *ciSettlementRig, number int, sha string) {
	t.Helper()
	if key := cistore.Key(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha); rig.ci.holds(key) {
		t.Fatalf("the bucket holds a record of #%d at %.7s, want none: the read the move overtook wrote nothing", number, sha)
	}
}

// holds reports whether the bucket holds key.
func (r *ciRecordRig) holds(key string) bool {
	r.t.Helper()
	_, err := r.bucket().Get(testnats.Context(r.t), key)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatalf("read %s: %v", key, err)
	}
	return true
}

// readRequest writes the read request of pull request number at sha as the listener's summary loop
// does for a head held long (cistore's requestRead), and answers its key.
func (r *ciSettlementRig) readRequest(t *testing.T, number int, sha string) string {
	t.Helper()
	value, err := json.Marshal(map[string]string{"kind": "read", "owner": ciSettlementOwner, "repo": ciSettlementName,
		"number": strconv.Itoa(number), "sha": sha})
	if err != nil {
		t.Fatalf("encode the read request: %v", err)
	}
	key := "read." + cistore.Key(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha)
	if _, err := r.ci.bucket().Create(testnats.Context(t), key, value); err != nil {
		t.Fatalf("write the read request of #%d: %v", number, err)
	}
	return key
}

// askedAbout is how many requests the stand-in took that name sha.
func (g *reconcileStandIn) askedAbout(sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := 0
	for _, request := range g.requests {
		if strings.Contains(request, sha) {
			asked++
		}
	}
	return asked
}

// headOf is the head pull request number's row holds.
func (r *ciSettlementRig) headOf(t *testing.T, number int) string {
	t.Helper()
	var head string
	if err := r.database.Pool.QueryRow(t.Context(), `select head_sha from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&head); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	return head
}

// gatedWriter holds the reconcile's first write of a read (RecordWorkflowRuns where the record
// lacks a suite's facts, else RecordHeadRuns), made under the lock of the pull request's head after
// its last check that the head is still current: entered is closed when that write begins, which
// then waits until release is closed.
type gatedWriter struct {
	entered, release chan struct{}
	once             sync.Once
	letGo            func()
}

func (g *gatedWriter) wrap(writer cireconcile.Writer) cireconcile.Writer {
	return &gatedRecordWriter{Writer: writer, gate: g}
}

type gatedRecordWriter struct {
	cireconcile.Writer
	gate *gatedWriter
}

// hold waits at the gate on the first write through it.
func (w *gatedRecordWriter) hold() {
	w.gate.once.Do(func() {
		close(w.gate.entered)
		<-w.gate.release
	})
}

func (w *gatedRecordWriter) RecordWorkflowRuns(ctx context.Context, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	w.hold()
	return w.Writer.RecordWorkflowRuns(ctx, head, runs, suites)
}

func (w *gatedRecordWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	w.hold()
	return w.Writer.RecordHeadRuns(ctx, head, observations)
}

// awaitRecordProcessed witnesses the record watch's statement: its deadline and mark commit
// together, so a zero-mark assertion after this cannot pass before that put was processed.
func (r *ciSettlementRig) awaitRecordProcessed(t *testing.T, number int, sha string) {
	t.Helper()
	r.awaitRecordProcessedOf(t, ciJobRepository, number, sha)
}

// awaitRecordProcessedOf waits until the deadline (ci_record_expires_at) of pull request number of
// repo holds the latest put of its record at sha, its time and the bucket's hour: the record
// watch's statement for that put, where a case runs the watch, or a settle's or a reconcile pass's
// read of it, which keep the same deadline.
func (r *ciSettlementRig) awaitRecordProcessedOf(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	want := r.ci.expiresAt(owner, name, number, sha).Truncate(time.Microsecond)
	testwait.Until(t, "the record watch applying the latest put", func() (bool, bool) {
		var applied bool
		if err := r.database.Pool.QueryRow(testwait.Context(t), `select coalesce(ci_record_expires_at >= $3, false)
			from pull_request_heads where repo = $1 and number = $2`, repo, number, want).Scan(&applied); err != nil {
			t.Fatalf("read the record watch's deadline: %v", err)
		}
		return applied, applied
	})
}

type ciSummaryPasses struct {
	ended               atomic.Int64
	scheduled, revision atomic.Uint64
}

func (p *ciSummaryPasses) SummaryScheduled(_ string, revision uint64, _ string) {
	p.scheduled.Store(revision)
}
func (p *ciSummaryPasses) SummaryPassEnded() {
	p.revision.Store(p.scheduled.Load())
	p.ended.Add(1)
}

func (p *ciSummaryPasses) advance(t *testing.T, fake *clocktest.Fake, by time.Duration) {
	t.Helper()
	before := p.ended.Load()
	fake.Advance(by)
	testwait.Until(t, "the natural summary pass to finish and arm its next timer", func() (int64, bool) {
		ended := p.ended.Load()
		return ended, ended > before
	})
}

// summaryOnFakeClock replaces a stopped summary loop with a real one whose own timeouts the
// test can advance. It uses the existing store clock and observer options, not a producer bypass.
func (r *ciSettlementRig) summaryOnFakeClock(t *testing.T) (*clocktest.Fake, *ciSummaryPasses) {
	t.Helper()
	fake, passes := clocktest.New(time.Now()), &ciSummaryPasses{}
	listener, err := cistore.Open(testwait.Context(t), r.ci.conn, logging.New("timed-listener"),
		cistore.WithReplicas(1), cistore.WithTTL(r.ci.ttl), cistore.WithVerify(true),
		cistore.WithClock(fake), cistore.WithSummaryObserver(passes))
	if err != nil {
		t.Fatalf("open the listener on its fake clock: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	if err := listener.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the timed listener's cache: %v", err)
	}
	r.ci.store = listener
	ctx, cancel := context.WithCancel(t.Context())
	done := cistore.StartSummaryLoop(ctx, listener, r.publisher, 20*time.Millisecond, 20*time.Millisecond,
		metrics.New().NewGauge("ci_timed_held", "held"), logging.New("timed-listener"))
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the timed listener to stop", done)
	})
	return fake, passes
}

func (p *ciSummaryPasses) awaitRecord(t *testing.T, fake *clocktest.Fake, ci *ciRecordRig, number int, sha string) {
	t.Helper()
	revision := ci.revision(ciSettlementOwner, ciSettlementName, number, sha)
	testwait.Until(t, "a completed summary decision on the latest record revision", func() (uint64, bool) {
		fake.Advance(20 * time.Millisecond)
		seen := p.revision.Load()
		return seen, seen >= revision
	})
}

func (r *ciSettlementRig) oldWebhook(t *testing.T, number int, sha string, id uint64, status, conclusion string) {
	t.Helper()
	fake := clocktest.New(time.Now().Add(-cireconcile.MarkWindow - time.Hour))
	listener, err := cistore.Open(testwait.Context(t), r.ci.conn, logging.New("older-listener"),
		cistore.WithTTL(r.ci.ttl), cistore.WithClock(clocktest.WithNow(clock.Real(), fake.Now)))
	if err != nil {
		t.Fatalf("open a listener with an old webhook clock: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	completedAt := ""
	if status == "completed" {
		completedAt = ciRunCompletedAt
	}
	suite := strconv.FormatUint(id, 10)
	if err := listener.Record(testwait.Context(t), contracts.CIObservation{
		Owner: ciSettlementOwner, Repo: ciSettlementName, Number: strconv.Itoa(number), SHA: sha,
		CheckName: checkStatesJob, CheckRunID: id, Status: status, Conclusion: conclusion, ObservedAt: ciRunCompletedAt,
		CompletedAt: completedAt, AppID: contracts.GithubActionsAppID, SuiteID: suite,
	}); err != nil {
		t.Fatalf("record the old-clock webhook: %v", err)
	}
	if err := listener.RecordSuiteEvent(testwait.Context(t), contracts.SuiteEventObservation{
		Owner: ciSettlementOwner, Repo: ciSettlementName, Number: strconv.Itoa(number), SHA: sha,
		SuiteID: suite, Event: "pull_request", Path: ciWorkflowPath, RunID: suite, Attempt: 1, RunStartedAt: ciAttemptStartedAt,
	}); err != nil {
		t.Fatalf("fold the old-clock workflow run: %v", err)
	}
}

func (r *ciSettlementRig) wantFallbackOnly(t *testing.T, number int, sha string) {
	t.Helper()
	writer := r.ci.writer()
	carriage, err := writer.CarriesHead(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha)
	if err != nil || !carriage.Carried || carriage.Overflowed {
		t.Fatalf("the old-clock webhook carries #%d: %+v, %v; want carried, not overflowed", number, carriage, err)
	}
	marks, err := writer.ReadMarks(testwait.Context(t), time.Now(), time.Now().Add(-cireconcile.MarkWindow), cistore.MarksCursor{})
	if err != nil || marks.Cursor.At.IsZero() || (!marks.Newest.IsZero() && time.Since(marks.Newest) < cireconcile.MarkWindow) {
		t.Fatalf("the read of the last hour's marks is %+v, %v; want a successful read with no recent webhook", marks, err)
	}
	var onlyFallback bool
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select ci_read_sha = head_sha and ci_gave_up_sha is distinct from head_sha
		and ci_record_expires_at > now() from pull_request_heads where repo = $1 and number = $2 and head_sha = $3`,
		ciJobRepository, number, sha).Scan(&onlyFallback); err != nil || !onlyFallback {
		t.Fatalf("#%d is selectable only by the stamped-head fallback: %t, %v", number, onlyFallback, err)
	}
}

// A parent's pull request Dispatch keeps under the parent's own repository (acme-upstream/widgets)
// and reads as the commit of the fork it was learned through (read_via, the rig's repository) is
// settled by the row's own key, while its CI record is the fork's, under the commit's repository:
//
//   - a: a head the CI reconcile gave up for good (ci_gave_up_sha): the fork's webhook success at it
//     settles (the listener's settlement marks the issue, through read_via), the settle stores when
//     its record expires on the parent's row (ci_record_expires_at), and schedules the mark a second
//     after that expiry that case 4h schedules for a given-up head of the issue's own repository;
//   - b: the former heads of an open parent pull request are read by the row's own key, and their
//     subject is the commit of the fork, carrying the row's key beside its number.
//
// Mutants: the expiry's update reads the subject's repository (no deadline, no mark); the former
// heads' statement reads the subject's repository (no subject at the former head); a former head's
// subject counts as current (b, its current flag); the settlement's mark reads no read_via (no
// settle).
func TestAParentHeadsSettleReadsItsRowByItsOwnKey(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCISettlementRig(t, checkStatesWithCI)
	writeHead(t, rig.database, parent, 70, settledH6, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $2, ci_gave_up_sha = $3, event_at = now() - interval '1 hour'
		where repo = $1 and number = 70`, parent, ciJobRepository, settledH6)

	t.Run("a the expiry of a given-up parent head", func(t *testing.T) {
		rig.startIntake(t, rig.issue)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		rig.awaitSettlement(t, 70, 1)

		settleOwed(t, rig.checkStatesRig)

		want := rig.ci.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6)
		var stored *time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = $1 and number = 70`,
			parent).Scan(&stored); err != nil {
			t.Fatalf("read the deadline of %s#70: %v", parent, err)
		}
		if stored == nil || !stored.Equal(want.Truncate(time.Microsecond)) {
			t.Fatalf("%s#70's ci_record_expires_at = %v, want the record's expiry %s", parent, stored, want)
		}
		wantFutureMark(t, rig.checkStatesRig, want.Add(time.Second))
	})

	t.Run("b the former heads of an open parent pull request", func(t *testing.T) {
		const formerH5 = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
		rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`, parent, formerH5)

		subjects, err := rig.settler.subjectsOf(t.Context(), []delivery.AttributedHead{{
			Repo: ciJobRepository, PullRepo: parent, Number: 70, HeadSHA: settledH6, Open: true,
		}})
		if err != nil {
			t.Fatalf("read the subjects of %s#70: %v", parent, err)
		}
		// Each wanted subject, by its head: the one pull request it holds, and whether an open pull
		// request is at it now (current).
		want := map[string]struct {
			pull    checkStatePullRequest
			current bool
		}{
			formerH5:  {checkStatePullRequest{number: 70, isFormer: true, rowRepo: parent}, false},
			settledH6: {checkStatePullRequest{number: 70, isFormer: false, rowRepo: parent}, true},
		}
		seen := map[string]bool{}
		for _, subject := range subjects {
			wanted, held := want[subject.head]
			if !held || seen[subject.head] || subject.repo != ciJobRepository || subject.current != wanted.current ||
				len(subject.pullRequests) != 1 || subject.pullRequests[0] != wanted.pull {
				t.Errorf("a subject of %s#70 = %+v, want one subject at each of %s (current) and %s (former), the commit of %s holding %+v, current %v",
					parent, subject, settledH6, formerH5, ciJobRepository, wanted.pull, wanted.current)
			}
			seen[subject.head] = true
		}
		if len(seen) != len(want) {
			t.Errorf("the subjects of %s#70 = %+v, want one at its head %s and one at its former head %s", parent, subjects, settledH6, formerH5)
		}
	})
}

func TestTheSettlerReadsSharedCIOnceAndStoresExpiryOnBothPullRequestRows(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, checkStatesWithCI)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, ciJobRepository, parent)

	owner, name, _ := strings.Cut(ciJobRepository, "/")
	rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	want := rig.ci.expiresAt(owner, name, 70, eachHeadH1).Truncate(time.Microsecond)
	counting := &countingCIRecords{records: rig.ci.reader}
	rig.settler.ciRecords = counting
	settleOwed(t, rig)

	if reads := counting.reads.Load(); reads != 1 {
		t.Errorf("settling the shared head read %d CI records, want 1", reads)
	}
	for _, repo := range []string{parent, ciJobRepository} {
		var stored *time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads
			where repo = $1 and number = 70 and head_sha = $2`, repo, eachHeadH1).Scan(&stored); err != nil {
			t.Fatalf("read the deadline of %s#70: %v", repo, err)
		}
		if stored == nil || !stored.Equal(want) {
			t.Errorf("%s#70's ci_record_expires_at = %v, want the shared record's expiry %s", repo, stored, want)
		}
	}
}
