//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cirecord"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const statesRenameFiltersGroup = "rename-filters"

const (
	statesVerificationAppID = 5341307
	statesOtherAppID        = 5341308
)

const (
	statesDispatchVerification = "Dispatch verification"
	statesMergeOrderCheck      = "Legion merge order"
	statesMergeWindowCheck     = "merge-window"
)

var statesDispatchWritten = []string{
	statesDispatchVerification, "Legion verification", "legion-verdict", statesMergeOrderCheck, statesMergeWindowCheck, "merge-bot",
}

var statesReservedStatuses = []string{statesDispatchVerification, "Legion verification", "legion-verdict", "tester", "architect"}

const statesOtherCIJob = "acme-lint"

const statesRenameFiltersStack = "rename-filters"

var statesRenameFiltersIssues = []statesIssueSpec{
	{row: "filter", title: "Dispatch's run and the window's run of a head pass the listener's filter as their own"},
	{row: "filter", title: "The window's run under its old name gets the verdict its new name gets"},
	{row: "other-first", title: "Another App's run of Dispatch's check that comes before Dispatch's own run is dropped"},
	{row: "reconcile-mark", title: "Runs only Dispatch's CI reconcile recovers keep their marks"},
	{row: "reconcile-running", title: "Dispatch's run in progress that only Dispatch's CI reconcile finds holds no head"},
	{row: "status-name", title: "Commit statuses of the reserved names supply no check run",
		verification: func(*statesIssue) string { return statesDoneCheck("k3", "before_merge", "", "tester") }},
}

func init() {
	registerStatesStack(statesRenameFiltersStack, startStatesRenameFilters)
	registerStatesCase(statesCase{
		Name: statesRenameFiltersGroup, Order: 31, Bound: 15 * time.Minute, Repo: liveRepo,
		Stack: []string{statesRenameFiltersStack}, Issues: statesRenameFiltersIssues,
		Run: (*statesProof).renameFilters,
	})
}

func startStatesRenameFilters(r *statesProof) {
	r.dispatchEnv = append(r.dispatchEnv,
		"ENVOY_VERIFICATION_APP_ID="+strconv.Itoa(statesVerificationAppID),
		"DISPATCH_APP_ID="+strconv.Itoa(statesWindowAppID),
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL=2s",
		"DISPATCH_TEST_CI_RECONCILE_AT_START=1",
	)
}

func (r *statesProof) renameFilters() {
	started := time.Now()
	fmt.Printf("== %s\n", statesRenameFiltersGroup)
	statesRunIDs = max(statesRunIDs, int64(r.issues["filter"][0].number)*100)
	r.rows(statesRenameFiltersGroup, started,
		statesRow{"filter", r.renameFilter},
		statesRow{"other-first", r.otherFirst},
		statesRow{"reconcile-mark", r.reconcileMark},
		statesRow{"reconcile-running", r.reconcileRunning},
		statesRow{"cyclic", r.cyclic},
		statesRow{"cyclic-edit", r.cyclicEdit},
		statesRow{"status-name", r.statusName},
	)
}

func ownRun(name, status, conclusion string, app int64, started time.Time) statesRun {
	run := nextRun(status, conclusion, started)
	run.name, run.app = name, app
	return run
}

func completed(run statesRun, conclusion string) statesRun {
	run.status, run.conclusion, run.completedAt = "completed", conclusion, time.Now()
	return run
}

type statesRecord struct{ cirecord.State }

func recordRunID(check cirecord.Check) string {
	return strconv.FormatUint(uint64(check.CheckRunID), 10)
}

func (r *statesProof) ciRecord(number int, head string) (statesRecord, bool) {
	r.t.Helper()
	owner, repo, _ := strings.Cut(liveRepo, "/")
	entry, err := r.ciRecords.Get(cirecord.Key(owner, repo, strconv.Itoa(number), head))
	if err != nil {
		if !errors.Is(err, nats.ErrKeyNotFound) {
			r.note("read the CI record of #%d at %.12s: %v", number, head, err)
		}
		return statesRecord{}, false
	}
	var record statesRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		r.t.Fatalf("decode the CI record of #%d at %s: %v", number, head, err)
	}
	return record, true
}

