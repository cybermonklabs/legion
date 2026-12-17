//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"time"
)

// The case group ci-status-fallback: where no counted check run of a CI check's name is at the
// head, Dispatch takes the newest commit status of that context, in any state, and accepts it only
// from the repository's trusted CI status identity, the login and account id `status_creator` of
// its `.dispatch/ci-checks.yaml` names (statesTrustedCreator). Statuses reach the CI record only
// from the CI reconcile pass's read of the head's statuses (newest first, each with its creator),
// so every row's pull request is opened with GitHub's updated_at past the pass's grace, and what
// GitHub holds of its head is told to the stand-in before; only older-delivery posts check_run and
// workflow_run deliveries, of acme-lint, a check run no Verification document names. Each
// state is read as Dispatch published it on the broker, as Dispatch's check_states holds it, and as
// the daemon took it; a status-derived answer names its source by its result id (ci-status:
// followed by the status's context, created_at, creator and creator_id) and its repository and
// head by the event's. Each row whose check must not pass waits, after its input reached the
// record, for the state that input decided -- no, CI case absent, on no CI result -- held by
// Dispatch's check_states and the daemon, and then holds that no yes comes for statesHold: a head
// with no record reads unknown, read_failed, so absent is a decision made from the record. In
// every row the stand-in's log holds no request attributable to state settlement
// (settler-requests). k3's name is ci.
//
//   - trusted-success: the newest status of ci is a trusted success: the pass reads it
//     (status-read), k3 is published yes with the status as its source (status-yes), and the
//     record holds the status with its creator (record).
//   - wrong-writer: an untrusted success alone (another login and id); a trusted failure, then a
//     newer success of the trusted login under another id; a trusted success, then a newer success
//     of another login under the trusted id. In each the record holds the newest status with its
//     creator (status-read), k3 is published no, absent (untrusted-no-pass), never yes and on no
//     status.
//   - newer-pending: a trusted success, then a newer trusted pending, beside a failed check run of
//     ci whose suite's event GitHub does not list: k3 is published no on the run (run-decides).
//     Dispatch is stopped, a workflow_run delivery classifies the run's suite workflow_dispatch,
//     which removes the run (classified), and Dispatch is started again, and the stand-in learns
//     its new CI reconcile pass's token: the first state of k3 after the start is no, CI case
//     not_completed, on no result, and k3 is never yes after it (pending-after-restart); the
//     record still holds the pending status with its creator (record-pending).
//   - newer-failure and newer-error: a trusted success, then a newer trusted failure or error: k3
//     is published not yes with the newer status as its source (newest-not-pass), and never yes.
//   - older-delivery, with the listener started again with verify on: GitHub holds a trusted
//     success of ci at H, and the stand-in holds open the CI reconcile pass's read of H's statuses,
//     begun then (older-read). GitHub then holds a newer trusted failure, and acme-lint's success,
//     whose deliveries make the listener ask Dispatch to verify H: within the bound on the held
//     read, the verify loop reads H's statuses and writes the failure, and the record holds it with
//     a verified revision (newer-applied). The held read is then answered with the older success
//     alone -- once k3 was published no with the failure as its source, or at that bound -- and
//     the pass goes on to list the CI-results runs, which it does after its heads: the record still
//     holds the failure, read whole (older-does-not-replace); k3's answer stands on the failure
//     (newer-applied), k3 is never yes, and its newest state stands on the failure, held by
//     Dispatch and the daemon (older-does-not-replace).
//   - counted-run-wins: a counted run of ci queued, running, failed or passed, each with a trusted
//     status of the other outcome (success, or failure beside the passed run), and a failed run
//     whose suite's event GitHub does not list beside a trusted success: each answer is the run's
//     (run-decides) and stays it, and the record holds the unlisted suite with no event
//     (unknown-counts).
//   - excluded-run-ignored: a trusted success beside a success, and beside a failure, of ci in a
//     suite GitHub lists as workflow_dispatch: k3 is published yes with the status as its source
//     (status-yes) and stays yes, and the record holds the suite's event and not its run
//     (excluded).
//   - no-identity: the repository's file is imported again naming only an App whose id is the
//     trusted creator's account id, and no status identity (app-only-map): a success of that
//     creator is read (status-read), k3 is published no, absent, and never yes (no-identity). The
//     file is imported back afterwards (map-restored).
//   - incomplete-record: a record as the release before wrote it, holding a success of ci with no
//     creator, written before #n opens, whose first state of k3 is no, absent, and never yes, the
//     record still with no creator (legacy-status); and a head where GitHub holds a trusted
//     success of ci: the pass reads it and k3 is published yes on it (trusted-first). GitHub then
//     refuses to read the head's statuses, and Dispatch is started again, whose first pass reads
//     the head: the read is refused (403), the record marks its statuses unread and still keeps the
//     success, and k3 is published unknown, read_failed, on no result, held by Dispatch and the
//     daemon, and never yes after it (incomplete-read).
//   - no-status: GitHub holds a passed run of acme-lint and no run and no status of ci: k3 is
//     published no, absent, never yes, and on no CI result (no-status).
//   - other-head: a trusted success at H2 only, and a passed run of acme-lint at H1; #n opens at
//     H1, the pass reads H1 and k3 there is published no, absent (h1-read); #n moves to H2, and k3
//     at H2 is published yes with the status at H2 as its source (h2-yes); k3 at H1 is never yes,
//     and stays no in Dispatch and the daemon (no-yes-at-h1).
//   - verdict-status: trusted successes named Legion verification and legion-verdict, beside the
//     checks kv1 and kv2 those names prove: the record holds both (status-read), and each check is
//     published no, absent, and never yes (verdict-not-proved).

// statesCIStatusGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesCIStatusGroup = "ci-status-fallback"

// statesCIStatusRows is the group's rows, in the order a run makes them.
var statesCIStatusRows = []string{
	"trusted-success", "wrong-writer", "newer-pending", "newer-failure", "newer-error", "older-delivery",
	"counted-run-wins", "excluded-run-ignored", "no-identity", "incomplete-record", "no-status", "other-head", "verdict-status",
}

// statesStatusCheck is the name k3 of the group's issues proves.
const statesStatusCheck = "ci"

// statesVerdictVerification is verdict-status's Verification document: two checks, each proved by
// a check run the verdict App alone may write.
const statesVerdictVerification = `:::check{#kv1 when="before_merge" ci_check="Legion verification" negative_control="A verification run that fails."}
The Legion verification check run passes at the head.
:::

:::check{#kv2 when="before_merge" ci_check="legion-verdict" negative_control="A verdict run that fails."}
The legion-verdict check run passes at the head.
:::
`

// The accounts no row trusts: another login and id, the trusted login under another id, and
// another login under the trusted id.
var (
	statesStranger     = statesAccount{login: "mallory", id: 6060}
	statesLoginOtherID = statesAccount{login: statesTrustedCreator.login, id: 7070}
	statesOtherLoginID = statesAccount{login: "acme-ci-fork", id: statesTrustedCreator.id}
)

// statesCIStatusIssues is each issue of the group, by its row.
var statesCIStatusIssues = func() []statesIssueSpec {
	ci := statesCIDocument(statesStatusCheck)
	spec := func(row, title string) statesIssueSpec {
		return statesIssueSpec{row: row, title: title, verification: ci}
	}
	return []statesIssueSpec{
		spec("trusted-success", "A trusted CI status success proves the check"),
		spec("wrong-writer", "An untrusted status success proves nothing"),
		spec("wrong-writer", "A newer status of the trusted login under another id proves nothing"),
		spec("wrong-writer", "A newer status of another login under the trusted id proves nothing"),
		spec("newer-pending", "A newer trusted pending status takes back the success"),
		spec("newer-failure", "A newer trusted failure status is no pass"),
		spec("newer-error", "A newer trusted error status is no pass"),
		spec("older-delivery", "An older status read later does not replace the newest"),
		spec("counted-run-wins", "A queued counted run decides over a trusted success status"),
		spec("counted-run-wins", "A running counted run decides over a trusted success status"),
		spec("counted-run-wins", "A failed counted run decides over a trusted success status"),
		spec("counted-run-wins", "A passed counted run decides over a trusted failure status"),
		spec("counted-run-wins", "A run of an unknown event decides over a trusted success status"),
		spec("excluded-run-ignored", "A trusted status proves the check beside a passed run by hand"),
		spec("excluded-run-ignored", "A trusted status proves the check beside a failed run by hand"),
		spec("no-identity", "A repository with no status identity trusts no status"),
		spec("incomplete-record", "A status recorded with no creator proves nothing"),
		spec("incomplete-record", "A head whose statuses cannot be read is not passed"),
		spec("no-status", "A head with no status and no run is not passed"),
		spec("other-head", "A status at another head proves nothing here"),
		{row: "verdict-status", title: "A status never stands in for the verdict check runs", verification: statesVerdictVerification},
	}
}()

// ciStatusFallback makes the group (group).
func (r *statesProof) ciStatusFallback() {
	r.group(statesCIStatusGroup, statesCIStatusRows, map[string]func(){
		"trusted-success":      r.trustedSuccess,
		"wrong-writer":         r.wrongWriter,
		"newer-pending":        r.newerPending,
		"newer-failure":        func() { r.newestTrustedNotPass("newer-failure", "failure") },
		"newer-error":          func() { r.newestTrustedNotPass("newer-error", "error") },
		"older-delivery":       r.olderDelivery,
		"counted-run-wins":     r.countedRunWins,
		"excluded-run-ignored": r.excludedRunIgnored,
		"no-identity":          r.noIdentity,
		"incomplete-record":    r.incompleteRecord,
		"no-status":            r.noStatus,
		"other-head":           r.otherHead,
		"verdict-status":       r.verdictStatus,
	})
}

