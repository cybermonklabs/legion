//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The case group ci-from-events: the check states settler, both results routes and the daemon's
// read of an issue's results take a CI job's result only from Dispatch's CI record, which only
// its CI-lane intake writes, from the copies of GitHub's deliveries the listener publishes on
// GitHub's lane
// (`notifications.github.<owner>.<repo>.ci.<event>.<action>`) and the answers Dispatch's CI repair
// publishes there (`….ci.repair`), and never from GitHub. Each row drives one issue of its own, whose
// Verification document holds k3, a before_merge check whose ci_check names acme-unit, and its one
// pull request on liveRepo; every webhook goes to the real listener. Each row reads k3 at its head
// five ways: the state Dispatch published on the broker, Dispatch's check_states, GET
// /api/v1/issues/{key}/results and GET /api/v2/issues/{key}/checks with the agent token, and the
// daemon's own client (dispatch.HTTPClient.IssueResults, the read the daemon's close makes), and
// what the daemon holds (its store and its engine's line). The driver keeps every message the
// broker carries under the CI kind of GitHub's lane (statesCILane). In every row the stand-in of
// GitHub logs no request of Dispatch's API client that reads CI evidence (settler-requests), the
// one client the settler and the results routes could read GitHub with.
//
//   - failure-from-lane: #n opens at H, and acme-unit's terminal failure (output title "2 tests
//     failed") is delivered whole: its check_run, its workflow run's and its suite's `completed`. The
//     lane carries the three copies (copies-on-lane); k3 at H is published no, for fail with the CI
//     case failure (no-from-lane), and no read of H by the CI repair, the backfill or Dispatch's API
//     client came before it (lane-only). Both routes read k3 failed at H with the result derived
//     from the run, whose observed text is the conclusion, the output's title and the run's URL, by
//     the actor github_app github-actions, made when the run completed, and the daemon's client
//     reads it no for fail (routes-read-fail); the daemon holds the no (daemon-holds).
//   - late-suite: #n opens at H, and acme-unit's terminal success arrives as its check_run alone.
//     Once the CI intake has applied it and the settler has taken every mark of the issue, the
//     routes read k3 unread for read_failed, naming the run's check suite, Dispatch holds it not yes,
//     and nothing whose answer reaches Dispatch has read H (unread-without-suite). Then its workflow
//     run's and its suite's `completed` reach the listener, which is killed at once, within its
//     five-second wait after the run's delivery: k3 at H is published yes (yes-from-suite-fact), no
//     listener settlement of #n reached the bus since the run's delivery (no-listener-settlement)
//     and nothing but the CI repair read H before the yes (lane-only), so only a CI-intake batch of
//     the suite's fact marked the head's states owed. The fact may reach the lane as the listener's
//     copy of the delivery or as the CI repair's answer, whichever comes first: the repair reads a
//     head's missing suite once its wait has passed, and both answers travel on the lane to the
//     intake. A settlement there is UNKNOWN, since it gives the yes a second cause. The routes read
//     the pass (routes-read-pass), and the listener starts again.
//   - no-evidence: #n opens at H while GitHub holds acme-unit's terminal success there, its suite
//     and its workflow run, and no webhook of them reaches the listener. k3 at H is published
//     unknown for read_failed (unread-not-absent) and never yes; the routes read it unread, saying
//     the record holds no row of the head (routes-read-unread); and once a CI repair pass has run
//     past the quiet-head read's wait, no process has read H and the lane carried nothing of H
//     (no-read-of-head).
//   - status-from-app-hook: #n opens at H, where no check run comes. A `status` of context
//     acme-unit, success, posted as a repository's webhook sends it, is answered 200 and recorded
//     nowhere: for statesHold the lane carries no status of H, Dispatch's record holds none, and k3
//     at H stays as it was (repository-hook-ignored). The same status posted as the webhook of the
//     listener's App (statesWindowAppID) is copied onto the lane (app-hook-copied), and Dispatch's
//     record holds it (status-row). A commit status proves no check: for statesHold after it, k3 at
//     H stays unknown for read_failed and is never published again (status-proves-no-check), no
//     process read H from GitHub (lane-only), and the routes read it unread, saying a commit status
//     proves no check and naming the context (routes-read-status).
//   - repaired-through-lane: #n opens at H with acme-unit's check run in progress delivered, and
//     GitHub holds its terminal failure, its suite and its workflow run, which no delivery brings.
//     The CI repair reads exactly the check run, its suite and its workflow run, each once
//     (repair-reads), and the lane carries its answer of each, a 200 naming H (repair-on-lane); k3
//     at H is published no for fail after its last read (no-from-repair), and the routes read the
//     failure derived from the run GitHub answered (routes-read-fail).
//   - two-workflows: #n opens at H; acme-unit runs in .github/workflows/ci.yaml and fails, and runs
//     later in .github/workflows/extra.yaml and passes, each delivered whole. k3 at H is published no
//     for no_result with the CI case ambiguous (ambiguous) and never yes (never-the-newer-pass); the
//     routes read it ambiguous, naming both runs and their workflow files (routes-read-ambiguous).
//     Control: the listener's record of #n at H, which keys its checks by name, holds the newer pass
//     alone (listener-record-control), the answer a reader of that record would give.
//
// The rows need the run's listener to serve the webhook of statesWindowAppID
// (ENVOY_MERGE_WINDOW_APP_ID), which status-from-app-hook reads; a listener that names no App
// records no status, and that row fails at app-hook-copied, naming the setting.

// statesCIFromEventsGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesCIFromEventsGroup = "ci-from-events"

// statesCIFromEventsRows are the rows of the group, in the order a run makes them. late-suite
// stops the listener and starts it again before it ends; every other row keeps it running.
var statesCIFromEventsRows = []string{"failure-from-lane", "late-suite", "no-evidence", "status-from-app-hook", "repaired-through-lane", "two-workflows"}

// statesCIFromEventsIssues is each issue of the group, by its row.
var statesCIFromEventsIssues = []statesIssueSpec{
	{row: "failure-from-lane", title: "A failed run fed through the CI lane reads failed in every reader"},
	{row: "late-suite", title: "A suite that arrives after its run marks the head's states owed"},
	{row: "no-evidence", title: "A head no CI event reached reads unread and nothing reads it from GitHub"},
	{row: "status-from-app-hook", title: "A commit status reaches the record only from the App's webhook"},
	{row: "repaired-through-lane", title: "A run's end the repair reads reaches every reader through the lane"},
	{row: "two-workflows", title: "One check name in two workflows reads ambiguous, never the newer pass"},
}

func init() {
	registerStatesCase(statesCase{
		Name: statesCIFromEventsGroup, Order: 11, Repo: liveRepo,
		Issues: statesCIFromEventsIssues, Run: (*statesProof).ciFromEvents,
	})
}

// statesWindowAppID is the GitHub App whose webhook the run's listener serves
// (ENVOY_MERGE_WINDOW_APP_ID): 5341305, the App production's listener names. The listener records
// and copies a `status` delivery only where that App's webhook sent it, with hook target type
// integration and that App's id.
const statesWindowAppID = 5341305

// statesFailedTitle is the output title of each failed run the group delivers.
const statesFailedTitle = "2 tests failed"

// statesExtraWorkflowPath is the second workflow file of two-workflows; statesWorkflowPath is the
// first.
const statesExtraWorkflowPath = ".github/workflows/extra.yaml"

// The notification stream and Dispatch's CI intake's durable on it (bus.DispatchCIDurable), which
// late-suite reads the progress of.
const (
	statesNotificationStream = "ENVOY_NOTIFICATIONS"
	statesCIDurable          = "dispatch-ci"
)

// ciEventsRows is one run of the group: the proof, what the broker carried under the CI kind of
// GitHub's lane since the group began (lane), and the daemon's own client of the run's Dispatch on
// the daemon's token (daemonClient).
type ciEventsRows struct {
	*statesProof
	lane         *statesCILane
	daemonClient *dispatch.HTTPClient
}