func (rec statesRecord) holding(id int64) []string {
	want := strconv.FormatInt(id, 10)
	var places []string
	for key, check := range rec.Checks {
		if recordRunID(check) == want {
			places = append(places, "checks["+key+"]")
		}
	}
	for key, runs := range rec.Runs {
		for _, run := range runs {
			if recordRunID(run) == want {
				places = append(places, "runs["+key+"]")
			}
		}
	}
	for name, apps := range rec.ChecksByApp {
		for app, run := range apps {
			if strconv.FormatUint(uint64(run.CheckRunID), 10) == want {
				places = append(places, "checks_by_app["+name+"]["+app+"]")
			}
		}
	}
	slices.Sort(places)
	return places
}

func (rec statesRecord) String() string {
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(rec.Checks)) {
		check := rec.Checks[key]
		parts = append(parts, fmt.Sprintf("%s=run %s %s/%s app %s window %t bot %t verification %t",
			key, recordRunID(check), check.Status, check.Conclusion, check.AppID, check.MergeWindow, check.MergeBot, check.Verification))
	}
	return strings.Join(parts, "; ")
}

func (r *statesProof) awaitRecord(number int, head, assertion, what string, want func(statesRecord) bool) statesRecord {
	r.t.Helper()
	var record statesRecord
	var held bool
	if !testwait.Holds(statesWait, 200*time.Millisecond, func() bool {
		record, held = r.ciRecord(number, head)
		return held && want(record)
	}) {
		r.fail(assertion, "within %s the CI record of #%d at %.12s did not come to hold %s (held %t): %s", statesWait, number, head, what, held, record)
	}
	return record
}

func (r *statesProof) awaitSettlement(number int, head string, from time.Time, assertion, after string, want func(statesSettlement) bool) statesSettlement {
	r.t.Helper()
	var seen []statesSettlement
	var found statesSettlement
	if !testwait.Holds(statesWait, 100*time.Millisecond, func() bool {
		seen = nil
		for _, settlement := range r.bus.settlementsOf(number, from) {
			if settlement.sha != head {
				continue
			}
			seen = append(seen, settlement)
			if want(settlement) {
				found = settlement
				return true
			}
		}
		return false
	}) {
		r.fail(assertion, "within %s of %s the listener published no settlement of #%d at %.12s that the row waits for; it published: %s",
			statesWait, after, number, head, settlementLines(seen))
	}
	return found
}

func settlementLines(settlements []statesSettlement) string {
	if len(settlements) == 0 {
		return "none"
	}
	lines := make([]string, 0, len(settlements))
	for _, settlement := range settlements {
		lines = append(lines, settlement.String())
	}
	return strings.Join(lines, "; ")
}

func holdsRun(id int64, conclusion string) func(statesSettlement) bool {
	return func(s statesSettlement) bool {
		return slices.ContainsFunc(s.runs, func(run statesSettledRun) bool { return run.ID == id && run.Conclusion == conclusion })
	}
}

