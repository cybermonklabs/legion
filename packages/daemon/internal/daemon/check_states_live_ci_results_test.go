//go:build e2e

package daemon

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The case group ci-results-from-record: Dispatch takes a CI job's result for a check's state from
// its own CI record of the head, which its CI-lane intake writes from the copies of GitHub's CI
// deliveries the listener publishes, and never from GitHub. Each row drives one issue of its own,
// whose Verification document holds k3, a before_merge check whose ci_check names the CI job
// acme-unit, and its one pull request on liveRepo; every webhook goes to the real listener, and each
// state is read as Dispatch published it on the broker, as Dispatch's check_states holds it, and as
// the daemon took it (its store and its engine's line). A run that ends is delivered whole: its
// check_run, then its workflow run's and its suite's `completed` (completeSuite), since the record
// reads a GitHub Actions run as unread until it holds the run's suite. In every row the stand-in of
// GitHub's log holds no request attributable to state settlement (settler-requests).
//
//   - before-start: #n opens at H; with Dispatch stopped, the terminal success of acme-unit at H,
//     its workflow run and its suite reach the listener, which records them, publishes their
//     copies and is killed before its summary loop settles the head, so no settlement of it reaches
//     the bus. Dispatch starts again, its CI-lane intake applies the copies it holds, and with the
//     listener still down the first state of k3 at H after the start is yes (initial-event). The
//     listener then starts again.
//   - record-only: #n opens at H, and acme-unit's terminal success is delivered whole: Dispatch's
//     record holds it, and k3 at H is published yes (yes).
//   - late-terminal: #n opens at H and acme-unit's check run starts (in_progress): for statesHold
//     k3 at H is not published yes, and Dispatch holds it not yes (no-yes-before-terminal). Then
//     its terminal success is delivered whole, and k3 at H is published yes after it
//     (yes-after-terminal), whether or not the listener has settled the head by then.
//   - former-head: #n opens at H1 while acme-unit runs there, the terminal success of acme-unit at
//     H2 is delivered whole, and #n moves from H1 to H2 (synchronize), so H1 is current for only
//     the moment between the two. k3 at H2 is published yes (h2-yes); k3 at H1 is never published
//     yes, and Dispatch and the daemon hold it not yes (no-yes-at-h1); and once a CI repair pass
//     has run past the moment H1's run, with no later proof of its end, would be owed a read at a
//     current head (the quiet-head fallback, need 9), no request of any maker has read H1 from
//     GitHub (no-read-of-h1): need 9 reads no former head.
//   - recovered-current: #e was opened at He with acme-unit in progress before the other rows
//     (prepareExpired), and GitHub holds its success, its suite and its workflow run, which no
//     delivery brings: the run names a suite Dispatch's record lacks, a gap that keeps k3 at He
//     unread, until the CI repair reads what the record is owed. k3 at He is published yes
//     (expired-yes), after exactly three reads under the repair's User-Agent, each once, asserted as
//     a set (repair-reads): the check run, its suite and its workflow run, each under the need the
//     record then makes due (need 9's fallback, need 1's proven end of the run, need 8's workflow
//     run of a suite that names none). #c opens at Hc and no webhook of acme-unit at Hc ever
//     reaches the listener, while GitHub holds its terminal success: Dispatch's record holds no row
//     of Hc, so no need reads it, and once a CI repair pass has run past the fallback's wait, k3 at
//     Hc is not yes and nothing has read Hc (no-read-of-hc). The rig then runs
//     `envoy-dispatch ci-backfill` once: k3 at Hc is published yes (current-yes), after the
//     backfill read Hc and never before (backfill-read). Last, the listener's record of He leaves
//     its bucket (expired), and Dispatch still holds k3 at He yes: its record keeps no expiry.
//     Neither yes waits on a listener settlement.

// statesCIResultsGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesCIResultsGroup = "ci-results-from-record"

// The rows of the group, in the order a run makes them. before-start comes first: it restarts
// Dispatch, so recovered-current's repaired head is prepared (prepareExpired) in the process every
// later row reads, whose log names each CI repair pass a row waits for (awaitRepairPass).
var statesCIResultsRows = []string{"before-start", "record-only", "late-terminal", "former-head", "recovered-current"}

func init() {
	registerStatesCase(statesCase{
		Name: statesCIResultsGroup, Order: 10, Repo: liveRepo,
		Issues: statesCIResultsIssues, Run: (*statesProof).ciResultsFromRecord,
	})
}

