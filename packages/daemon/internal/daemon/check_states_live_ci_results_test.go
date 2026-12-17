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
// the listener's CI record of the head, read through delivery.CIRecords, and never from GitHub, and
// stores that state, sending it to nobody. Each row drives one issue of its own, whose Verification
// document holds k3, a before_merge check whose ci_check names the CI job acme-unit, and its one
// pull request on liveRepo; every webhook goes to the real listener, and each state is read as
// Dispatch's check_states holds it. In every row the stand-in of GitHub's log holds no request
// attributable to state settlement (settler-requests), and Dispatch stores the row's states naming
// no event and raises no serial, the broker carries no check.state_changed of the row's issue, and
// the daemon holds no state of it (storedNotSent: states-stored, no-state-event,
// daemon-holds-none).
//
//   - before-start: #n opens at H, and Dispatch stores k3 there not yes (head-state); with Dispatch
//     stopped, the terminal success of acme-unit at H reaches the listener, which records it and is
//     killed before its summary loop settles it, so no CI event of it reaches the bus. Dispatch
//     starts again, and with the listener still down, it stores k3 at H yes (initial-event). The
//     listener then starts again.
//   - record-only: #n opens at H, and Dispatch stores k3 there not yes (head-state); acme-unit's one
//     check_run delivery is its terminal success: the record holds it, the listener settles the
//     head, and Dispatch stores k3 at H yes (yes).
//   - late-terminal: #n opens at H and acme-unit's check run starts (in_progress): the state of k3
//     at H Dispatch stores then is not yes, with the CI case not_completed
//     (no-yes-before-terminal), and for statesHold after it Dispatch stores no yes. Then its
//     terminal success arrives at the listener, which settles the head, and Dispatch stores k3 at H
//     yes after that settlement (yes-after-settlement).
//   - former-head: #n opens at H1 while acme-unit runs there, the terminal success of acme-unit at
//     H2 is recorded, and #n moves from H1 to H2 (synchronize). Dispatch stores k3 at H2 yes
//     (h2-yes), and for statesHold after it k3 at H1 not yes (no-yes-at-h1); once a CI reconcile
//     pass has run past the move and taken up H2 (h2-taken-up), no request of any maker has read H1
//     from GitHub (no-read-of-h1). Both of #n's events carry GitHub's updated_at of more than
//     cireconcile.UnreadGrace ago, so the pass takes each head up at once, as it takes up a head
//     whose webhooks have had their grace.
//   - recovered-current: two pull requests whose events are as old (statesBackdated). #c opens at
//     Hc and no webhook of acme-unit at Hc ever reaches the listener, while GitHub holds its
//     terminal success: the CI reconcile pass reads Hc from GitHub (recovery-read), writes the run
//     into the record, and Dispatch stores k3 at Hc yes after that read and never before it
//     (current-yes), and the listener settles Hc after the read (current-settled). The pass stores
//     the state from the record it repaired, so the yes and the settlement come in either order. #e
//     was opened at He with acme-unit running there before the first row (prepareExpired), and
//     GitHub holds its terminal success since: the record of He expires (expired), the pass reads
//     He again (expired-recovery-read), and Dispatch stores k3 at He yes after that read
//     (expired-yes), and the listener settles #e after it (expired-settled), in either order.

// statesCIResultsGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesCIResultsGroup = "ci-results-from-record"

// The rows of the group, in the order a run makes them. before-start comes first: it restarts
// Dispatch, whose new CI reconcile pass has a token the stand-in learns at its first listing, which
// no head a later row hands the pass can come before.
var statesCIResultsRows = []string{"before-start", "record-only", "late-terminal", "former-head", "recovered-current"}