func (r *statesProof) renameFilter() {
	issue := r.issues["filter"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	r.note("opened #%d at %.12s", pull.number, head)

	unit := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(head, unit)
	unitPosted := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, unit))
	r.completeSuite(pull, head, unit)
	first := r.awaitSettlement(pull.number, head, unitPosted, "head-settles", "acme-unit's success", holdsRun(unit.id, "success"))
	r.note("acme-unit's success (run %d) with its workflow run and suite settled #%d: %s", unit.id, pull.number, first)
	yes := r.awaitState(issue, head, from, "acme-unit's success", "k3-from-acme-unit", isYes)
	r.note("k3 at %.12s is %s", head, yes)

	failedRun := ownRun(statesDispatchVerification, "completed", "failure", statesVerificationAppID, time.Now().Add(-time.Minute))
	r.github.holds(head, unit, failedRun)
	verificationDone := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, failedRun))
	woken := r.awaitSettlement(pull.number, head, verificationDone, "verification-rearms", "Dispatch's run's failure", holdsRun(failedRun.id, "failure"))
	if slices.Contains(woken.failed, statesDispatchVerification) || slices.Contains(woken.failing, statesDispatchVerification) {
		r.fail("verification-reddens-nothing", "the settlement after Dispatch's run failed reddens the head with it: %s", woken)
	}
	if woken.snapshot != first.snapshot {
		r.fail("verification-out-of-hash", "Dispatch's run's failure moved the head's snapshot from %.12s to %.12s: %s", first.snapshot, woken.snapshot, woken)
	}
	r.awaitRecord(pull.number, head, "verification-marked", "Dispatch's run marked as Dispatch's own", func(rec statesRecord) bool {
		check, held := rec.Checks[statesDispatchVerification]
		return held && check.Verification && recordRunID(check) == strconv.FormatInt(failedRun.id, 10)
	})
	r.note("Dispatch's %s failure of App %d (run %d) re-armed the head's settlement, which a merger waiting on the head wakes on, with nothing failed and the snapshot unchanged, and the record marks it as Dispatch's own: %s",
		statesDispatchVerification, statesVerificationAppID, failedRun.id, woken)

	running := ownRun(statesDispatchVerification, "in_progress", "", statesVerificationAppID, time.Now())
	r.github.holds(head, unit, running)
	runningPosted := time.Now()
	r.listener.post("check_run", checkRunHook("created", pull, head, running))
	unheld := r.awaitSettlement(pull.number, head, runningPosted, "verification-holds-no-settlement", "Dispatch's next run's start", holdsRun(running.id, ""))
	if slices.Contains(unheld.running, statesDispatchVerification) || slices.Contains(unheld.failed, statesDispatchVerification) {
		r.fail("verification-holds-no-settlement", "the settlement groups Dispatch's run in progress: %s", unheld)
	}
	r.note("Dispatch's next run (run %d) in progress settled the head again rather than holding it: %s", running.id, unheld)

	untrusted := ownRun(statesDispatchVerification, "completed", "failure", statesOtherAppID, time.Now().Add(-time.Minute))
	r.github.holds(head, unit, running, untrusted)
	untrustedPosted := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, untrusted))
	r.awaitDropped(pull, head, untrusted, untrustedPosted, "untrusted-dropped")

	order := r.windowSubRows(pull, head, statesMergeOrderCheck, first, unit, running, untrusted)

	if state, reason, ciCase, held := r.publishedState(issue.key, "k3", head); !held || state != "yes" {
		r.fail("no-ci-proof", "after the own runs Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t), want acme-unit's yes", head, state, reason, ciCase, held)
	}
	r.note("read back: k3 at %.12s is still acme-unit's yes; no run of %s or %s moved it", head, statesDispatchVerification, statesMergeOrderCheck)

	old := r.issues["filter"][1]
	oldHead := old.head("opened")
	oldPull := r.open(old, oldHead, time.Now())
	oldUnit := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(oldHead, oldUnit)
	oldPosted := time.Now()
	r.listener.post("check_run", checkRunHook("completed", oldPull, oldHead, oldUnit))
	r.completeSuite(oldPull, oldHead, oldUnit)
	oldFirst := r.awaitSettlement(oldPull.number, oldHead, oldPosted, "head-settles", "acme-unit's success", holdsRun(oldUnit.id, "success"))
	r.note("opened #%d at %.12s, which acme-unit's success (run %d) settled, to read the window's run under its old name: %s", oldPull.number, oldHead, oldUnit.id, oldFirst)
	previous := r.windowSubRows(oldPull, oldHead, statesMergeWindowCheck, oldFirst, oldUnit)
	if !slices.Equal(order.failed, previous.failed) || !slices.Equal(order.failing, previous.failing) {
		r.fail("window-same-verdict", "a failed %s run and a failed %s run of the window's App give different verdicts, with each name read as %s: %s against %s",
			statesMergeOrderCheck, statesMergeWindowCheck, statesWindowPlace, order, previous)
	}
	r.note("read back: a failed %s run gives the verdict a failed %s run gives, with each name read as %s: %s", statesMergeOrderCheck, statesMergeWindowCheck, statesWindowPlace, order)
	r.noSettlerRequests(from)
}

const statesWindowPlace = "<window>"

type statesWindowVerdict struct {
	failed, failing []string
}

func (v statesWindowVerdict) String() string {
	return fmt.Sprintf("settlement failed %q failing %q", v.failed, v.failing)
}

func windowPlaced(names []string, name string) []string {
	placed := make([]string, 0, len(names))
	for _, each := range names {
		if each == name {
			each = statesWindowPlace
		}
		placed = append(placed, each)
	}
	slices.Sort(placed)
	return placed
}