// openForPass opens issue's pull request at head with GitHub's updated_at past the CI reconcile
// pass's grace, so its next pass reads head, and answers the pull request and when it was opened.
func (r *statesProof) openForPass(issue *statesIssue, head string) (statesPull, time.Time) {
	opened := time.Now()
	pull := r.open(issue, head, backdated())
	r.note("opened #%d of %s at %.12s (updated_at %s ago)", pull.number, issue.key, head, statesBackdated)
	return pull, opened
}

// statusIs is a judge of the record that holds s as the newest status of its context, with its
// state, its created_at as GitHub wrote it, and its creator's login and account id.
func statusIs(s statesStatus) func(statesRecord) string {
	return func(record statesRecord) string {
		held, ok := record.Statuses[s.context]
		created := s.createdAt.UTC().Format(time.RFC3339)
		if !ok || held.State != s.state || held.CreatedAt != created || held.CreatorLogin != s.creator.login || held.CreatorID != s.creator.id {
			return fmt.Sprintf("it holds %+v (held %t) as the status of %s, want %s created %s by %s (%d)", held, ok, s.context, s.state, created, s.creator.login, s.creator.id)
		}
		return ""
	}
}

// isStatusAnswer judges a state that stands on a status: a yes where yes says so, else not yes.
func isStatusAnswer(yes bool) func(statesEvent) bool {
	return func(event statesEvent) bool { return isYes(event) == yes && fromAnyStatus(event) }
}

// trustedSuccess is the row trusted-success (the group's comment).
func (r *statesProof) trustedSuccess() {
	issue := r.issues["trusted-success"][0]
	from := time.Now()
	head := issue.head("opened")
	success := ciStatus(statesStatusCheck, "success", time.Minute, statesTrustedCreator)
	r.github.holdsStatuses(head, success)
	pull, opened := r.openForPass(issue, head)
	read := r.awaitPassRead(head, opened, statesWait, "status-read", "/statuses")
	r.note("read back: the CI reconcile pass read the statuses of %.12s: %s", head, read)
	yes := r.awaitCheck(issue, "k3", head, read.at, "the pass's read", "status-yes", isYes)
	r.wantStatusSource(yes, success, head, "status-yes")
	r.heldAs(issue, yes, "status-yes")
	r.recordHolds(pull.number, head, "record", statusIs(success))
	r.noSettlerRequests(from)
}

// wrongWriter is the row wrong-writer (the group's comment).
func (r *statesProof) wrongWriter() {
	issues := r.issues["wrong-writer"]
	from := time.Now()
	held := [][]statesStatus{
		{ciStatus(statesStatusCheck, "success", time.Minute, statesStranger)},
		{ciStatus(statesStatusCheck, "success", time.Minute, statesLoginOtherID), ciStatus(statesStatusCheck, "failure", 2*time.Minute, statesTrustedCreator)},
		{ciStatus(statesStatusCheck, "success", time.Minute, statesOtherLoginID), ciStatus(statesStatusCheck, "success", 2*time.Minute, statesTrustedCreator)},
	}
	pulls := make([]statesPull, len(issues))
	opened := make([]time.Time, len(issues))
	for i, issue := range issues {
		r.github.holdsStatuses(issue.head("opened"), held[i]...)
		pulls[i], opened[i] = r.openForPass(issue, issue.head("opened"))
	}
	for i, issue := range issues {
		head := issue.head("opened")
		read := r.awaitPassRead(head, opened[i], statesWait, "status-read", "/statuses")
		newest := held[i][0]
		r.recordHolds(pulls[i].number, head, "status-read", statusIs(newest))
		r.note("read back: the record of #%d holds the newest status of ci, %s by %s (%d)", pulls[i].number, newest.state, newest.creator.login, newest.creator.id)
		r.decidedAbsent(issue, "k3", head, read.at, "the pass's read", "untrusted-no-pass")
	}
	time.Sleep(statesHold)
	for _, issue := range issues {
		head := issue.head("opened")
		r.neverYes(issue, "k3", head, from, "untrusted-no-pass")
		for _, event := range r.bus.statesOf(issue.key, "k3", head, from) {
			if fromAnyStatus(event) {
				r.fail("untrusted-no-pass", "%s stands on a status, though the newest status of ci is not the trusted identity's", event)
			}
		}
	}
	r.noSettlerRequests(from)
}

