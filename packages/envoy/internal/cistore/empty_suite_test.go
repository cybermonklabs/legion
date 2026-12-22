package cistore

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// emptySuiteApps are the Apps of the queued suites with no run one production head carried at
// once: suites GitHub creates for an App on every push, to which that App adds no run.
var emptySuiteApps = []string{"5789269", "5341243", "5447700"}

// actionsApp is GitHub Actions' public App id, written out rather than read from
// contracts.GithubActionsAppID, so a change of the constant fails the test instead of moving with
// it.
const actionsApp = "15368"

// A record written before the webhook route stopped taking suite requests, whose runs have all
// finished, settles once beside another App's queued suite, or three Apps' suites. A queued suite
// of GitHub Actions (App 15368) holds it, and so does a queued suite the record names no App for.
// A recorded run that is not finished holds it, whichever App's suite stands beside it. The store
// stands on a fake (newHeldRigOnFake): the record's last event and both passes are moments of it.
func TestAQueuedSuiteHoldsAHeadOnlyIfItIsActionsOrOfNoApp(t *testing.T) {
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

// A record a listener before the change left held by another App's queued suite publishes one
// settlement at the first summary pass that finds it in the store's copy, with no Record call: a
// fresh store reads the bucket, and the first pass of the summarizer attached to it, as a listener
// start attaches one (StartSummaryLoop), settles the record. A pass a minute later publishes
// nothing more. Both stores stand on one fake, whose moment the record's last event and the
// passes are taken from.
func TestARecordHeldByAnEmptySuiteSettlesAtTheFirstPassThatFindsIt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	h := head{"example-org", "example-repo", "63", "e3b7000000000000000000000000000000000063"}
	putRecord(t, openStore(t, conn, WithClock(fake)), h, heldBeforeTheChange(fake.Now()))

	r := startedRig(t, conn, WithClock(fake))
	first := fake.Now().UnixMilli()
	r.pass(first)
	wantTopics(t, r.pub, "the first pass", checksTopic(h))
	r.pass(first + time.Minute.Milliseconds())
	wantTopics(t, r.pub, "the first pass and a pass a minute later", checksTopic(h))
}