// ciFromEvents makes the group: every row, in statesCIFromEventsRows, each after the one before
// whatever it did, and the group's own line.
func (r *statesProof) ciFromEvents() {
	started := time.Now()
	fmt.Printf("== %s\n", statesCIFromEventsGroup)
	// The group's check runs are numbered from its first issue's own base, past every run an
	// earlier group of the run numbered, so no two runs of the run are one run.
	statesRunIDs = max(statesRunIDs, int64(r.issues["failure-from-lane"][0].number)*100)
	g := &ciEventsRows{
		statesProof:  r,
		lane:         watchCILane(r),
		daemonClient: dispatch.New(r.dispatch.base, dispatch.BearerTransport(r.dispatch.token, nil)),
	}
	failed := len(r.failed)
	rows := map[string]func(){
		"failure-from-lane":     g.failureFromLane,
		"late-suite":            g.lateSuite,
		"no-evidence":           g.noEvidence,
		"status-from-app-hook":  g.statusFromAppHook,
		"repaired-through-lane": g.repairedThroughLane,
		"two-workflows":         g.twoWorkflows,
	}
	for _, name := range statesCIFromEventsRows {
		r.row(name, rows[name])
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesCIFromEventsGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesCIFromEventsGroup, int(time.Since(started).Seconds()))
}

// withOutput is hook, a check_run delivery, with the output title title, which GitHub gives a run
// whose job wrote one, and no summary.
func withOutput(hook map[string]any, title string) map[string]any {
	hook["check_run"].(map[string]any)["output"] = map[string]any{"title": title, "summary": nil}
	return hook
}

// runPage is run's html_url at head as GitHub's answers and deliveries give it (statesRunObject).
func runPage(head string, run statesRun) string {
	page, _ := statesRunObject(head, run)["html_url"].(string)
	return page
}

