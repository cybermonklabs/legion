//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const statesTestReportGroup = "test-report-states"

const statesTestReportVerification = `:::check{#k3 when="before_merge" branches="%s" negative_control="A build whose unit tests fail."}
The unit tests pass at the head.
:::
`

var statesTestReportRows = []struct {
	name, title string
	run         func(*statesProof, *statesIssue)
}{
	{"report-before-start", "An accepted test report settles after Dispatch restarts", (*statesProof).reportBeforeStart},
	{"late-report", "A late test report changes a declared check to yes", (*statesProof).lateReport},
	{"former-head", "Current and former heads use their own test reports", (*statesProof).formerHeadReports},
	{"no-outcome-read", "A declared check takes no outcome from GitHub", (*statesProof).passingReport},
	{"state-and-event", "A published test pass agrees with the stored state", (*statesProof).passingReport},
}

func init() {
	issues := make([]statesIssueSpec, 0, len(statesTestReportRows))
	for _, row := range statesTestReportRows {
		issues = append(issues, statesIssueSpec{row: "report:" + row.name, title: row.title,
			verification: func(issue *statesIssue) string { return fmt.Sprintf(statesTestReportVerification, issue.branch) }})
	}
	registerStatesCase(statesCase{Name: statesTestReportGroup, Order: 17, Repo: liveRepo,
		Stack: []string{statesResultGrantStack}, Issues: issues, Run: (*statesProof).testReportStates})
}

func (r *statesProof) testReportStates() {
	fmt.Printf("== %s\n", statesTestReportGroup)
	started, failed := time.Now(), len(r.failed)
	for _, row := range statesTestReportRows {
		issue := r.issues["report:"+row.name][0]
		r.row(row.name, func() {
			issue.reportRevision = r.reportCheckRevision(issue)
			from := time.Now()
			defer r.requireNoReportOutcomeRead(from)
			row.run(r, issue)
		})
	}
	if len(r.failed) != failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesTestReportGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesTestReportGroup, int(time.Since(started).Seconds()))
}

func (r *statesProof) reportBeforeStart(issue *statesIssue) {
	h1 := issue.head("H1")
	from := time.Now()
	pull := r.open(issue, h1, time.Now())
	initial := r.awaitState(issue, h1, from, "the opened delivery", "head-state", func(e statesEvent) bool {
		return e.state == "no" && e.reason == "no_result"
	})
	r.requireReportState(issue, initial, "stored-state")
	r.awaitReportMarksDrained(issue)
	r.listener.stop()
	defer r.listener.start()

	// Prevent a live settle and leave no inherited debt to mask the startup mark.
	conn, err := pgx.Connect(r.t.Context(), r.dispatch.database)
	if err != nil {
		r.fail("hold-settler", "connect to Dispatch's database: %v", err)
	}
	defer conn.Close(r.t.Context())
	if _, err = conn.Exec(r.t.Context(), `select pg_advisory_lock($1, hashtext($2))`, int32(0x4C4F4F50), "check-states:"+issue.key); err != nil {
		r.fail("hold-settler", "take %s's settlement lease: %v", issue.key, err)
	}
	written := time.Now()
	r.postStatesReport(issue, pull, "pass")
	if !r.dispatch.stop() {
		r.fail("stop-dispatch", "Dispatch did not stop cleanly")
	}
	defer func() {
		if r.dispatch.command == nil {
			r.dispatch.start()
		}
	}()
	if got := r.bus.statesOf(issue.key, "k3", h1, written); len(got) != 0 {
		r.fail("initial-event", "the report settled before Dispatch stopped: %s", eventLines(got))
	}
	removed, err := conn.Exec(r.t.Context(), `delete from check_states_owed where issue_key = $1`, issue.key)
	if err != nil {
		r.fail("reset-startup-debt", "remove old marks for %s: %v", issue.key, err)
	}
	if err := conn.Close(r.t.Context()); err != nil {
		r.fail("release-settler", "release %s's settlement lease: %v", issue.key, err)
	}
	r.note("removed %d queued marks of %s before restart to isolate startup recovery", removed.RowsAffected(), issue.key)
	from = time.Now()
	r.dispatch.start()
	event := r.awaitState(issue, h1, from, "Dispatch's restart", "initial-event", func(statesEvent) bool { return true })
	if event.state != "yes" || event.ciCase != "test_pass" {
		r.fail("initial-event", "first check-state event after restart = %s, want yes/test_pass", event)
	}
	r.requireReportState(issue, event, "stored-state")
	if got := r.bus.settlementsOf(pull.number, written); len(got) != 0 {
		r.fail("no-ci-event", "the bus carried %d GitHub CI settlements between report intake and startup recovery", len(got))
	}
	r.github.awaitReconcileToken(from, statesWait)
}

