//go:build e2e

package daemon

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The case group ci-results-from-record: Dispatch takes a CI job's result for a check's state from
// the listener's CI record of the head, read through delivery.CIRecords, and never from GitHub.
// Each row drives one issue of its own, whose Verification document holds k3, a before_merge check
// whose ci_check names the CI job acme-unit, and its one pull request on liveRepo; every webhook
// goes to the real listener, and each state is read as Dispatch published it on the broker, as
// Dispatch's check_states holds it, and as the daemon took it (its store and its engine's line). In
// every row the stand-in of GitHub's log holds no request attributable to state settlement
// (settler-requests). Each run's workflow_run delivery, which gives the facts of its check suite,
// reaches the listener before the run's first check_run delivery, as GitHub sends them, since
// Dispatch reads a run of an open pull request's current head only once the record holds its
// suite's facts; where no webhook of a run comes, the CI reconcile pass lists the head's workflow
// runs from GitHub for them.
//
//   - before-start: #n opens at H; with Dispatch stopped, the terminal success of acme-unit at H
//     reaches the listener, which records it and is killed before its summary loop settles it, so
//     no CI event of it reaches the bus. Dispatch starts again, and with the listener still down,
//     the first state of k3 at H after the start is yes (initial-event). The listener then starts
//     again.
//   - record-only: #n opens at H, and acme-unit's one check_run delivery is its terminal success:
//     the record holds it, the listener settles the head, and k3 at H is published yes (yes).
//   - late-terminal: #n opens at H and acme-unit's check run starts (in_progress): the state of k3
//     at H the record publishes then is not yes (no-yes-before-terminal), and for statesHold after
//     it no yes comes. Then its terminal success arrives at the listener, which settles the head, and
//     k3 at H is published yes after that settlement (yes-after-settlement).
//   - former-head: #n opens at H1 while acme-unit runs there, the terminal success of acme-unit at
//     H2 is recorded, and #n moves from H1 to H2 (synchronize). k3 at H2 is published yes (h2-yes);
//     k3 at H1 is never published yes, and Dispatch and the daemon hold it not yes
//     (no-yes-at-h1); once a CI reconcile pass has run past the move and taken up H2 (h2-taken-up),
//     no request of any maker has read H1 from GitHub (no-read-of-h1). Both of #n's events carry
//     GitHub's updated_at of more than cireconcile.UnreadGrace ago, so the pass takes each head up
//     at once, as it takes up a head whose webhooks have had their grace.
//   - recovered-current: two pull requests whose events are as old (statesBackdated). #c opens at
//     Hc and no webhook of acme-unit at Hc ever reaches the listener, while GitHub holds its
//     terminal success: the CI reconcile pass reads Hc from GitHub (recovery-read), writes the run
//     into the record, and k3 at Hc is published yes after that read, never before it, and the
//     listener settles Hc (current-yes). The record watch marks Hc's issue at the write that adds
//     the run, so Dispatch can settle k3 before the listener's settlement, which trails its
//     debounce. #e was opened at He with acme-unit running there before the first row
//     (prepareExpired), and GitHub holds its terminal success since: the record of He expires
//     (expired), the pass reads He again (expired-recovery-read), and k3 at He is published yes
//     after that read, and the listener settles #e (expired-yes).

// statesCIResultsGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesCIResultsGroup = "ci-results-from-record"

// The rows of the group, in the order a run makes them. before-start comes first: it restarts
// Dispatch, whose new CI reconcile pass has a token the stand-in learns at its first listing, which
// no head a later row hands the pass can come before.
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
	{row: "recovered-current", title: "A current head whose terminal webhook was lost is recovered"},
	{row: "recovered-current", title: "A current head whose CI record expired is recovered"},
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

// statesBackdated is how old GitHub's updated_at is in each pull_request delivery of former-head
// and recovered-current: past cireconcile.UnreadGrace (ten minutes), the wait the CI reconcile pass
// leaves a head's own webhooks before it takes the head up, as a delivery GitHub sends late or
// sends again carries the time of the change it reports.
const statesBackdated = 11 * time.Minute

