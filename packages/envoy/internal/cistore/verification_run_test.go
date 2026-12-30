package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const verificationName = checknames.DispatchVerificationCheck

func verificationObservation(id uint64, status, conclusion, at, app string) contracts.CIObservation {
	run := recordRunsCheck(verificationName, id, status, conclusion, at)
	run.AppID = app
	return run
}

func recordVerificationWriterRuns(t *testing.T, writer *Writer, runs ...contracts.CIObservation) {
	t.Helper()
	if changed, err := writer.RecordRuns(t.Context(), runs); err != nil || !changed {
		t.Fatalf("record runs: changed %v, error %v", changed, err)
	}
}

// A Dispatch verification run of a configured App is stored with Verification true.
func TestADispatchVerificationRunOfItsAppIsMarked(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	if _, err := store.Record(t.Context(), verificationObservation(3, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; got.CheckRunID != 3 || !got.Verification {
		t.Fatalf("stored run = %+v, want run 3 marked Verification", got)
	}
}

// The same name from another App leaves no check_runs entry and no failure.
func TestADispatchVerificationRunOfAnotherAppIsDropped(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:06:00Z", foreignApp)
	for _, observation := range []contracts.CIObservation{ciOK, foreign} {
		if _, err := store.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := recordRunsStored(t, store)
	if _, held := st.Checks[verificationName]; held || len(st.ChecksByApp[verificationName]) != 0 {
		t.Fatalf("checks = %+v, by App %+v; want no Dispatch verification run of another App", st.Checks, st.ChecksByApp)
	}
	if sum := SummaryOf(st); sum.Failed.Count != 0 {
		t.Fatalf("summary failed = %+v, want no failure", sum.Failed)
	}
}

// A run named Legion merge order of the window's App counts as the window's run (spec R40 step 1).
func TestALegionMergeOrderRunOfTheWindowsAppIsMarked(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithMergeWindowApp(windowApp))
	order := windowRun(5, "failure", "2026-11-22T00:06:00Z", windowApp)
	order.CheckName = checknames.MergeOrderCheck
	if _, err := store.Record(t.Context(), order); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[checknames.MergeOrderCheck]; got.CheckRunID != 5 || !got.MergeWindow {
		t.Fatalf("stored run = %+v, want run 5 marked MergeWindow", got)
	}
}

// The summary of a head with ci-ok passed and a marked failed run lists the run in check_runs with
// conclusion failure, and has no failure and no failing check.
func TestAMarkedVerificationFailureIsInNoGroup(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	marked := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)
	for _, observation := range []contracts.CIObservation{ciOK, marked} {
		if _, err := store.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := recordRunsStored(t, store)
	sum := SummaryOf(st)
	if sum.Failed.Count != 0 || len(sum.FailingChecks) != 0 {
		t.Fatalf("failed = %+v, failing = %+v; want none", sum.Failed, sum.FailingChecks)
	}
	if !slices.ContainsFunc(sum.CheckRuns, func(run CheckRunRef) bool {
		return run.Name == verificationName && run.ID == 2 && run.Conclusion == "failure"
	}) {
		t.Fatalf("check runs = %+v, want the marked run 2 with conclusion failure", sum.CheckRuns)
	}
}

// With no App named, a failed Dispatch verification run is ordinary CI: its failure is in Failed.
func TestAnUnmarkedVerificationRunCountsAsAnyRun(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	if _, err := store.Record(t.Context(), verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; got.Verification {
		t.Fatalf("stored run = %+v, want it unmarked", got)
	}
	if sum := SummaryOf(st); sum.Failed.Count != 1 || !slices.Equal(sum.Failed.Checks, []string{verificationName}) {
		t.Fatalf("failed = %+v, want Dispatch verification", sum.Failed)
	}
}

// The reconcile writer drops a Dispatch verification run of an App it does not name.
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

// The reconcile writer first-marks a new Dispatch verification run of an App it names.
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
}

// On a write of the same CheckRunID the reconcile writer keeps the stored mark, whatever it names.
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
			if _, err := store.Record(t.Context(), run); err != nil {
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

// The reconcile writer first-marks no other check: a new merge-window, Legion merge order or
// merge-bot run it records stays unmarked.
func TestTheReconcileWriterFirstMarksNoOtherCheck(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterMergeApps(windowApp, botApp), WithWriterVerificationApps([]string{windowApp}))
	legacy := windowRun(1, "failure", "2026-11-22T00:07:00Z", windowApp)
	order := windowRun(2, "failure", "2026-11-22T00:07:00Z", windowApp)
	order.CheckName = checknames.MergeOrderCheck
	bot := botRun(3, "failure", "2026-11-22T00:07:00Z", botApp)
	recordVerificationWriterRuns(t, writer, legacy, order, bot)
	st, _ := recordRunsStored(t, store)
	for _, run := range []contracts.CIObservation{legacy, order, bot} {
		got := st.Checks[run.CheckName]
		if uint64(got.CheckRunID) != run.CheckRunID || got.MergeWindow || got.MergeBot || got.Verification {
			t.Errorf("%s = %+v, want the ordinary run %d", run.CheckName, got, run.CheckRunID)
		}
	}
	recordVerificationWriterRuns(t, writer, verificationObservation(4, "completed", "success", "2026-11-22T00:08:00Z", windowApp))
	st, _ = recordRunsStored(t, store)
	if got := st.Checks[verificationName]; !got.Verification {
		t.Fatalf("Dispatch verification = %+v, want it marked", got)
	}
}

// With no App named the reconcile writer does what it did before: a failed run of the name is
// ordinary CI.
func TestTheReconcileWriterWithNoAppKeepsTodaysBehaviour(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	run := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	recordVerificationWriterRuns(t, writer, run)
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; got.Verification || got.CheckRunID != 4 {
		t.Fatalf("stored run = %+v, want the ordinary run 4", got)
	}
	if got := SummaryOf(st).Failed; got.Count != 1 || !slices.Equal(got.Checks, []string{verificationName}) {
		t.Fatalf("without configured Apps, failed checks = %+v, want Dispatch verification", got)
	}
}

func (h *windowHead) verificationMarkLines(t *testing.T) []map[string]any {
	t.Helper()
	var marked []map[string]any
	for _, line := range logtest.JSONLines(t, h.logs.String()) {
		if line["msg"] == "dispatch verification run marked" {
			marked = append(marked, line)
		}
	}
	return marked
}

// A marked Dispatch verification run, pending or failed, leaves a claimed head's snapshot and claim
// as they were, so it never holds the head's settlement (spec R25b), and the listener logs one
// "dispatch verification run marked" line naming the head and the run. A write of the same run
// logs no second line.
func TestAMarkedVerificationRunLeavesTheSnapshotAlone(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp, WithVerificationApps([]string{botApp}))
	pending := verificationObservation(4, "in_progress", "", "2026-11-22T00:07:00Z", botApp)
	h.observe(t, pending)
	h.requireClaimStands(t, h.claimed, h.request, "the pending Dispatch verification run")
	failed := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", botApp)
	h.observe(t, failed)
	waitHeadCached(t, func(st State) bool { return st.Checks[verificationName].Status == "completed" }, h.s)
	h.requireClaimStands(t, h.claimed, h.request, "the failed Dispatch verification run")
	st, _ := recordRunsStored(t, h.s)
	if check := st.Checks[verificationName]; !check.Verification || check.MergeWindow || check.MergeBot || st.Hash() != h.claimed.Hash() {
		t.Fatalf("the Dispatch verification run is held as %+v under snapshot %s; want it marked Dispatch's and out of the claim's snapshot %s", check, st.Hash(), h.claimed.Hash())
	}
	if wire := storedChecksWire(t, h.s)[verificationName]; wire["verification"] != true || wire["merge_window"] != nil || wire["merge_bot"] != nil {
		t.Fatalf("the bucket holds the Dispatch verification run as %v; want verification true and no other mark", wire)
	}
	marked := h.verificationMarkLines(t)
	if len(marked) != 1 || marked[0]["owner"] != recordRunsOwner || marked[0]["repo"] != recordRunsRepo || marked[0]["number"] != recordRunsNumber ||
		marked[0]["sha"] != recordRunsSHA || marked[0]["check_run_id"] != float64(pending.CheckRunID) {
		t.Fatalf("the listener logged %v; want one %q line naming the head %s and run %d", marked, verificationRunMarked, recordRunsSHA, pending.CheckRunID)
	}

	h.answer(t, h.request, h.ciOK, h.window, failed)
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("Dispatch's answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
	}
	sum := h.settlement(t)
	if !slices.Equal(sum.Failed.Checks, []string{"merge-window"}) || slices.ContainsFunc(sum.FailingChecks, func(check FailingCheck) bool { return check.Name == verificationName }) {
		t.Fatalf("the settlement fails %+v with failing checks %v; want only the window's failed run, not Dispatch verification", sum.Failed, sum.FailingChecks)
	}
	if !slices.Contains(sum.CheckRuns, CheckRunRef{Name: verificationName, ID: 4, Conclusion: "failure", AppID: 5341240}) {
		t.Fatalf("the settlement names the check runs %+v; want the Dispatch verification run with its conclusion", sum.CheckRuns)
	}
	if marked := h.verificationMarkLines(t); len(marked) != 1 {
		t.Fatalf("the listener logged %d %q lines in all, want 1: the run was marked once", len(marked), verificationRunMarked)
	}
}

// A completed marked Dispatch verification run on a settled head re-arms the head, as the window's
// run does, so the listener settles it again with no new verify request and a waiting merger wakes
// (spec R25b). The new settlement names the run and fails nothing for it.
func TestAMarkedVerificationRunSettlesASettledHeadAgain(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp, WithVerificationApps([]string{botApp}))
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
	}
	first := h.settlement(t)

	verified := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", botApp)
	h.observe(t, verified)
	h.pass()
	if h.pub.count() != 2 {
		t.Fatalf("the Dispatch verification run on the settled head published %d settlements in all, want 2", h.pub.count())
	}
	again := h.settlement(t)
	if want := []CheckRunRef{{Name: verificationName, ID: 4, Conclusion: "failure", AppID: 5341240}, {Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 2, Conclusion: "failure", AppID: 5341305}}; !sameCheckRuns(again.CheckRuns, want) {
		t.Fatalf("the second settlement names the check runs %+v, want %+v", again.CheckRuns, want)
	}
	if !slices.Equal(again.Failed.Checks, first.Failed.Checks) || again.Generation <= first.Generation {
		t.Fatalf("the second settlement is of generation %d and fails %+v; want a generation past the first's %d and the first's failed group %+v",
			again.Generation, again.Failed, first.Generation, first.Failed)
	}
	if revision, held := heldRequest(t, h.s); held {
		t.Fatalf("the second settlement wrote a verify request at %d, want none", revision)
	}
}