func (r *statesProof) windowSubRows(pull statesPull, head, name string, first statesSettlement, held ...statesRun) statesWindowVerdict {
	window := ownRun(name, "in_progress", "", statesWindowAppID, time.Now())
	r.github.holds(head, append(slices.Clone(held), window)...)
	windowPosted := time.Now()
	r.listener.post("check_run", checkRunHook("created", pull, head, window))
	if testwait.Holds(statesHold, 100*time.Millisecond, func() bool { return len(r.bus.settlementsOf(pull.number, windowPosted)) > 0 }) {
		r.fail("window-holds", "the listener settled #%d while the window's %s run was in progress: %s", pull.number, name, settlementLines(r.bus.settlementsOf(pull.number, windowPosted)))
	}
	r.note("posted the window's %s run %d of App %d in progress at #%d; no settlement followed for %s", name, window.id, statesWindowAppID, pull.number, statesHold)

	windowFailed := completed(window, "failure")
	r.github.holds(head, append(slices.Clone(held), windowFailed)...)
	windowDone := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, windowFailed))
	verdict := r.awaitSettlement(pull.number, head, windowDone, "window-wakes", "the window's "+name+" run's failure", holdsRun(window.id, "failure"))
	if !slices.Contains(verdict.failed, name) || !slices.Contains(verdict.failing, name) {
		r.fail("window-in-failed-group", "the settlement after the window's %s run failed does not name it failed: %s", name, verdict)
	}
	if verdict.snapshot != first.snapshot {
		r.fail("window-out-of-hash", "the window's %s run moved the head's snapshot from %.12s to %.12s: %s", name, first.snapshot, verdict.snapshot, verdict)
	}
	r.awaitRecord(pull.number, head, "window-marked", "the window's "+name+" run marked as the window's own", func(rec statesRecord) bool {
		check, held := rec.Checks[name]
		return held && check.MergeWindow && recordRunID(check) == strconv.FormatInt(window.id, 10)
	})
	r.note("the window's %s failure re-armed the head's settlement, which a merger waiting on the window wakes on, with it failed and the snapshot unchanged, and the record marks it as the window's own: %s",
		name, verdict)
	if slices.Contains(verdict.failed, statesDispatchVerification) || slices.Contains(verdict.failing, statesDispatchVerification) {
		r.fail("window-in-failed-group", "the settlement after the window's %s run failed reddens the head with Dispatch's own run: %s", name, verdict)
	}
	passed := ownRun(name, "completed", "success", statesWindowAppID, time.Now())
	r.github.holds(head, append(slices.Clone(held), passed)...)
	passedPosted := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, passed))
	released := r.awaitSettlement(pull.number, head, passedPosted, "window-pass-wakes", "the window's "+name+" run's pass, posted finished", holdsRun(passed.id, "success"))
	r.note("the window's %s pass (run %d), posted finished as Dispatch posts it, re-armed the settled head: %s", name, passed.id, released)
	return statesWindowVerdict{failed: windowPlaced(verdict.failed, name), failing: windowPlaced(verdict.failing, name)}
}

func (r *statesProof) awaitDropped(pull statesPull, head string, run statesRun, posted time.Time, assertion string) {
	r.t.Helper()
	read := false
	if testwait.Holds(statesHold, 200*time.Millisecond, func() bool {
		rec, held := r.ciRecord(pull.number, head)
		read = read || held
		return len(rec.holding(run.id)) > 0
	}) {
		rec, _ := r.ciRecord(pull.number, head)
		r.fail(assertion, "the listener's record keeps App %d's %s run %d at %s: %s", run.app, run.name, run.id, rec.holding(run.id), rec)
	}
	if !read {
		r.fail(assertion, "UNKNOWN: for %s no read of the CI record of #%d at %.12s succeeded, so the row cannot show App %d's run dropped", statesHold, pull.number, head, run.app)
	}
	for _, settlement := range r.bus.settlementsOf(pull.number, posted) {
		if slices.Contains(settlement.failed, run.name) || slices.ContainsFunc(settlement.runs, func(settled statesSettledRun) bool { return settled.ID == run.id }) {
			r.fail(assertion, "a settlement after App %d's run reddens the head with it or names it: %s", run.app, settlement)
		}
	}
	r.note("read back: for %s the listener's record holds no run of App %d's %s run %d", statesHold, run.app, run.name, run.id)
}