// failureFromLane is the row failure-from-lane (the group's comment).
func (g *ciEventsRows) failureFromLane() {
	issue := g.issues["failure-from-lane"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	g.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	run := nextRun("completed", "failure", time.Now().Add(-time.Minute))
	g.github.holds(head, run)
	delivered := time.Now()
	g.listener.post("check_run", withOutput(checkRunHook("completed", pull, head, run), statesFailedTitle))
	g.completeSuite(pull, head, run)
	g.note("posted acme-unit's terminal failure at %.12s (check run %d, output title %q), its workflow run %d and its suite %d to the listener",
		head, run.id, statesFailedTitle, run.workflowRunID(), run.suiteID())
	no := g.requireState(issue, head, delivered, "the failure's delivery", "no-from-lane", "no", "fail", "failure")
	g.requireNeverYes(issue, head, from, "no-from-lane")
	g.requireCopies(head, delivered, "copies-on-lane", "check_run", "workflow_run", "check_suite")
	g.requireLaneOnly(head, from, no)

	reads := g.reads(issue, "routes-read-fail")
	g.requireReads(reads, head, "routes-read-fail", ciEventsWant{
		state: "fail", ciCase: "failure", result: "ci-run:" + strconv.FormatInt(run.id, 10),
		detail: []string{fmt.Sprintf("CI run %s concluded failure at %s", statesCIJob, head)},
		answer: "no", reason: "fail",
	})
	g.requireDerived(reads, head, run, "fail", "conclusion: failure\n"+statesFailedTitle+"\n"+runPage(head, run), "routes-read-fail")
	g.daemonHoldsState(issue, no)
	g.noSettlerRequests(from)
}

// ciApplied waits up to statesWait for Dispatch's CI intake to apply every copy the stream holds
// for it: its durable holds none to deliver and none awaiting its acknowledgement, which the
// intake sends once the batch that applied the copy committed. It ends the row at assertion as
// UNKNOWN where the intake does not.
func (g *ciEventsRows) ciApplied(assertion string) {
	g.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		info, err := g.bus.js.ConsumerInfo(statesNotificationStream, statesCIDurable)
		if err == nil && info.NumPending == 0 && info.NumAckPending == 0 {
			return
		}
		if time.Now().After(deadline) {
			if err != nil {
				g.fail(assertion, "UNKNOWN: Dispatch's durable %s could not be read within %s: %v", statesCIDurable, statesWait, err)
			}
			g.fail(assertion, "UNKNOWN: Dispatch's durable %s still holds %d copies to deliver and %d awaiting acknowledgement after %s",
				statesCIDurable, info.NumPending, info.NumAckPending, statesWait)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// marksTaken waits up to statesWait for the check states settler to take every mark of issue,
// which it deletes once it has stored the states it read, and ends the row at assertion as UNKNOWN
// where it does not.
func (g *ciEventsRows) marksTaken(issue *statesIssue, assertion string) {
	g.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		var marks int
		err := g.dispatchDB.QueryRow(context.Background(), `select count(*) from check_states_owed where issue_key = $1`, issue.key).Scan(&marks)
		if err == nil && marks == 0 {
			return
		}
		if time.Now().After(deadline) {
			g.fail(assertion, "UNKNOWN: check_states_owed still holds %d marks of %s after %s (%v)", marks, issue.key, statesWait, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// lateSuite is the row late-suite (the group's comment).
func (g *ciEventsRows) lateSuite() {
	issue := g.issues["late-suite"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	g.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	run := nextRun("completed", "success", time.Now().Add(-time.Minute))
	g.github.holds(head, run)
	runPosted := time.Now()
	g.listener.post("check_run", checkRunHook("completed", pull, head, run))
	g.ciApplied("unread-without-suite")
	g.marksTaken(issue, "unread-without-suite")
	g.note("posted acme-unit's terminal success at %.12s (check run %d) alone; Dispatch's CI intake applied it and the settler took every mark of %s", head, run.id, issue.key)
	g.requireReads(g.reads(issue, "unread-without-suite"), head, "unread-without-suite", ciEventsWant{
		state: "unread", ciCase: "read_failed", detail: []string{fmt.Sprintf("check suite %d", run.suiteID())},
		answer: "unknown", reason: "read_failed",
	})
	if state, reason, ciCase, held := g.publishedState(issue.key, "k3", head); !held || state == "yes" {
		g.fail("unread-without-suite", "Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t) while the record lacks its run's suite", head, state, reason, ciCase, held)
	}
	if reads := g.feedingReads(head, from); len(reads) > 0 {
		g.fail("unread-without-suite", "UNKNOWN: %.12s was read from GitHub before its suite's delivery, so the row cannot show what the delivery marks: %s", head, requestLines(reads))
	}

	listenerDown := false
	defer func() {
		if listenerDown {
			g.listener.start()
		}
	}()
	suitePosted := time.Now()
	g.completeSuite(pull, head, run)
	g.listener.kill()
	listenerDown = true
	g.note("posted the workflow run %d and the suite %d of check run %d, then killed the listener before its summary loop could settle #%d", run.workflowRunID(), run.suiteID(), run.id, pull.number)
	yes := g.requireState(issue, head, suitePosted, "the suite's delivery", "yes-from-suite-fact", "yes", "", "success")
	// The listener settles a head five seconds after its last delivery, so a settlement since the
	// run's delivery would mark the issue owed through the delivery intake, a cause of the yes
	// other than the suite's batch.
	if settled := g.bus.settlementsOf(pull.number, runPosted); len(settled) > 0 {
		g.fail("no-listener-settlement", "UNKNOWN: the listener published %d settlements of #%d after the run's delivery, so a mark of the delivery intake may have settled the head", len(settled), pull.number)
	}
	g.requireLaneOrRepairOnly(head, from, yes)
	g.requireCopies(head, suitePosted, "copies-on-lane", "workflow_run", "check_suite")
	reads := g.reads(issue, "routes-read-pass")
	g.requireReads(reads, head, "routes-read-pass", ciEventsWant{
		state: "pass", ciCase: "success", result: "ci-run:" + strconv.FormatInt(run.id, 10), answer: "yes",
	})
	g.requireDerived(reads, head, run, "pass", "conclusion: success\n"+runPage(head, run), "routes-read-pass")
	g.listener.start()
	listenerDown = false
	g.note("started the listener again")
	g.daemonHoldsState(issue, yes)
	g.noSettlerRequests(from)
}

// noEvidence is the row no-evidence (the group's comment).
func (g *ciEventsRows) noEvidence() {
	issue := g.issues["no-evidence"][0]
	from := time.Now()
	head := issue.head("opened")
	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	g.github.holds(head, success)
	opened := time.Now()
	pull := g.open(issue, head, opened)
	g.note("opened #%d at %.12s; GitHub holds acme-unit's terminal success there (check run %d), its suite and its workflow run, and no webhook of them reaches the listener",
		pull.number, head, success.id)
	unread := g.requireState(issue, head, from, "the opened delivery", "unread-not-absent", "unknown", "read_failed", "read_failed")
	g.requireReads(g.reads(issue, "routes-read-unread"), head, "routes-read-unread", ciEventsWant{
		state: "unread", ciCase: "read_failed", detail: []string{"no row of the head"}, answer: "unknown", reason: "read_failed",
	})

	cutoff := g.awaitRepairPass(opened.Add(2*statesOverdueAfter+time.Second), "no-read-of-head")
	if reads := g.github.readsOf(head, from); len(reads) > 0 {
		g.fail("no-read-of-head", "the stand-in of GitHub was asked for %.12s, which no CI event reached: %s", head, requestLines(reads))
	}
	for _, kind := range []string{"check_run", "check_suite", "workflow_run", "workflow_job", "status", "repair"} {
		if copies := g.lane.of(kind, head, from); len(copies) > 0 {
			g.fail("no-read-of-head", "GitHub's lane carried a %s message naming %.12s: %s", kind, head, copyLines(copies))
		}
	}
	g.requireNeverYes(issue, head, from, "no-read-of-head")
	g.note("read back: a CI repair pass with its cutoff at %s, past the quiet-head read's wait, no read of %.12s and nothing of it on the lane; k3 there: %s",
		cutoff.UTC().Format(time.RFC3339Nano), head, eventLines(g.bus.statesOf(issue.key, "k3", head, from)))
	g.daemonHoldsState(issue, unread)
	g.noSettlerRequests(from)
}

// statesStatus is one commit status a row posts: GitHub's id of it, its context and state, when it
// was made, and the user its delivery names as its sender, by login and id.
type statesStatus struct {
	id                int64
	context, state    string
	createdAt         time.Time
	sender            string
	senderID          int64
	targetURL, detail string
}

// statusHook is status as GitHub's `status` delivery of head carries it: the status's own fields at
// the top of its body, the branch of pull's head listed at head, the repository and the sender.
func statusHook(pull statesPull, head string, status statesStatus) map[string]any {
	made := status.createdAt.UTC().Format(time.RFC3339)
	return map[string]any{
		"id": status.id, "sha": head, "name": liveRepo, "context": status.context, "state": status.state,
		"target_url": status.targetURL, "description": status.detail, "created_at": made, "updated_at": made,
		"branches":   []any{map[string]any{"name": pull.branch, "commit": map[string]any{"sha": head}}},
		"repository": statesRepositoryHook(),
		"sender":     map[string]any{"login": status.sender, "id": status.senderID, "type": "User"},
	}
}

// statesStatusRow is one row of Dispatch's record of commit statuses (ci_commit_statuses): its
// context and its state.
type statesStatusRow struct {
	context, state string
}

// statusRows is each row of Dispatch's record of commit statuses at head of liveRepo, by context.
func (g *ciEventsRows) statusRows(head string) []statesStatusRow {
	g.t.Helper()
	rows, err := g.dispatchDB.Query(context.Background(), `select context, coalesce(state, '')
		from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 order by context`, liveRepo, head)
	if err != nil {
		g.t.Fatalf("read Dispatch's record of the statuses of %s: %v", head, err)
	}
	defer rows.Close()
	var out []statesStatusRow
	for rows.Next() {
		var row statesStatusRow
		if err := rows.Scan(&row.context, &row.state); err != nil {
			g.t.Fatalf("read a status row of %s: %v", head, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		g.t.Fatalf("read Dispatch's record of the statuses of %s: %v", head, err)
	}
	return out
}

// statusFromAppHook is the row status-from-app-hook (the group's comment).
func (g *ciEventsRows) statusFromAppHook() {
	issue := g.issues["status-from-app-hook"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.requireState(issue, head, from, "the opened delivery", "head-state", "unknown", "read_failed", "read_failed")
	status := statesStatus{
		id: int64(pull.number)*100 + 1, context: statesCIJob, state: "success", createdAt: time.Now().Add(-time.Minute),
		sender: "acme-ci-bot", senderID: int64(pull.number)*100 + 2,
		targetURL: fmt.Sprintf("https://ci.example.com/%s/%s", liveRepo, head), detail: "The unit tests passed.",
	}

	posted := time.Now()
	g.listener.postAs("status", fmt.Sprintf("check-states-status-repository-%d", time.Now().UnixNano()), statusHook(pull, head, status), statesHookTarget{kind: "repository", id: statesRepositoryID})
	g.note("posted a status %s of context %s at %.12s, sent by %s, as the webhook of repository %d sends it", status.state, status.context, head, status.sender, statesRepositoryID)
	time.Sleep(statesHold)
	if copies := g.lane.of("status", head, posted); len(copies) > 0 {
		g.fail("repository-hook-ignored", "GitHub's lane carried the repository webhook's status of %.12s: %s", head, copyLines(copies))
	}
	if rows := g.statusRows(head); len(rows) > 0 {
		g.fail("repository-hook-ignored", "Dispatch's record holds the statuses %+v of %.12s from a repository's webhook", rows, head)
	}
	if events := g.bus.statesOf(issue.key, "k3", head, posted); len(events) > 0 {
		g.fail("repository-hook-ignored", "k3 at %.12s changed after the repository webhook's status: %s", head, eventLines(events))
	}
	g.note("read back: for %s no status of %.12s on the lane, none in Dispatch's record, and k3 there still %s", statesHold, head, first)

	appPosted := time.Now()
	g.listener.postAs("status", fmt.Sprintf("check-states-status-app-%d", time.Now().UnixNano()), statusHook(pull, head, status), statesHookTarget{kind: "integration", id: statesWindowAppID})
	g.note("posted the same status as the webhook of App %d sends it", statesWindowAppID)
	deadline := time.Now().Add(statesHold)
	for len(g.lane.of("status", head, appPosted)) == 0 {
		if time.Now().After(deadline) {
			g.fail("app-hook-copied", "within %s GitHub's lane carried no status of %.12s from the webhook of App %d: the run's listener must serve that App's webhook (ENVOY_MERGE_WINDOW_APP_ID=%d)",
				statesHold, head, statesWindowAppID, statesWindowAppID)
		}
		time.Sleep(100 * time.Millisecond)
	}
	g.requireCopies(head, appPosted, "app-hook-copied", "status")
	want := []statesStatusRow{{context: status.context, state: status.state}}
	for recorded := time.Now().Add(statesHold); !slices.Equal(g.statusRows(head), want); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(recorded) {
			g.fail("status-row", "within %s Dispatch's record holds the statuses %+v of %.12s, want %+v: the status the App's webhook sent",
				statesHold, g.statusRows(head), head, want)
		}
	}
	g.note("read back: Dispatch's record holds the status %s of %s at %.12s", status.state, status.context, head)
	// A commit status proves no check: k3 at H stays unknown for read_failed, as before the status,
	// so the settler publishes nothing new for it.
	time.Sleep(statesHold)
	if events := g.bus.statesOf(issue.key, "k3", head, appPosted); len(events) > 0 {
		g.fail("status-proves-no-check", "k3 at %.12s changed after the App webhook's status: %s", head, eventLines(events))
	}
	g.requireNeverYes(issue, head, from, "status-proves-no-check")
	for _, read := range g.feedingReads(head, from) {
		g.fail("lane-only", "%.12s was read from GitHub (%s), so the state does not show the deliveries alone: %s", head, read, requestLines(g.github.readsOf(head, from)))
	}
	g.requireReads(g.reads(issue, "routes-read-status"), head, "routes-read-status", ciEventsWant{
		state: "unread", ciCase: "read_failed", detail: []string{"a commit status proves no check", fmt.Sprintf("%q", statesCIJob)},
		answer: "unknown", reason: "read_failed",
	})
	g.daemonHoldsState(issue, first)
	g.noSettlerRequests(from)
}

// requireRepairAnswers ends the row at repair-on-lane unless the lane carried, since from, a repair
// answer of each object of run at head (its check run, its suite and its workflow run), each a 200
// naming head, and notes them.
func (g *ciEventsRows) requireRepairAnswers(head string, run statesRun, from time.Time) {
	g.t.Helper()
	answers := g.lane.of("repair", head, from)
	for _, object := range []struct {
		kind string
		id   int64
	}{{"check_run", run.id}, {"check_suite", run.suiteID()}, {"workflow_run", run.workflowRunID()}} {
		if !slices.ContainsFunc(answers, func(answer statesCICopy) bool {
			return answer.repair.Kind == object.kind && answer.repair.ObjectID == object.id && answer.repair.Status == http.StatusOK
		}) {
			g.fail("repair-on-lane", "GitHub's lane carried no repair answer of %s %d at %.12s answered 200: %s", object.kind, object.id, head, copyLines(answers))
		}
	}
	g.note("read back: GitHub's lane carried the CI repair's answers of %.12s: %s", head, copyLines(answers))
}

// repairedThroughLane is the row repaired-through-lane (the group's comment).
func (g *ciEventsRows) repairedThroughLane() {
	issue := g.issues["repaired-through-lane"][0]
	from := time.Now()
	head := issue.head("opened")
	running := nextRun("in_progress", "", time.Now())
	pull := issue.pullAt(head, time.Now())
	g.github.holds(head, running)
	g.listener.post("check_run", checkRunHook("created", pull, head, running))
	g.open(issue, head, pull.updatedAt)
	done := running
	done.status, done.conclusion, done.completedAt = "completed", "failure", time.Now()
	g.github.holds(head, done)
	g.note("opened #%d at %.12s with acme-unit's check run %d in progress delivered; GitHub now holds its terminal failure, its suite %d and its workflow run %d, which no webhook brings",
		pull.number, head, running.id, done.suiteID(), done.workflowRunID())

	no := g.requireState(issue, head, from, "the CI repair's reads of the head", "no-from-repair", "no", "fail", "failure")
	repaired := g.repairReads(statesExpiredPrep{issue: issue, pull: pull, head: head, run: done, from: from})
	if last := repaired[len(repaired)-1]; no.at.Before(last.at) {
		g.fail("no-from-repair", "%s came before the CI repair's last read of %.12s (%s)", no, head, last)
	}
	g.requireRepairAnswers(head, done, from)
	g.note("read back: the CI repair read %.12s once for each owed object (%s), then %s", head, requestLines(repaired), no)
	g.requireNeverYes(issue, head, from, "no-from-repair")

	reads := g.reads(issue, "routes-read-fail")
	g.requireReads(reads, head, "routes-read-fail", ciEventsWant{
		state: "fail", ciCase: "failure", result: "ci-run:" + strconv.FormatInt(done.id, 10),
		detail: []string{fmt.Sprintf("CI run %s concluded failure at %s", statesCIJob, head)},
		answer: "no", reason: "fail",
	})
	g.requireDerived(reads, head, done, "fail", "conclusion: failure\n"+runPage(head, done), "routes-read-fail")
	g.daemonHoldsState(issue, no)
	g.noSettlerRequests(from)
}

// inWorkflow is hook, a workflow_run delivery, with its run's workflow file path.
func inWorkflow(hook map[string]any, path string) map[string]any {
	hook["workflow_run"].(map[string]any)["path"] = path
	return hook
}

// listenerCheck is the run the listener's record of pull request number at head keeps under the
// check name name (cistore.State's checks, which the listener keys by name): its check-run id and
// conclusion, and false where the bucket holds no record there or the record no check of name.
func (g *ciEventsRows) listenerCheck(number int, head, name string) (id, conclusion string, found bool) {
	g.t.Helper()
	owner, repo, _ := strings.Cut(liveRepo, "/")
	entry, err := g.ciRecords.Get(fmt.Sprintf("%s.%s.pr%d.%s", owner, repo, number, head))
	if err != nil {
		return "", "", false
	}
	var record struct {
		Checks map[string]struct {
			CheckRunID json.RawMessage `json:"check_run_id"`
			Conclusion string          `json:"conclusion"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		g.t.Fatalf("decode the listener's record of #%d at %s: %v", number, head, err)
	}
	check, held := record.Checks[name]
	if !held {
		return "", "", false
	}
	return strings.Trim(string(check.CheckRunID), `"`), check.Conclusion, true
}

// twoWorkflows is the row two-workflows (the group's comment).
func (g *ciEventsRows) twoWorkflows() {
	issue := g.issues["two-workflows"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	g.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	inCI := nextRun("completed", "failure", time.Now().Add(-3*time.Minute))
	inCI.completedAt = inCI.startedAt.Add(time.Minute)
	inExtra := nextRun("completed", "success", time.Now().Add(-time.Minute))
	g.github.holds(head, inCI, inExtra)
	posted := time.Now()
	g.listener.post("check_run", checkRunHook("completed", pull, head, inCI))
	g.completeSuite(pull, head, inCI)
	g.listener.post("check_run", checkRunHook("completed", pull, head, inExtra))
	g.listener.post("workflow_run", inWorkflow(workflowRunHook(pull, head, inExtra), statesExtraWorkflowPath))
	g.listener.post("check_suite", checkSuiteHook(pull, head, inExtra))
	g.note("posted acme-unit's failure in %s (check run %d, suite %d) and its later success in %s (check run %d, suite %d) at %.12s, each with its workflow run and its suite",
		statesWorkflowPath, inCI.id, inCI.suiteID(), statesExtraWorkflowPath, inExtra.id, inExtra.suiteID(), head)

	ambiguous := g.requireState(issue, head, posted, "the two workflows' runs", "ambiguous", "no", "no_result", "ambiguous")
	g.requireNeverYes(issue, head, from, "never-the-newer-pass")
	g.requireLaneOnly(head, from, ambiguous)
	g.requireReads(g.reads(issue, "routes-read-ambiguous"), head, "routes-read-ambiguous", ciEventsWant{
		state: "no_result", ciCase: "ambiguous",
		detail: []string{
			fmt.Sprintf("check run %d of %s", inCI.id, statesWorkflowPath),
			fmt.Sprintf("check run %d of %s", inExtra.id, statesExtraWorkflowPath),
		},
		answer: "no", reason: "no_result",
	})

	id, conclusion, found := g.listenerCheck(pull.number, head, statesCIJob)
	if !found || id != strconv.FormatInt(inExtra.id, 10) || conclusion != "success" {
		g.fail("listener-record-control", "the listener's record of #%d at %.12s keeps acme-unit as check run %q concluded %q (found %t), want the newer pass %d alone, the answer a reader of that record would give",
			pull.number, head, id, conclusion, found, inExtra.id)
	}
	g.note("read back: the listener's record of #%d at %.12s keeps acme-unit as check run %s, %s: the newer pass, which Dispatch's record does not take", pull.number, head, id, conclusion)
	g.daemonHoldsState(issue, ambiguous)
	g.noSettlerRequests(from)
}
