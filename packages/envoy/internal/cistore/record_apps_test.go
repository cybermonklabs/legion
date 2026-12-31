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

//nolint:paralleltest // testing.AllocsPerRun counts every allocation of the process, and panics in a parallel test.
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

const (
	appsCIOK    = "ci-ok"
	appsActions = "15368"
	appsOther   = "5341240"
)

func appsRun(id uint64, app, status, conclusion, observedAt string) contracts.CIObservation {
	run := recordRunsCheck(appsCIOK, id, status, conclusion, observedAt)
	run.AppID = app
	return run
}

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

func TestCIRecordKeepsTheNewestRunOfEachApp(t *testing.T) {
	t.Parallel()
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
			if decision, err := s.Record(t.Context(), row.then); err != nil || decision != DecisionTransition {
				t.Fatalf("run %d of App %s answered %q, %v, want transition", row.then.CheckRunID, row.then.AppID, decision, err)
			}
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

			recordAll(t, s, appsRun(90, appsActions, "completed", "failure", at+"2:00Z"))
			archived, archiveRevision := recordRunsStored(t, s)
			if archiveRevision <= written || archived.Hash() != st.Hash() || archived.Generation != st.Generation ||
				archived.LastEventAt != st.LastEventAt || !slices.Equal(SummaryOf(archived).CheckRuns, wantRuns) ||
				!slices.Equal(settledRunsByApp(t, archived), wantByApp) ||
				!slices.ContainsFunc(archived.Runs[appsCIOK], func(run Check) bool { return run.CheckRunID == 90 }) {
				t.Fatalf("archiving App %s's older run 90 changed its published evidence, or left it out of the name's other runs: before %+v, after %+v", appsActions, st, archived)
			}
			recordAll(t, s, row.then)
			if _, again := recordRunsStored(t, s); again != archiveRevision {
				t.Fatalf("redelivering run %d moved the record's revision from %d to %d", row.then.CheckRunID, archiveRevision, again)
			}
		})
	}
}

func TestARecordOfTheReleaseBeforeReadsByItsChecksAlone(t *testing.T) {
	t.Parallel()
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

	var wire map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	delete(wire, "checks_by_app")
	delete(wire, "runs")
	delete(wire, "runs_whole")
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

// Under another App's newer run of the window's or the bot's name, the record keeps the App's own
// displaced run 300 and another App's older run 350 among the name's other runs (State.Runs), and
// neither run 300's completion nor run 350 changes the published evidence: run 300 keeps its mark,
// and run 350 is of the App of the name's run.
func TestTheWindowsAndTheBotsArchivedRunsDoNotChangeSettlement(t *testing.T) {
	t.Parallel()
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
			st, again := recordRunsStored(t, s)
			if again <= revision || !st.SettledEmitted || st.Hash() != settled.Hash() ||
				st.Generation != settled.Generation || st.LastEventAt != settled.LastEventAt || len(st.ChecksByApp[row.name]) != 0 {
				t.Fatalf("the %s App's older completion should change only the archive: before %+v, after %+v", row.name, settled, st)
			}
			if got := st.Runs[row.name]; len(got) != 1 || got[0].CheckRunID != 300 || got[0].Status != "completed" {
				t.Fatalf("archived %s runs = %+v, want run 300 completed", row.name, got)
			}
			completed := again
			olderForeign := recordRunsCheck(row.name, 350, "completed", "failure", at+"4:00Z")
			olderForeign.AppID = foreignApp
			recordAll(t, s, olderForeign)
			st, again = recordRunsStored(t, s)
			if got := st.Runs[row.name]; again <= completed || len(got) != 2 || got[0].CheckRunID != 300 || got[1].CheckRunID != 350 {
				t.Fatalf("App %s's older run 350 of %s left the record at revision %d (was %d) with the name's other runs %+v; want it written and runs 300 and 350 kept",
					foreignApp, row.name, again, completed, got)
			}
			if st.Hash() != settled.Hash() || st.Generation != settled.Generation || st.LastEventAt != settled.LastEventAt || !st.SettledEmitted ||
				len(st.ChecksByApp[row.name]) != 0 {
				t.Fatalf("keeping App %s's older run 350 of %s changed its published evidence: before %+v, after %+v", foreignApp, row.name, settled, st)
			}
		})
	}
}