func (r *statesProof) otherFirst() {
	issue := r.issues["other-first"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	unit := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(head, unit)
	unitPosted := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, unit))
	r.completeSuite(pull, head, unit)
	first := r.awaitSettlement(pull.number, head, unitPosted, "head-settles", "acme-unit's success", holdsRun(unit.id, "success"))
	r.note("opened #%d at %.12s, which acme-unit's success (run %d) settled before any %s run reached it: %s", pull.number, head, unit.id, statesDispatchVerification, first)

	other := ownRun(statesDispatchVerification, "completed", "failure", statesOtherAppID, time.Now().Add(-time.Minute))
	r.github.holds(head, unit, other)
	otherPosted := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, other))
	r.awaitDropped(pull, head, other, otherPosted, "other-first-dropped")

	own := ownRun(statesDispatchVerification, "completed", "failure", statesVerificationAppID, time.Now().Add(-time.Minute))
	r.github.holds(head, unit, other, own)
	ownPosted := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, own))
	woken := r.awaitSettlement(pull.number, head, ownPosted, "own-after-other-rearms", "Dispatch's run's failure after the other App's", holdsRun(own.id, "failure"))
	if slices.Contains(woken.failed, statesDispatchVerification) || slices.Contains(woken.failing, statesDispatchVerification) ||
		slices.ContainsFunc(woken.runs, func(run statesSettledRun) bool { return run.ID == other.id }) {
		r.fail("own-after-other-reddens-nothing", "the settlement after Dispatch's run failed reddens the head with %s or names App %d's run %d: %s",
			statesDispatchVerification, statesOtherAppID, other.id, woken)
	}
	rec := r.awaitRecord(pull.number, head, "own-after-other-marked", "Dispatch's run marked as Dispatch's own and the other App's run in no place", func(rec statesRecord) bool {
		check, held := rec.Checks[statesDispatchVerification]
		return held && check.Verification && recordRunID(check) == strconv.FormatInt(own.id, 10) && len(rec.holding(other.id)) == 0
	})
	r.note("read back: Dispatch's %s failure of App %d (run %d), after App %d's run %d, re-armed the head with nothing failed, and the record marks it as Dispatch's own: %s; %s",
		statesDispatchVerification, statesVerificationAppID, own.id, statesOtherAppID, other.id, woken, rec)
	r.noSettlerRequests(from)
}

func (r *statesProof) setCIServing(event bool) {
	r.t.Helper()
	ctx := context.Background()
	tag, err := r.dispatchDB.Exec(ctx, `update ci_lane_controls set serving = $1 where generation = (select max(generation) from ci_lane_controls)`, event)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("select CI serving %t: %v (%d rows)", event, err, tag.RowsAffected())
	}
	if _, err := r.dispatchDB.Exec(ctx, `select pg_notify('dispatch_ci_serving', '')`); err != nil {
		r.t.Fatalf("wake Dispatch's CI polling: %v", err)
	}
}

func (r *statesProof) reconcileMark() {
	issue := r.issues["reconcile-mark"][0]
	from := time.Now()
	head := issue.head("opened")
	unit := nextRun("completed", "success", time.Now().Add(-2*time.Minute))
	trusted := ownRun(statesDispatchVerification, "completed", "failure", statesVerificationAppID, time.Now().Add(-2*time.Minute))
	untrusted := ownRun(statesDispatchVerification, "completed", "failure", statesOtherAppID, time.Now().Add(-2*time.Minute))
	window := ownRun(statesMergeWindowCheck, "completed", "success", statesWindowAppID, time.Now().Add(-2*time.Minute))
	r.github.holds(head, unit, trusted, untrusted, window)
	pull := r.open(issue, head, time.Now())
	r.note("opened #%d at %.12s; GitHub holds acme-unit's success (run %d), Dispatch's %s failure of App %d (run %d), App %d's %s failure (run %d) and the window's %s success of App %d (run %d), and no check_run delivery of them reaches the listener",
		pull.number, head, unit.id, statesDispatchVerification, statesVerificationAppID, trusted.id, statesOtherAppID, statesDispatchVerification, untrusted.id,
		statesMergeWindowCheck, statesWindowAppID, window.id)

	r.pastReconcileGrace(pull, head)

	listed := time.Now()
	r.setCIServing(false)
	defer r.setCIServing(true)
	r.note("selected legacy CI serving, which starts Dispatch's CI reconcile")
	rec := r.awaitRecord(pull.number, head, "reconcile-recorded", "the runs the reconcile read", func(rec statesRecord) bool {
		_, unitHeld := rec.Checks[statesCIJob]
		_, ownHeld := rec.Checks[statesDispatchVerification]
		_, windowHeld := rec.Checks[statesMergeWindowCheck]
		return unitHeld && ownHeld && windowHeld
	})
	reads := r.github.by(statesMakerCIRecord, listed)
	if !slices.ContainsFunc(reads, func(read statesLoggedRequest) bool {
		return strings.HasSuffix(read.path, "/commits/"+head+"/check-runs")
	}) {
		r.fail("reconcile-read", "the stand-in logged no read of %.12s's check runs by Dispatch's CI reconcile: %s", head, requestLines(reads))
	}
	r.note("Dispatch's CI reconcile read %.12s's check runs (%d reads under %s) and wrote the record: %s", head, len(reads), statesReconcileAgent, rec)

	own := rec.Checks[statesDispatchVerification]
	if !own.Verification || recordRunID(own) != strconv.FormatInt(trusted.id, 10) {
		r.fail("reconcile-marks-own", "the reconcile recorded %s as run %s, verification %t; want Dispatch's run %d marked as Dispatch's own: %s",
			statesDispatchVerification, recordRunID(own), own.Verification, trusted.id, rec)
	}
	if places := rec.holding(untrusted.id); len(places) > 0 {
		r.fail("reconcile-drops-other", "the reconcile kept App %d's %s run %d at %s: %s", statesOtherAppID, statesDispatchVerification, untrusted.id, places, rec)
	}
	if check := rec.Checks[statesMergeWindowCheck]; check.MergeWindow {
		r.fail("reconcile-window-ordinary", "the reconcile marked the window's run %s as the window's own, which only the listener first-marks: %s", recordRunID(check), rec)
	}
	settled := r.awaitSettlement(pull.number, head, listed, "reconcile-reddens-nothing", "the reconcile's record", holdsRun(trusted.id, "failure"))
	if slices.Contains(settled.failed, statesDispatchVerification) || slices.Contains(settled.failing, statesDispatchVerification) ||
		slices.ContainsFunc(settled.runs, func(run statesSettledRun) bool { return run.ID == untrusted.id }) {
		r.fail("reconcile-reddens-nothing", "the settlement of the reconcile's record reddens the head with Dispatch's run or names App %d's: %s", statesOtherAppID, settled)
	}
	r.note("read back: Dispatch's run is marked as Dispatch's own, App %d's run is in no check_runs entry, the window's run is ordinary, and the settlement reddens nothing: %s",
		statesOtherAppID, settled)
	r.noSettlerRequests(from)
}