// A new conclusion of a marked Dispatch verification run that the record holds, the same run id
// rerun, re-arms a settled head again, so each completion of the check wakes a waiting merger
// (spec R25b).
func TestAConclusionUpdateOfAMarkedVerificationRunSettlesAgain(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp, WithVerificationApps([]string{botApp}))
	failed := verificationObservation(4, "completed", "failure", "2026-11-22T00:07:00Z", botApp)
	h.observe(t, failed)
	h.answer(t, h.request, h.ciOK, h.window, failed)
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
	}
	passed := verificationObservation(4, "completed", "success", "2026-11-22T00:09:00Z", botApp)
	h.observe(t, passed)
	waitHeadCached(t, func(st State) bool { return st.Checks[verificationName].Conclusion == "success" }, h.s)
	h.pass()
	if h.pub.count() != 2 {
		t.Fatalf("the Dispatch verification run's new conclusion published %d settlements in all, want 2", h.pub.count())
	}
	if again := h.settlement(t); !slices.Contains(again.CheckRuns, CheckRunRef{Name: verificationName, ID: 4, Conclusion: "success", AppID: 5341240}) {
		t.Fatalf("the second settlement names the check runs %+v; want the Dispatch verification run's new conclusion", again.CheckRuns)
	}
	if st, _ := recordRunsStored(t, h.s); !st.Checks[verificationName].Verification {
		t.Fatalf("the rerun is held as %+v; want its mark kept", st.Checks[verificationName])
	}
}