func (r *statesProof) lateReport(issue *statesIssue) {
	h0, h1 := issue.head("H0"), issue.head("H1")
	pull := issue.pullAt(h0, time.Now())
	r.github.pull(pull)
	r.postStatesReport(issue, pull, "pass")
	from := time.Now()
	pull = r.open(issue, h0, from)
	r.requireReportEvent(issue, h0, from, "declared-at-h0", "yes", "test_pass")

	// The earlier inventory declares k3, but its evidence cannot pass k3 at H1.
	from, atH1 := r.moveReportPull(issue, pull, h1)
	r.requireReportEvent(issue, h1, from, "missing-report", "no", "test_not_run")
	r.listener.stop()
	defer r.listener.start()
	r.awaitReportMarksDrained(issue)
	from = r.postStatesReport(issue, atH1, "pass")
	r.requireReportEvent(issue, h1, from, "late-yes", "yes", "test_pass")
}

func (r *statesProof) formerHeadReports(issue *statesIssue) {
	h1, h2 := issue.head("H1"), issue.head("H2")
	from := time.Now()
	atH1 := r.open(issue, h1, time.Now())
	r.awaitReportOpen(issue, h1, from)
	moved, atH2 := r.moveReportPull(issue, atH1, h2)
	r.awaitReportOpen(issue, h2, moved)
	fromH2 := r.postStatesReport(issue, atH2, "pass")
	yes := r.requireReportEvent(issue, h2, fromH2, "h2-yes", "yes", "test_pass")
	r.awaitReportMarksDrained(issue)
	r.requireNoFormerHeadYes(issue, h1, from)

	fromH1 := r.postStatesReport(issue, atH1, "fail")
	r.requireReportEvent(issue, h1, fromH1, "h1-late-fail", "no", "test_fail")
	r.requireNoFormerHeadYes(issue, h1, from)
	r.requireReportState(issue, yes, "h2-stays-yes")
}

func (r *statesProof) passingReport(issue *statesIssue) {
	h1 := issue.head("H1")
	from := time.Now()
	pull := r.open(issue, h1, time.Now())
	r.awaitReportOpen(issue, h1, from)
	from = r.postStatesReport(issue, pull, "pass")
	r.requireReportEvent(issue, h1, from, "report-yes", "yes", "test_pass")
}

func (r *statesProof) moveReportPull(issue *statesIssue, before statesPull, head string) (time.Time, statesPull) {
	from := time.Now()
	pull := issue.pullAt(head, from)
	r.github.pull(pull)
	r.listener.post("pull_request", pullRequestHook("synchronize", pull, before.head))
	return from, pull
}

func (r *statesProof) awaitReportOpen(issue *statesIssue, head string, from time.Time) {
	initial := r.awaitState(issue, head, from, "the pull request delivery", "head-state", func(e statesEvent) bool {
		return e.state == "no" && e.reason == "no_result"
	})
	r.requireReportState(issue, initial, "stored-state")
}

