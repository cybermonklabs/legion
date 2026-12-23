package cistore

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

const verificationName = "Dispatch verification"

func verificationObservation(id uint64, status, conclusion, at, app string) contracts.CIObservation {
	run := recordRunsCheck(verificationName, id, status, conclusion, at)
	run.AppID = app
	return run
}

func TestRecordHeldRejectsForeignVerificationRuns(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	trusted := verificationObservation(3, "completed", "failure", "", windowApp)
	if err := store.Record(t.Context(), trusted); err != nil {
		t.Fatal(err)
	}
	waitCacheChecks(t, store, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 1)
	before, revision := recordRunsStored(t, store)
	for _, id := range []uint64{2, 9} {
		foreign := verificationObservation(id, "completed", "success", "", foreignApp)
		foreign.Number = ""
		got, err := store.RecordHeld(t.Context(), foreign)
		after, afterRevision := recordRunsStored(t, store)
		if err != nil || len(got) != 0 || afterRevision != revision ||
			after.Checks[verificationName] != before.Checks[verificationName] ||
			len(after.ChecksByApp[verificationName]) != 0 || after.Hash() != before.Hash() ||
			after.Generation != before.Generation {
			t.Errorf("held foreign run %d changed the record: heads=%v error=%v record=%+v", id, got, err, after)
		}
	}
	trusted.Number, trusted.Conclusion = "", "success"
	if got, err := store.RecordHeld(t.Context(), trusted); err != nil || len(got) != 1 {
		t.Fatalf("held trusted run: heads=%v error=%v, want one written head", got, err)
	}
	after, _ := recordRunsStored(t, store)
	if got := after.Checks[verificationName]; got.CheckRunID != 3 || !got.Verification || got.Conclusion != "success" {
		t.Fatalf("trusted run = %+v, want marked run 3 updated to success", got)
	}
}

func TestAnAppLessVerificationUpdateKeepsItsKnownPublisher(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	unknown := verificationObservation(9, "completed", "success", "", "")
	if err := store.Record(t.Context(), unknown); err != nil {
		t.Fatal(err)
	}
	if keys := bucketKeys(t, store); len(keys) != 0 {
		t.Fatalf("App-less new run created a record: %v", keys)
	}
	trusted := verificationObservation(3, "in_progress", "", "", windowApp)
	if err := store.Record(t.Context(), trusted); err != nil {
		t.Fatal(err)
	}
	trusted.AppID, trusted.Status, trusted.Conclusion = "", "completed", "success"
	if err := store.Record(t.Context(), trusted); err != nil {
		t.Fatal(err)
	}
	after, _ := recordRunsStored(t, store)
	if got := after.Checks[verificationName]; got.AppID != windowApp || !got.Verification || got.Conclusion != "success" {
		t.Fatalf("App-less update left %+v, want known marked run completed successfully", got)
	}
}

func TestASupersededMarkedRunRemainsReadableByApp(t *testing.T) {
	for _, tc := range []struct {
		name         string
		apps         []string
		sameSnapshot bool
	}{
		{"cutover", []string{windowApp, foreignApp}, true},
		{"rollback", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
			older := verificationObservation(3, "completed", "success", "2026-11-22T00:05:00Z", windowApp)
			if err := store.Record(t.Context(), older); err != nil {
				t.Fatal(err)
			}
			before, _ := recordRunsStored(t, store)
			writer := dispatchWriter(t, conn, WithWriterVerificationApps(tc.apps))
			newer := verificationObservation(9, "in_progress", "", "", foreignApp)
			recordVerificationWriterRuns(t, writer, newer)
			after, _ := recordRunsStored(t, store)
			if current := after.Checks[verificationName]; current.CheckRunID != 9 || current.Verification != tc.sameSnapshot {
				t.Errorf("primary run = %+v, want run 9 marked=%t", current, tc.sameSnapshot)
			}
			if (after.Hash() == before.Hash()) != tc.sameSnapshot ||
				(after.Generation == before.Generation) != tc.sameSnapshot {
				t.Errorf("generation and snapshot moved from %d/%s to %d/%s; unchanged should be %t",
					before.Generation, before.Hash(), after.Generation, after.Hash(), tc.sameSnapshot)
			}
			oldResult := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: "success"}
			if runs := SummaryOf(after, tc.sameSnapshot).CheckRunsByApp; !slices.Contains(runs, oldResult) {
				t.Fatalf("per-App rows after displacement = %+v, want the marked run 3", runs)
			}
			displaced := after
			older.AppID, older.Conclusion, older.ObservedAt = "", "failure", "2026-11-22T00:06:00Z"
			recordVerificationWriterRuns(t, writer, older)
			after, _ = recordRunsStored(t, store)
			if after.Hash() != displaced.Hash() {
				t.Fatalf("updating the displaced marked run changed the snapshot")
			}
			oldResult.Conclusion = "failure"
			for _, state := range []State{after, MergeStates(before, after), MergeStates(after, before)} {
				if runs := SummaryOf(state, tc.sameSnapshot).CheckRunsByApp; !slices.Contains(runs, oldResult) {
					t.Errorf("per-App rows = %+v, want the displaced App's run 3 updated to failure", runs)
				}
			}
		})
	}
}

func TestARecordOfAMarkedVerificationRunAloneCarriesNothing(t *testing.T) {
	for _, row := range []struct {
		name    string
		apps    []string
		run     contracts.CIObservation
		carried bool
	}{
		{"marked verification", []string{windowApp}, verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp), false},
		{"ordinary verification", nil, verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp), true},
		{"ordinary CI", []string{windowApp}, recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			store := openStore(t, conn, WithVerificationApps(row.apps))
			writer := dispatchWriter(t, conn)
			if err := store.Record(t.Context(), row.run); err != nil {
				t.Fatal(err)
			}
			st, _ := recordRunsStored(t, store)
			if !st.Webhook || len(st.Checks) != 1 || uint64(st.Checks[row.run.CheckName].CheckRunID) != row.run.CheckRunID {
				t.Fatalf("the listener did not write the webhook record: %+v", st)
			}
			carriage, err := writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			if err != nil || carriage.Carried != row.carried {
				t.Errorf("CarriesHead = %+v (%v), want Carried=%v", carriage, err, row.carried)
			}
			got, err := writer.ReadHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			if err != nil || got.Carried != row.carried {
				t.Errorf("ReadHead = %+v (%v), want Carried=%v", got, err, row.carried)
			}
		})
	}
}