// cireconcileInterval is cireconcile.Interval, which this module cannot import: how far a CI
// reconcile pass moves on the deadline of a head whose record it found still in the bucket
// (advanceExpiry), whatever interval the process runs its passes at.
const cireconcileInterval = 5 * time.Minute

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
		// The Dispatch before-start started again has a CI reconcile pass of its own, with a token
		// of its own: no head is handed that pass before the stand-in knows it.
		if !r.dispatchStarted.IsZero() {
			r.github.awaitReconcileToken(r.dispatchStarted, statesWait)
			r.note("the stand-in of GitHub knows the token of the CI reconcile pass of the Dispatch before-start started again")
		}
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
	r.listener.post("workflow_run", workflowRunHook("requested", pull, head, run))
	r.listener.post("check_run", checkRunHook("completed", pull, head, run))
	written := time.Now()
	r.listener.kill()
	listenerDown = true
	r.note("posted acme-unit's terminal success at %.12s (check run %d) to the listener, which answered 200 once it recorded it, then killed the listener", head, run.id)
	held, err := recordHeld(r.ciRecords, pull.number, head)
	if err != nil || !held {
		r.fail("record-held", "the CI record's bucket holds no record of #%d at %.12s after the listener answered its delivery (%v)", pull.number, head, err)
	}
	if settled := r.bus.settlementsOf(pull.number, from); len(settled) > 0 {
		r.fail("listener-quiet", "UNKNOWN: the listener published %d settlements of #%d before it was killed, so a CI event would reach Dispatch's start", len(settled), pull.number)
	}
	r.note("read back: the CI record's bucket holds #%d at %.12s, and the bus carried no settlement of #%d", pull.number, head, pull.number)

	restarted := time.Now()
	r.dispatchStarted = restarted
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
	r.listener.post("workflow_run", workflowRunHook("requested", pull, head, run))
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, run))
	r.note("posted acme-unit's workflow run, then its terminal success at %.12s (check run %d), its one check_run delivery", head, run.id)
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
	r.listener.post("workflow_run", workflowRunHook("requested", pull, head, running))
	r.listener.post("check_run", checkRunHook("created", pull, head, running))
	r.note("posted acme-unit's check run %d at %.12s in progress; its terminal event is withheld", running.id, head)
	progress := r.awaitState(issue, head, started, "the in-progress delivery", "no-yes-before-terminal", func(event statesEvent) bool {
		return event.id > first.id
	})
	if isYes(progress) {
		r.fail("no-yes-before-terminal", "the state of k3 at %.12s the in-progress run published is %s, before any terminal event", head, progress)
	}
	if progress.ciCase != "not_completed" {
		r.fail("no-yes-before-terminal", "the state of k3 at %.12s while its run goes on is %s, want the CI case not_completed", head, progress)
	}
	time.Sleep(statesHold)
	if yes := r.bus.statesOf(issue.key, "k3", head, started); len(yes) > 0 && isYesAny(yes) {
		r.fail("no-yes-before-terminal", "k3 at %.12s was published yes while its run went on, before its terminal event: %s", head, eventLines(yes))
	}
	if state, reason, ciCase, held := r.publishedState(issue.key, "k3", head); !held || state == "yes" {
		r.fail("no-yes-before-terminal", "Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t) while its run goes on", head, state, reason, ciCase, held)
	}
	r.note("read back: %s, and for %s no yes of k3 at %.12s; Dispatch's check_states holds it not yes", progress, statesHold, head)

	done := running
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	r.github.holds(head, done)
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, done))
	r.note("posted the terminal success of check run %d at %.12s to the listener", done.id, head)
	yes := r.awaitState(issue, head, terminal, "the terminal success", "yes-after-settlement", isYes)
	settled := r.bus.settlementsOf(pull.number, terminal)
	if len(settled) == 0 || settled[0].at.After(yes.at) {
		r.fail("yes-after-settlement", "the yes of k3 at %.12s (%s) came before any settlement of #%d reached the bus (%d since the terminal event)", head, yes, pull.number, len(settled))
	}
	r.note("read back: the listener's settlement of #%d on %s, %s after the terminal event, then %s", pull.number, settled[0].subject,
		settled[0].at.Sub(terminal).Round(time.Millisecond), yes)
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
	updated := time.Now().Add(-statesBackdated)
	running := nextRun("in_progress", "", time.Now())
	r.github.holds(h1, running)
	atH1 := issue.pullAt(h1, updated)
	r.listener.post("workflow_run", workflowRunHook("requested", atH1, h1, running))
	r.listener.post("check_run", checkRunHook("created", atH1, h1, running))
	pull := r.open(issue, h1, updated)
	r.note("posted acme-unit's check run %d at H1 %.12s in progress, then opened #%d at H1 (updated_at %s ago); H1's terminal event never comes",
		running.id, h1, pull.number, statesBackdated)
	atH1State := r.awaitState(issue, h1, from, "the opened delivery", "h1-state", func(event statesEvent) bool { return event.ciCase == "not_completed" || isYes(event) })
	r.note("k3 at H1: %s", atH1State)

	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(h2, success)
	atH2 := issue.pullAt(h2, updated.Add(time.Second))
	r.listener.post("workflow_run", workflowRunHook("requested", atH2, h2, success))
	r.listener.post("check_run", checkRunHook("completed", atH2, h2, success))
	r.github.pull(atH2)
	r.listener.post("pull_request", pullRequestHook("synchronize", atH2, h1))
	r.note("posted acme-unit's terminal success at H2 %.12s (check run %d), then #%d's synchronize from H1 to H2", h2, success.id, pull.number)
	yes := r.awaitState(issue, h2, from, "the move to H2", "h2-yes", isYes)
	r.note("read back: %s", yes)

	// The settles of the move and of H2's settlement have run once H2's yes is published; a yes at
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

	// H2's yes is settled from the head row the move wrote, so a pass that began after it lists that
	// head among the heads it takes up.
	r.awaitPassAfter(yes.at)
	var readSHA *string
	if err := r.dispatchDB.QueryRow(r.t.Context(), `select ci_read_sha from pull_request_heads where lower(repo) = lower($1) and number = $2`,
		liveRepo, pull.number).Scan(&readSHA); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read #%d's head row: %v", pull.number, err)
	}
	if readSHA == nil || *readSHA != h2 {
		r.fail("h2-taken-up", "after a CI reconcile pass that began after the move, #%d's head row was taken up at %v, want H2 %.12s", pull.number, readSHA, h2)
	}
	if reads := r.github.readsOf(h1, from); len(reads) > 0 {
		r.fail("no-read-of-h1", "the stand-in of GitHub was asked for H1 %.12s, a former head: %s", h1, requestLines(reads))
	}
	r.note("read back: a CI reconcile pass after the move took up #%d at H2 %.12s, and no request of any maker read H1 %.12s (%s)", pull.number, h2, h1, r.github.summary(from))
	r.daemonHoldsYes(issue, yes)
	r.noSettlerRequests(from)
}