func sameCheckRuns(a, b []CheckRunRef) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(run CheckRunRef) bool { return !slices.Contains(b, run) })
}

// With both Apps of a cutover named, each App's newest Dispatch verification run is published by
// App (CheckRunsByApp), so a ruleset pinned to either App finds its run, whether the listener's
// deliveries or one reconcile listing brought them; neither run moves the snapshot or a group.
func TestEachListedAppsVerificationRunIsPublishedByApp(t *testing.T) {
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	pinned := verificationObservation(3, "completed", "success", "2026-11-22T00:06:00Z", windowApp)
	newer := verificationObservation(4, "completed", "failure", "2026-11-22T00:07:00Z", botApp)
	apps := []string{windowApp, botApp}
	for _, row := range []struct {
		name   string
		record func(t *testing.T, conn *natsgo.Conn) *Store
	}{
		{name: "listener", record: func(t *testing.T, conn *natsgo.Conn) *Store {
			store := openStore(t, conn, WithVerificationApps(apps))
			for _, run := range []contracts.CIObservation{ciOK, pinned, newer} {
				if _, err := store.Record(t.Context(), run); err != nil {
					t.Fatal(err)
				}
			}
			return store
		}},
		{name: "reconcile listing", record: func(t *testing.T, conn *natsgo.Conn) *Store {
			store := openStore(t, conn)
			recordVerificationWriterRuns(t, dispatchWriter(t, conn, WithWriterVerificationApps(apps)), ciOK, pinned, newer)
			return store
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			st, _ := recordRunsStored(t, row.record(t, conn))
			var ciOnly State
			ciOnly.Checks = map[string]Check{"ci-ok": st.Checks["ci-ok"]}
			if st.Hash() != ciOnly.Hash() {
				t.Fatalf("the record with both Apps' Dispatch verification runs hashes as %s, want %s, the hash of ci-ok alone: by App %+v", st.Hash(), ciOnly.Hash(), st.ChecksByApp)
			}
			sum := SummaryOf(st)
			for _, want := range []CheckRunRef{{Name: verificationName, ID: 3, Conclusion: "success", AppID: 5341305}, {Name: verificationName, ID: 4, Conclusion: "failure", AppID: 5341240}} {
				if !slices.Contains(sum.CheckRunsByApp, want) {
					t.Errorf("check runs by App = %+v, want %+v among them", sum.CheckRunsByApp, want)
				}
			}
			if sum.Failed.Count != 0 || len(sum.FailingChecks) != 0 {
				t.Errorf("failed = %+v, failing = %+v; want none", sum.Failed, sum.FailingChecks)
			}
		})
	}
}