func TestAMarkedRunIsOrdinaryCIOnceTheAppIsUnset(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	configured := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerify(true), WithVerificationApps([]string{windowApp}))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	run := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)
	for _, observation := range []contracts.CIObservation{ciOK, run} {
		if err := configured.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	waitCacheChecks(t, configured, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
	h := &windowHead{s: configured, writer: dispatchWriter(t, conn), z: testSummarizer(configured, 0), pub: &recPub{}, fake: fake}
	h.pass()
	h.answer(t, asked(t, h.z), ciOK, run)
	h.pass()
	if h.pub.count() != 1 || h.settlement(t).Failed.Count != 0 {
		t.Fatal("configured listener did not settle once without the marked failure")
	}
	before, _ := recordRunsStored(t, configured)
	if before.SettledHash != before.Hash() {
		t.Fatal("the original settlement was not verified")
	}
	configured.StopWatch()

	restart := func(apps []string) Summary {
		store := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerify(true), WithVerificationApps(apps))
		defer store.StopWatch()
		if err := store.RearmMarkReads(t.Context()); err != nil {
			t.Fatal(err)
		}
		h := &windowHead{s: store, z: testSummarizer(store, 0), pub: &recPub{}, fake: fake}
		h.pass()
		if h.pub.count() > 1 {
			t.Fatalf("restart published %d settlements, want at most one", h.pub.count())
		}
		after, _ := recordRunsStored(t, store)
		if after.Hash() != before.Hash() || after.SettledHash != before.SettledHash || after.Checks[verificationName] != before.Checks[verificationName] {
			t.Fatal("restart changed the verified snapshot or the stored run")
		}
		if revision, held := heldRequest(t, store); held {
			t.Fatalf("restart requested another verification at revision %d", revision)
		}
		if h.pub.count() == 0 {
			return Summary{}
		}
		return h.settlement(t)
	}
	rolledBack := restart(nil)
	if rolledBack.Snapshot != before.Hash() || !slices.Equal(rolledBack.Failed.Checks, []string{verificationName}) ||
		len(rolledBack.FailingChecks) != 1 || rolledBack.FailingChecks[0].Name != verificationName {
		t.Fatalf("rollback settlement = %+v, want unchanged snapshot and ordinary CI failure", rolledBack)
	}
	if again := restart(nil); again.Snapshot != "" {
		t.Fatal("second start with the same setting republished the settlement")
	}
	restored := restart([]string{windowApp})
	if restored.Snapshot != before.Hash() || restored.Failed.Count != 0 {
		t.Fatalf("re-enabling the setting did not settle with the mark: %+v", restored)
	}
}

func TestAnUnfinishedMarkedRunHoldsNoSettlementOnceTheAppIsUnset(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	first := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerificationApps([]string{windowApp}))
	for _, observation := range []contracts.CIObservation{
		recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"),
		verificationObservation(2, "in_progress", "", "2026-11-22T00:06:00Z", windowApp),
	} {
		if err := first.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := recordRunsStored(t, first)
	if !before.Checks[verificationName].Verification {
		t.Fatal("configured listener did not store the mark")
	}
	first.StopWatch()

	store := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := &windowHead{s: store, z: testSummarizer(store, 0), pub: &recPub{}, fake: fake}
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("the unfinished marked run held settlement after restart: got %d publications", h.pub.count())
	}
	got := h.settlement(t)
	if got.Running.Count != 0 || got.Queued.Count != 0 || got.Failed.Count != 0 ||
		!slices.Equal(got.Passed.Checks, []string{"ci-ok"}) ||
		!slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 2, AppID: 5341305}) {
		t.Fatalf("rollback settlement = %+v, want the unfinished run only in check_runs", got)
	}
}

func TestAnUnsettledMarkedRunEndsAtANewerGenerationAfterTheAppIsUnset(t *testing.T) {
	for _, row := range []struct {
		name          string
		reconcile     bool
		writerAppList []string
	}{
		{name: "listener_unset_first"},
		{name: "dispatch_unset_first", writerAppList: []string{windowApp}},
		{name: "unset_dispatch_recovers", reconcile: true},
		{name: "configured_dispatch_recovers", reconcile: true, writerAppList: []string{windowApp}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			first := openStore(t, conn, WithVerificationApps([]string{windowApp}))
			ci := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
			running := verificationObservation(2, "in_progress", "", "2026-11-22T00:06:00Z", windowApp)
			for _, run := range []contracts.CIObservation{ci, running} {
				if err := first.Record(t.Context(), run); err != nil {
					t.Fatal(err)
				}
			}
			first.StopWatch()
			store := openStore(t, conn, WithVerificationApps(row.writerAppList))
			writer := dispatchWriter(t, conn, WithWriterVerificationApps(row.writerAppList))
			read := func() State {
				st, _ := recordRunsStored(t, store)
				return st
			}
			before := read()
			if before.SettledEmitted || !before.Checks[verificationName].Verification {
				t.Fatalf("baseline must be unsettled and marked: %+v", before)
			}
			write := func(run contracts.CIObservation) {
				t.Helper()
				var err error
				if !row.reconcile {
					err = store.Record(t.Context(), run)
				} else {
					_, err = writer.RecordRuns(t.Context(), []contracts.CIObservation{run})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			failure := verificationObservation(2, "completed", "failure", "2026-11-22T00:07:00Z", windowApp)
			write(failure)
			after := read()
			if after.Generation <= before.Generation || after.Hash() != before.Hash() ||
				!slices.Equal(SummaryOf(after, false).Failed.Checks, []string{verificationName}) {
				t.Fatalf("completed marked run: generation %d → %d, want a newer generation with the same hash and an ordinary CI failure", before.Generation, after.Generation)
			}
			if got := SummaryOf(after, true).Failed.Count; got != 0 {
				t.Fatalf("configured reader counted the marked failure: %d failures", got)
			}
			write(failure)
			write(running)
			write(verificationObservation(2, "completed", "success", "2026-11-22T00:06:00Z", windowApp))
			if replay := read(); replay.Generation != after.Generation || replay.Checks[verificationName] != after.Checks[verificationName] {
				t.Fatalf("a stale or duplicate observation changed the newer conclusion: %+v", replay.Checks[verificationName])
			}
		})
	}
}

func TestTheSettlementLineNamesItsRunsInNoGroup(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", windowApp)
	h.observe(t, run)
	h.answer(t, h.request, h.ciOK, h.window, run)
	publish := func(h *windowHead, group string, want []any) {
		t.Helper()
		h.z.pass(t.Context(), h.pub, logging.NewWithWriter("listener", h.logs), h.fake.Now().UnixMilli())
		line, found := logtest.LineWhere(logtest.JSONLines(t, h.logs.String()), func(line map[string]any) bool {
			return line["msg"] == "checks settlement published"
		})
		names, ok := line["in_no_group"].([]any)
		if !found || !ok || !slices.Equal(names, want) || line["dispatch_verification_group"] != group {
			t.Fatalf("settlement log = %+v, want in_no_group %v and dispatch_verification_group %s", line, want, group)
		}
	}
	publish(h, "none", []any{verificationName})
	h.s.StopWatch()

	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	store := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ordinary := &windowHead{s: store, z: testSummarizer(store, 0), pub: &recPub{}, fake: fake, logs: &logtest.Buffer{}}
	if err := store.RearmMarkReads(t.Context()); err != nil {
		t.Fatal(err)
	}
	publish(ordinary, "failed", []any{})
}

func claimVerificationHead(t *testing.T, options ...Option) *windowHead {
	t.Helper()
	h := claimWindowHead(t, windowApp, options...)
	h.window = windowRun(2, "success", "2026-11-22T00:07:00Z", windowApp)
	if err := h.s.Record(t.Context(), h.window); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks[h.window.CheckName].Conclusion == "success" }, h.s)
	return h
}