// The passes after a start publish nothing for a record already settled for its state
// (settled_emitted), while the first settles a held record beside it, which shows it looked at
// both. A run recorded later re-arms the settled head, and the next pass settles it again, once,
// as a settlement that supersedes the earlier one (superseded_settlement); a pass a minute after
// that publishes nothing. Both stores stand on one fake, whose moment the records' last events
// and the passes are taken from; the later run is recorded at the second pass's moment.
func TestASettledHeadIsNotPublishedAgainUntilALaterRun(t *testing.T) {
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

// A head that settled and then was re-armed by a rerequested delivery before the change, which
// recorded the App's suite queued again beside the run GitHub queued anew, is held while that run
// is not finished and settles again once it is, superseding its earlier settlement. The store
// stands on a fake (newHeldRigOnFake), whose moment the record's last event and the passes are
// taken from.
func TestAHeadReArmedByASuiteRequestSettlesOnceItsRunsFinish(t *testing.T) {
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

// checksTopic is the topic h's settlement is published on.
func checksTopic(h head) string {
	return contracts.GithubSubject(h.owner, h.repo, "pr."+h.number+".checks")
}

// heldBeforeTheChange is the putRecord edit that makes a record one a listener before the change
// left: its runs finished in GitHub Actions' completed suite, and another App's suite queued with
// no run, taken from a requested delivery, holds it, its last event two hours before now, a moment
// of the store's fake.
func heldBeforeTheChange(now time.Time) func(st *State) {
	return func(st *State) {
		st.LastEventAt = now.Add(-2 * time.Hour).UnixMilli()
		st.Suites["6200"] = Suite{ID: "6200", AppID: "5789269", Status: "queued", ObservedAt: "2026-11-22T01:00:00Z"}
	}
}

// putRecord writes h's record to the bucket as a listener wrote it: two finished runs and GitHub
// Actions' completed suite, unsettled, stamped, edited by edit, and waits for s's cache to hold it.
// A suite that is not completed is written with the run_count field a listener before the change
// kept for it. The write goes through the bucket's jetstream handle, whose Put takes the test's
// deadline as its context.
func putRecord(t *testing.T, s *Store, h head, edit func(st *State)) {
	t.Helper()
	st := State{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Checks: map[string]Check{
			"build": {Name: "build", CheckRunID: 801, URL: "https://example-host/runs/801", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
			"test":  {Name: "test", CheckRunID: 802, URL: "https://example-host/runs/802", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
		},
		Suites: map[string]Suite{
			"100": {ID: "100", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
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

// startedRig opens a fresh store on conn's bucket with options (openStore), WithClock among them,
// and attaches a summarizer to it, as a listener start does (StartSummaryLoop): the store reads the
// bucket whole, then the attach counts every record the store read as changed (attachSummary). The
// test runs each pass itself (heldRig.pass) at the time it gives, so it counts what each pass
// published once that pass has returned.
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

// wantTopics fails unless pub has published one settlement on each of topics, in that order, and
// no other; what names the passes run so far.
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

// forkSuiteWaiting is GitHub Actions' suite of a workflow run waiting for a person to approve it,
// on a fork's pull request: completed, action_required, no run, and no pull request listed on it.
func forkSuiteWaiting(h head, id string) contracts.CIObservation {
	suite := suiteObservation(h, id, actionsApp, "completed", "action_required", "2026-11-30T05:32:05Z")
	suite.SuiteListsNoPullRequest = true
	return suite
}

// A record whose head waits for a person to approve a workflow run -- GitHub Actions' suite
// completed with the conclusion action_required, no run and no pull request listed, as GitHub
// answers a fork's pull request from a first-time contributor, beside a workflow that ran at once
// and passed -- is held, not settled green: it publishes nothing at any pass, and its held line
// names the suite as it is written, with the status waiting and its conclusion. The controls are a
// write of the suite completed, as GitHub reports it, under a hold rule that holds no completed
// suite, under which the record settles green before the approval, and a held line that names the
// conclusion of a completed suite alone, under which the line reads status=waiting with no
// conclusion.
func TestAForkHeadWaitingForApprovalOfAWorkflowRunIsHeld(t *testing.T) {
	r := newHeldRig(t)
	h := head{"example-org", "example-repo", "56", "5e1d000000000000000000000000000000000056"}
	r.record(h.check("lint", 9561, "completed", "success", "2026-11-30T05:32:00Z"))
	r.record(forkSuiteWaiting(h, "125398687191"))
	st := cachedAsStored(t, r.store, h)
	bound := st.LastEventAt + heldBound.Milliseconds()

	for _, at := range []int64{st.LastEventAt + time.Second.Milliseconds(), bound - 1, bound} {
		r.pass(at)
	}
	if published := r.pub.count(); published != 0 {
		t.Fatalf("a head waiting for approval of a workflow run published %d settlements, want none: %v", published, r.pub.all())
	}
	line := r.wantHeldLines(1, "at the bound")[0]
	if suites, _ := line["suites"].([]any); len(suites) != 1 || suites[0] != "125398687191 app="+actionsApp+" status=waiting conclusion=action_required" {
		t.Fatalf("the held line names the suites %v, want the suite waiting for approval with its conclusion", line["suites"])
	}
}

// A fork head's record as a writer that knows no waiting status left it -- a finished run, and
// GitHub Actions' suite completed with the conclusion action_required, with no no_pull_request,
// since that writer's Suite has none -- is ready to settle: the older rule holds no completed
// suite, so it settles the head green on CI GitHub has not run. A write of the same suite at the
// same updated_at, listing no pull request (recordSuite, which Store.RecordSuite calls), writes it
// in the form of a workflow run waiting for approval -- the status waiting, its conclusion
// action_required and NoPullRequest kept -- and reports a change, which moves the record's last
// event. The record so written, with every no_pull_request taken out, as the listener of the
// release before reads it, is not ready: that listener keeps the status and holds GitHub Actions'
// suite that has not completed. The same observation again changes nothing, and neither does
// GitHub's report of the suite in progress at the same updated_at, which ranks below the completed
// suite the form stands for. GitHub's approved suite, completed with the conclusion failure at a
// newer updated_at, replaces the form with the status completed. The controls are the earlier
// rule, which writes the hold only as no_pull_request, under which the record the older listener
// reads is ready; an ordering by the status a suite is written with rather than the one GitHub
// reported, under which the waiting write ranks below the stored completed suite and is refused at
// the same updated_at, and the report in progress replaces the form.
func TestASuiteWaitingForApprovalIsWrittenInAFormTheListenerOfTheReleaseBeforeHolds(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	h := head{"example-org", "example-repo", "61", "5e1d000000000000000000000000000000000061"}
	const suiteID, lastEventAt = "900", int64(1764480780000)
	raw := `{"owner":"` + h.owner + `","repo":"` + h.repo + `","number":"` + h.number + `","sha":"` + h.sha + `",` +
		`"checks":{"lint":{"name":"lint","check_run_id":9611,"url":"https://example-host/runs/9611","status":"completed","conclusion":"success","observed_at":"2026-11-30T05:33:00Z"}},` +
		`"suites":{"` + suiteID + `":{"id":"` + suiteID + `","app_id":"` + actionsApp + `","status":"completed","conclusion":"action_required","observed_at":"2026-11-30T05:32:05Z"}},` +
		`"last_event_at":` + strconv.FormatInt(lastEventAt, 10) + `,"generation":1,"emitted_count":0,"settled_emitted":false,"schema":1}`
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), []byte(raw)); err != nil {
		t.Fatalf("store the record a writer of the release before left: %v", err)
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !SettlementReady(st) {
		t.Fatalf("the record a writer of the release before left is not ready, want it ready as the older rule reads it: %+v", st)
	}

	waiting := forkSuiteWaiting(h, suiteID)
	if changed, err := s.recordSuite(ctx, waiting); err != nil || !changed {
		t.Fatalf("the write of the suite waiting for approval changed the record %t (%v), want a change", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if suite := st.Suites[suiteID]; suite.Status != approvalWaitStatus || suite.Conclusion != "action_required" || !suite.NoPullRequest {
		t.Fatalf("the suite waiting for approval is written %+v, want status %s, conclusion action_required, no pull request listed", suite, approvalWaitStatus)
	}
	if st.LastEventAt == lastEventAt {
		t.Fatalf("the write of the suite waiting for approval left the record's last event at %d, want it moved", lastEventAt)
	}
	if older := asTheOlderListenerReads(t, s, h); SettlementReady(older) {
		t.Fatalf("the record as the listener of the release before reads it is ready, want it held: %+v", older.Suites)
	}

	if changed, err := s.recordSuite(ctx, waiting); err != nil || changed {
		t.Fatalf("the same observation again changed the record %t (%v), want no change", changed, err)
	}
	running := suiteObservation(h, suiteID, actionsApp, "in_progress", "", waiting.ObservedAt)
	running.SuiteListsNoPullRequest = true
	if changed, err := s.recordSuite(ctx, running); err != nil || changed {
		t.Fatalf("GitHub's report of the suite in progress at the same updated_at changed the record %t (%v), want no change", changed, err)
	}

	approved := suiteObservation(h, suiteID, actionsApp, "completed", "failure", "2026-11-30T06:10:00Z")
	approved.SuiteListsNoPullRequest = true
	if changed, err := s.recordSuite(ctx, approved); err != nil || !changed {
		t.Fatalf("GitHub's approved suite changed the record %t (%v), want a change", changed, err)
	}
	if suite := getState(t, s, h.owner, h.repo, h.number, h.sha).Suites[suiteID]; suite.Status != "completed" || suite.Conclusion != "failure" {
		t.Fatalf("the approved suite is written %+v, want status completed, conclusion failure", suite)
	}
}

// asTheOlderListenerReads is h's record in the bucket as the listener of the release before reads
// it: with no no_pull_request on any suite, since that listener's Suite has no such field.
func asTheOlderListenerReads(t *testing.T, s *Store, h head) State {
	t.Helper()
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	for id, suite := range st.Suites {
		suite.NoPullRequest = false
		st.Suites[id] = suite
	}
	return st
}

// Two shapes of an action_required suite that hold nothing, and settle. GitHub Actions' suite
// that lists its pull request, as on a head in the pull request's own repository where a bot's
// review started a workflow that waits for approval nobody gives: holding it would leave the head
// unsettled for good. And another App's action_required suite, whose run concluding so is in the
// record and already counts as failing. The controls are a hold that ignores the pull request
// GitHub listed, which holds the first, and a hold of any App's suite, which holds the second.
func TestAnActionRequiredSuiteThatListsItsPullRequestOrIsAnotherAppsHoldsNothing(t *testing.T) {
	r := newHeldRig(t)
	own := head{"example-org", "example-repo", "4209", "7f035bfa41000000000000000000000000000000"}
	r.record(own.check("lint", 9581, "completed", "success", "2026-11-30T05:32:00Z"))
	r.record(suiteObservation(own, "125398687400", actionsApp, "completed", "action_required", "2026-11-30T05:32:05Z"))
	if st := cachedAsStored(t, r.store, own); !SettlementReady(st) {
		t.Fatal("GitHub Actions' action_required suite that lists its pull request held the head: a bot's review wait nobody approves would hold it for good")
	}

	other := head{"example-org", "example-repo", "57", "5e1d000000000000000000000000000000000057"}
	r.record(other.check("scan", 9571, "completed", "action_required", "2026-11-30T05:32:00Z"))
	theirs := suiteObservation(other, "125398687300", "777", "completed", "action_required", "2026-11-30T05:32:05Z")
	theirs.SuiteListsNoPullRequest = true
	r.record(theirs)
	if st := cachedAsStored(t, r.store, other); !SettlementReady(st) {
		t.Fatal("another App's action_required suite held its head: its run concluding so already counts as failing")
	}
}

// A suite written again with only GitHub's listing of a pull request changed is written, and
// settles nothing again: the settled record keeps its generation, its last event and its one
// published settlement, as a newer commit status in the same state does. A listener of the release
// before drops the listing at its next write of the record, and the suite's next delivery writes
// it back: a re-arm there would publish the settled head again. The control is a comparison that
// re-arms on the listing alone, which publishes the record a second time.
func TestASuiteWrittenAgainWithOnlyItsPullRequestListingChangedSettlesNothingAgain(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "58", "5e1d000000000000000000000000000000000058"}
	if err := record(s, h.check("lint", 9591, "completed", "success", "2026-11-30T05:33:00Z")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	const suiteID = "125398687600"
	suite := suiteObservation(h, suiteID, actionsApp, "completed", "success", "2026-11-30T05:33:05Z")
	if err := record(s, suite); err != nil {
		t.Fatalf("record the suite: %v", err)
	}
	cachedAsStored(t, s, h)
	pub := &recPub{}
	logger := logging.New("test")
	runSummaryTick(s, pub, 0, logger)
	if published := pub.count(); published != 1 {
		t.Fatalf("the ready record published %d settlements, want one", published)
	}
	settled := cachedAsStored(t, s, h)

	suite.SuiteListsNoPullRequest = true
	if err := record(s, suite); err != nil {
		t.Fatalf("record the suite again with its listing: %v", err)
	}
	again := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !again.Suites[suiteID].NoPullRequest {
		t.Fatalf("the suite written again holds %+v, want its listing recorded", again.Suites[suiteID])
	}
	if again.Generation != settled.Generation || again.LastEventAt != settled.LastEventAt || !again.SettledEmitted {
		t.Fatalf("a write of the listing alone moved the record from generation %d, last event %d to %d, %d (settled %t)",
			settled.Generation, settled.LastEventAt, again.Generation, again.LastEventAt, again.SettledEmitted)
	}
	waitCached(t, s, h.key(), func(st State) bool { return st.Suites[suiteID].NoPullRequest })
	runSummaryTick(s, pub, 0, logger)
	if published := pub.count(); published != 1 {
		t.Fatalf("a write of the listing alone published %d settlements in all, want the one before it", published)
	}
}

// A record held for a reason no later run mends gets its held line: one that overflowed, which
// never settles, and one that holds no check run at all (a commit status alone).
func TestAHeldHeadThatWaitsOnNoEndGetsItsHeldLine(t *testing.T) {
	t.Run("an overflowed record", func(t *testing.T) {
		r := newHeldRig(t)
		h := head{"example-org", "example-repo", "52", "5e1d000000000000000000000000000000000052"}
		r.record(h.check("deploy", 9601, "in_progress", "", "2026-11-30T01:01:00Z"))
		cachedAsStored(t, r.store, h)
		if err := r.store.markOverflowed(h.key()); err != nil {
			t.Fatalf("mark the record overflowed: %v", err)
		}
		st := cachedAsStored(t, r.store, h)
		r.pass(st.LastEventAt + heldBound.Milliseconds() + time.Hour.Milliseconds())
		r.wantHeldLines(1, "an overflowed record")
	})
	t.Run("a record of a commit status alone", func(t *testing.T) {
		r := newHeldRig(t)
		h := head{"example-org", "example-repo", "53", "5e1d000000000000000000000000000000000053"}
		if _, err := r.store.recordStatus(context.Background(), h.status("local/test", "success", "2026-11-30T01:00:00Z")); err != nil {
			t.Fatalf("record the status: %v", err)
		}
		st := cachedAsStored(t, r.store, h)
		r.pass(st.LastEventAt + heldBound.Milliseconds() + time.Hour.Milliseconds())
		r.wantHeldLines(1, "a record of a commit status alone")
	})
}