// statesCIResultsIssues is each issue of the group, by its row.
var statesCIResultsIssues = []statesIssueSpec{
	{row: "before-start", title: "A terminal success held before the settler starts is stored at its first pass"},
	{row: "record-only", title: "A terminal success in the CI record is stored yes"},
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

// statesHold is how long late-terminal and former-head watch for a yes that must not come: well
// past the settler's sweep (a second) and the listener's debounce (five seconds).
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

// openedNotYes waits for Dispatch to store the first state of k3 at head of issue, whose pull
// request was just opened there with no run of acme-unit in the record, and ends the row at
// head-state unless it is not yes: a yes later in the row is then a change Dispatch stored.
func (r *statesProof) openedNotYes(issue *statesIssue, head string) statesStoredState {
	r.t.Helper()
	first := r.awaitStored(issue, "k3", head, "the opened delivery", "head-state", func(statesStoredState) bool { return true })
	if isYes(first) {
		r.fail("head-state", "Dispatch stored k3 at %.12s of %s as %s once its pull request opened, before any run of %s reached the record", head, issue.key, first, statesCIJob)
	}
	return first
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
	first := r.openedNotYes(issue, head)
	r.note("opened #%d at %.12s: Dispatch stores k3 there %s", pull.number, head, first)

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
	yes := r.awaitStored(issue, "k3", head, "Dispatch's start", "initial-event", isYes)
	if yes.ciCase != "success" {
		r.fail("initial-event", "Dispatch stored the yes of k3 at %.12s with the CI case %q, want success", head, yes.ciCase)
	}
	if settled := r.bus.settlementsOf(pull.number, written); len(settled) > 0 {
		r.fail("no-ci-event", "the bus carried %d settlements of #%d between the record's write and the yes, so the yes did not come from the start alone", len(settled), pull.number)
	}
	r.note("read back: Dispatch stores k3 at %.12s %s, read %s after its start; no CI event of #%d reached the bus", head, yes, yes.at.Sub(restarted).Round(time.Millisecond), pull.number)
	r.listener.start()
	listenerDown = false
	r.note("started the listener again")
	r.storedNotSent(issue, head)
	r.noSettlerRequests(from)
}

// recordOnly is the row record-only (the group's comment).
func (r *statesProof) recordOnly() {
	issue := r.issues["record-only"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	first := r.openedNotYes(issue, head)
	r.note("opened #%d at %.12s: Dispatch stores k3 there %s", pull.number, head, first)
	run := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(head, run)
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, run))
	r.note("posted acme-unit's terminal success at %.12s (check run %d), its one delivery", head, run.id)
	yes := r.awaitStored(issue, "k3", head, "the terminal success", "yes", isYes)
	if yes.ciCase != "success" {
		r.fail("yes", "Dispatch stored the yes of k3 at %.12s with the CI case %q, want success", head, yes.ciCase)
	}
	r.note("read back: Dispatch stores k3 at %.12s %s, read %s after the delivery", head, yes, yes.at.Sub(terminal).Round(time.Millisecond))
	r.storedNotSent(issue, head)
	r.noSettlerRequests(from)
}

// lateTerminal is the row late-terminal (the group's comment).
func (r *statesProof) lateTerminal() {
	issue := r.issues["late-terminal"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	first := r.openedNotYes(issue, head)
	r.note("opened #%d at %.12s: Dispatch stores k3 there %s", pull.number, head, first)

	started := time.Now()
	running := nextRun("in_progress", "", started)
	r.github.holds(head, running)
	r.listener.post("check_run", checkRunHook("created", pull, head, running))
	r.note("posted acme-unit's check run %d at %.12s in progress; its terminal event is withheld", running.id, head)
	progress := r.awaitStored(issue, "k3", head, "the in-progress delivery", "no-yes-before-terminal", func(stored statesStoredState) bool {
		return stored.ciCase == "not_completed" || isYes(stored)
	})
	if isYes(progress) {
		r.fail("no-yes-before-terminal", "Dispatch stored k3 at %.12s as %s while its run goes on, before any terminal event", head, progress)
	}
	r.neverYes(issue, "k3", head, statesHold, "no-yes-before-terminal", "its run goes on, before its terminal event")
	r.note("read back: Dispatch stores k3 at %.12s %s, and for %s no yes", head, progress, statesHold)

	done := running
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	r.github.holds(head, done)
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, head, done))
	r.note("posted the terminal success of check run %d at %.12s to the listener", done.id, head)
	yes := r.awaitStored(issue, "k3", head, "the terminal success", "yes-after-settlement", isYes)
	settled := r.bus.settlementsOf(pull.number, terminal)
	if len(settled) == 0 || settled[0].at.After(yes.at) {
		r.fail("yes-after-settlement", "Dispatch stored the yes of k3 at %.12s (%s) before any settlement of #%d reached the bus (%d since the terminal event)", head, yes, pull.number, len(settled))
	}
	r.note("read back: the listener's settlement of #%d on %s, %s after the terminal event, then Dispatch stores k3 %s", pull.number, settled[0].subject,
		settled[0].at.Sub(terminal).Round(time.Millisecond), yes)
	r.storedNotSent(issue, head)
	r.noSettlerRequests(from)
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
	r.listener.post("check_run", checkRunHook("created", atH1, h1, running))
	pull := r.open(issue, h1, updated)
	r.note("posted acme-unit's check run %d at H1 %.12s in progress, then opened #%d at H1 (updated_at %s ago); H1's terminal event never comes",
		running.id, h1, pull.number, statesBackdated)
	atH1State := r.awaitStored(issue, "k3", h1, "the opened delivery", "h1-state", func(stored statesStoredState) bool {
		return stored.ciCase == "not_completed" || isYes(stored)
	})
	r.note("Dispatch stores k3 at H1 %s", atH1State)

	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(h2, success)
	atH2 := issue.pullAt(h2, updated.Add(time.Second))
	r.listener.post("check_run", checkRunHook("completed", atH2, h2, success))
	r.github.pull(atH2)
	r.listener.post("pull_request", pullRequestHook("synchronize", atH2, h1))
	r.note("posted acme-unit's terminal success at H2 %.12s (check run %d), then #%d's synchronize from H1 to H2", h2, success.id, pull.number)
	yes := r.awaitStored(issue, "k3", h2, "the move to H2", "h2-yes", isYes)
	r.note("read back: Dispatch stores k3 at H2 %s", yes)

	// The settles of the move and of H2's settlement have run once H2's yes is stored; a yes at H1
	// would come from one of them.
	r.neverYes(issue, "k3", h1, statesHold, "no-yes-at-h1", "the former head took H2's success")
	if stored, held := r.storedState(issue.key, "k3", h1); !held || isYes(stored) {
		r.fail("no-yes-at-h1", "Dispatch stores k3 at H1 %.12s as %s (held %t), want not yes", h1, stored, held)
	}
	r.note("read back: for %s after H2's yes Dispatch stored no yes of k3 at H1", statesHold)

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
	r.storedNotSent(issue, h1, h2)
	r.noSettlerRequests(from)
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
// webhook never comes.
func (r *statesProof) prepareExpired() statesExpiredPrep {
	issue := r.issues["recovered-current"][1]
	prep := statesExpiredPrep{issue: issue, head: issue.head("opened"), from: time.Now()}
	updated := time.Now().Add(-statesBackdated)
	prep.run = nextRun("in_progress", "", time.Now())
	prep.pull = issue.pullAt(prep.head, updated)
	r.github.holds(prep.head, prep.run)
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
	read := r.readBeforeYes(issue, head, opened, statesWait, "recovery-read", "current-yes")
	r.note("read back: the CI reconcile pass read the check runs of %.12s from GitHub, and Dispatch stored no yes of k3 there before it: %s", head, read)
	yes := r.awaitStored(issue, "k3", head, "the CI reconcile pass's read", "current-yes", isYes)
	if yes.ciCase != "success" {
		r.fail("current-yes", "Dispatch stored the yes of k3 at %.12s with the CI case %q, want success", head, yes.ciCase)
	}
	settled := r.awaitSettlement(pull.number, read.at, "current-settled")
	r.note("read back: after the read, Dispatch stores k3 %s, and the listener settles #%d %s after the read", yes, pull.number, settled.at.Sub(read.at).Round(time.Millisecond))
	r.storedNotSent(issue, head)

	// The expired record.
	if stored, held := r.storedState(expired.issue.key, "k3", expired.head); held && isYes(stored) {
		r.fail("expired-yes", "Dispatch stores k3 at %.12s as %s while its run goes on", expired.head, stored)
	}
	gone := r.awaitExpired(expired)
	r.note("read back: the record of #%d at %.12s left the CI record's bucket, seen %s after its write", expired.pull.number, expired.head, gone.Sub(expired.written).Round(time.Second))
	// A pass that probes the bucket a moment before the broker drops the record finds it there and
	// checks again an Interval on (cireconcile's advanceExpiry), so the read may come that much
	// later. The pass reads no head whose record carries it (the record of a webhook, holding a
	// run), so any read of He since the preparation is one made after its record went.
	again := r.readBeforeYes(expired.issue, expired.head, expired.from, statesWait+cireconcileInterval, "expired-recovery-read", "expired-yes")
	r.note("read back: the CI reconcile pass read the check runs of %.12s from GitHub again, and Dispatch stored no yes of k3 there before it: %s", expired.head, again)
	yesAgain := r.awaitStored(expired.issue, "k3", expired.head, "the CI reconcile pass's read of the expired head", "expired-yes", isYes)
	settledAgain := r.awaitSettlement(expired.pull.number, again.at, "expired-settled")
	r.note("read back: after the read, Dispatch stores k3 %s, and the listener settles #%d %s after the read", yesAgain, expired.pull.number,
		settledAgain.at.Sub(again.at).Round(time.Millisecond))
	r.storedNotSent(expired.issue, expired.head)
	r.noSettlerRequests(from)
	r.noSettlerRequests(expired.from)
}