// newerPending is the row newer-pending (the group's comment).
func (r *statesProof) newerPending() {
	issue := r.issues["newer-pending"][0]
	from := time.Now()
	head := issue.head("opened")
	unknown := nextID()
	failed := ciRun(statesStatusCheck, "completed", "failure", unknown)
	success := ciStatus(statesStatusCheck, "success", 2*time.Minute, statesTrustedCreator)
	pending := ciStatus(statesStatusCheck, "pending", time.Minute, statesTrustedCreator)
	r.github.holds(head, failed)
	r.github.holdsStatuses(head, pending, success)
	pull, opened := r.openForPass(issue, head)
	r.note("GitHub holds ci's failed check run %d of suite %d, whose event its listing of workflow runs does not name, and the statuses of ci: a trusted success, then a newer trusted pending", failed.id, unknown)
	read := r.awaitPassRead(head, opened, statesWait, "status-read", "/statuses")
	r.note("read back: the CI reconcile pass read the statuses of %.12s: %s", head, read)
	byRun := r.awaitCheck(issue, "k3", head, read.at, "the pass's read", "run-decides", isCIFailure(failed))
	r.note("read back: %s", byRun)

	restarted := r.restartDispatch(func() {
		r.sendWorkflowRun(pull, head, workflowRun(unknown, "workflow_dispatch", failed))
		r.recordHolds(pull.number, head, "classified", func(record statesRecord) string {
			return firstWrong(eventIs(record, failed, "workflow_dispatch"), lacksRun(record, failed))
		})
		r.note("posted suite %d's workflow_run (workflow_dispatch) to the listener; the record holds the event and not the run", unknown)
	})
	after := r.awaitCheck(issue, "k3", head, restarted, "Dispatch's start", "pending-after-restart", anyState)
	if isYes(after) || after.ciCase != "not_completed" || !fromNoCI(after) {
		r.fail("pending-after-restart", "the first state of k3 after Dispatch's start is %s, want no, case not_completed, on no result, from the newest status, which is pending", after)
	}
	r.note("read back: %s after Dispatch's start", after)
	r.heldAs(issue, after, "pending-after-restart")
	time.Sleep(statesHold)
	r.neverYes(issue, "k3", head, restarted, "pending-after-restart")
	r.recordHolds(pull.number, head, "record-pending", statusIs(pending))
	r.note("read back: the record holds the pending status of ci with its creator, through the read, the listener's write and Dispatch's restart")
	r.noSettlerRequests(from)
}

// newestTrustedNotPass is the row named row, newer-failure or newer-error (the group's comment): a
// trusted success, then a newer trusted status in state.
func (r *statesProof) newestTrustedNotPass(row, state string) {
	issue := r.issues[row][0]
	from := time.Now()
	head := issue.head("opened")
	newer := ciStatus(statesStatusCheck, state, time.Minute, statesTrustedCreator)
	r.github.holdsStatuses(head, newer, ciStatus(statesStatusCheck, "success", 2*time.Minute, statesTrustedCreator))
	pull, opened := r.openForPass(issue, head)
	read := r.awaitPassRead(head, opened, statesWait, "status-read", "/statuses")
	r.note("read back: the CI reconcile pass read the statuses of %.12s: %s", head, read)
	answer := r.awaitCheck(issue, "k3", head, read.at, "the pass's read", "newest-not-pass", isStatusAnswer(false))
	r.wantStatusSource(answer, newer, head, "newest-not-pass")
	r.heldAs(issue, answer, "newest-not-pass")
	r.recordHolds(pull.number, head, "newest-not-pass", statusIs(newer))
	time.Sleep(statesHold)
	r.neverYes(issue, "k3", head, from, "newest-not-pass")
	r.noSettlerRequests(from)
}

// statesHeldReadBound is how long older-delivery holds the CI reconcile pass's read of a head's
// statuses open at most: within Dispatch's bound on one GitHub request (githubapp.RequestTimeout,
// twenty seconds), past which the pass would give the read up and write none of it.
const statesHeldReadBound = 16 * time.Second

// olderDelivery is the row older-delivery (the group's comment), with the listener's verify on.
func (r *statesProof) olderDelivery() {
	r.withVerifyingListener(r.olderDeliveryVerified)
}

