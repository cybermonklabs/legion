//go:build e2e

package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const statesCIResultsGroup = "ci-results-from-record"

var statesCIResultsRows = []string{"before-start", "record-only", "late-terminal", "former-head", "recovered-current"}

func init() {
	registerStatesCase(statesCase{
		Name: statesCIResultsGroup, Order: 10, Repo: liveRepo,
		Issues: statesCIResultsIssues, Run: (*statesProof).ciResultsFromRecord,
	})
}

var statesCIResultsIssues = []statesIssueSpec{
	{row: "before-start", title: "A terminal success held before the settler starts is published at its first pass"},
	{row: "record-only", title: "A terminal success in the CI record is published yes"},
	{row: "late-terminal", title: "A run in progress stays not yes until its terminal success arrives"},
	{row: "former-head", title: "The new head's success never makes the former head pass"},
	{row: "recovered-current", title: "A current head no event reached is read by the backfill"},
	{row: "recovered-current", title: "A current head whose run's end was lost is read by the repair"},
}

const statesCIJob = "acme-unit"

const statesCIVerification = `:::check{#k3 when="before_merge" ci_check="acme-unit" negative_control="A build whose unit tests fail."}
The unit tests pass at the head.
:::
`

const statesWait = 90 * time.Second

const statesHold = 10 * time.Second

var statesRunIDs int64

func (r *statesProof) ciResultsFromRecord() {
	started := time.Now()
	fmt.Printf("== %s\n", statesCIResultsGroup)
	statesRunIDs = int64(r.issues["record-only"][0].number) * 100
	failed := len(r.failed)
	expired := statesExpiredPrep{}
	rows := map[string]func(){
		"before-start":  r.beforeStart,
		"record-only":   r.recordOnly,
		"late-terminal": r.lateTerminal,
		"former-head":   r.formerHead,
		"recovered-current": func() {
			r.recoveredCurrent(expired)
		},
	}
	for _, name := range statesCIResultsRows {
		r.row(name, rows[name])
		if name != "before-start" {
			continue
		}
		expired = r.prepareExpired()
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesCIResultsGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesCIResultsGroup, int(time.Since(started).Seconds()))
}

func nextRun(status, conclusion string, started time.Time) statesRun {
	statesRunIDs++
	run := statesRun{id: statesRunIDs, name: statesCIJob, status: status, conclusion: conclusion, startedAt: started}
	if status == "completed" {
		run.completedAt = time.Now()
	}
	return run
}

func (r *statesProof) open(issue *statesIssue, head string, updated time.Time) statesPull {
	pull := issue.pullAt(head, updated)
	r.github.pull(pull)
	r.listener.post("pull_request", pullRequestHook("opened", pull, ""))
	return pull
}

func (r *statesProof) completeSuite(pull statesPull, head string, run statesRun) {
	r.listener.post("workflow_run", workflowRunHook(pull, head, run))
	r.listener.post("check_suite", checkSuiteHook(pull, head, run))
}

func isYes(event statesEvent) bool { return event.state == "yes" }

func (r *statesProof) awaitState(issue *statesIssue, head string, from time.Time, after, assertion string, want func(statesEvent) bool) statesEvent {
	r.t.Helper()
	var events []statesEvent
	var wanted statesEvent
	if !testwait.Holds(statesWait, 100*time.Millisecond, func() bool {
		events = r.bus.statesOf(issue.key, "k3", head, from)
		at := slices.IndexFunc(events, want)
		if at < 0 {
			return false
		}
		wanted = events[at]
		return true
	}) {
		r.fail(assertion, "no state of k3 at %.12s of %s that the row waits for came within %s of %s; the bus carried: %s",
			head, issue.key, statesWait, after, eventLines(events))
	}
	return wanted
}

func (r *statesProof) daemonHoldsYes(issue *statesIssue, event statesEvent) {
	r.t.Helper()
	var held record.HeldCheckState
	var ok bool
	var lines []loggedRecord
	if !testwait.Holds(statesWait, 200*time.Millisecond, func() bool {
		held, ok = r.daemonHolds(issue.key, event.repo, event.head, "k3")
		lines = r.engineHeld(issue.key, "k3", event.head, "yes")
		return ok && held.State == "yes" && len(lines) > 0
	}) {
		r.fail("daemon-holds-yes", "within %s of the yes on the bus the daemon holds k3 at %.12s of %s as %+v (held %t) and its engine logged %d %q lines of yes",
			statesWait, event.head, issue.key, held, ok, len(lines), statesHeldLine)
	}
	r.note("read back: the daemon holds k3 at %.12s of %s %s at Dispatch's sequence %d, and its engine logged %q", event.head, issue.key, held.State, held.Seq, statesHeldLine)
}