func (r *statesProof) awaitReportMarksDrained(issue *statesIssue) {
	deadline := time.Now().Add(statesWait)
	for {
		var pending bool
		if err := r.dispatchDB.QueryRow(r.t.Context(), `select exists(select 1 from check_states_owed where issue_key = $1 and due_at <= now())`, issue.key).Scan(&pending); err != nil {
			r.fail("pending-marks", "read due marks of %s: %v", issue.key, err)
		}
		if !pending {
			return
		}
		if time.Now().After(deadline) {
			r.fail("pending-marks", "due marks of %s did not drain", issue.key)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r *statesProof) requireNoFormerHeadYes(issue *statesIssue, head string, from time.Time) {
	state, reason, ciCase, held := r.publishedState(issue.key, "k3", head)
	if !held || state != "no" {
		r.fail("no-yes-at-h1", "Dispatch holds former head %.12s as %s (%s/%s, held %t), want no", head, state, reason, ciCase, held)
	}
	if events := r.bus.statesOf(issue.key, "k3", head, from); isYesAny(events) {
		r.fail("no-yes-at-h1", "H2's report published a yes at H1: %s", eventLines(events))
	}
}

func (r *statesProof) requireReportEvent(issue *statesIssue, head string, from time.Time, assertion, state, ciCase string) statesEvent {
	event := r.awaitState(issue, head, from, "the test report or head change", assertion, func(e statesEvent) bool {
		return e.state == state && e.ciCase == ciCase
	})
	r.requireReportState(issue, event, "stored-state")
	return event
}

func (r *statesProof) requireReportState(issue *statesIssue, event statesEvent, assertion string) {
	var seq int64
	var state, reason, ciCase string
	err := r.dispatchDB.QueryRow(r.t.Context(), `select event_seq, state, reason, ci_case from check_states
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
		issue.key, event.repo, event.head, event.check).Scan(&seq, &state, &reason, &ciCase)
	if err != nil || event.seq <= 0 || seq != event.seq || state != event.state || reason != event.reason || ciCase != event.ciCase {
		r.fail(assertion, "%s (sequence %d) disagrees with check_states: event_seq=%d state=%q reason=%q ci_case=%q (%v)", event, event.seq, seq, state, reason, ciCase, err)
	}
	deadline := time.Now().Add(statesWait)
	for {
		held, ok := r.daemonHolds(issue.key, event.repo, event.head, event.check)
		lines := r.engineHeld(issue.key, event.check, event.head, event.state)
		if ok && held.Seq == event.seq && held.State == event.state && held.Reason == event.reason && held.CICase == event.ciCase && len(lines) > 0 {
			r.note("%s: check_states and the bus agree, and the daemon logged %q", event, statesHeldLine)
			return
		}
		if time.Now().After(deadline) {
			r.fail("daemon-held-state", "the daemon holds %+v (present %t, %d engine lines), want %s", held, ok, len(lines), event)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r *statesProof) requireNoReportOutcomeRead(from time.Time) {
	if reads := r.github.settlement(from); len(reads) != 0 {
		r.fail("no-outcome-read", "the settler called GitHub for outcomes: %s", requestLines(reads))
	}
	seen := make(map[string]bool)
	for _, request := range r.github.since(from) {
		if request.maker == statesMakerReportIdentity && strings.HasPrefix(request.path, statesReportRepositoryAPI+"/check-runs/") {
			if seen[request.path] {
				r.fail("no-outcome-read", "a second read of %s followed the intake identity read", request.path)
			}
			seen[request.path] = true
		}
	}
	r.note("GitHub logged no settler outcome requests (%s)", r.github.summary(from))
}

func (r *statesProof) reportCheckRevision(issue *statesIssue) int {
	var checks struct {
		Items []struct {
			BlockID string `json:"block_id"`
			Version int    `json:"version"`
		} `json:"items"`
	}
	r.dispatch.user(http.MethodGet, "/api/v2/issues/"+issue.key+"/checks", nil, http.StatusOK, &checks)
	for _, check := range checks.Items {
		if check.BlockID == "k3" && check.Version > 0 {
			return check.Version
		}
	}
	r.fail("check-revision", "Dispatch did not list k3 with a revision on %s: %+v", issue.key, checks.Items)
	return 0
}