// A marked Dispatch verification run still in progress holds no settlement: Dispatch's answer to
// the claim's request publishes the head, and nothing fails for the run (spec R25b).
func TestAPendingMarkedVerificationRunHoldsNoSettlement(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp, WithVerificationApps([]string{botApp}))
	pending := verificationObservation(4, "in_progress", "", "2026-11-22T00:07:00Z", botApp)
	h.observe(t, pending)
	h.answer(t, h.request, h.ciOK, h.window, pending)
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("Dispatch's answer to the claim's request %d, with the Dispatch verification run in progress, published %d settlements, want 1", h.request, h.pub.count())
	}
	if sum := h.settlement(t); !slices.Equal(sum.Failed.Checks, []string{"merge-window"}) || len(sum.FailingChecks) != 1 {
		t.Fatalf("the settlement fails %+v with failing checks %v; want only the window's failed run", sum.Failed, sum.FailingChecks)
	}
}

// During a cutover each listed App's newest Dispatch verification run is published by App. A new
// conclusion of the older App's run, the same run id patched, re-arms the settled head, whether it
// arrives after a settlement or while one is published, with or without a verify request, so the
// next settlement names the new conclusion with no new verify request (spec R25b, R27).
func TestANewConclusionOfAnAppsVerificationRunSettlesAgain(t *testing.T) {
	t.Parallel()
	const after, duringVerified, duringResettle = 0, 1, 2
	for _, row := range []struct {
		name string
		when int
	}{
		{name: "after the settlement", when: after},
		{name: "while the settlement is published", when: duringVerified},
		{name: "while a settlement with no verify request is published", when: duringResettle},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp, WithVerificationApps([]string{windowApp, botApp}))
			pinned := verificationObservation(3, "completed", "success", "2026-11-22T00:06:30Z", windowApp)
			newer := verificationObservation(4, "completed", "failure", "2026-11-22T00:07:00Z", botApp)
			patched := verificationObservation(3, "completed", "failure", "2026-11-22T00:09:00Z", windowApp)
			repatched := verificationObservation(3, "completed", "success", "2026-11-22T00:10:00Z", windowApp)
			h.observe(t, pinned)
			h.observe(t, newer)
			record := func(run contracts.CIObservation) func() {
				return func() {
					if _, err := h.s.Record(t.Context(), run); err != nil {
						t.Errorf("record run %d %s: %v", run.CheckRunID, run.Conclusion, err)
					}
				}
			}
			duringPublication := func(run contracts.CIObservation) {
				var once sync.Once
				h.pub.onPublish = func(contracts.Envelope) { once.Do(record(run)) }
			}
			if row.when == duringVerified {
				duringPublication(patched)
			}
			h.answer(t, h.request, h.ciOK, h.window, pinned, newer)
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
			}
			pinnedRun := CheckRunRef{Name: verificationName, ID: 3, Conclusion: "success", AppID: 5341305}
			if first := h.settlement(t); !slices.Contains(first.CheckRunsByApp, pinnedRun) {
				t.Fatalf("the first settlement names the check runs by App %+v, want %+v among them", first.CheckRunsByApp, pinnedRun)
			}
			if row.when != duringVerified {
				record(patched)()
			}
			waitHeadCached(t, func(st State) bool {
				return st.ChecksByApp[verificationName][windowApp].Conclusion == "failure" && st.Claim == nil
			}, h.s)
			want, settlements := CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341305}, 2
			if row.when == duringResettle {
				duringPublication(repatched)
				h.pass()
				if h.pub.count() != 2 {
					t.Fatalf("the patched run published %d settlements in all, want 2", h.pub.count())
				}
				waitHeadCached(t, func(st State) bool {
					return st.ChecksByApp[verificationName][windowApp].Conclusion == "success" && st.Claim == nil
				}, h.s)
				want, settlements = CheckRunRef{Name: verificationName, ID: 3, Conclusion: "success", AppID: 5341305}, 3
			}
			h.pass()
			if h.pub.count() != settlements {
				t.Fatalf("the last new conclusion published %d settlements in all, want %d", h.pub.count(), settlements)
			}
			if again := h.settlement(t); !slices.Contains(again.CheckRunsByApp, want) {
				t.Fatalf("the last settlement names the check runs by App %+v, want %+v among them", again.CheckRunsByApp, want)
			}
			if revision, held := heldRequest(t, h.s); held {
				t.Fatalf("a later settlement wrote a verify request at %d, want none", revision)
			}
		})
	}
}