func TestADispatchVerificationRunOfItsAppIsMarked(t *testing.T) {
	for _, app := range []string{windowApp, botApp} {
		t.Run(app, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, botApp}))
			run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", app)
			h.observe(t, run)
			h.answer(t, h.request, h.ciOK, h.window, run)
			if wire := storedChecksWire(t, h.s)[verificationName]; wire["verification"] != true {
				t.Fatalf("stored check = %v, want verification true after the reconciliation write", wire)
			}
			if err := h.s.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			var count int
			for _, line := range logtest.JSONLines(t, h.logs.String()) {
				if line["msg"] != "dispatch verification run marked" {
					continue
				}
				count++
				if line["owner"] != recordRunsOwner || line["repo"] != recordRunsRepo || line["number"] != recordRunsNumber ||
					line["sha"] != recordRunsSHA || line["check_run_id"] != float64(run.CheckRunID) {
					t.Fatalf("mark log does not identify the run: %v", line)
				}
			}
			if count != 1 {
				t.Fatalf("mark log count = %d, want 1", count)
			}
		})
	}
}

func TestADispatchVerificationRunOfAnotherAppIsDropped(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	for range 2 {
		if err := h.s.Record(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
	}
	stored, _ := recordRunsStored(t, h.s)
	if _, ok := stored.Checks[verificationName]; ok {
		t.Fatalf("stored another App's Dispatch verification: %+v", stored.Checks[verificationName])
	}
	h.requireClaimStands(t, h.claimed, h.request, "the foreign run")
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	if got := h.settlement(t); got.Failed.Count != 0 || len(got.FailingChecks) != 0 || slices.ContainsFunc(got.CheckRuns, func(run CheckRunRef) bool { return run.Name == verificationName }) {
		t.Fatalf("foreign run leaked into the settlement: %+v", got)
	}
	var count int
	for _, line := range logtest.JSONLines(t, h.logs.String()) {
		if line["msg"] == "dispatch verification run of another app dropped" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("drop log count = %d, want 1 for the same run id", count)
	}
}

func TestDroppedVerificationLogRemembersOnlyRecentRuns(t *testing.T) {
	var store Store
	for id := uint64(1); id <= verificationDropLogCapacity+1; id++ {
		if !store.rememberForeignVerification(id) {
			t.Fatalf("first sighting of run %d was suppressed", id)
		}
	}
	if store.rememberForeignVerification(verificationDropLogCapacity + 1) {
		t.Fatal("a duplicate of the latest run should not log again")
	}
	if !store.rememberForeignVerification(1) {
		t.Fatal("the oldest run should have been evicted")
	}
}

func TestTheReconcileWriterDropsAVerificationRunOfAnotherApp(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp}))
	ci := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	recordVerificationWriterRuns(t, writer, ci, foreign)
	st, _ := recordRunsStored(t, store)
	if _, held := st.Checks[verificationName]; held || st.Checks["ci-ok"].CheckRunID != 1 {
		t.Fatalf("recovered checks = %+v, want ci-ok and no verification run from the other App", st.Checks)
	}
}

func TestTheReconcileWriterMarksANewVerificationRunOfItsApp(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp, botApp}))
	ci := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	trusted := verificationObservation(3, "completed", "failure", "2026-11-22T00:07:00Z", botApp)
	recordVerificationWriterRuns(t, writer, ci, trusted)
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; !got.Verification || uint64(got.CheckRunID) != trusted.CheckRunID {
		t.Fatalf("recovered verification = %+v, want the marked trusted run", got)
	}
	if got := SummaryOf(st, true); !SettlementReady(st) || got.Failed.Count != 0 || !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341240}) {
		t.Fatalf("recovered head cannot settle with only ci-ok grouped: %+v", got)
	}
}

func TestTheReconcileWriterKeepsTheMarkOnASameIDWrite(t *testing.T) {
	for _, row := range []struct {
		name                     string
		listenerApps, writerApps []string
		marked                   bool
	}{
		{name: "configured writer", listenerApps: []string{windowApp}, writerApps: []string{windowApp}, marked: true},
		{name: "unconfigured writer", listenerApps: []string{windowApp}, marked: true},
		{name: "previously unmarked", writerApps: []string{windowApp}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			store := openStore(t, conn, WithVerificationApps(row.listenerApps))
			writer := dispatchWriter(t, conn, WithWriterVerificationApps(row.writerApps))
			run := verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
			if err := store.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			run.Conclusion = "failure"
			recordVerificationWriterRuns(t, writer, run)
			st, _ := recordRunsStored(t, store)
			if got := st.Checks[verificationName]; got.Verification != row.marked || got.Conclusion != "failure" || got.CheckRunID != 3 {
				t.Fatalf("updated check = %+v, want run 3 with conclusion failure and mark %v", got, row.marked)
			}
		})
	}
}

func TestTheReconcileWriterFirstMarksNoOtherCheck(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp}))
	legacy := windowRun(1, "failure", "2026-11-22T00:07:00Z", windowApp)
	order := windowRun(2, "failure", "2026-11-22T00:07:00Z", windowApp)
	order.CheckName = "Legion merge order"
	bot := botRun(3, "failure", "2026-11-22T00:07:00Z", windowApp)
	recordVerificationWriterRuns(t, writer, legacy, order, bot)
	st, _ := recordRunsStored(t, store)
	for _, run := range []contracts.CIObservation{legacy, order, bot} {
		got := st.Checks[run.CheckName]
		if uint64(got.CheckRunID) != run.CheckRunID || got.MergeWindow || got.MergeBot || got.Verification {
			t.Errorf("%s = %+v, want the ordinary run %d", run.CheckName, got, run.CheckRunID)
		}
	}
}

func TestTheReconcileWriterWithNoAppKeepsTodaysBehaviour(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	run := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	recordVerificationWriterRuns(t, writer, run)
	st, _ := recordRunsStored(t, store)
	if got := SummaryOf(st, false).Failed; got.Count != 1 || !slices.Equal(got.Checks, []string{verificationName}) {
		t.Fatalf("without configured Apps, failed checks = %+v, want Dispatch verification", got)
	}
	before := st.Checks[verificationName]
	if before.Verification || before.VerificationUpdatedAt == 0 {
		t.Fatalf("unmarked completion = %+v, want the ordinary result with an update time", before)
	}
	// Turning the setting back on must not write a duplicate or forget the order of this run.
	restored := dispatchWriter(t, conn, WithWriterVerificationApps([]string{foreignApp}))
	if changed, err := restored.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || changed {
		t.Fatalf("replaying the same unmarked run after restoring its App: changed=%t, err=%v", changed, err)
	}
}