func (r *statesProof) noSettlerRequests(from time.Time) {
	r.t.Helper()
	if settled := r.github.settlement(from); len(settled) > 0 {
		r.fail("settler-requests", "the stand-in of GitHub logged %d requests attributable to state settlement during the row, each answered 500: %s",
			len(settled), requestLines(settled))
	}
	r.note("read back: the stand-in of GitHub logged no request attributable to state settlement during the row (%s)", r.github.summary(from))
}

func (r *statesProof) beforeStart() {
	issue := r.issues["before-start"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	first := r.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	r.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	r.dispatch.stop()
	r.note("stopped Dispatch (SIGINT)")
	listenerDown := false
	defer func() {
		if listenerDown {
			r.listener.start()
		}
	}()
	run := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(head, run)
	r.listener.post("check_run", checkRunHook("completed", pull, head, run))
	r.completeSuite(pull, head, run)
	written := time.Now()
	r.listener.kill()
	listenerDown = true
	r.note("posted acme-unit's terminal success at %.12s (check run %d), its workflow run and its suite to the listener, which answered each 200 once it recorded it and published its copy, then killed the listener", head, run.id)
	held, err := recordHeld(r.ciRecords, pull.number, head)
	if err != nil || !held {
		r.fail("record-held", "the CI record's bucket holds no record of #%d at %.12s after the listener answered its delivery (%v)", pull.number, head, err)
	}
	if settled := r.bus.settlementsOf(pull.number, from); len(settled) > 0 {
		r.fail("listener-quiet", "UNKNOWN: the listener published %d settlements of #%d before it was killed, so a CI event would reach Dispatch's start", len(settled), pull.number)
	}
	r.note("read back: the CI record's bucket holds #%d at %.12s, and the bus carried no settlement of #%d", pull.number, head, pull.number)

	restarted := time.Now()
	r.dispatch.start()
	r.note("started Dispatch again on its database and its broker, with the listener still down")
	yes := r.awaitState(issue, head, restarted, "Dispatch's start", "initial-event", func(statesEvent) bool { return true })
	if !isYes(yes) {
		r.fail("initial-event", "the first state of k3 at %.12s of %s after Dispatch's start is %s, want yes from the record it holds", head, issue.key, yes)
	}
	if yes.ciCase != "success" {
		r.fail("initial-event", "the yes of k3 at %.12s names the CI case %q, want success", head, yes.ciCase)
	}
	if settled := r.bus.settlementsOf(pull.number, written); len(settled) > 0 {
		r.fail("no-ci-event", "the bus carried %d settlements of #%d between the record's write and the yes, so the yes did not come from the start alone", len(settled), pull.number)
	}
	r.note("read back: %s after Dispatch's start, %s; no CI event of #%d reached the bus", yes, yes.at.Sub(restarted).Round(time.Millisecond), pull.number)
	r.listener.start()
	listenerDown = false
	r.note("started the listener again")
	r.daemonHoldsYes(issue, yes)
	r.noSettlerRequests(from)
}

func (r *statesProof) recordOnly() {
	issue := r.issues["record-only"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	first := r.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	r.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)
	run := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(head, run)
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, run))
	r.completeSuite(pull, head, run)
	r.note("posted acme-unit's terminal success at %.12s (check run %d), its workflow run and its suite", head, run.id)
	yes := r.awaitState(issue, head, terminal, "the terminal success", "yes", isYes)
	if yes.ciCase != "success" {
		r.fail("yes", "the yes of k3 at %.12s names the CI case %q, want success", head, yes.ciCase)
	}
	if state, reason, _, held := r.publishedState(issue.key, "k3", head); !held || state != "yes" {
		r.fail("yes", "Dispatch's check_states holds k3 at %.12s as %q (%s, held %t), want yes", head, state, reason, held)
	}
	r.note("read back: %s, %s after the delivery; Dispatch's check_states holds yes", yes, yes.at.Sub(terminal).Round(time.Millisecond))
	r.daemonHoldsYes(issue, yes)
	r.noSettlerRequests(from)
}