// statesCIResultsIssues is each issue of the group, by its row.
var statesCIResultsIssues = []statesIssueSpec{
	{row: "before-start", title: "A terminal success held before the settler starts is published at its first pass"},
	{row: "record-only", title: "A terminal success in the CI record is published yes"},
	{row: "late-terminal", title: "A run in progress stays not yes until its terminal success arrives"},
	{row: "former-head", title: "The new head's success never makes the former head pass"},
	{row: "recovered-current", title: "A current head no event reached is read by the backfill"},
	{row: "recovered-current", title: "A current head whose run's end was lost is read by the repair"},
}

// statesCIJob is the CI job k3 names.
const statesCIJob = "acme-unit"

// statesCIVerification is the Verification document of every issue of the group: k3, a
// before_merge check whose ci_check names statesCIJob, so Dispatch takes its state from that job's
// run in the CI record of each head.
const statesCIVerification = `:::check{#k3 when="before_merge" ci_check="acme-unit" negative_control="A build whose unit tests fail."}
The unit tests pass at the head.
:::
`

// statesWait bounds each wait for what a row's drive must bring: a state, a settlement, a read.
const statesWait = 90 * time.Second

// statesHold is how long late-terminal watches for a yes that must not come before the terminal
// event: well past the listener's debounce (five seconds).
const statesHold = 10 * time.Second

// statesRunIDs numbers the check runs of the run, from the run's own base, so no two are one run.
var statesRunIDs int64

// ciResultsFromRecord makes the group: every row, in statesCIResultsRows, each after the one
// before whatever it did, and the group's own line.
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
		// The quiet and the grace of He's run start here, and it waits out the rows between, so
		// recovered-current finds its reads made and the listener's record of it near its end.
		expired = r.prepareExpired()
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesCIResultsGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesCIResultsGroup, int(time.Since(started).Seconds()))
}

// nextRun is a new check run of statesCIJob, in status, with conclusion where it is completed.
func nextRun(status, conclusion string, started time.Time) statesRun {
	statesRunIDs++
	run := statesRun{id: statesRunIDs, name: statesCIJob, status: status, conclusion: conclusion, startedAt: started}
	if status == "completed" {
		run.completedAt = time.Now()
	}
	return run
}

// open posts the opened delivery of issue's pull request at head, GitHub's clock of it at updated,
// and tells the stand-in GitHub holds the pull request there.
func (r *statesProof) open(issue *statesIssue, head string, updated time.Time) statesPull {
	pull := issue.pullAt(head, updated)
	r.github.pull(pull)
	r.listener.post("pull_request", pullRequestHook("opened", pull, ""))
	return pull
}

// completeSuite posts what GitHub sends once run, completed, has ended its suite at pull's head: the
// `completed` of its workflow run's attempt, then of its check suite, so Dispatch's record holds the
// head whole, each run with its suite and its workflow run.
func (r *statesProof) completeSuite(pull statesPull, head string, run statesRun) {
	r.listener.post("workflow_run", workflowRunHook(pull, head, run))
	r.listener.post("check_suite", checkSuiteHook(pull, head, run))
}

// isYes judges a state event.
func isYes(event statesEvent) bool { return event.state == "yes" }