func TestAnUndatedFailureReplacesAnUnmarkedVerificationPass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		apps   []string
		legacy bool
	}{
		{"unset", nil, false},
		{"restored", []string{windowApp}, false},
		{"restored_legacy", []string{windowApp}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			store := openStore(t, conn)
			run := verificationObservation(3, "completed", "success", "2026-11-22T00:10:00Z", windowApp)
			ordinary := run
			ordinary.CheckName = "lint"
			ordinary.CheckRunID = 4
			for _, observation := range []contracts.CIObservation{run, ordinary} {
				if err := store.Record(t.Context(), observation); err != nil {
					t.Fatal(err)
				}
			}
			if tc.legacy {
				if _, err := store.update(t.Context(), run.Owner, run.Repo, run.Number, run.SHA, "", func(st *State) bool {
					check := st.Checks[verificationName]
					check.VerificationUpdatedAt = 0
					st.Checks[verificationName] = check
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := recordRunsStored(t, store)
			writer := dispatchWriter(t, conn, WithWriterVerificationApps(tc.apps))
			run.Conclusion, run.ObservedAt = "failure", ""
			ordinary.Conclusion, ordinary.ObservedAt = "failure", ""
			if _, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{run, ordinary}); err != nil {
				t.Fatal(err)
			}
			after, _ := recordRunsStored(t, store)
			got := after.Checks[verificationName]
			if got.CheckRunID != 3 || got.Verification || got.Conclusion != "failure" || got.ObservedAt != "" ||
				got.VerificationUpdatedAt <= before.Checks[verificationName].VerificationUpdatedAt {
				t.Fatalf("undated unmarked failure was not stored as the new verification result: %+v", got)
			}
			for _, marks := range []bool{false, true} {
				if !slices.Contains(SummaryOf(after, marks).Failed.Checks, verificationName) {
					t.Errorf("unmarked result did not count as a CI failure with readMarks=%t", marks)
				}
			}
			if after.Checks["lint"] != before.Checks["lint"] {
				t.Errorf("ordinary CI replaced its dated pass: %+v", after.Checks["lint"])
			}
		})
	}
}

func TestReplayingAnUnstampedVerificationRunDoesNotRearmCI(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerify(true))
	run := verificationObservation(2, "completed", "success", "2026-11-22T00:06:00Z", windowApp)
	for _, observation := range []contracts.CIObservation{
		recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"), run,
	} {
		if err := store.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	// The previous release persisted ordinary runs without an update stamp.
	if _, err := store.update(t.Context(), run.Owner, run.Repo, run.Number, run.SHA, "", func(st *State) bool {
		check := st.Checks[verificationName]
		check.VerificationUpdatedAt = 0
		st.Checks[verificationName] = check
		st.SettledEmitted, st.SettledHash = true, st.Hash()
		return true
	}); err != nil {
		t.Fatal(err)
	}
	before, revision := recordRunsStored(t, store)
	if before.SettledHash == "" || !before.SettledEmitted {
		t.Fatalf("want a settled snapshot before replay: %+v", before)
	}
	if err := store.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	after, written := recordRunsStored(t, store)
	if written != revision || !after.SettledEmitted || after.Generation != before.Generation ||
		after.SettledHash != before.SettledHash || after.Checks[verificationName].VerificationUpdatedAt != 0 {
		t.Fatalf("unchanged legacy run re-armed CI: revision %d→%d, generation %d→%d, settled=%t, stamp=%d",
			revision, written, before.Generation, after.Generation, after.SettledEmitted, after.Checks[verificationName].VerificationUpdatedAt)
	}
	run.Conclusion = "failure"
	if err := store.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	after, _ = recordRunsStored(t, store)
	if got := after.Checks[verificationName]; got.Conclusion != "failure" || got.Verification || got.VerificationUpdatedAt == 0 {
		t.Fatalf("changed ordinary result = %+v, want a failure with its first order stamp", got)
	}
}

func recordVerificationWriterRuns(t *testing.T, writer *Writer, runs ...contracts.CIObservation) {
	t.Helper()
	if changed, err := writer.RecordRuns(t.Context(), runs); err != nil || !changed {
		t.Fatalf("record runs: changed %v, error %v", changed, err)
	}
}

func TestALegionMergeOrderRunOfTheWindowsAppIsMarked(t *testing.T) {
	for _, name := range []string{"merge-window", "Legion merge order"} {
		t.Run(name, func(t *testing.T) {
			h := claimVerificationHead(t)
			h.answer(t, h.request, h.ciOK, h.window)
			h.pass()
			run := windowRun(3, "failure", "2026-11-22T00:08:00Z", windowApp)
			run.CheckName, run.Status, run.Conclusion = name, "in_progress", ""
			h.observe(t, run)
			stored, _ := recordRunsStored(t, h.s)
			check := stored.Checks[name]
			if !check.MergeWindow || stored.Hash() != h.claimed.Hash() {
				t.Fatalf("new window run = %+v under hash %q, want marked with hash %q", check, stored.Hash(), h.claimed.Hash())
			}
			if terminal(stored) || !waitsOnAnEnd(stored) {
				t.Fatalf("the in-progress %s run must hold settlement like the legacy window run", name)
			}
			if !hasCheckRunID(State{Checks: map[string]Check{name: check}}) {
				t.Fatalf("the %s run ID was lost", name)
			}
			h.pass()
			if got := h.pub.count(); got != 1 {
				t.Fatalf("settlements = %d while window run is in progress, want still 1", got)
			}
			run.Status, run.Conclusion = "completed", "failure"
			if err := h.s.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			waitHeadCached(t, func(st State) bool { return st.Checks[name].Conclusion == "failure" }, h.s)
			h.pass()
			if got := h.pub.count(); got != 2 {
				t.Fatalf("settlements = %d, want 2 after the window run completes", got)
			}
			got := h.settlement(t)
			if !slices.Equal(got.Failed.Checks, []string{name}) || len(got.FailingChecks) != 1 || got.FailingChecks[0].Name != name ||
				!slices.Contains(got.CheckRuns, CheckRunRef{Name: name, ID: run.CheckRunID, Conclusion: "failure", AppID: 5341305}) {
				t.Fatalf("the window's hold should be visible in the failed group and as a run: %+v", got)
			}
			if summary := h.pub.last().PayloadSummary; !strings.Contains(summary, "failing: "+name) {
				t.Fatalf("settlement notice = %q, want %s in the failing checks", summary, name)
			}
			if revision, held := heldRequest(t, h.s); held {
				t.Fatalf("window check wrote a verify request at %d, want none", revision)
			}
		})
	}
}

func TestAMarkedVerificationRunLeavesTheSnapshotAlone(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "in_progress", "", "2026-11-22T00:08:00Z", windowApp)
	h.observe(t, run)
	stored, _ := recordRunsStored(t, h.s)
	if after, before := stored.Hash(), h.claimed.Hash(); after != before {
		t.Fatalf("snapshot after verification run = %q, want unchanged %q", after, before)
	}
	h.requireClaimStands(t, h.claimed, h.request, "a running verification check")
	h.answer(t, h.request, h.ciOK, h.window, run)
	h.pass()
	if got := h.pub.count(); got != 1 {
		t.Fatalf("settlements with the verification run still running = %d, want 1", got)
	}
}