// awaitSettlement waits up to statesWait for the listener's first settlement of pull request number
// at or after from on the bus, and ends the row at assertion where none comes. The CI reconcile
// pass stores the state from the record it repaired, so the settlement can come after the state.
func (r *statesProof) awaitSettlement(number int, from time.Time, assertion string) statesSettlement {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		if settled := r.bus.settlementsOf(number, from); len(settled) > 0 {
			return settled[0]
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the listener published no settlement of #%d within %s of the CI reconcile pass's read", number, statesWait)
			return statesSettlement{}
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// readBeforeYes waits up to within for the CI reconcile pass's read of head's check runs at or
// after from, and ends the row at readAssertion where none comes. Each poll reads Dispatch's stored
// state of k3 at head of issue before it reads the stand-in's log, so a yes it reads in a poll
// whose read of the log then finds no such read was stored before the read, and ends the row at
// yesAssertion.
func (r *statesProof) readBeforeYes(issue *statesIssue, head string, from time.Time, within time.Duration, readAssertion, yesAssertion string) statesLoggedRequest {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		stored, held := r.storedState(issue.key, "k3", head)
		for _, request := range r.github.readsOf(head, from) {
			if request.maker == statesMakerReconcile && strings.HasSuffix(request.path, "/check-runs") {
				return request
			}
		}
		if held && isYes(stored) {
			r.fail(yesAssertion, "Dispatch stored k3 at %.12s of %s as %s before the CI reconcile pass read it from GitHub", head, issue.key, stored)
		}
		if time.Now().After(deadline) {
			r.fail(readAssertion, "the CI reconcile pass read no check runs of %.12s from GitHub within %s; the stand-in was asked: %s",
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