// awaitSettlement waits for the listener's first settlement of pull request number at or after
// from, taking it only within statesWait of from, and fails assertion naming the wait where none
// comes by then.
func (r *statesProof) awaitSettlement(number int, from time.Time, assertion string) statesSettlement {
	r.t.Helper()
	deadline := from.Add(statesWait)
	for {
		if settled := r.bus.settlementsOf(number, from); len(settled) > 0 && !settled[0].at.After(deadline) {
			return settled[0]
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the listener published no settlement of #%d within %s of %s", number, statesWait, from.UTC().Format("15:04:05.000"))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// awaitPassAfter waits for a CI reconcile pass that began after from to end (Dispatch's
// ci_reconcile_passes), the pass that takes up every head an event left unread by then.
func (r *statesProof) awaitPassAfter(from time.Time) {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		var ended bool
		if err := r.dispatchDB.QueryRow(r.t.Context(), `
			select exists (select 1 from ci_reconcile_passes where started_at > $1 and ended_at is not null)`, from).Scan(&ended); err != nil {
			r.t.Fatalf("read Dispatch's CI reconcile passes: %v", err)
		}
		if ended {
			return
		}
		if time.Now().After(deadline) {
			r.fail("pass", "no CI reconcile pass that began after %s ended within %s", from.UTC().Format(time.RFC3339), statesWait)
		}
		time.Sleep(time.Second)
	}
}

// statesExpiredPrep is the pull request prepareExpired opened for recovered-current's expired
// record: its issue, the pull request, its head, and when the record of that head was written.
type statesExpiredPrep struct {
	issue   *statesIssue
	pull    statesPull
	head    string
	written time.Time
	run     statesRun
	from    time.Time
}

// prepareExpired opens recovered-current's second pull request with acme-unit running at its head,
// before the rows that take the record's lifetime to pass: the in-progress delivery, then the
// opened delivery (updated_at statesBackdated ago), and GitHub's terminal success of the run, whose
// webhook never comes. It reads k3's state there once the record holds the run.
func (r *statesProof) prepareExpired() statesExpiredPrep {
	issue := r.issues["recovered-current"][1]
	prep := statesExpiredPrep{issue: issue, head: issue.head("opened"), from: time.Now()}
	updated := time.Now().Add(-statesBackdated)
	prep.run = nextRun("in_progress", "", time.Now())
	prep.pull = issue.pullAt(prep.head, updated)
	r.github.holds(prep.head, prep.run)
	r.listener.post("workflow_run", workflowRunHook("requested", prep.pull, prep.head, prep.run))
	r.listener.post("check_run", checkRunHook("created", prep.pull, prep.head, prep.run))
	prep.written = time.Now()
	r.open(issue, prep.head, updated)
	done := prep.run
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	r.github.holds(prep.head, done)
	r.note("prepared recovered-current's expiring record: #%d of %s opened at %.12s (updated_at %s ago) with acme-unit's check run %d in progress, recorded at %s; GitHub now holds its terminal success, whose webhook never comes",
		prep.pull.number, issue.key, prep.head, statesBackdated, prep.run.id, prep.written.UTC().Format("15:04:05"))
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
	pull := r.open(issue, head, time.Now().Add(-statesBackdated))
	r.note("opened #%d at %.12s (updated_at %s ago); GitHub holds acme-unit's terminal success there (check run %d), and no webhook of it reaches the listener",
		pull.number, head, statesBackdated, success.id)
	read := r.awaitRead(head, opened, statesWait, "recovery-read")
	r.note("read back: the CI reconcile pass read the check runs of %.12s from GitHub: %s", head, read)
	if early := r.bus.statesOf(issue.key, "k3", head, from); isYesAny(statesBefore(early, read.at)) {
		r.fail("current-yes", "k3 at %.12s was published yes before the CI reconcile pass read it: %s", head, eventLines(early))
	}
	yes := r.awaitState(issue, head, read.at, "the CI reconcile pass's read", "current-yes", isYes)
	if yes.ciCase != "success" {
		r.fail("current-yes", "the yes of k3 at %.12s names the CI case %q, want success", head, yes.ciCase)
	}
	settled := r.awaitSettlement(pull.number, read.at, "current-yes")
	r.note("read back: %s, %s after the read; the listener's settlement of #%d, %s after the read", yes, yes.at.Sub(read.at).Round(time.Millisecond),
		pull.number, settled.at.Sub(read.at).Round(time.Millisecond))
	r.daemonHoldsYes(issue, yes)

	// The expired record.
	before := r.bus.statesOf(expired.issue.key, "k3", expired.head, expired.from)
	if isYesAny(before) {
		r.fail("expired-yes", "k3 at %.12s was published yes while its run went on: %s", expired.head, eventLines(before))
	}
	r.note("k3 at %.12s of %s while its record holds the run in progress: %s", expired.head, expired.issue.key, eventLines(before))
	gone := r.awaitExpired(expired)
	r.note("read back: the record of #%d at %.12s left the CI record's bucket, seen %s after its write", expired.pull.number, expired.head, gone.Sub(expired.written).Round(time.Second))
	// A pass that probes the bucket a moment before the broker drops the record finds it there and
	// checks again an Interval on (cireconcile's advanceExpiry), so the read may come that much
	// later. The pass reads no head whose record carries it (the record of a webhook, holding a
	// run), so any read of He since the preparation is one made after its record went.
	again := r.awaitRead(expired.head, expired.from, statesWait+cireconcileInterval, "expired-recovery-read")
	r.note("read back: the CI reconcile pass read the check runs of %.12s from GitHub again: %s", expired.head, again)
	yesAgain := r.awaitState(expired.issue, expired.head, again.at, "the CI reconcile pass's read of the expired head", "expired-yes", isYes)
	settledAgain := r.awaitSettlement(expired.pull.number, again.at, "expired-yes")
	r.note("read back: %s, %s after the read; the listener's settlement of #%d, %s after the read", yesAgain, yesAgain.at.Sub(again.at).Round(time.Millisecond),
		expired.pull.number, settledAgain.at.Sub(again.at).Round(time.Millisecond))
	r.daemonHoldsYes(expired.issue, yesAgain)
	r.noSettlerRequests(from)
	r.noSettlerRequests(expired.from)
}

// awaitRead waits up to within for the CI reconcile pass's read of head's check runs at or after
// from, and ends the row at assertion where none comes.
func (r *statesProof) awaitRead(head string, from time.Time, within time.Duration, assertion string) statesLoggedRequest {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		for _, request := range r.github.readsOf(head, from) {
			if request.maker == statesMakerReconcile && strings.HasSuffix(request.path, "/check-runs") {
				return request
			}
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the CI reconcile pass read no check runs of %.12s from GitHub within %s; the stand-in was asked: %s",
				head, within, requestLines(r.github.readsOf(head, from)))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// awaitExpired waits for the record of expired's head to leave the CI record's bucket, which its age
// limit does statesRecordLifetime after the record's last write, and answers when it saw that: the
// bucket holding no record of the head, or the CI reconcile pass's read of the head, which it makes
// only once the record that carried the head is gone, and whose write can land between two of
// these polls.
func (r *statesProof) awaitExpired(expired statesExpiredPrep) time.Time {
	r.t.Helper()
	deadline := expired.written.Add(statesRecordLifetime + statesWait)
	for {
		held, err := recordHeld(r.ciRecords, expired.pull.number, expired.head)
		if err != nil {
			r.t.Fatalf("read the CI record's bucket: %v", err)
		}
		if !held {
			return time.Now()
		}
		for _, request := range r.github.readsOf(expired.head, expired.from) {
			if request.maker == statesMakerReconcile {
				return request.at
			}
		}
		if time.Now().After(deadline) {
			r.fail("expired", "the CI record's bucket still holds #%d at %.12s %s after its write", expired.pull.number, expired.head, time.Since(expired.written).Round(time.Second))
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