func TestAMarkedVerificationFailureIsInNoGroup(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", windowApp)
	h.observe(t, run)
	stored, _ := recordRunsStored(t, h.s)
	got := SummaryOf(stored, true)
	if !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341305}) {
		t.Fatalf("check runs = %+v, want the failed verification run visible", got.CheckRuns)
	}
	if got.Failed.Count != 0 || len(got.FailingChecks) != 0 {
		t.Fatalf("verification failure entered a failed group: %+v, %+v", got.Failed, got.FailingChecks)
	}
	if got.Passed.Count != 2 || !slices.Equal(got.Passed.Checks, []string{"ci-ok", "merge-window"}) || got.Running.Count+got.Queued.Count+got.Cancelled.Count+got.Skipped.Count != 0 {
		t.Fatalf("only ci-ok and the legacy window run should be grouped: %+v", got)
	}
}

func TestAMarkedVerificationRunSettlesASettledHeadAgain(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	settled, _ := recordRunsStored(t, h.s)
	h.observe(t, verificationObservation(3, "completed", "success", "2026-11-22T00:08:00Z", windowApp))
	requireVerificationResettlement(t, h, settled, "success")
}

func TestAConclusionUpdateOfAMarkedVerificationRunSettlesAgain(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
	h.observe(t, run)
	h.answer(t, h.request, h.ciOK, h.window, run)
	h.pass()
	settled, _ := recordRunsStored(t, h.s)
	// GitHub can keep completed_at when a completed check run's conclusion is patched.
	run.Conclusion = "failure"
	if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks[verificationName].Conclusion == "failure" }, h.s)
	requireVerificationResettlement(t, h, settled, "failure")
	if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("duplicate conclusion published %d settlements, want still 2", got)
	}
}

func TestAMarkedPassWaitsForTheClaimGenerationToAdvance(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
	run := verificationObservation(3, "completed", "failure", "", windowApp)
	other := verificationObservation(9, "completed", "success", "2026-11-22T00:09:00Z", foreignApp)
	h.observe(t, run)
	before, _ := recordRunsStored(t, h.s)
	run.Conclusion, run.ObservedAt = "success", "2026-11-22T00:10:00Z"
	h.observe(t, run)
	pending, _ := recordRunsStored(t, h.s)
	if pending.Generation != before.Generation || pending.Claim == nil {
		t.Fatalf("pass replaced the original claim: generation %d, claim %+v", pending.Generation, pending.Claim)
	}
	for _, readMarks := range []bool{false, true} {
		summary := SummaryOf(pending, readMarks)
		ref := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: "failure"}
		if !slices.Contains(summary.CheckRuns, ref) || slices.Contains(summary.Passed.Checks, verificationName) ||
			slices.Contains(summary.Failed.Checks, verificationName) == readMarks ||
			summary.VerificationUpdates[3].ObservedAt != before.Checks[verificationName].ObservedAt ||
			summary.VerificationUpdates[3].UpdatedAt != before.Checks[verificationName].VerificationUpdatedAt {
			t.Fatalf("pending pass did not keep the prior failure and its ordering: %+v", summary)
		}
	}
	h.observe(t, other)
	pending, _ = recordRunsStored(t, h.s)
	checkConclusion := func(summary Summary, want string) {
		t.Helper()
		ref := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: want}
		if !slices.Contains(summary.CheckRunsByApp, ref) {
			t.Fatalf("App results = %+v, want %+v", summary.CheckRunsByApp, ref)
		}
	}
	checkConclusion(SummaryOf(pending, true), "failure")
	checkConclusion(SummaryOf(pending, false), "failure")
	h.answer(t, h.request, h.ciOK, h.window, run, other)
	h.pub.onPublish = func(contracts.Envelope) {
		h.pub.onPublish = nil
		during, _ := recordRunsStored(t, h.s)
		if during.Claim == nil || during.Generation != before.Generation {
			t.Fatalf("publisher no longer holds the original generation: %+v", during)
		}
		checkConclusion(h.settlement(t), "failure")
		checkConclusion(SummaryOf(during, true), "failure")
	}
	h.pass()
	checkConclusion(h.settlement(t), "failure")
	next, _ := recordRunsStored(t, h.s)
	waitHeadCached(t, func(st State) bool { return st.Generation == next.Generation }, h.s)
	h.pass()
	after := h.settlement(t)
	if h.pub.count() != 2 || after.Generation <= before.Generation || after.Snapshot != before.Hash() {
		t.Fatalf("want publication at the next generation on the original snapshot: %+v", after)
	}
	checkConclusion(after, "success")
	if revision, held := heldRequest(t, h.s); held {
		t.Fatalf("a second verification request was written at revision %d", revision)
	}
}

func TestANewerTimeOfAMarkedVerificationRunRepublishes(t *testing.T) {
	for _, location := range []string{"primary", "secondary"} {
		t.Run(location, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
			failure := verificationObservation(3, "completed", "failure", "2026-11-22T00:10:00Z", windowApp)
			h.observe(t, failure)
			runs := []contracts.CIObservation{h.ciOK, h.window, failure}
			if location == "secondary" {
				newer := verificationObservation(9, "completed", "success", "2026-11-22T00:20:00Z", foreignApp)
				h.observe(t, newer)
				runs = append(runs, newer)
			}
			h.answer(t, h.request, runs...)
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("settlements = %d, want the first verified settlement", h.pub.count())
			}
			first := h.settlement(t)
			original := first.VerificationUpdates[failure.CheckRunID]
			if original.Repo != recordRunsOwner+"/"+recordRunsRepo || original.Generation != first.Generation ||
				original.ObservedAt != failure.ObservedAt || original.UpdatedAt == 0 {
				t.Fatalf("initial ordering data = %+v, want the published record and GitHub time", original)
			}
			failure.ObservedAt = "2026-11-22T00:30:00Z"
			if err := h.s.Record(t.Context(), failure); err != nil {
				t.Fatal(err)
			}
			updated, _ := recordRunsStored(t, h.s)
			if updated.SettledEmitted || updated.Generation <= first.Generation || updated.SettledHash != first.Snapshot {
				t.Fatalf("new GitHub time did not re-arm the verified snapshot: settled=%v generation=%d hash=%q",
					updated.SettledEmitted, updated.Generation, updated.SettledHash)
			}
			waitHeadCached(t, func(st State) bool { return st.Generation == updated.Generation }, h.s)
			h.pass()
			if rev, requested := heldRequest(t, h.s); requested || h.pub.count() != 2 {
				t.Fatalf("request %d present=%v, settlements=%d; want no request and two settlements", rev, requested, h.pub.count())
			}
			last := h.settlement(t)
			order := last.VerificationUpdates[failure.CheckRunID]
			if order.Repo != original.Repo || order.Generation != last.Generation || order.Generation <= original.Generation ||
				order.ObservedAt != failure.ObservedAt || order.UpdatedAt <= original.UpdatedAt || last.Snapshot != first.Snapshot {
				t.Fatalf("second settlement's order = %+v; want the new GitHub time and generation on the original snapshot", order)
			}
			// A repeated observation, an alternative text for the same instant, and a stale time are not news.
			for _, at := range []string{failure.ObservedAt, "2026-11-22T01:30:00+01:00", "2026-11-22T00:10:00Z"} {
				failure.ObservedAt = at
				if err := h.s.Record(t.Context(), failure); err != nil {
					t.Fatal(err)
				}
				st, _ := recordRunsStored(t, h.s)
				if st.Generation != last.Generation || !st.SettledEmitted {
					t.Fatalf("timestamp %s re-armed the published result: generation=%d, settled=%v", at, st.Generation, st.SettledEmitted)
				}
			}
			h.pass()
			if h.pub.count() != 2 {
				t.Fatalf("settlements = %d, want no third publication", h.pub.count())
			}
		})
	}
}

