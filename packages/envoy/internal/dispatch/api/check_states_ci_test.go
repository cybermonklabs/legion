package api

//ci:reads packages/contracts/fixtures/checks-settlement/listener-rules.json TestEachCIRecordCaseGivesItsState reads the two check names past 2,048 runes that the listener's rules key by a cut and a digest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciRecordRig is a NATS server whose CI bucket the listener's own store opened, with a bucket of
// an hour's MaxAge, that store, which writes each record as a webhook does (cistore.Store.Record),
// and the reader the check states settler reads CI through (cistore.WithSettlerLookup). It holds
// no GitHub client, and neither does checkStatesCIAt.
type ciRecordRig struct {
	t      *testing.T
	uri    string
	conn   *natsgo.Conn
	store  *cistore.Store
	reader *cistore.Reader
}

func newCIRecordRig(t *testing.T) *ciRecordRig {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	store, err := cistore.Open(t.Context(), conn, logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	t.Cleanup(store.StopWatch)
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	rig := &ciRecordRig{t: t, uri: uri, conn: conn, store: store}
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
	reader, err := cistore.OpenReader(conn, js, cistore.WithSettlerLookup(nil))
	if err != nil {
		r.t.Fatalf("open the settler's CI reader: %v", err)
	}
	return reader
}

// ciRecordSHA is the commit of pull request number in these rows: each row's own.
func ciRecordSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

// webhook records a run of pull request number of owner/repo at sha as the listener's webhook
// route does.
func (r *ciRecordRig) webhook(owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) {
	r.t.Helper()
	if err := r.store.Record(testnats.Context(r.t), contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number),
		SHA: sha, CheckName: contracts.CheckNameKey(name), CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt}); err != nil {
		r.t.Fatalf("record %s/%s#%d's run %d: %v", owner, repo, number, id, err)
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
// last put and the bucket's hour.
func (r *ciRecordRig) expiresAt(owner, repo string, number int, sha string) time.Time {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.t.Fatalf("read the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	return entry.Created().Add(time.Hour)
}

// stateCheckBlock is a `before_merge` check of ACME-1 that CI proves where its `ci_check`, as given,
// names a run, and that holds results.
func stateCheckBlock(id, ciCheck string, results ...model.CheckResult) model.CheckBlock {
	return model.CheckBlock{BlockID: id, IssueKey: "ACME-1", ArtifactID: "verification", Text: "The unit tests pass.",
		When: docs.CheckWhenBeforeMerge, NegativeControl: "Break a unit test.", CICheck: ciCheck, Version: 1, Results: results}
}

// placedResult is a result a role recorded against check id at sha, placed at the head's basis
// as the results route places one that stands there.
func placedResult(id, role, verdict, sha string) model.CheckResult {
	moved := false
	return model.CheckResult{ID: "result-" + id + "-" + role, IssueKey: "ACME-1", CheckIssueKey: "ACME-1", CheckArtifactID: "verification",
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
func stateOfCheck(check model.CheckBlock, head checkStateHead, answer checkStateCI, proved bool) ciStateWant {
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
// at a current head and at a former one, is unknown for read_failed; a record without the job's
// run is no for absent; a run queued or in progress, and a rerun in progress after a success, no
// for not_completed; success yes of the role ci; neutral, skipped and cancelled no for no_result;
// each failing conclusion no for fail, under its own word, and a conclusion the event's cases do
// not list under failure. The expiry of every record a read found comes back by pull request,
// the overflow's included, which carries the expiry of each key it matched. Then: one run copied
// onto two pull requests at one commit with no time, completed in one and in progress in the
// other, either way round and read in either order, is yes once; the two names of the listener's
// rules fixture past 2,048 runes are found under the key the listener cut them to; a `ci_check`
// padded with blanks is the run it names, and one of blanks alone is no check of CI's; and of two
// blocks that name one job, the one holding a recorded result is an ordinary check, decided by
// that result, while the other is CI's.
//
// What the settle does with its marks in each case (the overflow settles them; a read that failed
// deletes the marks it read and inserts a retry mark with failures 1, due 30 s on) is the
// settler's, and the subtest at the test's end holds it (ciRecordCasesSettle); the rows hold the
// answer the settle reads to choose (ciReadSettles). It fails at main, which has no
// checkStatesCIAt.
func TestEachCIRecordCaseGivesItsState(t *testing.T) {
	t.Parallel()
	r := newCIRecordRig(t)
	const owner, repo = "acme", "widgets"
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	unit := func(results ...model.CheckResult) []model.CheckBlock {
		return []model.CheckBlock{stateCheckBlock("k3", "acme-unit", results...)}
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
	type expiryWant func(sha string) map[int]prExpiry
	none := func(string) map[int]prExpiry { return map[int]prExpiry{} }
	type row struct {
		name    string
		sha     string
		prs     []checkStatePullRequest
		checks  []model.CheckBlock
		write   func(sha string)
		reader  *cistore.Reader
		want    map[string]ciStateWant
		failed  bool
		settles bool
		expiry  expiryWant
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
		{name: "an overflowed record", prs: current(5), write: func(sha string) { r.overflow(owner, repo, 5, sha) },
			want: map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[int]prExpiry {
				expires := r.expiresAt(owner, repo, 5, sha)
				return map[int]prExpiry{5: {earliest: expires, latest: expires}}
			}},
		{name: "an overflowed record beside a later success under another spelling", prs: current(6), write: func(sha string) {
			r.overflow("Acme", "Widgets", 6, sha)
			r.webhook(owner, repo, 6, sha, "acme-unit", 60, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[int]prExpiry {
			return map[int]prExpiry{6: {earliest: r.expiresAt("Acme", "Widgets", 6, sha), latest: r.expiresAt(owner, repo, 6, sha), multiKey: true}}
		}},
		{name: "no record at a current head", prs: current(7), write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none},
		{name: "no record at a former head", prs: []checkStatePullRequest{{number: 8, isFormer: true}}, write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none},
		{name: "a success at a former head", prs: []checkStatePullRequest{{number: 9, isFormer: true}}, write: func(sha string) {
			r.webhook(owner, repo, 9, sha, "acme-unit", 90, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[int]prExpiry {
			expires := r.expiresAt(owner, repo, 9, sha)
			return map[int]prExpiry{9: {earliest: expires, latest: expires, isFormer: true}}
		}},
		{name: "a record without the job's run", prs: current(10), write: func(sha string) {
			r.webhook(owner, repo, 10, sha, "acme-lint", 100, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "absent")}, settles: true, expiry: func(sha string) map[int]prExpiry {
			expires := r.expiresAt(owner, repo, 10, sha)
			return map[int]prExpiry{10: {earliest: expires, latest: expires}}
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
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[int]prExpiry {
			return map[int]prExpiry{
				40: {earliest: r.expiresAt(owner, repo, 40, sha), latest: r.expiresAt(owner, repo, 40, sha), isFormer: true},
				41: {earliest: r.expiresAt(owner, repo, 41, sha), latest: r.expiresAt(owner, repo, 41, sha)},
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
			checks: []model.CheckBlock{stateCheckBlock("k-long-a", failedName), stateCheckBlock("k-long-b", passedName)},
			write: func(sha string) {
				for _, id := range []uint64{130, 131} {
					object := long[id]
					object["head_sha"] = sha
					observation, ok := contracts.GithubCIObservation("check_run", object, owner, repo, "50")
					if !ok {
						t.Fatalf("the fixture's run %d maps to no observation", id)
					}
					if err := r.store.Record(testnats.Context(t), observation); err != nil {
						t.Fatalf("record the fixture's run %d: %v", id, err)
					}
				}
			},
			want: map[string]ciStateWant{"k-long-a": no(model.PassSubjectReasonFail, "failure"), "k-long-b": yes}, settles: true},
		row{name: "a ci_check padded with blanks, and one of blanks alone", prs: current(51),
			checks: []model.CheckBlock{
				stateCheckBlock("k-padded", "  acme-unit  "),
				stateCheckBlock("k-blank", "   ", placedResult("k-blank", "tester", "pass", ciRecordSHA(51))),
			},
			write: func(sha string) { r.webhook(owner, repo, 51, sha, "acme-unit", 510, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-padded": yes, "k-blank": {state: model.PassStandsYes, roles: []string{"tester"}}}, settles: true},
		row{name: "two blocks that name one job, one holding a recorded result", prs: current(52),
			checks: []model.CheckBlock{
				stateCheckBlock("k-recorded", "acme-unit", placedResult("k-recorded", "tester", "fail", ciRecordSHA(52))),
				stateCheckBlock("k-sibling", "acme-unit"),
			},
			write: func(sha string) { r.webhook(owner, repo, 52, sha, "acme-unit", 520, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-recorded": {state: model.PassStandsNo, reason: model.PassSubjectReasonFail}, "k-sibling": yes}, settles: true},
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
		answers, expiry, err := checkStatesCIAt(t.Context(), reader, head)
		if failed := err != nil; failed != row.failed || ciReadSettles(err) != row.settles {
			t.Fatalf("%s: the read answered %v, want failed %t and settled %t", row.name, err, row.failed, row.settles)
		}
		if row.settles && row.failed {
			var overflow *cistore.OverflowError
			if !errors.As(err, &overflow) {
				t.Fatalf("%s: the read answered %v, want a *cistore.OverflowError", row.name, err)
			}
			if got, want := expiry.byPR[row.prs[0].number], (prExpiry{earliest: overflow.ExpiresAt, latest: overflow.LastExpiresAt, multiKey: overflow.MultiKey}); got != want {
				t.Fatalf("%s: the read's expiry of #%d is %+v, want the overflow's %+v", row.name, row.prs[0].number, got, want)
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
		if len(answers) != countProved(row.want) {
			t.Fatalf("%s: the read answered %d checks, want %d", row.name, len(answers), countProved(row.want))
		}
	}
	t.Run("what a settle does with the marks it read", ciRecordCasesSettle)
}

// sameExpiry reports whether two expiries by pull request hold the same entries, each time
// compared as an instant.
func sameExpiry(got, want map[int]prExpiry) bool {
	if len(got) != len(want) {
		return false
	}
	for number, w := range want {
		g, held := got[number]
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
// leaves one mark due a second after the first key's expiry. It fails at main, which has no
// settler.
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
			wantEvents(t, row.name, eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
			left := marksHeld(t, rig.database, rig.issue)
			for _, mark := range left {
				if slices.Contains(read, mark.id) {
					t.Fatalf("%s: the settle kept the mark %d it read, want each mark it read deleted", row.name, mark.id)
				}
			}
			switch {
			case !row.retry && len(left) != 0:
				t.Fatalf("%s: the settle left the marks %+v, want none", row.name, left)
			case row.retry && (len(left) != 1 || left[0].failures != 1 || left[0].dueIn < 20*time.Second || left[0].dueIn > 30*time.Second):
				t.Fatalf("%s: the settle left the marks %+v, want one new mark, failures 1, due 30s on", row.name, left)
			}
		})
	}
}

// TestARenamedRepositorysFormerHeadKeepsItsRecordedResult: k3's success is recorded under
// acme/widgets at H1 while #70 is open there; a push moves #70 to H2; then the boot's rename pass
// renames acme/widgets to acme/tools, and a process booted with the pair reads the record of a
// head under its repository's old name too (cistore.WithSettlerLookup(refs.Renames.RepoAliases)).
// The settler publishes k3 yes at (acme/tools, H1), the former head, from the record stored
// under the old name, with no call to GitHub and no write to the bucket. It fails at main, which
// has no settler; without the aliases, k3 at H1 reads unknown for read_failed.
func TestARenamedRepositorysFormerHeadKeepsItsRecordedResult(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 701, "completed", "success", "2026-12-01T09:00:00Z")
	pushHead(t, rig.database, "acme/widgets", 70, "", eachHeadH1, rig.issue, formerSecond(0))
	pushHead(t, rig.database, "acme/widgets", 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	settleOwed(t, rig)
	revision := rig.ci.revision("acme", "widgets", 70, eachHeadH1)

	pairs := []store.RepoRename{{From: "acme/widgets", To: "acme/tools"}}
	rig.exec(t, `insert into repo_projects (repo, project, created_by, renamed_to) values ('acme/widgets', $1, '{"kind":"user","id":"alice"}', 'acme/tools')`, ciJobProject)
	if err := store.RewriteRenamedRepositories(t.Context(), rig.database.Pool, pairs).Err(); err != nil {
		t.Fatalf("the rename pass: %v", err)
	}
	deps := rig.served.deps
	deps.Renames = refs.NewRenames(pairs)
	deps.Attributor = delivery.NewAttributor(deps.Renames)
	deps.CIRecords = rig.ci.settlerReader(deps.Renames.RepoAliases)
	rig.settler = newCheckStatesSettler(deps, rig.settler.leases, rig.settler.schedule, checkStatesHooks{})
	events := settleOwed(t, rig)
	wantEvents(t, "k3 at the former head H1 after the rename", eventsOfCheck(events, "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "yes", ""})
	if repo := eventsOfCheck(events, "k3", eachHeadH1)[0].Payload.Repo; repo != "acme/tools" {
		t.Fatalf("k3 at H1 names %s, want acme/tools", repo)
	}
	if after := rig.ci.revision("acme", "widgets", 70, eachHeadH1); after != revision {
		t.Fatalf("the settle wrote the record of H1 (revision %d to %d), want no write", revision, after)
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
// nothing. It fails at main, which has no settler.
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
				if got := (stateAt{subject.state, subject.reason, subject.ciCase, subject.roles}); !held || got.state != want.state || got.reason != want.reason || got.ciCase != want.ciCase {
					t.Fatalf("%s: the results route answers k3 at %s %s (held %v), want %s", row.name, repo, got, held, want)
				}
			}
		})
	}
}