// olderDeliveryVerified is older-delivery while the listener's verify is on: the CI reconcile
// pass's read of the head's statuses, begun while GitHub held only the older success, is held open
// until Dispatch's verify loop has read and written the newer failure, and is answered then.
func (r *statesProof) olderDeliveryVerified() {
	issue := r.issues["older-delivery"][0]
	from := time.Now()
	head := issue.head("opened")
	older := ciStatus(statesStatusCheck, "success", 3*time.Minute, statesTrustedCreator)
	newer := ciStatus(statesStatusCheck, "failure", time.Minute, statesTrustedCreator)
	r.github.holdsStatuses(head, older)
	held := r.github.holdNextStatusesRead(head)
	defer held.let()
	pull, _ := r.openForPass(issue, head)
	r.note("GitHub holds a trusted success of ci at H %.12s, created %s; the stand-in will hold the next read of H's statuses open",
		head, older.createdAt.UTC().Format(time.RFC3339))
	select {
	case <-held.arrived:
	case <-time.After(statesWait):
		r.fail("older-read", "the CI reconcile pass read no statuses of %.12s within %s; the stand-in was asked: %s", head, statesWait, requestLines(r.github.readsOf(head, from)))
	}
	letBy := held.arrivedAt.Add(statesHeldReadBound)
	r.note("the CI reconcile pass's read of H's statuses arrived at %s; the stand-in holds it, to answer with the success alone",
		held.arrivedAt.UTC().Format("15:04:05.000"))

	suite := nextID()
	lint := ciRun(statesOtherJob, "completed", "success", suite)
	lintRun := workflowRun(suite, "pull_request", lint)
	r.github.holdsStatuses(head, newer, older)
	r.github.holds(head, lint)
	r.github.holdsWorkflowRuns(head, lintRun)
	r.sendWorkflowRun(pull, head, lintRun)
	r.sendRun(pull, head, lint)
	r.note("GitHub now holds a newer trusted failure of ci at H, created %s, and acme-lint's success (check run %d), whose deliveries the listener records and holds for Dispatch's verify read",
		newer.createdAt.UTC().Format(time.RFC3339), lint.id)

	// The held read is let go once the record holds the newer failure with a verified revision and
	// k3 was published on it, or, where the settler has not yet published that answer, at the bound
	// on the held read: the answer must then come after the late write, from the record it left.
	var applied statesEvent
	for {
		record, _, ok, err := r.readRecord(pull.number, head)
		recorded := err == nil && ok && statusIs(newer)(record) == "" && record.VerifiedRev != 0
		if recorded {
			for _, event := range r.bus.statesOf(issue.key, "k3", head, from) {
				if isStatusAnswer(false)(event) {
					applied = event
				}
			}
		}
		if recorded && (applied.id != 0 || time.Now().After(letBy)) {
			break
		}
		if time.Now().After(letBy) {
			held.let()
			r.fail("newer-applied", "UNKNOWN: within the %s the pass's read can be held, the record did not hold the newer failure with a verified revision (held %t, %v), so the late older read tests nothing",
				statesHeldReadBound, ok, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The stand-in logs a request once it has answered it, so before the held read is let go every
	// read of H's statuses in its log is a later one.
	newerReads := statusReadsOf(r.github.readsOf(head, from))
	if len(newerReads) == 0 || newerReads[0].maker != statesMakerReconcile || newerReads[0].status != http.StatusOK {
		r.fail("newer-applied", "the stand-in logged no read of H's statuses answered while the first was held (%s), so the newer failure reached the record by no newer read", requestLines(newerReads))
	}
	newerRead := newerReads[0]
	r.note("read back: Dispatch's verify loop read H's statuses after the held read began (%s) and wrote the newer failure, with a verified revision", newerRead)
	if applied.id != 0 {
		r.note("read back: before the held read is let go, %s", applied)
	}

	released := time.Now()
	held.let()
	r.note("let the held read go at %s: the pass gets the older success alone", released.UTC().Format("15:04:05.000"))
	listing := r.awaitPassListing(released, "older-read")
	var lateRead statesLoggedRequest
	for _, request := range statusReadsOf(r.github.readsOf(head, from)) {
		if lateRead.at.IsZero() || request.at.Before(lateRead.at) {
			lateRead = request
		}
	}
	if !lateRead.at.Before(newerRead.at) || lateRead.status != http.StatusOK || lateRead.maker != statesMakerReconcile {
		r.fail("older-read", "the first read of H's statuses was logged as %s, want the CI reconcile pass's held read, begun before %s and answered 200", lateRead, newerRead)
	}
	r.note("read back: the held read was answered 200 (%s), and the pass went on to list the CI-results runs, which it does after the heads it took up: %s", lateRead, listing)
	record, raw, ok, err := r.readRecord(pull.number, head)
	if err != nil || !ok || statusIs(newer)(record) != "" || record.StatusesUnread {
		r.fail("older-does-not-replace", "once the pass wrote its late read, the CI record of #%d at %.12s holds %s (held %t, %v), want the newer failure as ci's status, read whole", pull.number, head, raw, ok, err)
	}
	r.note("read back: once the pass wrote the older success, the record still holds the newer failure as ci's status")
	if applied.id == 0 {
		applied = r.awaitCheck(issue, "k3", head, from, "the newer failure's write", "newer-applied", isStatusAnswer(false))
		r.note("read back: after the late write, %s", applied)
	}
	r.wantStatusSource(applied, newer, head, "newer-applied")
	r.heldAs(issue, applied, "older-does-not-replace")
	time.Sleep(statesHold)
	r.neverYes(issue, "k3", head, from, "older-does-not-replace")
	r.recordHolds(pull.number, head, "older-does-not-replace", statusIs(newer))
	events := r.bus.statesOf(issue.key, "k3", head, from)
	kept := events[len(events)-1]
	r.wantStatusSource(kept, newer, head, "older-does-not-replace")
	r.heldAs(issue, kept, "older-does-not-replace")
	r.noSettlerRequests(from)
}

// countedRunWins is the row counted-run-wins (the group's comment).
func (r *statesProof) countedRunWins() {
	issues := r.issues["counted-run-wins"]
	from := time.Now()
	type variant struct {
		issue  *statesIssue
		kind   string
		run    statesRun
		pull   statesPull
		opened time.Time
		answer statesEvent
	}
	kinds := []string{"queued", "running", "failed", "passed", "unknown-event"}
	variants := make([]*variant, len(issues))
	for i, issue := range issues {
		v := &variant{issue: issue, kind: kinds[i]}
		head := issue.head("opened")
		suite := nextID()
		statusState := "success"
		switch v.kind {
		case "queued":
			v.run = ciRun(statesStatusCheck, "queued", "", suite)
		case "running":
			v.run = ciRun(statesStatusCheck, "in_progress", "", suite)
		case "failed", "unknown-event":
			v.run = ciRun(statesStatusCheck, "completed", "failure", suite)
		case "passed":
			v.run = ciRun(statesStatusCheck, "completed", "success", suite)
			statusState = "failure"
		}
		r.github.holds(head, v.run)
		if v.kind != "unknown-event" {
			r.github.holdsWorkflowRuns(head, workflowRun(suite, "pull_request", v.run))
		}
		r.github.holdsStatuses(head, ciStatus(statesStatusCheck, statusState, time.Minute, statesTrustedCreator))
		v.pull, v.opened = r.openForPass(issue, head)
		listed := "pull_request"
		if v.kind == "unknown-event" {
			listed = "no listed event"
		}
		r.note("#%d: GitHub holds ci's check run %d %s in suite %d (%s), and a trusted %s status of ci", v.pull.number, v.run.id, v.kind, suite, listed, statusState)
		variants[i] = v
	}
	for _, v := range variants {
		head := v.issue.head("opened")
		read := r.awaitPassRead(head, v.opened, statesWait, "status-read", "/statuses")
		var want func(statesEvent) bool
		switch v.kind {
		case "queued", "running":
			want = func(event statesEvent) bool { return event.ciCase == "not_completed" }
		case "passed":
			want = isCIYes(v.run)
		default:
			want = isCIFailure(v.run)
		}
		answer := r.awaitCheck(v.issue, "k3", head, read.at, "the pass's read", "run-decides", want)
		v.answer = answer
		if v.kind == "queued" || v.kind == "running" {
			if isYes(answer) || !fromNoCI(answer) {
				r.fail("run-decides", "%s for the %s run, want no on no result", answer, v.kind)
			}
		}
		r.note("read back: #%d (%s): %s", v.pull.number, v.kind, answer)
		r.heldAs(v.issue, answer, "run-decides")
		if v.kind == "unknown-event" {
			r.recordHolds(v.pull.number, head, "unknown-counts", func(record statesRecord) string {
				if event, known := record.SuiteEvents[suiteOf(v.run)]; known {
					return fmt.Sprintf("it holds the event %q for suite %s, which GitHub lists no workflow run of", event, suiteOf(v.run))
				}
				return checkRunIs(record, statesStatusCheck, v.run)
			})
		}
	}
	time.Sleep(statesHold)
	for _, v := range variants {
		head := v.issue.head("opened")
		if v.kind == "passed" {
			r.stayed(v.issue, "k3", head, v.answer.at.Add(time.Nanosecond), "run-decides", "yes")
			continue
		}
		r.neverYes(v.issue, "k3", head, from, "run-decides")
	}
	r.noSettlerRequests(from)
}

// excludedRunIgnored is the row excluded-run-ignored (the group's comment).
func (r *statesProof) excludedRunIgnored() {
	issues := r.issues["excluded-run-ignored"]
	from := time.Now()
	conclusions := []string{"success", "failure"}
	runs := make([]statesRun, len(issues))
	statuses := make([]statesStatus, len(issues))
	pulls := make([]statesPull, len(issues))
	opened := make([]time.Time, len(issues))
	for i, issue := range issues {
		head := issue.head("opened")
		suite := nextID()
		runs[i] = ciRun(statesStatusCheck, "completed", conclusions[i], suite)
		statuses[i] = ciStatus(statesStatusCheck, "success", time.Minute, statesTrustedCreator)
		r.github.holds(head, runs[i])
		r.github.holdsWorkflowRuns(head, workflowRun(suite, "workflow_dispatch", runs[i]))
		r.github.holdsStatuses(head, statuses[i])
		pulls[i], opened[i] = r.openForPass(issue, head)
		r.note("#%d: GitHub holds ci's %s, check run %d of suite %d (workflow_dispatch), and a trusted success status of ci", pulls[i].number, conclusions[i], runs[i].id, suite)
	}
	yeses := make([]statesEvent, len(issues))
	for i, issue := range issues {
		head := issue.head("opened")
		read := r.awaitPassRead(head, opened[i], statesWait, "status-read", "/statuses")
		yeses[i] = r.awaitCheck(issue, "k3", head, read.at, "the pass's read", "status-yes", isStatusAnswer(true))
		r.wantStatusSource(yeses[i], statuses[i], head, "status-yes")
		r.heldAs(issue, yeses[i], "status-yes")
		r.recordHolds(pulls[i].number, head, "excluded", func(record statesRecord) string {
			return firstWrong(eventIs(record, runs[i], "workflow_dispatch"), lacksRun(record, runs[i]))
		})
	}
	time.Sleep(statesHold)
	for i, issue := range issues {
		r.stayed(issue, "k3", issue.head("opened"), yeses[i].at.Add(time.Nanosecond), "status-yes", "yes")
	}
	r.noSettlerRequests(from)
}

// statesOtherJob is a check run no group's Verification document names.
const statesOtherJob = "acme-lint"

// holdsOtherRun has GitHub hold a passed run of statesOtherJob in a pull_request suite at head, and
// no other run, so the CI reconcile pass's read of head writes a record even where GitHub holds no
// status of ci there, and the settler's answer for ci is one decided from a record.
func (r *statesProof) holdsOtherRun(head string) {
	suite := nextID()
	run := ciRun(statesOtherJob, "completed", "success", suite)
	r.github.holds(head, run)
	r.github.holdsWorkflowRuns(head, workflowRun(suite, "pull_request", run))
}

// noIdentity is the row no-identity (the group's comment).
func (r *statesProof) noIdentity() {
	issue := r.issues["no-identity"][0]
	from := time.Now()
	head := issue.head("opened")
	if err := r.importCIChecks(statesAppOnlyYAML); err != nil {
		r.fail("app-only-map", "%v", err)
	}
	defer func() {
		if err := r.importCIChecks(statesCIChecksYAML); err != nil {
			r.fail("map-restored", "%v", err)
		}
	}()
	success := ciStatus(statesStatusCheck, "success", time.Minute, statesTrustedCreator)
	r.github.holdsStatuses(head, success)
	pull, opened := r.openForPass(issue, head)
	read := r.awaitPassRead(head, opened, statesWait, "status-read", "/statuses")
	r.recordHolds(pull.number, head, "status-read", statusIs(success))
	r.note("read back: the record holds a success of ci by %s (%d), the account whose id the file now names as its App", success.creator.login, success.creator.id)
	r.decidedAbsent(issue, "k3", head, read.at, "the pass's read", "no-identity")
	time.Sleep(statesHold)
	r.neverYes(issue, "k3", head, from, "no-identity")
	r.noSettlerRequests(from)
}

// incompleteRecord is the row incomplete-record (the group's comment).
func (r *statesProof) incompleteRecord() {
	legacy, refused := r.issues["incomplete-record"][0], r.issues["incomplete-record"][1]
	from := time.Now()

	legacyHead := legacy.head("opened")
	created := time.Now().Add(-time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339)
	r.putRecord(legacy.number, legacyHead, legacyRecord(legacy.number, legacyHead, map[string]any{}, map[string]any{
		statesStatusCheck: map[string]any{"context": statesStatusCheck, "state": "success", "created_at": created,
			"url": "https://ci.acme.example/ci/" + legacyHead, "description": "ci success", "observed_at": time.Now().UnixMilli()},
	}))
	r.note("wrote the record of #%d at %.12s as the release before wrote it: a success of ci created %s, with no creator", legacy.number, legacyHead, created)
	// Opened after the record is written, the head's first state is computed from it: a head with
	// no record reads unknown, read_failed, so absent is the record's status refused.
	r.open(legacy, legacyHead, time.Now())
	r.decidedAbsent(legacy, "k3", legacyHead, from, "the opened delivery", "legacy-status")

	refusedHead := refused.head("opened")
	success := ciStatus(statesStatusCheck, "success", time.Minute, statesTrustedCreator)
	r.github.holdsStatuses(refusedHead, success)
	refusedPull, opened := r.openForPass(refused, refusedHead)
	first := r.awaitPassRead(refusedHead, opened, statesWait, "trusted-first", "/statuses")
	yes := r.awaitCheck(refused, "k3", refusedHead, first.at, "the pass's read", "trusted-first", isStatusAnswer(true))
	r.wantStatusSource(yes, success, refusedHead, "trusted-first")
	r.heldAs(refused, yes, "trusted-first")
	r.github.refuseStatuses(refusedHead)
	r.note("GitHub now refuses to read the statuses of %.12s, while it still holds the trusted success", refusedHead)
	// This process reads a head whose record carries nothing again only after its wait
	// (cireconcile's UnrecordedRetry, ten minutes), when the record has left the bucket; a Dispatch
	// started again keeps no wait, and its first pass reads the head, which the first read left
	// unread, while the record still holds the success.
	restarted := r.restartDispatch(func() {})
	read := r.awaitPassRead(refusedHead, restarted, statesWait, "incomplete-read", "/statuses")
	if read.status != http.StatusForbidden {
		r.fail("incomplete-read", "UNKNOWN: the stand-in answered the statuses read %s, want the 403 refusal the row makes", read)
	}
	r.note("read back: the restarted Dispatch's CI reconcile pass read the statuses of %.12s, which GitHub refused: %s", refusedHead, read)
	r.recordHolds(refusedPull.number, refusedHead, "incomplete-read", func(record statesRecord) string {
		if !record.StatusesUnread {
			return "it does not mark its statuses unread after a statuses read GitHub refused"
		}
		return statusIs(success)(record)
	})
	r.note("read back: the record marks its statuses unread and still keeps the trusted success")
	unread := r.awaitCheck(refused, "k3", refusedHead, read.at, "the refused read", "incomplete-read", func(event statesEvent) bool {
		return event.state == "unknown" && event.ciCase == "read_failed" && fromNoCI(event)
	})
	r.note("read back: %s", unread)
	r.heldAs(refused, unread, "incomplete-read")

	time.Sleep(statesHold)
	r.neverYes(legacy, "k3", legacyHead, from, "legacy-status")
	r.recordHolds(legacy.number, legacyHead, "legacy-status", func(record statesRecord) string {
		held, ok := record.Statuses[statesStatusCheck]
		if !ok || held.CreatorLogin != "" || held.CreatorID != 0 {
			return fmt.Sprintf("it holds %+v (held %t) as the status of ci, want the success with no creator the release before wrote", held, ok)
		}
		return ""
	})
	r.neverYes(refused, "k3", refusedHead, read.at, "incomplete-read")
	r.noSettlerRequests(from)
}

// noStatus is the row no-status (the group's comment).
func (r *statesProof) noStatus() {
	issue := r.issues["no-status"][0]
	from := time.Now()
	head := issue.head("opened")
	r.holdsOtherRun(head)
	_, opened := r.openForPass(issue, head)
	read := r.awaitPassRead(head, opened, statesWait, "status-read", "/statuses")
	r.decidedAbsent(issue, "k3", head, read.at, "the pass's read", "no-status")
	time.Sleep(statesHold)
	r.neverYes(issue, "k3", head, from, "no-status")
	for _, event := range r.bus.statesOf(issue.key, "k3", head, from) {
		if !fromNoCI(event) {
			r.fail("no-status", "%s stands on a CI result, at a head GitHub holds no run and no status of ci at", event)
		}
	}
	r.noSettlerRequests(from)
}

// otherHead is the row other-head (the group's comment).
func (r *statesProof) otherHead() {
	issue := r.issues["other-head"][0]
	from := time.Now()
	h1, h2 := issue.head("H1"), issue.head("H2")
	r.holdsOtherRun(h1)
	success := ciStatus(statesStatusCheck, "success", time.Minute, statesTrustedCreator)
	r.github.holdsStatuses(h2, success)
	updated := backdated()
	opened := time.Now()
	pull := r.open(issue, h1, updated)
	r.note("opened #%d at H1 %.12s (updated_at %s ago); GitHub holds a trusted success of ci at H2 %.12s alone", pull.number, h1, statesBackdated, h2)
	h1Read := r.awaitPassRead(h1, opened, statesWait, "h1-read", "/statuses")
	r.decidedAbsent(issue, "k3", h1, h1Read.at, "the pass's read of H1", "h1-read")
	moved := time.Now()
	atH2 := issue.pullAt(h2, updated.Add(time.Second))
	r.github.pull(atH2)
	r.listener.post("pull_request", pullRequestHook("synchronize", atH2, h1))
	r.note("moved #%d from H1 to H2", pull.number)
	read := r.awaitPassRead(h2, moved, statesWait, "h2-yes", "/statuses")
	yes := r.awaitCheck(issue, "k3", h2, read.at, "the pass's read of H2", "h2-yes", isStatusAnswer(true))
	r.wantStatusSource(yes, success, h2, "h2-yes")
	r.heldAs(issue, yes, "h2-yes")
	time.Sleep(statesHold)
	r.neverYes(issue, "k3", h1, from, "no-yes-at-h1")
	r.stayed(issue, "k3", h1, h1Read.at, "no-yes-at-h1", "no")
	r.noSettlerRequests(from)
}

// verdictStatus is the row verdict-status (the group's comment).
func (r *statesProof) verdictStatus() {
	issue := r.issues["verdict-status"][0]
	from := time.Now()
	head := issue.head("opened")
	verification := ciStatus("Legion verification", "success", time.Minute, statesTrustedCreator)
	verdict := ciStatus("legion-verdict", "success", time.Minute, statesTrustedCreator)
	r.github.holdsStatuses(head, verification, verdict)
	pull, opened := r.openForPass(issue, head)
	read := r.awaitPassRead(head, opened, statesWait, "status-read", "/statuses")
	r.recordHolds(pull.number, head, "status-read", func(record statesRecord) string {
		return firstWrong(statusIs(verification)(record), statusIs(verdict)(record))
	})
	r.note("read back: the record holds trusted successes named Legion verification and legion-verdict")
	r.decidedAbsent(issue, "kv1", head, read.at, "the pass's read", "verdict-not-proved")
	r.decidedAbsent(issue, "kv2", head, read.at, "the pass's read", "verdict-not-proved")
	time.Sleep(statesHold)
	r.neverYes(issue, "kv1", head, from, "verdict-not-proved")
	r.neverYes(issue, "kv2", head, from, "verdict-not-proved")
	r.noSettlerRequests(from)
}