func TestAnUndatedMarkedFailureReplacesADatedPass(t *testing.T) {
	for _, location := range []string{"primary", "secondary"} {
		t.Run(location, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
			run := verificationObservation(3, "completed", "success", "2026-11-22T00:10:00Z", windowApp)
			h.observe(t, run)
			runs := []contracts.CIObservation{h.ciOK, h.window, run}
			if location == "secondary" {
				other := verificationObservation(9, "completed", "success", "2026-11-22T00:20:00Z", foreignApp)
				h.observe(t, other)
				runs = append(runs, other)
			}
			h.answer(t, h.request, runs...)
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("settlements = %d, want the first verified settlement", h.pub.count())
			}
			before, revision := recordRunsStored(t, h.s)
			next := run
			next.ObservedAt, next.Conclusion = "", "neutral"
			if err := h.s.Record(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			if _, written := recordRunsStored(t, h.s); written != revision {
				t.Fatalf("undated pass-equivalent observation rewrote the dated pass")
			}
			next.Conclusion = "failure"
			if err := h.s.Record(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			after, _ := recordRunsStored(t, h.s)
			got := after.Checks[verificationName].appRun()
			if location == "secondary" {
				got = after.ChecksByApp[verificationName][windowApp]
			}
			if got.CheckRunID != 3 || !got.Verification || got.Conclusion != "failure" || got.ObservedAt != "" ||
				after.Generation <= before.Generation || after.SettledEmitted || after.SettledHash != before.SettledHash {
				t.Fatalf("undated marked failure was not retained on the verified snapshot: run=%+v, generation=%d", got, after.Generation)
			}
			waitHeadCached(t, func(st State) bool { return st.Generation == after.Generation }, h.s)
			h.pass()
			summary := h.settlement(t)
			want := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: "failure"}
			if h.pub.count() != 2 || !slices.Contains(append(summary.CheckRuns, summary.CheckRunsByApp...), want) {
				t.Fatalf("want a second settlement with the undated failure, got %d: %+v", h.pub.count(), summary)
			}
			if rev, requested := heldRequest(t, h.s); requested {
				t.Fatalf("wrote a second verification request at revision %d", rev)
			}
		})
	}
}

func TestAnUndatedMarkedFailureIsVisibleBeforeTheClaimAdvances(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "success", "2026-11-22T00:10:00Z", windowApp)
	h.observe(t, run)
	before, _ := recordRunsStored(t, h.s)
	// Do not advance the clock: the second committed write must still get a larger stamp.
	run.Conclusion, run.ObservedAt = "failure", ""
	h.observe(t, run)
	failed, revision := recordRunsStored(t, h.s)
	stamp := failed.Checks[verificationName].VerificationUpdatedAt
	if failed.Claim == nil || failed.Generation != before.Generation ||
		stamp != before.Checks[verificationName].VerificationUpdatedAt+1 {
		t.Fatalf("same-generation failure did not advance its stamp by one: before=%+v, after=%+v", before, failed)
	}
	h.observe(t, run)
	if _, replayRevision := recordRunsStored(t, h.s); replayRevision != revision {
		t.Fatalf("duplicate failure changed record revision from %d to %d", revision, replayRevision)
	}
	for _, copies := range [][2]State{{before, failed}, {failed, before}} {
		if got := MergeStates(copies[:]...).Checks[verificationName]; verificationMayPass(got.Conclusion) || got.VerificationUpdatedAt != stamp {
			t.Fatalf("same-generation fold did not keep the failure's stamp: %+v", got)
		}
	}
	h.answer(t, h.request, h.ciOK, h.window, run)
	h.pass()
	next, _ := recordRunsStored(t, h.s)
	check := func(generation uint64) {
		t.Helper()
		summary := h.settlement(t)
		ref := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: "failure"}
		if summary.Generation != generation || summary.VerificationUpdates[3].UpdatedAt != stamp ||
			!slices.Contains(summary.CheckRuns, ref) {
			t.Fatalf("want failure with the same stamp at generation %d: %+v", generation, summary)
		}
	}
	check(before.Generation)
	if next.Generation <= before.Generation {
		t.Fatalf("the first publication did not re-arm: %+v", next)
	}
	waitHeadCached(t, func(st State) bool { return st.Generation == next.Generation }, h.s)
	h.pass()
	check(next.Generation)
	if rev, held := heldRequest(t, h.s); held || h.pub.count() != 2 {
		t.Fatalf("verification request %d present=%v, got %d settlements", rev, held, h.pub.count())
	}
}

func TestASecondaryMarkedVerificationRunRepublishesWithoutAnotherRequest(t *testing.T) {
	for _, timing := range []string{"after_settlement", "during_publication"} {
		t.Run(timing, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
			older := verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
			newer := verificationObservation(9, "completed", "success", "2026-11-22T00:08:00Z", foreignApp)
			h.observe(t, older)
			h.observe(t, newer)
			h.answer(t, h.request, h.ciOK, h.window, older, newer)
			failed := older
			failed.Conclusion = "failure"
			if timing == "during_publication" {
				// A different run ID does not set the current claim's same-ID change flag.
				// After choosing its first payload, the publisher must notice the new App run.
				failed.CheckRunID = 4
				h.pub.onPublish = func(contracts.Envelope) {
					h.pub.onPublish = nil
					if err := h.s.Record(t.Context(), failed); err != nil {
						t.Fatal(err)
					}
					current, _ := recordRunsStored(t, h.s)
					if current.Claim == nil || current.Claim.VerificationChanged || current.Generation != h.claimed.Generation {
						t.Fatalf("secondary run must leave the current claim unchanged: %+v", current.Claim)
					}
				}
			}
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("settlements = %d, want the first verified settlement", h.pub.count())
			}
			first := h.settlement(t)
			before := CheckRunRef{Name: verificationName, ID: 3, Conclusion: "success", AppID: 5341305}
			if !slices.Contains(first.CheckRunsByApp, before) {
				t.Fatalf("first settlement did not show the earlier success: %+v", first.CheckRunsByApp)
			}
			if timing == "after_settlement" {
				if err := h.s.Record(t.Context(), failed); err != nil {
					t.Fatal(err)
				}
			}
			armed, _ := recordRunsStored(t, h.s)
			if armed.SettledEmitted || armed.Generation <= first.Generation || armed.SettledHash != first.Snapshot {
				t.Fatalf("secondary verification did not re-arm on the verified snapshot: settled=%v generation=%d verified=%q",
					armed.SettledEmitted, armed.Generation, armed.SettledHash)
			}
			waitHeadCached(t, func(st State) bool { return st.Generation == armed.Generation }, h.s)
			h.pass()
			if revision, held := heldRequest(t, h.s); held || h.pub.count() != 2 {
				t.Fatalf("request %d present=%v, settlements=%d; want no request and two settlements", revision, held, h.pub.count())
			}
			after := h.settlement(t)
			want := CheckRunRef{Name: verificationName, ID: failed.CheckRunID, Conclusion: "failure", AppID: 5341305}
			if after.Generation != armed.Generation || after.Snapshot != first.Snapshot || after.Failed.Count != 0 ||
				!slices.Contains(after.CheckRunsByApp, want) {
				t.Fatalf("second settlement did not carry the secondary failure without changing CI: %+v", after)
			}
		})
	}
}

