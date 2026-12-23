package cistore

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The fold needs one working run map per name. Cloning each input's by-App map
// and folding the result for both inputs of that name exceeds this allowance.
func TestMergeStatesFoldsRunsWithoutCloningEachInputMap(t *testing.T) {
	const names = 64
	st := State{Checks: make(map[string]Check, names), ChecksByApp: make(map[string]map[string]AppRun, names)}
	for i := range names {
		name := "check-" + strconv.Itoa(i)
		st.Checks[name] = Check{Name: name, CheckRunID: 2, AppID: "15368"}
		st.ChecksByApp[name] = map[string]AppRun{"5341240": {CheckRunID: 1}}
	}
	var merged State
	allocations := testing.AllocsPerRun(10, func() { merged = MergeStates(st) })
	if len(merged.ChecksByApp) != names {
		t.Fatalf("merged App runs cover %d check names, want %d", len(merged.ChecksByApp), names)
	}
	if max := float64(4 * names); allocations > max {
		t.Fatalf("fold allocated %.0f times for %d names, want at most %.0f", allocations, names, max)
	}
}

// appsCIOK is the check the rules here pin to an App. appsActions is GitHub Actions' App id, the
// App a base branch's rules name for ci-ok, and appsOther another App that posts a run of the same
// name.
const (
	appsCIOK    = "ci-ok"
	appsActions = "15368"
	appsOther   = "5341240"
)

// appsRun is a run of ci-ok on recordRunsHead posted by app. Its times fall after
// contracts.CIOKEvidenceEnd, so no run here is one of ci-ok's from before that end
// (Check.BeforeCIOKEnd).
func appsRun(id uint64, app, status, conclusion, observedAt string) contracts.CIObservation {
	run := recordRunsCheck(appsCIOK, id, status, conclusion, observedAt)
	run.AppID = app
	return run
}