func (r *statesProof) pastReconcileGrace(pull statesPull, head string) {
	r.t.Helper()
	ctx := context.Background()
	if !testwait.Holds(statesWait, 200*time.Millisecond, func() bool {
		tag, err := r.dispatchDB.Exec(ctx, `update pull_request_heads set event_at = now() - interval '1 hour'
			where lower(repo) = lower($1) and number = $2 and head_sha = $3`, liveRepo, pull.number, head)
		return err == nil && tag.RowsAffected() == 1
	}) {
		r.fail("head-known", "within %s Dispatch's pull_request_heads held no row of #%d at %.12s", statesWait, pull.number, head)
	}
	r.note("dated #%d's last event an hour back in Dispatch's pull_request_heads, past the reconcile's grace before it reads a head", pull.number)
	if _, held := r.ciRecord(pull.number, head); held {
		r.fail("no-listener-record", "UNKNOWN: the listener's record of #%d at %.12s exists before the reconcile ran, so the row cannot show what only the reconcile records", pull.number, head)
	}
}

func (r *statesProof) reconcileRunning() {
	issue := r.issues["reconcile-running"][0]
	from := time.Now()
	head := issue.head("opened")
	unit := nextRun("completed", "success", time.Now().Add(-2*time.Minute))
	running := ownRun(statesDispatchVerification, "in_progress", "", statesVerificationAppID, time.Now().Add(-time.Minute))
	r.github.holds(head, unit, running)
	pull := r.open(issue, head, time.Now())
	r.note("opened #%d at %.12s; GitHub holds acme-unit's success (run %d) and Dispatch's %s run of App %d (run %d) in progress, and no check_run delivery of them reaches the listener",
		pull.number, head, unit.id, statesDispatchVerification, statesVerificationAppID, running.id)
	r.pastReconcileGrace(pull, head)

	listed := time.Now()
	r.setCIServing(false)
	defer r.setCIServing(true)
	r.note("selected legacy CI serving, which starts Dispatch's CI reconcile")
	rec := r.awaitRecord(pull.number, head, "reconcile-records-running", "Dispatch's run in progress", func(rec statesRecord) bool {
		check, held := rec.Checks[statesDispatchVerification]
		return held && recordRunID(check) == strconv.FormatInt(running.id, 10)
	})
	own := rec.Checks[statesDispatchVerification]
	if own.Status != "in_progress" || !own.Verification {
		r.fail("reconcile-marks-running", "the reconcile recorded Dispatch's run %d as %s/%s, verification %t; want it in progress and marked as Dispatch's own: %s",
			running.id, own.Status, own.Conclusion, own.Verification, rec)
	}
	r.note("Dispatch's CI reconcile recorded Dispatch's run %d in progress and marked it as Dispatch's own: %s", running.id, rec)
	settled := r.awaitSettlement(pull.number, head, listed, "reconcile-running-holds-nothing", "the reconcile's record", holdsRun(running.id, ""))
	if slices.Contains(settled.running, statesDispatchVerification) || slices.Contains(settled.failed, statesDispatchVerification) ||
		slices.Contains(settled.failing, statesDispatchVerification) {
		r.fail("reconcile-running-holds-nothing", "the settlement of the reconcile's record groups Dispatch's run in progress: %s", settled)
	}
	r.note("read back: the reconcile's record settled #%d at %.12s with Dispatch's run in progress in no group: %s", pull.number, head, settled)
	r.noSettlerRequests(from)
}