func TestTheListenersCopyTakesTheWindowsAndTheBotsRunOutOfTheOtherAppsRuns(t *testing.T) {
	t.Parallel()
	completed := time.Date(2026, 12, 24, 13, 37, 56, 0, time.UTC)
	for _, row := range []struct {
		name, app string
		option    Option
		marked    func(Check) bool
	}{
		{checknames.MergeWindowCheck, windowApp, WithMergeWindowApp(windowApp), func(run Check) bool { return run.MergeWindow && !run.MergeBot }},
		{checknames.MergeBotCheck, botApp, WithMergeBotApp(botApp), func(run Check) bool { return run.MergeBot && !run.MergeWindow }},
	} {
		for _, timing := range []struct {
			name     string
			listener time.Duration
		}{
			{"the listener's copy observed earlier", -time.Second},
			{"both copies observed at its completion", 0},
			{"the listener's copy observed later", time.Second},
		} {
			own := recordRunsCheck(row.name, 159473993406, "completed", "failure", completed.Format(time.RFC3339))
			own.AppID = row.app
			foreign := recordRunsCheck(row.name, own.CheckRunID+1, "completed", "success", completed.Add(time.Minute).Format(time.RFC3339))
			foreign.AppID = foreignApp
			listener := own
			listener.ObservedAt = completed.Add(timing.listener).Format(time.RFC3339)
			filed := func(st State) (string, bool) {
				for app, run := range st.ChecksByApp[row.name] {
					if app == row.app || uint64(run.CheckRunID) == own.CheckRunID {
						return app, true
					}
				}
				return "", false
			}
			open := func(t *testing.T, writer ...WriterOption) (*Store, *Writer) {
				conn, cleanup := connectNATS(t)
				t.Cleanup(cleanup)
				return openStore(t, conn, row.option), dispatchWriter(t, conn, writer...)
			}
			write := func(t *testing.T, writer *Writer, runs ...contracts.CIObservation) {
				t.Helper()
				if _, err := writer.RecordRuns(t.Context(), runs); err != nil {
					t.Fatalf("write Dispatch's read of the head: %v", err)
				}
			}

			t.Run(row.name+"/"+timing.name+"/a writer that names no App filed the run first", func(t *testing.T) {
				s, writer := open(t)
				recordAll(t, s, foreign)
				write(t, writer, own, foreign)
				read, _ := recordRunsStored(t, s)
				if _, held := filed(read); !held {
					t.Fatalf("Dispatch's write left the other Apps' runs of %s as %+v; want App %s's run %d among them, the state the listener's copy is to clear",
						row.name, read.ChecksByApp, row.app, own.CheckRunID)
				}

				recordAll(t, s, listener)
				st, _ := recordRunsStored(t, s)
				if app, held := filed(st); held {
					t.Errorf("after the listener's copy of App %s's run %d the other Apps' runs of %s hold it under App %s: %+v",
						row.app, own.CheckRunID, row.name, app, st.ChecksByApp)
				}
				runs := st.Runs[row.name]
				if kept := slices.IndexFunc(runs, func(run Check) bool { return uint64(run.CheckRunID) == own.CheckRunID }); kept < 0 || !row.marked(runs[kept]) {
					t.Errorf("after the listener's copy the archived %s runs are %+v; want run %d marked App %s's", row.name, runs, own.CheckRunID, row.app)
				}
			})

			t.Run(row.name+"/"+timing.name+"/Dispatch read the run first as the name's own", func(t *testing.T) {
				s, writer := open(t, WithWriterMergeApps(windowApp, botApp))
				write(t, writer, own)
				recordAll(t, s, listener)
				write(t, writer, own, foreign)
				read, _ := recordRunsStored(t, s)
				if app, held := filed(read); held {
					t.Errorf("Dispatch's write that kept App %s's run %d beside App %s's newer run filed it among the other Apps' runs of %s under App %s: %+v",
						row.app, own.CheckRunID, foreignApp, row.name, app, read.ChecksByApp)
				}
				recordAll(t, s, foreign)
				st, _ := recordRunsStored(t, s)
				if app, held := filed(st); held {
					t.Errorf("after Dispatch kept App %s's run %d beside App %s's newer run the other Apps' runs of %s hold it under App %s: %+v",
						row.app, own.CheckRunID, foreignApp, row.name, app, st.ChecksByApp)
				}
			})
		}
	}
}