func TestAMarkedConclusionChangeKeepsTheClaimAndResettles(t *testing.T) {
	checkMarkedCompletionUnderClaim(t, false)
}

func TestTheVerifyAnswerThatRecordsAMarkedCompletionPublishesWithoutASecondRequest(t *testing.T) {
	checkMarkedCompletionUnderClaim(t, true)
}

func checkMarkedCompletionUnderClaim(t *testing.T, verifyAnswerWritesRun bool) {
	t.Helper()
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "in_progress", "", "2026-11-22T00:07:00Z", windowApp)
	h.observe(t, run)
	h.requireClaimStands(t, h.claimed, h.request, "the unfinished marked run")

	run.Status, run.Conclusion = "completed", "failure"
	if verifyAnswerWritesRun {
		changed, err := h.writer.RecordRuns(t.Context(), []contracts.CIObservation{h.ciOK, h.window, run})
		if err != nil || !changed {
			t.Fatalf("verify read did not write the completion: changed=%t, error=%v", changed, err)
		}
	} else if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks[verificationName].Conclusion == "failure" }, h.s)
	h.pass()
	claim := h.claimed.Claim
	_, held, err := h.s.ClaimStillHeld(verifyRecordKey, claim.Generation, claim.Hash, claim.ID, claim.ClaimedAt, 0, h.fake.Now().UnixMilli(), 0)
	revision, requested := heldRequest(t, h.s)
	if err != nil || !held || !requested || revision != h.request {
		t.Fatalf("original verify claim held = %t (%v), request %d (present %t); want the original claim and request %d", held, err, revision, requested, h.request)
	}
	if h.pub.count() != 0 {
		t.Fatal("the listener settled before Dispatch answered")
	}

	if verifyAnswerWritesRun {
		answer(t, h.writer, h.request, h.s)
	} else {
		h.answer(t, h.request, h.ciOK, h.window, run)
	}
	h.pass()
	if got := h.pub.count(); got != 1 || h.settlement(t).Generation != claim.Generation {
		t.Fatalf("after answer: %d settlements; want one at generation %d", got, claim.Generation)
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("published %d settlements after the next pass, want a second at generation %d", got, claim.Generation+1)
	}
	got := h.settlement(t)
	if got.Generation != claim.Generation+1 || got.Snapshot != claim.Hash ||
		!slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341305}) {
		t.Fatalf("second settlement = %+v; want the concluded run at generation %d on snapshot %s", got, claim.Generation+1, claim.Hash)
	}
	reader := &Reader{bucket: h.s.kv()}
	state, found, err := reader.Head(t.Context(), recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	if err != nil || !found {
		t.Fatalf("read the window's CI record: found=%t, error=%v", found, err)
	}
	window := SummaryOf(state, false)
	if window.Generation != got.Generation || window.Snapshot != got.Snapshot || !slices.Equal(window.Failed.Checks, []string{verificationName}) {
		t.Fatalf("window with no App at the new generation did not see the failure: %+v", window)
	}
	h.pass()
	revision, requested = heldRequest(t, h.s)
	if requested || h.pub.count() != 2 {
		t.Fatalf("after re-settlement: request %d (present %t), settlements %d; want no request and still two settlements", revision, requested, h.pub.count())
	}
}

func requireVerificationResettlement(t *testing.T, h *windowHead, before State, conclusion string) {
	t.Helper()
	if !before.SettledEmitted || before.SettledHash == "" || h.pub.count() != 1 {
		t.Fatalf("head was not verified and settled once: %+v, %d settlements", before, h.pub.count())
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("settlements = %d, want 2 after the verification run", got)
	}
	if revision, held := heldRequest(t, h.s); held {
		t.Fatalf("verification run wrote a verify request at %d, want none", revision)
	}
	after, _ := recordRunsStored(t, h.s)
	if !after.SettledEmitted || after.Generation <= before.Generation || after.SettledHash != before.SettledHash {
		t.Fatalf("verification run moved the verified snapshot: generation %d -> %d, hash %q -> %q", before.Generation, after.Generation, before.SettledHash, after.SettledHash)
	}
	if got := h.settlement(t); !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: conclusion, AppID: 5341305}) || got.Failed.Count != 0 {
		t.Fatalf("new settlement does not show the verification conclusion without CI failure: %+v", got)
	}
}

func TestAnUnmarkedVerificationRunCountsAsAnyRun(t *testing.T) {
	for _, row := range []struct {
		name  string
		apps  []string
		fails []string
	}{
		{"unset", nil, []string{verificationName}},
		{"configured", []string{windowApp}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps(row.apps))
			run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
			if err := h.s.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			stored, _ := recordRunsStored(t, h.s)
			if got := SummaryOf(stored, len(row.apps) != 0).Failed; got.Count != len(row.fails) || !slices.Equal(got.Checks, row.fails) {
				t.Fatalf("failed checks = %+v, want %v", got, row.fails)
			}
		})
	}
}