func (r *statesProof) userCall(method, path string, body any) (int, string) {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(method, r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	status, answer := r.dispatch.do(request)
	return status, string(answer)
}

func (r *statesProof) postVerification(key, content string) (int, string) {
	r.t.Helper()
	return r.userCall(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "verification.md", "content": content})
}

func (r *statesProof) bareIssue(assertion, title string) string {
	r.t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": title, "force": true, "repo": liveRepo}, http.StatusCreated, &created)
	if created.Key == "" {
		r.fail(assertion, "Dispatch created the issue %q with no key", title)
	}
	return created.Key
}

func (r *statesProof) cyclic() {
	from := time.Now()
	key := r.bareIssue("cyclic-issue", "A check whose ci_check names an own check is refused")
	for _, name := range statesDispatchWritten {
		status, answer := r.postVerification(key, statesDoneCheck("k9", "before_merge", "", name))
		if status != http.StatusBadRequest || !strings.Contains(answer, "INVALID_CI_CHECK") {
			r.fail("cyclic-refused", "Dispatch answered a Verification check whose ci_check names %q %d %s, want 400 INVALID_CI_CHECK", name, status, answer)
		}
		r.note("Dispatch refused a Verification check whose ci_check names %q: %d %s", name, status, strings.TrimSpace(answer))
	}
	status, answer := r.postVerification(key, statesDoneCheck("k9", "before_merge", "", statesCIJob))
	if status != http.StatusCreated {
		r.fail("cyclic-control", "Dispatch answered the same document with ci_check %q %d %s, want 201, so the refusals above may not come from the names", statesCIJob, status, answer)
	}
	r.note("control: Dispatch took the same document with ci_check %q (%d) on %s", statesCIJob, status, key)
	r.noSettlerRequests(from)
}

func (r *statesProof) cyclicEdit() {
	from := time.Now()
	key := r.bareIssue("edit-issue", "An edit whose ci_check names an own check is refused")
	status, answer := r.postVerification(key, statesDoneCheck("k9", "before_merge", "", statesCIJob))
	var stored struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(answer), &stored) != nil || stored.Artifact.ID == "" {
		r.fail("edit-stored", "Dispatch answered a Verification document whose k9 has ci_check %q %d %s, want 201 with the document's id", statesCIJob, status, answer)
	}
	r.note("stored %s's Verification document %s, whose k9 has ci_check %q", key, stored.Artifact.ID, statesCIJob)
	refused := func(what string, status int, answer string) {
		if status != http.StatusBadRequest || !strings.Contains(answer, "INVALID_CI_CHECK") {
			r.fail("edit-refused", "Dispatch answered %s %d %s, want 400 INVALID_CI_CHECK", what, status, answer)
		}
		r.note("Dispatch refused %s: %d %s", what, status, strings.TrimSpace(answer))
	}
	taken := func(what string, status, want int, answer string) {
		if status != want {
			r.fail("edit-control", "Dispatch answered %s %d %s, want %d, so the refusal before it may not come from the name", what, status, answer, want)
		}
		r.note("control: Dispatch took %s (%d)", what, status)
	}

	status, answer = r.postVerification(key, statesDoneCheck("k9", "before_merge", "", statesDispatchVerification))
	refused(fmt.Sprintf("a next version of the stored document whose k9 has ci_check %q", statesDispatchVerification), status, answer)
	status, answer = r.postVerification(key, statesDoneCheck("k9", "before_merge", "", statesOtherCIJob))
	taken(fmt.Sprintf("a next version whose k9 has ci_check %q", statesOtherCIJob), status, http.StatusCreated, answer)

	insert := func(job string) (int, string) {
		return r.userCall(http.MethodPost, "/api/v1/artifacts/"+stored.Artifact.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": statesDoneCheck("k10", "before_merge", "", job)}},
		})
	}
	status, answer = insert(statesDispatchVerification)
	refused(fmt.Sprintf("an edit that inserts a check k10 whose ci_check names %q", statesDispatchVerification), status, answer)
	status, answer = insert(statesOtherCIJob)
	taken(fmt.Sprintf("an edit that inserts a check k10 whose ci_check names %q", statesOtherCIJob), status, http.StatusOK, answer)
	r.noSettlerRequests(from)
}