// A Dispatch verification run of another App that the store drops still counts in its GitHub
// Actions suite (State.DroppedRuns), so the suite's run count is met without the run's evidence.
func TestADroppedVerificationRunStillCountsInItsSuite(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	ciOK.AppID, ciOK.SuiteID = contracts.GithubActionsAppID, "9000"
	spoof := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", contracts.GithubActionsAppID)
	spoof.SuiteID = "9000"
	for _, run := range []contracts.CIObservation{ciOK, spoof} {
		if _, err := store.Record(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	suite := contracts.CIObservation{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA,
		SuiteID: "9000", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-22T00:07:00Z", SuiteLatestRuns: 2}
	if _, err := store.RecordSuite(t.Context(), suite); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, store)
	if _, held := st.Checks[verificationName]; held {
		t.Fatalf("checks = %+v, want no Dispatch verification run of GitHub Actions", st.Checks)
	}
	if !slices.Equal(st.DroppedRuns["9000"], []checkRunID{2}) {
		t.Fatalf("dropped runs = %+v, want run 2 under suite 9000", st.DroppedRuns)
	}
	if gaps := suiteGaps(st, ""); len(gaps) != 0 {
		t.Fatalf("suite gaps = %+v, want none: the suite's two runs are ci-ok and the dropped run", gaps)
	}
}

// A completion update that names no App, of an older Dispatch verification run of a named App that
// the record keeps among the name's runs, takes that run's App and is recorded, not dropped.
func TestAnUpdateWithNoAppOfAKeptVerificationRunIsRecorded(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	logs := &logtest.Buffer{}
	store := openStoreLogging(t, conn, logging.NewWithWriter("listener", logs), WithVerificationApps([]string{windowApp}))
	older := verificationObservation(3, "completed", "success", "2026-11-22T00:06:00Z", windowApp)
	newer := verificationObservation(4, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
	update := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", "")
	for _, run := range []contracts.CIObservation{older, newer, update} {
		if _, err := store.Record(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := recordRunsStored(t, store)
	if !slices.ContainsFunc(st.Runs[verificationName], func(run Check) bool {
		return run.CheckRunID == 3 && run.Conclusion == "failure" && run.AppID == windowApp
	}) {
		t.Fatalf("kept runs = %+v, want run 3 of App %s with the update's conclusion failure", st.Runs[verificationName], windowApp)
	}
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "dispatch verification run of another app dropped" {
			t.Fatalf("the listener logged %v for a run of a named App", line)
		}
	}
}

// An unfinished marked Dispatch verification run is waited on by no reader of the record: the
// record waits on no end, and its held line names no running check. The same run unmarked, the
// control, is waited on and named running (spec R25b).
func TestAnUnfinishedMarkedVerificationRunHoldsNoReader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		marked  bool
		running []any
	}{
		{name: "marked", marked: true, running: []any{}},
		{name: "unmarked", marked: false, running: []any{verificationName + ":in_progress"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pending := Check{Name: verificationName, CheckRunID: 4, Status: "in_progress", ObservedAt: "2026-11-22T00:07:00Z", AppID: botApp}
			if row.marked {
				pending.setOwn(markVerification)
			}
			st := State{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA, Checks: map[string]Check{
				"ci-ok":          {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T00:05:00Z"},
				verificationName: pending,
			}}
			if got := waitsOnAnEnd(st); got == row.marked {
				t.Errorf("the record with the %s run in progress waits on an end: %t, want %t", row.name, got, !row.marked)
			}
			logs := &logtest.Buffer{}
			logHeld(logging.NewWithWriter("test", logs), owedLine{key: Key(st.Owner, st.Repo, st.Number, st.SHA)}, st, "")
			lines := logtest.JSONLines(t, logs.String())
			if len(lines) != 1 {
				t.Fatalf("the held line was written %d times, want once:\n%s", len(lines), logs.String())
			}
			running, _ := lines[0]["running"].([]any)
			if !slices.Equal(running, row.running) || lines[0]["every_check_finished"] != row.marked {
				t.Fatalf("the held line names running %v with every check finished %v; want running %v and %t", lines[0]["running"], lines[0]["every_check_finished"], row.running, row.marked)
			}
		})
	}
}

func verificationDropLines(t *testing.T, logs *logtest.Buffer) []map[string]any {
	t.Helper()
	var dropped []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == verificationRunDropped {
			dropped = append(dropped, line)
		}
	}
	return dropped
}

func spoofedVerificationRun(h head) contracts.CIObservation {
	run := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", contracts.GithubActionsAppID)
	run.Owner, run.Repo, run.Number, run.SHA, run.SuiteID = h.owner, h.repo, h.number, h.sha, "100"
	return run
}

// The listener logs a dropped Dispatch verification run of another App only for a write that
// landed: a refused write logs no drop, and the write that lands answers the drop and logs it once,
// naming the head, the run and its App.
func TestADropIsLoggedOnlyForAWriteThatLanded(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, kv := wrapStore(t, conn, 0, WithVerificationApps([]string{windowApp}))
	logs := &logtest.Buffer{}
	s.logger = logging.NewWithWriter("listener", logs)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	spoof := spoofedVerificationRun(h)
	kv.onWrite(func(int) error { return natsgo.ErrAuthorization })
	if decision, err := s.Record(t.Context(), spoof); !errors.Is(err, natsgo.ErrAuthorization) {
		t.Fatalf("the refused write answered %q, %v; want the refusal", decision, err)
	}
	if lines := verificationDropLines(t, logs); len(lines) != 0 {
		t.Fatalf("the refused write logged the drop: %v", lines)
	}
	kv.onWrite(nil)
	if decision, err := s.Record(t.Context(), spoof); err != nil || decision != DecisionDropped {
		t.Fatalf("the write that lands answered %q, %v; want %q", decision, err, DecisionDropped)
	}
	lines := verificationDropLines(t, logs)
	if len(lines) != 1 || lines[0]["number"] != h.number || lines[0]["sha"] != h.sha || lines[0]["check_run_id"] != 2.0 || lines[0]["app_id"] != contracts.GithubActionsAppID {
		t.Fatalf("the landed drop logged %v; want one line naming #%s, run 2 and App %s", lines, h.number, contracts.GithubActionsAppID)
	}
	if st, _ := recordRunsStored(t, s); !slices.Equal(st.DroppedRuns["100"], []checkRunID{2}) {
		t.Fatalf("dropped runs = %+v, want run 2 under suite 100", st.DroppedRuns)
	}
}

// A caller whose context ends after the leader of its key's writes took its observation into the
// leader's batch answers the end and logs no drop, though the leader still folds the observation:
// the caller reads nothing the leader's fold writes (run it under -race).
func TestACallerThatLeavesABatchLogsNoDrop(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, _ := wrapStore(t, conn, 0, WithVerificationApps([]string{windowApp}))
	logs := &logtest.Buffer{}
	s.logger = logging.NewWithWriter("listener", logs)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	var calls atomic.Int32
	leaderQueued, queued, detached, release := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.queueHook = func(key string) {
		if key != h.key() {
			return
		}
		switch calls.Add(1) {
		case 1:
			close(leaderQueued)
			<-queued
		case 2:
			close(queued)
		case 3:
			close(detached)
			<-release
		}
	}
	leader := make(chan error, 1)
	go func() {
		_, err := s.Record(t.Context(), recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"))
		leader <- err
	}()
	<-leaderQueued
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan error, 1)
	go func() {
		_, err := s.Record(ctx, spoofedVerificationRun(h))
		left <- err
	}()
	<-detached
	cancel()
	close(release)
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that left answered %v, want its context's end", err)
	}
	if err := <-leader; err != nil {
		t.Fatalf("the leader's write: %v", err)
	}
	if st, _ := recordRunsStored(t, s); !slices.Equal(st.DroppedRuns["100"], []checkRunID{2}) {
		t.Fatalf("dropped runs = %+v, want run 2 under suite 100: the leader folds the caller's observation", st.DroppedRuns)
	}
	if lines := verificationDropLines(t, logs); len(lines) != 0 {
		t.Fatalf("the caller that left logged the drop: %v", lines)
	}
}

// A delivery that names no pull request, of a Dispatch verification run of another App, is dropped
// from each record of its commit: each record whose write landed answers the drop and logs it,
// naming that record's head, and a record whose write failed logs nothing. The redelivery answers
// the drop again for each record, the one that already held it included.
func TestAHeldDeliveryLogsEachDropThatLanded(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, kv := wrapStore(t, conn, 0, WithVerificationApps([]string{windowApp}))
	logs := &logtest.Buffer{}
	s.logger = logging.NewWithWriter("listener", logs)
	first := head{"acme", "widgets", "7", heldCommit}
	second := head{"acme", "widgets", "8", heldCommit}
	for _, h := range []head{first, second} {
		putRecord(t, s, h, func(*State) {})
	}
	kv.onWrite(func(call int) error {
		if call == 2 {
			return natsgo.ErrAuthorization
		}
		return nil
	})
	spoof := spoofedVerificationRun(first)
	spoof.Number = ""
	records, err := s.RecordHeld(t.Context(), spoof)
	want := []HeldRecord{{CIHead: contracts.CIHead{Owner: first.owner, Repo: first.repo, Number: first.number, SHA: first.sha}, Decision: DecisionDropped, Changed: true}}
	if !errors.Is(err, natsgo.ErrAuthorization) || !slices.Equal(records, want) {
		t.Fatalf("RecordHeld answered %+v, %v; want %+v beside the refusal", records, err, want)
	}
	lines := verificationDropLines(t, logs)
	if len(lines) != 1 || lines[0]["number"] != first.number || lines[0]["check_run_id"] != 2.0 || lines[0]["app_id"] != contracts.GithubActionsAppID {
		t.Fatalf("the held drops logged %v; want one line naming #%s, run 2 and App %s", lines, first.number, contracts.GithubActionsAppID)
	}
	kv.onWrite(nil)
	records, err = s.RecordHeld(t.Context(), spoof)
	want = []HeldRecord{
		{CIHead: contracts.CIHead{Owner: first.owner, Repo: first.repo, Number: first.number, SHA: first.sha}, Decision: DecisionDropped},
		{CIHead: contracts.CIHead{Owner: second.owner, Repo: second.repo, Number: second.number, SHA: second.sha}, Decision: DecisionDropped, Changed: true},
	}
	if err != nil || !slices.Equal(records, want) {
		t.Fatalf("the redelivery answered %+v, %v; want %+v", records, err, want)
	}
	if lines := verificationDropLines(t, logs); len(lines) != 3 || lines[1]["number"] != first.number || lines[2]["number"] != second.number {
		t.Fatalf("the held drops logged %v; want the redelivery's drop of #%s and #%s after the first", lines, first.number, second.number)
	}
}

// A caller of Record queued behind other writes of its key, whose context ends after the write
// handed the lead took the caller's observation into its batch, answers its context's end: it reads
// nothing that batch's fold writes (run it under -race) and logs no drop.
func TestACallerCancelledInAHandedOverBatchSharesNothingWithIt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	logs := &logtest.Buffer{}
	store := openStoreLogging(t, conn, logging.NewWithWriter("listener", logs), WithVerificationApps([]string{windowApp}))
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:06:00Z", foreignApp)
	key := Key(foreign.Owner, foreign.Repo, foreign.Number, foreign.SHA)
	queued := func(want int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the key's queue to hold %d writes", want), func() (int, bool) {
			store.combineMu.Lock()
			defer store.combineMu.Unlock()
			got := -1
			if c := store.combiners[key]; c != nil {
				got = len(c.queue)
			}
			return got, got == want
		})
	}
	ended := make(chan error, 3)
	hold := func(started chan<- struct{}, release <-chan struct{}) {
		go func() {
			_, err := store.update(context.Background(), foreign.Owner, foreign.Repo, foreign.Number, foreign.SHA, "", func(*State) bool {
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
				return false
			})
			ended <- err
		}()
	}
	firstStarted, firstRelease := make(chan struct{}, 1), make(chan struct{})
	leadStarted, leadRelease := make(chan struct{}, 1), make(chan struct{})
	lastStarted, lastRelease := make(chan struct{}, 1), make(chan struct{})
	hold(firstStarted, firstRelease)
	<-firstStarted
	hold(leadStarted, leadRelease)
	queued(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recorded := make(chan error, 1)
	go func() {
		_, err := store.Record(ctx, foreign)
		recorded <- err
	}()
	queued(2)
	hold(lastStarted, lastRelease)
	queued(3)
	close(firstRelease)
	<-leadStarted
	cancel()
	close(leadRelease)
	if err := <-recorded; !errors.Is(err, context.Canceled) {
		t.Fatalf("Record answered %v, want its context's end", err)
	}
	close(lastRelease)
	for range 3 {
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
	}
	if lines := verificationDropLines(t, logs); len(lines) != 0 {
		t.Fatalf("the cancelled caller logged the drop: %v", lines)
	}
}

// A marked Dispatch verification run stays by App on its stored mark alone: a writer that lists only
// another App keeps it in check_runs_by_app when that App's newer run takes the name.
func TestAMarkedRunOfAnAppTheWriterDoesNotListStaysByApp(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	both := openStore(t, conn, WithVerificationApps([]string{windowApp, botApp}))
	onlyBot := openStore(t, conn, WithVerificationApps([]string{botApp}))
	if _, err := both.Record(t.Context(), verificationObservation(3, "completed", "success", "2026-11-22T00:06:30Z", windowApp)); err != nil {
		t.Fatal(err)
	}
	if _, err := onlyBot.Record(t.Context(), verificationObservation(4, "completed", "failure", "2026-11-22T00:07:00Z", botApp)); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, onlyBot)
	if got := st.Checks[verificationName]; got.CheckRunID != 4 || !got.Verification {
		t.Fatalf("the name's run = %+v, want App %s's run 4 marked", got, botApp)
	}
	if got := st.ChecksByApp[verificationName][windowApp]; got.CheckRunID != 3 || !got.Verification {
		t.Fatalf("App %s's run by App = %+v (all %+v), want its marked run 3", windowApp, got, st.ChecksByApp)
	}
}