// awaitState waits up to statesWait for an event of k3 at head of issue read at or after from that
// want holds, and ends the row at assertion, naming the events it read, where none comes.
func (r *statesProof) awaitState(issue *statesIssue, head string, from time.Time, after, assertion string, want func(statesEvent) bool) statesEvent {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		events := r.bus.statesOf(issue.key, "k3", head, from)
		for _, event := range events {
			if want(event) {
				return event
			}
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "no state of k3 at %.12s of %s that the row waits for came within %s of %s; the bus carried: %s",
				head, issue.key, statesWait, after, eventLines(events))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// daemonHoldsYes holds that the daemon took the yes of k3 at head of issue: its store holds yes,
// and its engine logged that it holds it. It waits up to statesWait, the daemon's intake reading
// the event off its durable as Dispatch's outbox published it.
func (r *statesProof) daemonHoldsYes(issue *statesIssue, event statesEvent) {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		held, ok := r.daemonHolds(issue.key, event.repo, event.head, "k3")
		lines := r.engineHeld(issue.key, "k3", event.head, "yes")
		if ok && held.State == "yes" && len(lines) > 0 {
			r.note("read back: the daemon holds k3 at %.12s of %s %s at Dispatch's sequence %d, and its engine logged %q", event.head, issue.key, held.State, held.Seq, statesHeldLine)
			return
		}
		if time.Now().After(deadline) {
			r.fail("daemon-holds-yes", "within %s of the yes on the bus the daemon holds k3 at %.12s of %s as %+v (held %t) and its engine logged %d %q lines of yes",
				statesWait, event.head, issue.key, held, ok, len(lines), statesHeldLine)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// noSettlerRequests holds that the stand-in's log holds no request attributable to state settlement
// since from, and notes what it holds.
func (r *statesProof) noSettlerRequests(from time.Time) {
	r.t.Helper()
	if settled := r.github.settlement(from); len(settled) > 0 {
		r.fail("settler-requests", "the stand-in of GitHub logged %d requests attributable to state settlement during the row, each answered 500: %s",
			len(settled), requestLines(settled))
	}
	r.note("read back: the stand-in of GitHub logged no request attributable to state settlement during the row (%s)", r.github.summary(from))
}

// beforeStart is the row before-start (the group's comment).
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

// recordOnly is the row record-only (the group's comment).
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

// lateTerminal is the row late-terminal (the group's comment).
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
	// The record holds the run with no suite, a gap that reads unread; a read of the suite that
	// finds it in progress reads not_completed. Neither is yes, and either may come.
	time.Sleep(statesHold)
	if yes := r.bus.statesOf(issue.key, "k3", head, started); len(yes) > 0 && isYesAny(yes) {
		r.fail("no-yes-before-terminal", "k3 at %.12s was published yes while its run went on, before its terminal event: %s", head, eventLines(yes))
	}
	state, reason, ciCase, held := r.publishedState(issue.key, "k3", head)
	if !held || state == "yes" {
		r.fail("no-yes-before-terminal", "Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t) while its run goes on", head, state, reason, ciCase, held)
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

// isYesAny is whether any of events is a yes.
func isYesAny(events []statesEvent) bool {
	for _, event := range events {
		if isYes(event) {
			return true
		}
	}
	return false
}

// formerHead is the row former-head (the group's comment).
func (r *statesProof) formerHead() {
	issue := r.issues["former-head"][0]
	from := time.Now()
	h1, h2 := issue.head("H1"), issue.head("H2")
	opened := time.Now()
	running := nextRun("in_progress", "", opened)
	r.github.holds(h1, running)
	atH1 := issue.pullAt(h1, opened)
	r.listener.post("check_run", checkRunHook("created", atH1, h1, running))
	delivered := time.Now()
	pull := r.open(issue, h1, opened)
	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(h2, success)
	atH2 := issue.pullAt(h2, opened.Add(time.Second))
	r.listener.post("check_run", checkRunHook("completed", atH2, h2, success))
	r.completeSuite(atH2, h2, success)
	r.github.pull(atH2)
	r.listener.post("pull_request", pullRequestHook("synchronize", atH2, h1))
	r.note("posted acme-unit's check run %d at H1 %.12s in progress, opened #%d at H1, then posted acme-unit's terminal success at H2 %.12s (check run %d), its workflow run and its suite, and #%d's synchronize from H1 to H2; H1's terminal event never comes",
		running.id, h1, pull.number, h2, success.id, pull.number)
	yes := r.awaitState(issue, h2, from, "the move to H2", "h2-yes", isYes)
	r.note("read back: %s", yes)

	// The settles of the move and of H2's whole head have run once H2's yes is published; a yes at
	// H1 would come from one of them.
	time.Sleep(statesHold)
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

	// H1's run has no later proof of its end, so only the quiet-head fallback could owe it a read:
	// due its quiet and its grace after the run's delivery, at a current head alone. A pass whose
	// cutoff is past that would have read H1 were H1 a head the fallback reads.
	cutoff := r.awaitRepairPass(delivered.Add(2*statesOverdueAfter+time.Second), "no-read-of-h1")
	if reads := r.github.readsOf(h1, from); len(reads) > 0 {
		r.fail("no-read-of-h1", "the stand-in of GitHub was asked for H1 %.12s, a former head: %s", h1, requestLines(reads))
	}
	r.note("read back: a CI repair pass with its cutoff at %s, past the fallback's wait for H1's run, and no request of any maker read H1 %.12s (%s)",
		cutoff.UTC().Format(time.RFC3339Nano), h1, r.github.summary(from))
	r.daemonHoldsYes(issue, yes)
	r.noSettlerRequests(from)
}

// statesRepairPass is the line Dispatch logs at the end of each CI repair pass, with the cutoff it
// names: the time the pass compared each need's due time with.
var statesRepairPass = regexp.MustCompile(`msg="dispatch ci repair: pass" cutoff=(\S+)`)

// awaitRepairPass waits up to statesWait for a CI repair pass of Dispatch's running process whose
// cutoff is at or after at, read off the process's log, so each read a need due by at owes has been
// made by then, and answers that cutoff. Where none comes, it ends the row at assertion as UNKNOWN:
// a read that was not made then shows nothing.
func (r *statesProof) awaitRepairPass(at time.Time, assertion string) time.Time {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		var cutoffs []string
		for _, match := range statesRepairPass.FindAllStringSubmatch(r.dispatch.output.String(), -1) {
			cutoff, err := time.Parse(time.RFC3339, match[1])
			if err == nil && !cutoff.Before(at) {
				return cutoff
			}
			cutoffs = append(cutoffs, match[1])
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "UNKNOWN: no CI repair pass of Dispatch's process had a cutoff at or after %s within %s, so a read it did not make shows nothing; the passes' cutoffs: %s",
				at.UTC().Format(time.RFC3339Nano), statesWait, strings.Join(cutoffs, ", "))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// statesExpiredPrep is the pull request prepareExpired opened for recovered-current's repaired
// head: its issue, the pull request, its head and its run, when the run's delivery was posted
// (written), whether the listener's bucket then held the head's record (held, or the read's error),
// and when the preparation began (from).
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

// prepareExpired opens recovered-current's second pull request with acme-unit running at its head,
// before the rows that give its run the repair's quiet and grace and its listener's record its
// lifetime: the in-progress delivery, then the opened delivery, and GitHub's terminal success of
// the run, its suite and its workflow run, which no webhook brings.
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
	done := prep.run
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	r.github.holds(prep.head, done)
	r.note("prepared recovered-current's repaired head: #%d of %s opened at %.12s with acme-unit's check run %d in progress, delivered at %s; GitHub now holds its terminal success, its suite %d and its workflow run %d, which no webhook brings",
		prep.pull.number, issue.key, prep.head, prep.run.id, prep.written.UTC().Format("15:04:05"), done.suiteID(), done.workflowRunID())
	return prep
}

// recoveredCurrent is the row recovered-current (the group's comment).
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

	// The repaired head, whose reads the rows since its preparation have given time to.
	yesAgain := r.awaitState(expired.issue, expired.head, expired.from, "the CI repair's reads of the head", "expired-yes", isYes)
	if yesAgain.ciCase != "success" {
		r.fail("expired-yes", "the yes of k3 at %.12s names the CI case %q, want success", expired.head, yesAgain.ciCase)
	}
	repaired := r.repairReads(expired)
	if last := repaired[len(repaired)-1]; yesAgain.at.Before(last.at) {
		r.fail("expired-yes", "the yes of k3 at %.12s (%s) came before the CI repair's last read of it (%s)", expired.head, yesAgain, last)
	}
	r.note("read back: the CI repair read %.12s once for each owed object (%s), then %s", expired.head, requestLines(repaired), yesAgain)
	r.daemonHoldsYes(expired.issue, yesAgain)

	// The head no event reached: no need is owed a read of it.
	cutoff := r.awaitRepairPass(opened.Add(2*statesOverdueAfter+time.Second), "no-read-of-hc")
	if reads := r.github.readsOf(head, from); len(reads) > 0 {
		r.fail("no-read-of-hc", "the stand-in of GitHub was asked for %.12s before the backfill ran: %s", head, requestLines(reads))
	}
	if early := r.bus.statesOf(issue.key, "k3", head, from); isYesAny(early) {
		r.fail("no-read-of-hc", "k3 at %.12s was published yes before anything read it: %s", head, eventLines(early))
	}
	r.note("read back: a CI repair pass with its cutoff at %s, past the fallback's wait, and nothing read %.12s; k3 there: %s",
		cutoff.UTC().Format(time.RFC3339Nano), head, eventLines(r.bus.statesOf(issue.key, "k3", head, from)))
	backfilled := time.Now()
	output := r.backfill("backfill-read")
	lines := strings.Split(strings.TrimSpace(output), "\n")
	r.note("ran envoy-dispatch ci-backfill --steady-hour %s once; its last line: %s", statesBackfillReading, lines[len(lines)-1])
	yes := r.awaitState(issue, head, backfilled, "the backfill", "current-yes", isYes)
	if yes.ciCase != "success" {
		r.fail("current-yes", "the yes of k3 at %.12s names the CI case %q, want success", head, yes.ciCase)
	}
	// The backfill makes the first read of Hc. Once its rows are in the record, the record is owed
	// the run's suite and its workflow run, so the CI repair reads those: a read after the
	// backfill's first is the record being completed, not a read the row forbids.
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

	gone := r.awaitExpired(expired, repaired[len(repaired)-1].at)
	if state, reason, ciCase, held := r.publishedState(expired.issue.key, "k3", expired.head); !held || state != "yes" {
		r.fail("expired-yes", "once the listener's record of %.12s left its bucket, Dispatch's check_states holds k3 there as %q (%s/%s, held %t), want yes",
			expired.head, state, reason, ciCase, held)
	}
	if after := r.bus.statesOf(expired.issue.key, "k3", expired.head, yesAgain.at); len(after) > 1 {
		r.fail("expired-yes", "k3 at %.12s changed after its yes: %s", expired.head, eventLines(after))
	}
	r.note("read back: the listener's record of #%d at %.12s left its bucket, seen at %s; Dispatch still holds k3 there yes",
		expired.pull.number, expired.head, gone.UTC().Format("15:04:05"))
	if again := r.repairReads(expired); len(again) != len(repaired) {
		r.fail("repair-reads", "the CI repair read %.12s again after its yes: %s", expired.head, requestLines(again))
	}
	r.noSettlerRequests(from)
	r.noSettlerRequests(expired.from)
}

// repairReads is each read of expired's head the CI repair made since its preparation, in the
// order made, and ends the row at repair-reads unless they are exactly the three objects GitHub
// holds there and the record lacked, each read once: the check run, its suite and its workflow
// run, by their ids.
func (r *statesProof) repairReads(expired statesExpiredPrep) []statesLoggedRequest {
	r.t.Helper()
	repo := "/repos/" + liveRepo
	want := []string{
		fmt.Sprintf("%s/check-runs/%d", repo, expired.run.id),
		fmt.Sprintf("%s/check-suites/%d", repo, expired.run.suiteID()),
		fmt.Sprintf("%s/actions/runs/%d", repo, expired.run.workflowRunID()),
	}
	var reads []statesLoggedRequest
	var paths []string
	for _, request := range r.github.readsOf(expired.head, expired.from) {
		if request.maker == statesMakerRepair {
			reads = append(reads, request)
			paths = append(paths, request.path)
		}
	}
	slices.Sort(paths)
	slices.Sort(want)
	if !slices.Equal(paths, want) {
		r.fail("repair-reads", "the CI repair's reads of %.12s are %s, want exactly %s, each once; it was asked: %s",
			expired.head, strings.Join(paths, ", "), strings.Join(want, ", "), requestLines(r.github.readsOf(expired.head, expired.from)))
	}
	return reads
}

// awaitExpired waits for the listener's record of expired's head to leave its bucket, which the age
// limit does statesRecordLifetime after the record's last write: the run's delivery, or, where the
// listener folds the CI repair's answers onto the record it holds, the repair's last read (last).
// It answers when it saw that, and ends the row at expired where the bucket never held the record,
// since a record that is not there then shows nothing.
func (r *statesProof) awaitExpired(expired statesExpiredPrep, last time.Time) time.Time {
	r.t.Helper()
	if expired.heldErr != nil || !expired.held {
		r.fail("expired", "UNKNOWN: the listener's bucket held no record of #%d at %.12s after its delivery (%v), so its leaving shows nothing", expired.pull.number, expired.head, expired.heldErr)
	}
	deadline := last.Add(statesRecordLifetime + statesWait)
	for {
		held, err := recordHeld(r.ciRecords, expired.pull.number, expired.head)
		if err != nil {
			r.t.Fatalf("read the CI record's bucket: %v", err)
		}
		if !held {
			return time.Now()
		}
		if time.Now().After(deadline) {
			r.fail("expired", "the listener's bucket still holds #%d at %.12s %s after its delivery", expired.pull.number, expired.head, time.Since(expired.written).Round(time.Second))
		}
		time.Sleep(time.Second)
	}
}

// statesBefore is each of events read before at.
func statesBefore(events []statesEvent, at time.Time) []statesEvent {
	var out []statesEvent
	for _, event := range events {
		if event.at.Before(at) {
			out = append(out, event)
		}
	}
	return out
}