func (r *statesProof) statusName() {
	issue := r.issues["status-name"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	first := r.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	r.note("opened #%d at %.12s: k3, whose ci_check names tester, is %s there", pull.number, head, first)

	unit := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(head, unit)
	r.listener.post("check_run", checkRunHook("completed", pull, head, unit))
	r.completeSuite(pull, head, unit)
	r.awaitRecord(pull.number, head, "record-held", "acme-unit's success", func(rec statesRecord) bool {
		check, held := rec.Checks[unit.name]
		return held && recordRunID(check) == strconv.FormatInt(unit.id, 10)
	})
	r.note("acme-unit's success (run %d) gave the listener a record of #%d at %.12s", unit.id, pull.number, head)

	posted := time.Now()
	for i, name := range statesReservedStatuses {
		status := statesStatus{
			id: int64(pull.number)*100 + int64(i) + 1, context: name, state: "success", createdAt: time.Now().Add(-time.Minute),
			sender: "check-states-role", senderID: int64(pull.number)*100 + 50,
			targetURL: fmt.Sprintf("https://ci.example.com/%s/%s/%d", liveRepo, head, i), detail: "A status that names a reserved check.",
		}
		r.listener.postAs("status", fmt.Sprintf("check-states-status-name-%d-%d", time.Now().UnixNano(), i), statusHook(pull, head, status),
			statesHookTarget{kind: "integration", id: statesWindowAppID})
	}
	r.note("posted success statuses of the contexts %q at %.12s as the webhook of App %d", statesReservedStatuses, head, statesWindowAppID)
	var rows []string
	if !testwait.Holds(statesWait, 200*time.Millisecond, func() bool {
		rows = nil
		dbRows, err := r.dispatchDB.Query(context.Background(), `select context from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 order by context`, liveRepo, head)
		if err != nil {
			return false
		}
		defer dbRows.Close()
		for dbRows.Next() {
			var name string
			if dbRows.Scan(&name) == nil {
				rows = append(rows, name)
			}
		}
		for _, name := range statesReservedStatuses {
			if !slices.Contains(rows, name) {
				return false
			}
		}
		return true
	}) {
		r.fail("statuses-reach", "within %s Dispatch's record of %.12s's statuses holds %q, not every one of %q, so the row shows nothing", statesWait, head, rows, statesReservedStatuses)
	}
	r.note("read back: the statuses reached the listener and Dispatch's record holds %q at %.12s", rows, head)
	rec := r.awaitRecord(pull.number, head, "no-check-run", "each status", func(rec statesRecord) bool {
		for _, name := range statesReservedStatuses {
			if _, held := rec.Statuses[name]; !held {
				return false
			}
		}
		return true
	})
	for _, name := range statesReservedStatuses {
		if check, found := rec.Checks[name]; found {
			r.fail("no-check-run", "the listener's record holds a check run %s of %q from a commit status: %s", recordRunID(check), name, rec)
		}
	}
	r.note("read back: the listener's record holds each status and the checks %s", rec)
	var events []statesEvent
	if testwait.Holds(statesHold, 200*time.Millisecond, func() bool {
		events = r.bus.statesOf(issue.key, "k3", head, posted)
		return slices.ContainsFunc(events, isYes)
	}) {
		r.fail("status-proves-no-check", "k3, whose ci_check names tester, came to yes at %.12s after a commit status named tester: %s", head, eventLines(events))
	}
	if state, reason, ciCase, held := r.publishedState(issue.key, "k3", head); held && state == "yes" {
		r.fail("status-proves-no-check", "Dispatch's check_states holds k3 at %.12s as yes (%s/%s) from a commit status", head, reason, ciCase)
	}
	r.note("read back: no check run of the status names, and k3 at %.12s is not yes: %s", head, eventLines(r.bus.statesOf(issue.key, "k3", head, from)))
	r.noSettlerRequests(from)
}