func TestConfiguredReadersIgnoreVerificationStoredWithoutAnAppList(t *testing.T) {
	for _, tc := range []struct {
		name, status, conclusion string
	}{
		{"running", "in_progress", ""},
		{"failed", "completed", "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			fake := verifyFake()
			unset := openStore(t, conn, WithClock(stampsOn(t, fake)))
			ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
			foreign := verificationObservation(2, tc.status, tc.conclusion, "2026-11-22T00:06:00Z", foreignApp)
			h := &windowHead{s: unset, z: testSummarizer(unset, 0), pub: &recPub{}, fake: fake}
			h.observe(t, ciOK)
			unsetWriter := dispatchWriter(t, conn)
			ciOnly, err := unsetWriter.ReadHeadFromLeader(ciOK.Owner, ciOK.Repo, ciOK.Number, ciOK.SHA)
			if err != nil || !ciOnly.Found {
				t.Fatalf("read the ordinary CI snapshot: found=%t, err=%v", ciOnly.Found, err)
			}
			h.observe(t, foreign)
			stored, _ := recordRunsStored(t, unset)
			ordinary := SummaryOf(stored, false)
			if ordinary.Failed.Count+ordinary.Running.Count != 1 {
				t.Fatalf("unset reader did not count the foreign run as ordinary CI: %+v", ordinary)
			}
			h.pass()
			if (h.pub.count() == 1) != (tc.status == "completed") {
				t.Fatalf("unset listener published %d times for a %s check", h.pub.count(), tc.status)
			}
			unset.StopWatch()

			configured := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerificationApps([]string{windowApp}))
			if err := configured.RearmMarkReads(t.Context()); err != nil {
				t.Fatal(err)
			}
			writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp}))
			read, err := writer.ReadHeadFromLeader(ciOK.Owner, ciOK.Repo, ciOK.Number, ciOK.SHA)
			if err != nil || !read.Found {
				t.Fatalf("read the configured snapshot: found=%t, err=%v", read.Found, err)
			}
			if read.Snapshot() != ciOnly.Snapshot() {
				t.Error("configured snapshot includes a foreign run stored while unset")
			}
			if read.WaitsOnAnEnd() {
				t.Error("configured writer waits for a foreign run stored while unset")
			}
			h = &windowHead{s: configured, z: testSummarizer(configured, 0), pub: &recPub{}, fake: fake}
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("configured listener published %d settlements, want one without the foreign run", h.pub.count())
			}
			got := h.settlement(t)
			if got.Snapshot != ciOnly.state.Hash() || !slices.Equal(got.Passed.Checks, []string{"ci-ok"}) ||
				got.Failed.Count != 0 || got.Running.Count != 0 || len(got.FailingChecks) != 0 ||
				len(got.CheckRuns) != 1 || len(got.CheckRunsByApp) != 0 || len(got.VerificationUpdates) != 0 {
				t.Errorf("configured settlement includes the foreign run: %+v", got)
			}
			after, _ := recordRunsStored(t, configured)
			if after.Checks[verificationName] != stored.Checks[verificationName] {
				t.Fatal("configuration discarded the run needed by an unset reader")
			}
			h.pass()
			if h.pub.count() != 1 {
				t.Fatal("the same configuration settled twice")
			}
		})
	}
}

func TestAllowedVerificationReplacingAForeignPrimaryKeepsTheVerifiedSnapshot(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	unset := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", foreignApp)
	for _, run := range []contracts.CIObservation{ciOK, foreign} {
		if err := unset.Record(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	unset.StopWatch()

	apps := []string{windowApp}
	configured := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerify(true), WithVerificationApps(apps))
	writer := dispatchWriter(t, conn, WithWriterVerificationApps(apps))
	h := &windowHead{s: configured, writer: writer, z: testSummarizer(configured, 0), pub: &recPub{}, fake: fake}
	h.pass()
	h.answer(t, asked(t, h.z), ciOK, foreign)
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("setup published %d settlements, want one verified settlement", h.pub.count())
	}
	before, _ := recordRunsStored(t, configured)
	if !before.SettledEmitted || before.SettledHash == "" {
		t.Fatal("setup did not retain a verified snapshot")
	}

	h.observe(t, verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp))
	after, _ := recordRunsStored(t, configured)
	if after.SettledHash != before.SettledHash {
		t.Fatalf("allowed replacement cleared the verified snapshot: %q -> %q", before.SettledHash, after.SettledHash)
	}
	if primary := after.Checks[verificationName]; primary.CheckRunID != 3 || !primary.Verification {
		t.Fatalf("allowed replacement did not become the marked primary: %+v", primary)
	}
	if old := after.ChecksByApp[verificationName][foreignApp]; old.CheckRunID != 2 || old.Conclusion != "failure" {
		t.Fatalf("allowed replacement forgot the rollback result: %+v", old)
	}
	h.pass()
	if h.pub.count() != 2 {
		t.Fatalf("allowed replacement published %d settlements in total, want two", h.pub.count())
	}
	if revision, held := heldRequest(t, configured); held {
		t.Fatalf("allowed replacement requested verification again at revision %d", revision)
	}
	got := h.settlement(t)
	if got.Snapshot != before.SettledHash || got.Failed.Count != 0 || len(got.CheckRunsByApp) != 0 ||
		!slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "success", AppID: 5341305}) {
		t.Fatalf("replacement settlement changed CI or exposed the foreign run: %+v", got)
	}
}

func TestConfiguredSummaryPromotesAnAllowedRunBehindAForeignPrimary(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	unset := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(9, "in_progress", "", "2026-11-22T00:06:00Z", foreignApp)
	for _, run := range []contracts.CIObservation{ciOK, foreign} {
		if err := unset.Record(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	unset.StopWatch()

	apps := []string{windowApp}
	configured := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerificationApps(apps))
	allowed := verificationObservation(3, "completed", "failure", "2026-11-22T00:07:00Z", windowApp)
	if err := configured.Record(t.Context(), allowed); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool {
		return st.ChecksByApp[verificationName][windowApp].CheckRunID == 3
	}, configured)
	stored, _ := recordRunsStored(t, configured)
	if primary, secondary := stored.Checks[verificationName], stored.ChecksByApp[verificationName][windowApp]; primary.CheckRunID != 9 || secondary.CheckRunID != 3 || !secondary.Verification {
		t.Fatalf("test requires the foreign primary and the allowed marked copy: primary=%+v, secondary=%+v", primary, secondary)
	}
	rollback := SummaryOf(stored, false)
	if len(rollback.VerificationApps) != 0 || rollback.Running.Count != 1 {
		t.Fatalf("unset summary did not retain the ordinary foreign run without an App list: %+v", rollback)
	}
	state := stored.WithVerificationApps(apps)
	if !state.VerificationMarked() {
		t.Error("direct reader did not select the allowed marked copy")
	}
	assertSummary := func(label string, got Summary) {
		t.Helper()
		want := CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341305}
		if !slices.Contains(got.CheckRuns, want) || len(got.CheckRuns) != 2 || len(got.CheckRunsByApp) != 0 {
			t.Errorf("%s did not name the allowed run as the primary: %+v", label, got)
		}
		if got.Failed.Count != 0 || got.Running.Count != 0 || !slices.Equal(got.Passed.Checks, []string{"ci-ok"}) {
			t.Errorf("%s put verification into a CI group: %+v", label, got)
		}
		if !slices.Equal(got.VerificationApps, apps) {
			t.Errorf("%s App list = %v, want %v", label, got.VerificationApps, apps)
		}
	}
	assertSummary("direct summary", SummaryOf(state, true))
	h := &windowHead{s: configured, z: testSummarizer(configured, 0), pub: &recPub{}, fake: fake}
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("listener published %d settlements, want one", h.pub.count())
	}
	assertSummary("published settlement", h.settlement(t))
}