func (r *statesProof) lateTerminal() {
	issue := r.issues["late-terminal"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	first := r.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	r.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	started := time.Now()
	running := nextRun("in_progress", "", started)
	r.github.holds(head, running)
	r.listener.post("check_run", checkRunHook("created", pull, head, running))
	r.note("posted acme-unit's check run %d at %.12s in progress; its terminal event is withheld", running.id, head)
	var state, reason, ciCase, broken string
	if testwait.Holds(statesHold, 100*time.Millisecond, func() bool {
		yes := r.bus.statesOf(issue.key, "k3", head, started)
		var held bool
		state, reason, ciCase, held = r.publishedState(issue.key, "k3", head)
		switch {
		case isYesAny(yes):
			broken = fmt.Sprintf("k3 at %.12s was published yes while its run went on, before its terminal event: %s", head, eventLines(yes))
		case !held || state == "yes":
			broken = fmt.Sprintf("Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t) while its run goes on", head, state, reason, ciCase, held)
		}
		return broken != ""
	}) {
		r.fail("no-yes-before-terminal", "%s", broken)
	}
	r.note("read back: for %s no yes of k3 at %.12s (%s); Dispatch's check_states holds it %s (%s/%s)", statesHold, head,
		eventLines(r.bus.statesOf(issue.key, "k3", head, started)), state, reason, ciCase)

	done := running
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	r.github.holds(head, done)
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, done))
	r.completeSuite(pull, head, done)
	r.note("posted the terminal success of check run %d at %.12s, its workflow run and its suite to the listener", done.id, head)
	yes := r.awaitState(issue, head, terminal, "the terminal success", "yes-after-terminal", isYes)
	if yes.ciCase != "success" {
		r.fail("yes-after-terminal", "the yes of k3 at %.12s names the CI case %q, want success", head, yes.ciCase)
	}
	r.note("read back: %s, %s after the terminal event; the listener's settlements of #%d since it: %d", yes,
		yes.at.Sub(terminal).Round(time.Millisecond), pull.number, len(r.bus.settlementsOf(pull.number, terminal)))
	r.daemonHoldsYes(issue, yes)
	r.noSettlerRequests(from)
}

func isYesAny(events []statesEvent) bool {
	for _, event := range events {
		if isYes(event) {
			return true
		}
	}
	return false
}

func (r *statesProof) formerHead() {
	issue := r.issues["former-head"][0]
	from := time.Now()
	h1, h2 := issue.head("H1"), issue.head("H2")
	opened := time.Now()
	running := nextRun("in_progress", "", opened)
	r.github.holds(h1, running)
	atH1 := r.open(issue, h1, opened)
	r.listener.post("check_run", checkRunHook("created", atH1, h1, running))
	r.awaitState(issue, h1, from, "opening H1", "h1-state", func(event statesEvent) bool { return !isYes(event) })
	formerSuccess := running
	formerSuccess.status, formerSuccess.conclusion, formerSuccess.completedAt = "completed", "success", time.Now()
	r.github.holds(h1, formerSuccess)

	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(h2, success)
	atH2 := issue.pullAt(h2, opened.Add(time.Second))
	r.github.pull(atH2)
	r.listener.post("pull_request", pullRequestHook("synchronize", atH2, h1))
	r.awaitState(issue, h2, from, "the move to H2", "h2-unread", func(event statesEvent) bool { return !isYes(event) })
	r.completeSuite(atH2, h2, success)
	lost := r.loseTerminalCopy(atH2, h2, success)
	read := r.awaitReceiptRepair(h2, success, lost, "h2-receipt-repair")
	yes := r.awaitState(issue, h2, lost.from, "receipt recovery", "h2-yes", isYes)
	if yes.at.Before(read.at) || yes.ciCase != "success" {
		r.fail("h2-yes", "%s did not follow the repair's successful answer: %s", yes, read)
	}
	r.note("read back: %s", yes)

	if atH1 := r.bus.statesOf(issue.key, "k3", h1, from); isYesAny(atH1) {
		r.fail("no-yes-at-h1", "k3 at the former head H1 %.12s was published yes, from H2's success: %s", h1, eventLines(atH1))
	}
	if state, reason, ciCase, held := r.publishedState(issue.key, "k3", h1); !held || state == "yes" {
		r.fail("no-yes-at-h1", "Dispatch's check_states holds k3 at H1 %.12s as %q (%s/%s, held %t), want not yes", h1, state, reason, ciCase, held)
	}
	if held, ok := r.daemonHolds(issue.key, yes.repo, h1, "k3"); !ok || held.State == "yes" {
		r.fail("no-yes-at-h1", "the daemon holds k3 at H1 %.12s as %+v (held %t), want not yes", h1, held, ok)
	}
	r.note("read back: k3 at H1 never published yes (%s); Dispatch and the daemon hold it not yes", eventLines(r.bus.statesOf(issue.key, "k3", h1, from)))

	if reads := r.github.readsOf(h1, from); len(reads) > 0 {
		r.fail("no-read-of-h1", "the stand-in of GitHub was asked for H1 %.12s, a former head: %s", h1, requestLines(reads))
	}
	r.note("read back: receipt recovery read H2 and nothing read H1 %.12s (%s)", h1, r.github.summary(from))
	r.daemonHoldsYes(issue, yes)
	r.noSettlerRequests(from)
}

