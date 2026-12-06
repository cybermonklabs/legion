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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// settler's, and TestTheSettlerTakesCIResultsFromTheListenersRecordAlone holds it; this test holds
// the answer the settle reads to choose (ciReadSettles). It fails at main, which has no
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