func TestSameNamedForeignRunsKeepTheirApp(t *testing.T) {
	t.Parallel()
	const at = "2026-12-20T00:0"
	type delivery struct {
		id                             uint64
		status, conclusion, observedAt string
	}
	for _, row := range []struct {
		name        string
		first, then delivery
	}{
		{"Actions' older run completes after the newer run",
			delivery{200, "in_progress", "", at + "3:00Z"}, delivery{200, "completed", "success", at + "6:00Z"}},
		{"Actions' run fails after its older success and the newer run",
			delivery{100, "completed", "success", at + "3:00Z"}, delivery{200, "completed", "failure", at + "6:00Z"}},
		{"Actions' run passes after its older failure and the newer run",
			delivery{250, "completed", "failure", at + "4:00Z"}, delivery{280, "completed", "success", at + "6:00Z"}},
	} {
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
			t.Run(tc.label+"/"+row.name, func(t *testing.T) {
				conn, cleanup := connectNATS(t)
				defer cleanup()
				fake := standingFake()
				s := openStore(t, conn, append([]Option{WithClock(stampsOn(t, fake))}, tc.opts...)...)
				actions := func(d delivery) (contracts.CIObservation, CheckRunRef) {
					run := recordRunsCheck(tc.name, d.id, d.status, d.conclusion, d.observedAt)
					run.AppID = appsActions
					return run, CheckRunRef{Name: tc.name, ID: d.id, Conclusion: d.conclusion, Status: openStatus(d.status), AppID: 15368}
				}
				first, firstRef := actions(row.first)
				newer := recordRunsCheck(tc.name, 300, "completed", "success", at+"5:00Z")
				newer.AppID = tc.app
				own := CheckRunRef{Name: tc.name, ID: 300, Conclusion: "success", AppID: appIDNumber(tc.app)}
				recordAll(t, s, first)
				before, _ := recordRunsStored(t, s)
				recordAll(t, s, newer)
				after, _ := recordRunsStored(t, s)
				want := []CheckRunRef{firstRef, own}
				if got := settledRunsByApp(t, after); !slices.Equal(got, want) {
					t.Errorf("settlement App runs = %+v, want %+v", got, want)
				}
				delete(after.ChecksByApp, tc.name)
				if got := settledRunsByApp(t, MergeStates(before, after)); !slices.Equal(got, want) {
					t.Errorf("merged records' App runs = %+v, want %+v", got, want)
				}

				settled, revision := settleRecordRunsHead(t, s, fake)
				fake.Advance(time.Second)
				then, thenRef := actions(row.then)
				recordAll(t, s, then)
				st, written := recordRunsStored(t, s)
				if written <= revision || st.SettledEmitted || st.SettledHash != "" ||
					st.Generation != settled.Generation+1 || st.LastEventAt != fake.Now().UnixMilli() {
					t.Fatalf("Actions' run %d, older than App %s's run 300, did not change the record as a change does: before %+v, after %+v", then.CheckRunID, tc.app, settled, st)
				}
				want = []CheckRunRef{thenRef, own}
				if got := settledRunsByApp(t, st); !slices.Equal(got, want) {
					t.Fatalf("after Actions' run %d the settlement App runs are %+v, want Actions' newest state beside run 300: %+v", then.CheckRunID, got, want)
				}
			})
		}
	}
}

func TestMergeStatesKeepsEachAppsNewestRunInAnyOrder(t *testing.T) {
	t.Parallel()
	head := func() State {
		return State{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA}
	}
	check := func(name string, id checkRunID, app, observedAt string) Check {
		return Check{Name: name, CheckRunID: id, Status: "completed", Conclusion: "success", ObservedAt: observedAt, AppID: app}
	}
	twoApps := head()
	twoApps.Checks = map[string]Check{appsCIOK: check(appsCIOK, 200, appsOther, "2026-12-20T00:05:00Z")}
	twoApps.ChecksByApp = map[string]map[string]AppRun{appsCIOK: {appsActions: check(appsCIOK, 100, appsActions, "2026-12-20T00:04:00Z").appRun()}}
	noApp := head()
	noApp.Checks = map[string]Check{appsCIOK: check(appsCIOK, 100, "", "2026-12-20T00:04:00Z")}
	newer := head()
	newer.Checks = map[string]Check{appsCIOK: check(appsCIOK, 150, appsActions, "2026-12-20T00:04:30Z")}
	marked := func(id checkRunID, app, observedAt string) State {
		run := check(verificationName, id, app, observedAt)
		run.setOwn(markVerification)
		st := head()
		st.Checks = map[string]Check{verificationName: run}
		return st
	}
	onlyWindowApp := marked(100, windowApp, "2026-12-20T00:04:00Z")
	onlyBotApp := marked(200, botApp, "2026-12-20T00:05:00Z")
	for _, row := range []struct {
		name    string
		check   string
		states  []State
		primary checkRunID
		want    map[string]map[string]AppRun
	}{
		{
			name: "ci-ok of two Apps beside a record with no App", check: appsCIOK, states: []State{twoApps, noApp, newer}, primary: 200,
			want: map[string]map[string]AppRun{appsCIOK: {appsActions: newer.Checks[appsCIOK].appRun()}},
		},
		{
			name: "one listed App's marked Dispatch verification run in each record", check: verificationName, states: []State{onlyWindowApp, onlyBotApp}, primary: 200,
			want: map[string]map[string]AppRun{verificationName: {windowApp: onlyWindowApp.Checks[verificationName].appRun()}},
		},
	} {
		for _, order := range everyOrder(row.states) {
			ids := make([]checkRunID, len(order))
			for k, st := range order {
				ids[k] = st.Checks[row.check].CheckRunID
			}
			merged := MergeStates(order...)
			if !reflect.DeepEqual(merged.ChecksByApp, row.want) || merged.Checks[row.check].CheckRunID != row.primary {
				t.Errorf("%s: records whose own runs of %s are %v, folded in that order, keep run %d and the runs by App %+v; want run %d and %+v",
					row.name, row.check, ids, merged.Checks[row.check].CheckRunID, merged.ChecksByApp, row.primary, row.want)
			}
		}
	}
}

func everyOrder(states []State) [][]State {
	if len(states) <= 1 {
		return [][]State{slices.Clone(states)}
	}
	var orders [][]State
	for i, first := range states {
		for _, rest := range everyOrder(slices.Concat(states[:i], states[i+1:])) {
			orders = append(orders, append([]State{first}, rest...))
		}
	}
	return orders
}

func TestMergeStatesLeavesThePrimaryAppOutOfSecondaryRuns(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