// settledRunsByApp is the check_runs_by_app of st's settlement (SummaryOf) as its payload carries
// it, nil where the payload leaves the field out.
func settledRunsByApp(t *testing.T, st State) []CheckRunRef {
	t.Helper()
	raw, err := json.Marshal(SummaryOf(st))
	if err != nil {
		t.Fatalf("encode the settlement: %v", err)
	}
	var payload struct {
		RunsByApp []CheckRunRef `json:"check_runs_by_app"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	return payload.RunsByApp
}

// A newer run of a check's name from another App does not hide the run of the App that a base
// branch's rules name for the check (Verification v83, c-ready). GitHub's ruleset takes ci-ok from
// GitHub Actions alone; another App posts a newer run of ci-ok, which fails. Whichever run arrives
// first, and also where Actions' older run completes only after the other App's newer run, the
// record keeps the newest run of ci-ok of each App: the settlement's check_runs names ci-ok once,
// by its newest run, as it always has, and check_runs_by_app names Actions' run that passed beside
// the other App's that failed. The arrival that changes what check_runs_by_app names is a change
// like any other: it moves the snapshot, re-arms the settled head and restarts its quiet period. A
// run of Actions older than the one the record keeps of it, and that run delivered again, change
// nothing.
func TestCIRecordKeepsTheNewestRunOfEachApp(t *testing.T) {
	const at = "2026-12-20T00:0"
	actionsPassed := appsRun(100, appsActions, "completed", "success", at+"4:00Z")
	otherFailed := appsRun(200, appsOther, "completed", "failure", at+"5:00Z")
	for _, row := range []struct {
		name  string
		first []contracts.CIObservation
		then  contracts.CIObservation
	}{
		{"the other App's newer run arrives after the named App's run", []contracts.CIObservation{actionsPassed}, otherFailed},
		{"the other App's newer run arrives before the named App's run", []contracts.CIObservation{otherFailed}, actionsPassed},
		{"the named App's run completes after the other App's newer run",
			[]contracts.CIObservation{appsRun(100, appsActions, "in_progress", "", at+"3:00Z"), otherFailed}, appsRun(100, appsActions, "completed", "success", at+"6:00Z")},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := standingFake()
			s := openStore(t, conn, WithClock(stampsOn(t, fake)))
			build := recordRunsCheck("build", 50, "completed", "success", at+"1:00Z")
			build.AppID = appsActions
			recordAll(t, s, append([]contracts.CIObservation{build}, row.first...)...)
			settled, revision := settleRecordRunsHead(t, s, fake)
			fake.Advance(time.Second)
			recordAll(t, s, row.then)
			st, written := recordRunsStored(t, s)
			if written <= revision || st.Hash() == settled.Hash() || st.SettledEmitted ||
				st.Generation != settled.Generation+1 || st.LastEventAt != fake.Now().UnixMilli() {
				t.Fatalf("run %d of App %s did not change the record as a change does: before %+v, after %+v", row.then.CheckRunID, row.then.AppID, settled, st)
			}
			wantRuns := []CheckRunRef{{Name: "build", ID: 50, Conclusion: "success", AppID: 15368}, {Name: appsCIOK, ID: 200, Conclusion: "failure", AppID: 5341240}}
			if got := SummaryOf(st).CheckRuns; !slices.Equal(got, wantRuns) {
				t.Fatalf("the settlement's check_runs are %+v, want each name once, by its newest run: %+v", got, wantRuns)
			}
			wantByApp := []CheckRunRef{
				{Name: "build", ID: 50, Conclusion: "success", AppID: 15368},
				{Name: appsCIOK, ID: 100, Conclusion: "success", AppID: 15368},
				{Name: appsCIOK, ID: 200, Conclusion: "failure", AppID: 5341240},
			}
			if got := settledRunsByApp(t, st); !slices.Equal(got, wantByApp) {
				t.Fatalf("the settlement's check_runs_by_app are %+v, want the newest run of each name by each App: %+v", got, wantByApp)
			}

			recordAll(t, s, appsRun(90, appsActions, "completed", "failure", at+"2:00Z"), row.then)
			if _, again := recordRunsStored(t, s); again != written {
				t.Fatalf("an older run of Actions' and run %d delivered again moved the record's revision from %d to %d", row.then.CheckRunID, written, again)
			}
		})
	}
}

// A record of this release keeps the runs of other Apps in a field that the listener of the
// release before does not know. That release reads the record's checks as written, each name once,
// and its write drops the field, which leaves a record of the earlier form: this release reads it
// by its checks alone, its settlement naming each check once in check_runs and leaving
// check_runs_by_app out, and its next write of the named App's run fills check_runs_by_app.
func TestARecordOfTheReleaseBeforeReadsByItsChecksAlone(t *testing.T) {
	const at = "2026-12-20T00:0"
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	actionsPassed := appsRun(100, appsActions, "completed", "success", at+"4:00Z")
	recordAll(t, s, actionsPassed, appsRun(200, appsOther, "completed", "failure", at+"5:00Z"))
	key := Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var before struct {
		Checks map[string]Check `json:"checks"`
	}
	if err := json.Unmarshal(entry.Value(), &before); err != nil {
		t.Fatalf("the release before cannot read the record: %v\n%s", err, entry.Value())
	}
	if len(before.Checks) != 1 || before.Checks[appsCIOK].CheckRunID != 200 {
		t.Fatalf("the release before reads the record's checks as %+v, want ci-ok once, by run 200", before.Checks)
	}

	// The release before writes the record again: every field it knows, and none it does not.
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	delete(wire, "checks_by_app")
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), key, raw); err != nil {
		t.Fatalf("store the record the release before wrote: %v", err)
	}
	waitCached(t, s, key, func(st State) bool { return settledRunsByApp(t, st) == nil })
	st, _ := recordRunsStored(t, s)
	wantRuns := []CheckRunRef{{Name: appsCIOK, ID: 200, Conclusion: "failure", AppID: 5341240}}
	if got := SummaryOf(st).CheckRuns; !slices.Equal(got, wantRuns) {
		t.Fatalf("the record of the earlier form settles check_runs %+v, want %+v", got, wantRuns)
	}
	if got := settledRunsByApp(t, st); got != nil {
		t.Fatalf("the record of the earlier form settles check_runs_by_app %+v, want none", got)
	}

	recordAll(t, s, actionsPassed)
	st, _ = recordRunsStored(t, s)
	wantByApp := []CheckRunRef{
		{Name: appsCIOK, ID: 100, Conclusion: "success", AppID: 15368},
		{Name: appsCIOK, ID: 200, Conclusion: "failure", AppID: 5341240},
	}
	if got := settledRunsByApp(t, st); !slices.Equal(got, wantByApp) {
		t.Fatalf("after the named App's run is written again, check_runs_by_app is %+v, want %+v", got, wantByApp)
	}
	if got := SummaryOf(st).CheckRuns; !slices.Equal(got, wantRuns) {
		t.Fatalf("after the named App's run is written again, check_runs is %+v, want %+v", got, wantRuns)
	}
}

// The merge window's and the merge bot's own checks keep no run of another App beside the name's
// own run: no reader takes either by App, and a run the store marks as the window's or the bot's
// changes the record by its mark alone. The window's or the bot's run 300 still runs when another
// App posts a newer run of the same name, 400, which takes its place as any newer run does; run
// 300 then completes. As in the release before, an older run of a name changes nothing where the
// name's own run concluded: the record is not written again and the settled head stays settled.
func TestTheWindowsAndTheBotsOwnRunsKeepNoRunOfAnotherApp(t *testing.T) {
	const at = "2026-12-20T00:0"
	for _, row := range []struct {
		name, app string
		option    Option
	}{
		{checknames.MergeWindowCheck, windowApp, WithMergeWindowApp(windowApp)},
		{checknames.MergeBotCheck, appsOther, WithMergeBotApp(appsOther)},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := standingFake()
			s := openStore(t, conn, WithClock(stampsOn(t, fake)), row.option)
			own := func(status, conclusion, observedAt string) contracts.CIObservation {
				run := recordRunsCheck(row.name, 300, status, conclusion, observedAt)
				run.AppID = row.app
				return run
			}
			foreign := recordRunsCheck(row.name, 400, "completed", "success", at+"5:00Z")
			foreign.AppID = foreignApp
			recordAll(t, s, recordRunsCheck("build", 50, "completed", "success", at+"1:00Z"), own("in_progress", "", at+"3:00Z"), foreign)
			settled, revision := settleRecordRunsHead(t, s, fake)
			if got := settled.Checks[row.name]; got.CheckRunID != 400 || got.MergeWindow || got.MergeBot {
				t.Fatalf("%s is %+v, want App %s's newer run 400, unmarked", row.name, got, foreignApp)
			}
			fake.Advance(time.Second)
			recordAll(t, s, own("completed", "success", at+"6:00Z"))
			if st, again := recordRunsStored(t, s); again != revision || !st.SettledEmitted {
				t.Fatalf("the %s App's run 300 completing after App %s's newer run wrote the record again (revision %d, then %d) or left it unsettled: %+v",
					row.name, foreignApp, revision, again, st)
			}
		})
	}
}

func TestSameNamedForeignRunsKeepTheirApp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		app   string
		label string
		opts  []Option
	}{
		{checknames.MergeBotCheck, appsOther, "bot configured", []Option{WithMergeBotApp(appsOther)}},
		{checknames.MergeWindowCheck, windowApp, "window configured", []Option{WithMergeWindowApp(windowApp)}},
		{checknames.MergeBotCheck, appsOther, "bot not configured", nil},
		{checknames.MergeWindowCheck, windowApp, "window not configured", nil},
	} {
		t.Run(tc.label, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn, tc.opts...)
			foreign := recordRunsCheck(tc.name, 250, "completed", "failure", "2026-12-20T00:04:00Z")
			foreign.AppID = appsActions
			newer := recordRunsCheck(tc.name, 300, "completed", "success", "2026-12-20T00:05:00Z")
			newer.AppID = tc.app
			recordAll(t, s, foreign)
			before, _ := recordRunsStored(t, s)
			recordAll(t, s, newer)
			after, _ := recordRunsStored(t, s)
			want := []CheckRunRef{
				{Name: tc.name, ID: 250, Conclusion: "failure", AppID: 15368},
				{Name: tc.name, ID: 300, Conclusion: "success", AppID: appIDNumber(tc.app)},
			}
			if got := settledRunsByApp(t, after); !slices.Equal(got, want) {
				t.Errorf("settlement App runs = %+v, want %+v", got, want)
			}
			delete(after.ChecksByApp, tc.name)
			if got := settledRunsByApp(t, MergeStates(before, after)); !slices.Equal(got, want) {
				t.Errorf("merged records' App runs = %+v, want %+v", got, want)
			}
		})
	}
}

// Records of one commit fold into the same runs by App in any order (MergeStates). One record
// keeps App 5341240's run 200 of ci-ok as its own and Actions' run 100 beside it; another, last
// written by a writer that dropped the run's App, holds run 100 as its own with no App; a third
// holds Actions' newer run 150 as its own. A run that names no App can stand for no App's run, so
// the fold keeps Actions' run 150 beside run 200, and nothing for run 100 without its App, in
// every order.
func TestMergeStatesKeepsEachAppsNewestRunInAnyOrder(t *testing.T) {
	head := func() State {
		return State{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA}
	}
	check := func(id checkRunID, app, observedAt string) Check {
		return Check{Name: appsCIOK, CheckRunID: id, Status: "completed", Conclusion: "success", ObservedAt: observedAt, AppID: app}
	}
	twoApps := head()
	twoApps.Checks = map[string]Check{appsCIOK: check(200, appsOther, "2026-12-20T00:05:00Z")}
	twoApps.ChecksByApp = map[string]map[string]AppRun{appsCIOK: {appsActions: check(100, appsActions, "2026-12-20T00:04:00Z").appRun()}}
	noApp := head()
	noApp.Checks = map[string]Check{appsCIOK: check(100, "", "2026-12-20T00:04:00Z")}
	newer := head()
	newer.Checks = map[string]Check{appsCIOK: check(150, appsActions, "2026-12-20T00:04:30Z")}
	want := map[string]map[string]AppRun{appsCIOK: {appsActions: newer.Checks[appsCIOK].appRun()}}
	for _, order := range [][]State{
		{twoApps, noApp, newer}, {twoApps, newer, noApp}, {noApp, twoApps, newer},
		{noApp, newer, twoApps}, {newer, twoApps, noApp}, {newer, noApp, twoApps},
	} {
		ids := make([]checkRunID, len(order))
		for k, st := range order {
			ids[k] = st.Checks[appsCIOK].CheckRunID
		}
		merged := MergeStates(order...)
		if !reflect.DeepEqual(merged.ChecksByApp, want) || merged.Checks[appsCIOK].CheckRunID != 200 {
			t.Errorf("records whose own runs of ci-ok are %v, folded in that order, keep run %d and the runs by App %+v; want run 200 and %+v",
				ids, merged.Checks[appsCIOK].CheckRunID, merged.ChecksByApp, want)
		}
	}
}

func TestMergeStatesLeavesThePrimaryAppOutOfSecondaryRuns(t *testing.T) {
	const name = checknames.MergeBotCheck
	older := State{Checks: map[string]Check{name: {Name: name, AppID: appsOther, CheckRunID: 100}}}
	newer := State{Checks: map[string]Check{name: {Name: name, AppID: appsOther, CheckRunID: 200, MergeBot: true}}}
	for _, order := range [][]State{{older, newer}, {newer, older}} {
		st := MergeStates(order...)
		if got := st.Checks[name]; got.CheckRunID != 200 || !got.MergeBot {
			t.Fatalf("primary run = %+v, want marked run 200", got)
		}
		if len(st.ChecksByApp) != 0 {
			t.Errorf("secondary App runs = %+v, want none for the primary App", st.ChecksByApp)
		}
	}
}

// A later observation of a run that names no App, of a run the record keeps beside the name's own
// run (State.ChecksByApp), completes that run under the App it was kept for, and leaves the name's
// own run, another App's newer one, in its place.
func TestAWriteWithoutAnAppCompletesAKnownSecondaryRun(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	const namedApp = "98765"
	run := appsRun(100, namedApp, "in_progress", "", "2026-12-20T00:03:00Z")
	recordAll(t, s, run, appsRun(200, appsOther, "completed", "failure", "2026-12-20T00:05:00Z"))
	run.AppID, run.Status, run.Conclusion, run.ObservedAt = "", "completed", "success", "2026-12-20T00:06:00Z"
	recordAll(t, s, run)
	st, _ := recordRunsStored(t, s)
	if got := st.ChecksByApp[appsCIOK][namedApp]; got.CheckRunID != 100 || got.Status != "completed" || got.Conclusion != "success" {
		t.Fatalf("the write without an App left App %s's run %+v, want run 100 completed with success", namedApp, got)
	}
	if got := st.Checks[appsCIOK]; got.CheckRunID != 200 || got.AppID != appsOther {
		t.Fatalf("the write without an App replaced the other App's newer run: %+v", got)
	}
}