type statesExpiredPrep struct {
	issue   *statesIssue
	pull    statesPull
	head    string
	run     statesRun
	written time.Time
	held    bool
	heldErr error
	from    time.Time
}

func (r *statesProof) prepareExpired() statesExpiredPrep {
	issue := r.issues["recovered-current"][1]
	prep := statesExpiredPrep{issue: issue, head: issue.head("opened"), from: time.Now()}
	prep.run = nextRun("in_progress", "", time.Now())
	prep.pull = issue.pullAt(prep.head, time.Now())
	r.github.holds(prep.head, prep.run)
	r.listener.post("check_run", checkRunHook("created", prep.pull, prep.head, prep.run))
	prep.written = time.Now()
	prep.held, prep.heldErr = recordHeld(r.ciRecords, prep.pull.number, prep.head)
	r.open(issue, prep.head, prep.pull.updatedAt)
	return prep
}

func (r *statesProof) recoveredCurrent(expired statesExpiredPrep) {
	issue := r.issues["recovered-current"][0]
	from := time.Now()
	head := issue.head("opened")
	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(head, success)
	opened := time.Now()
	pull := r.open(issue, head, opened)
	r.note("opened #%d at %.12s; GitHub holds acme-unit's terminal success there (check run %d), its suite and its workflow run, and no webhook of them reaches the listener",
		pull.number, head, success.id)

	r.awaitState(issue, head, from, "opening the quiet head", "quiet-head-unread", func(event statesEvent) bool {
		return event.state == "unknown" && event.reason == "read_failed"
	})
	done := expired.run
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	r.github.holds(expired.head, done)
	r.completeSuite(expired.pull, expired.head, done)
	lost := r.loseTerminalCopy(expired.pull, expired.head, done)
	repairRead := r.awaitReceiptRepair(expired.head, done, lost, "current-receipt-repair")
	yesAgain := r.awaitState(expired.issue, expired.head, lost.from, "receipt recovery", "expired-yes", isYes)
	if yesAgain.ciCase != "success" || yesAgain.at.Before(repairRead.at) {
		r.fail("expired-yes", "the yes of k3 at %.12s did not follow the receipt repair's success: %s, read %s", expired.head, yesAgain, repairRead)
	}
	r.note("read back: %s", yesAgain)
	r.daemonHoldsYes(expired.issue, yesAgain)

	if reads := r.github.readsOf(head, from); len(reads) > 0 {
		r.fail("no-read-of-hc", "the stand-in of GitHub was asked for %.12s before the backfill ran: %s", head, requestLines(reads))
	}
	if early := r.bus.statesOf(issue.key, "k3", head, from); isYesAny(early) {
		r.fail("no-read-of-hc", "k3 at %.12s was published yes before anything read it: %s", head, eventLines(early))
	}
	if state, reason, ciCase, held := r.publishedState(issue.key, "k3", head); !held || state != "unknown" || reason != "read_failed" {
		r.fail("no-read-of-hc", "quiet head %.12s after receipt recovery: %q (%s/%s, held %t), want unknown for read_failed", head, state, reason, ciCase, held)
	}
	r.note("read back: the receipt recovery ran, but nothing read quiet head %.12s; k3 there: %s",
		head, eventLines(r.bus.statesOf(issue.key, "k3", head, from)))
	backfilled := time.Now()
	output := r.backfill("backfill-read")
	lines := strings.Split(strings.TrimSpace(output), "\n")
	r.note("ran envoy-dispatch ci-backfill --steady-hour %s once; its last line: %s", statesBackfillReading, lines[len(lines)-1])
	yes := r.awaitState(issue, head, backfilled, "the backfill", "current-yes", isYes)
	if yes.ciCase != "success" {
		r.fail("current-yes", "the yes of k3 at %.12s names the CI case %q, want success", head, yes.ciCase)
	}
	read := r.github.readsOf(head, from)
	var first *statesLoggedRequest
	for i := range read {
		if read[i].maker == statesMakerBackfill {
			first = &read[i]
			break
		}
		r.fail("backfill-read", "%.12s was read by %s before the backfill: %s", head, read[i].maker, read[i])
	}
	if first == nil || !slices.ContainsFunc(read, func(request statesLoggedRequest) bool {
		return request.maker == statesMakerBackfill && strings.HasSuffix(request.path, "/commits/"+head+"/check-runs")
	}) {
		r.fail("backfill-read", "the backfill did not list the check runs of %.12s; the stand-in was asked: %s", head, requestLines(read))
	}
	if first != nil && (yes.at.Before(first.at) || isYesAny(statesBefore(r.bus.statesOf(issue.key, "k3", head, from), first.at))) {
		r.fail("current-yes", "k3 at %.12s was published yes before the backfill read it (%s): %s", head, first, eventLines(r.bus.statesOf(issue.key, "k3", head, from)))
	}
	r.note("read back: the backfill's reads of %.12s (%s), then %s", head, requestLines(read), yes)
	r.daemonHoldsYes(issue, yes)

	gone := r.awaitExpired(expired, repairRead.at)
	if state, reason, ciCase, held := r.publishedState(expired.issue.key, "k3", expired.head); !held || state != "yes" {
		r.fail("expired-yes", "once the listener's record of %.12s left its bucket, Dispatch's check_states holds k3 there as %q (%s/%s, held %t), want yes",
			expired.head, state, reason, ciCase, held)
	}
	if after := r.bus.statesOf(expired.issue.key, "k3", expired.head, yesAgain.at); len(after) > 1 {
		r.fail("expired-yes", "k3 at %.12s changed after its yes: %s", expired.head, eventLines(after))
	}
	r.note("read back: the listener's record of #%d at %.12s left its bucket, seen at %s; Dispatch still holds k3 there yes",
		expired.pull.number, expired.head, gone.UTC().Format("15:04:05"))
	r.requireReceiptRepairRead(expired.head, done, lost, "repair-reads")
	r.noSettlerRequests(from)
	r.noSettlerRequests(expired.from)
}

func (r *statesProof) awaitExpired(expired statesExpiredPrep, last time.Time) time.Time {
	r.t.Helper()
	if expired.heldErr != nil || !expired.held {
		r.fail("expired", "UNKNOWN: the listener's bucket held no record of #%d at %.12s after its delivery (%v), so its leaving shows nothing", expired.pull.number, expired.head, expired.heldErr)
	}
	deadline := last.Add(statesRecordLifetime + statesWait)
	if !testwait.Holds(time.Until(deadline), time.Second, func() bool {
		held, err := recordHeld(r.ciRecords, expired.pull.number, expired.head)
		if err != nil {
			r.t.Fatalf("read the CI record's bucket: %v", err)
		}
		return !held
	}) {
		r.fail("expired", "the listener's bucket still holds #%d at %.12s %s after its delivery", expired.pull.number, expired.head, time.Since(expired.written).Round(time.Second))
	}
	return time.Now()
}

func statesBefore(events []statesEvent, at time.Time) []statesEvent {
	var out []statesEvent
	for _, event := range events {
		if event.at.Before(at) {
			out = append(out, event)
		}
	}
	return out
}

func legionPlanted49() {
	x := 49
	x = x // planted 49
	_ = x
}
