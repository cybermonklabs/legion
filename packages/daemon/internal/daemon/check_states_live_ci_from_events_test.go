//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The case group ci-from-events (INFRA-3663, plan-ci-from-events §7, W2-R2 Task R4): the check
// states settler, both results routes and the daemon's read of an issue's results take a CI job's
// result only from Dispatch's CI record, which only its CI-lane intake writes, from the copies of
// GitHub's deliveries the listener publishes on GitHub's lane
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
//     record holds it with its sender as its creator (status-row). The head now holds a row, and a
//     status is no check run: k3 at H is published no for no_result with the CI case absent
//     (app-hook-recorded), and the routes read it absent, naming no run of acme-unit there
//     (routes-read-absent).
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

// statesWindowAppID is the GitHub App whose webhook the run's listener serves
// (ENVOY_MERGE_WINDOW_APP_ID): 5341305, the App production's listener names. The listener records
// and copies a `status` delivery only where that App's webhook sent it, with hook target type
// integration and that App's id (plan-ci-from-events D17).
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

// statesCICopy is one message the broker carried under the CI kind of GitHub's lane: when the
// driver read it, its subject, its kind (the subject's token after `ci`: check_run, check_suite,
// workflow_run, workflow_job, status or repair), its data, and, for a repair answer, the object it
// answers (repair).
type statesCICopy struct {
	at      time.Time
	subject string
	kind    string
	data    []byte
	repair  *statesRepairAnswer
}

func (c statesCICopy) String() string {
	if c.repair != nil {
		return fmt.Sprintf("%s %s: %s %d, %d (need %s, %s)", c.at.UTC().Format("15:04:05.000"), c.subject, c.repair.Kind, c.repair.ObjectID, c.repair.Status, c.repair.Need, c.repair.Reason)
	}
	return c.at.UTC().Format("15:04:05.000") + " " + c.subject
}

// statesRepairAnswer is the part of a repair answer's payload a row reads (contracts.CIRepair): the
// kind and id of the object read, the head it is of, the need and reason it was read under, and
// GitHub's status.
type statesRepairAnswer struct {
	Kind     string `json:"kind"`
	ObjectID int64  `json:"object_id"`
	HeadSHA  string `json:"head_sha"`
	Need     string `json:"need"`
	Reason   string `json:"reason"`
	Status   int    `json:"status"`
}

// statesCILane is every message the driver read under the CI kind of GitHub's lane, in the order
// it read them.
type statesCILane struct {
	mu     sync.Mutex
	copies []statesCICopy
}

// watchCILane subscribes to every repository's CI kind on GitHub's lane on the run's broker
// (`notifications.github.*.*.ci.>`) until the test ends, and keeps what it carries.
func watchCILane(r *statesProof) *statesCILane {
	r.t.Helper()
	lane := &statesCILane{}
	subscription, err := r.bus.conn.Subscribe("notifications.github.*.*.ci.>", lane.take)
	if err != nil {
		r.t.Fatalf("subscribe to GitHub's lane's CI kind: %v", err)
	}
	r.t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := r.bus.conn.Flush(); err != nil {
		r.t.Fatalf("flush the CI lane's subscription: %v", err)
	}
	return lane
}

// take keeps one message, decoding a repair answer's payload, which the envelope carries as a
// string of its JSON (contracts.GithubCIRepairEnvelope).
func (l *statesCILane) take(message *nats.Msg) {
	copied := statesCICopy{at: time.Now(), subject: message.Subject, data: slices.Clone(message.Data)}
	if tokens := strings.Split(message.Subject, "."); len(tokens) > 5 && tokens[4] == "ci" {
		copied.kind = tokens[5]
	}
	if copied.kind == "repair" {
		var envelope struct {
			Payload string `json:"payload"`
		}
		var answer statesRepairAnswer
		if json.Unmarshal(message.Data, &envelope) == nil && json.Unmarshal([]byte(envelope.Payload), &answer) == nil {
			copied.repair = &answer
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.copies = append(l.copies, copied)
}

// of is each message of kind the driver read at or after from that names head: a repair answer by
// its head_sha, any other copy where its data holds head.
func (l *statesCILane) of(kind, head string, from time.Time) []statesCICopy {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []statesCICopy
	for _, copied := range l.copies {
		if copied.kind != kind || copied.at.Before(from) {
			continue
		}
		if copied.repair != nil && copied.repair.HeadSHA != head || copied.repair == nil && !bytes.Contains(copied.data, []byte(head)) {
			continue
		}
		out = append(out, copied)
	}
	return out
}

// copyLines is copies, one per line, for a failure's text.
func copyLines(copies []statesCICopy) string {
	if len(copies) == 0 {
		return "none"
	}
	lines := make([]string, len(copies))
	for index, copied := range copies {
		lines[index] = copied.String()
	}
	return strings.Join(lines, "; ")
}

// requireCopies ends the row at assertion unless the lane carried, since from, a copy of each of
// kinds naming head, and notes them.
func (g *ciEventsRows) requireCopies(head string, from time.Time, assertion string, kinds ...string) {
	g.t.Helper()
	var seen []string
	for _, kind := range kinds {
		copies := g.lane.of(kind, head, from)
		if len(copies) == 0 {
			g.fail(assertion, "GitHub's lane carried no %s copy naming %.12s since %s", kind, head, from.UTC().Format("15:04:05.000"))
		}
		seen = append(seen, copyLines(copies))
	}
	g.note("read back: GitHub's lane carried, naming %.12s: %s", head, strings.Join(seen, "; "))
}

// ciEventsCI is k3's ci member as a results route answers it (Dispatch's model.CheckCI).
type ciEventsCI struct {
	Run    string `json:"run"`
	State  string `json:"state"`
	Case   string `json:"case"`
	Detail string `json:"detail"`
	Line   string `json:"line"`
	Commit string `json:"commit"`
	Repo   string `json:"repo"`
	Result string `json:"result"`
}

// ciEventsResult is one result of k3 as a results route answers it.
type ciEventsResult struct {
	ID        string    `json:"id"`
	Verdict   string    `json:"verdict"`
	Role      string    `json:"role"`
	Observed  string    `json:"observed"`
	CommitSHA string    `json:"commit_sha"`
	CreatedAt time.Time `json:"created_at"`
	Actor     struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

// ciEventsSubject is one subject of k3's pass_stands as a results route answers it: the head it is
// at, the answer and reason there, and the ci member read at that head.
type ciEventsSubject struct {
	Basis struct {
		Commit string `json:"commit"`
	} `json:"basis"`
	Answer string      `json:"answer"`
	Reason string      `json:"reason"`
	CI     *ciEventsCI `json:"ci"`
}

// ciEventsCheck is k3 as a results route answers it: its ci member, its results, and the subject
// of its pass_stands at each head.
type ciEventsCheck struct {
	BlockID    string           `json:"block_id"`
	CI         *ciEventsCI      `json:"ci"`
	Results    []ciEventsResult `json:"results"`
	PassStands struct {
		Subjects []ciEventsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

// ciEventsRoute is k3 as one results route answered it: the route, and the check.
type ciEventsRoute struct {
	route string
	check ciEventsCheck
}

// ciEventsReads is k3 of an issue as each reader of Dispatch's results answer gave it: the two
// routes, each with the agent token, and the daemon's own client (daemon).
type ciEventsReads struct {
	routes []ciEventsRoute
	daemon dispatch.CheckBlock
}

// reads reads k3 of issue from both results routes and through the daemon's client, and ends the
// row at assertion where an answer holds no k3 or the daemon's client fails.
func (g *ciEventsRows) reads(issue *statesIssue, assertion string) ciEventsReads {
	g.t.Helper()
	var v1 struct {
		Checks []ciEventsCheck `json:"checks"`
	}
	g.dispatch.agentGet("/api/v1/issues/"+issue.key+"/results", &v1)
	var v2 struct {
		Items []ciEventsCheck `json:"items"`
	}
	g.dispatch.agentGet("/api/v2/issues/"+issue.key+"/checks", &v2)
	var reads ciEventsReads
	for _, answer := range []struct {
		route  string
		checks []ciEventsCheck
	}{{"GET /api/v1/issues/{key}/results", v1.Checks}, {"GET /api/v2/issues/{key}/checks", v2.Items}} {
		index := slices.IndexFunc(answer.checks, func(check ciEventsCheck) bool { return check.BlockID == "k3" })
		if index < 0 {
			g.fail(assertion, "%s of %s holds no check k3: %+v", answer.route, issue.key, answer.checks)
		}
		reads.routes = append(reads.routes, ciEventsRoute{route: answer.route, check: answer.checks[index]})
	}
	ctx, cancel := context.WithTimeout(context.Background(), statesWait)
	defer cancel()
	results, err := g.daemonClient.IssueResults(ctx, issue.key)
	if err != nil {
		g.fail(assertion, "the daemon's client did not read the results of %s: %v", issue.key, err)
	}
	index := slices.IndexFunc(results.Checks, func(check dispatch.CheckBlock) bool { return check.BlockID == "k3" })
	if index < 0 {
		g.fail(assertion, "the daemon's client read no check k3 of %s: %+v", issue.key, results.Checks)
	}
	reads.daemon = results.Checks[index]
	return reads
}

// ciEventsWant is k3's read at one head every reader must give: its ci member's state, case and
// derived result ("" for none), words its detail must hold, and its pass_stands answer and reason
// there.
type ciEventsWant struct {
	state, ciCase, result string
	detail                []string
	answer, reason        string
}

// requireReads ends the row at assertion unless both routes give k3 at head want's ci member, the
// same one, with want's pass_stands subject there, and the daemon's client reads that subject's
// answer and reason; it notes what they read.
func (g *ciEventsRows) requireReads(reads ciEventsReads, head, assertion string, want ciEventsWant) {
	g.t.Helper()
	for _, read := range reads.routes {
		ci := read.check.CI
		switch {
		case ci == nil:
			g.fail(assertion, "%s gives k3 no ci member, want %s (%s) at %.12s", read.route, want.state, want.ciCase, head)
		case ci.Run != statesCIJob || ci.State != want.state || ci.Case != want.ciCase || ci.Commit != head || ci.Repo != liveRepo || ci.Result != want.result:
			g.fail(assertion, "%s gives k3 the ci member %+v, want run %s, %s (%s) at %s of %s with result %q",
				read.route, *ci, statesCIJob, want.state, want.ciCase, head, liveRepo, want.result)
		}
		for _, words := range want.detail {
			if !strings.Contains(ci.Detail, words) {
				g.fail(assertion, "%s gives k3 the detail %q, which does not hold %q", read.route, ci.Detail, words)
			}
		}
		index := slices.IndexFunc(read.check.PassStands.Subjects, func(subject ciEventsSubject) bool { return subject.Basis.Commit == head })
		if index < 0 {
			g.fail(assertion, "%s gives k3 no pass_stands subject at %.12s: %+v", read.route, head, read.check.PassStands.Subjects)
		}
		subject := read.check.PassStands.Subjects[index]
		if subject.Answer != want.answer || subject.Reason != want.reason || subject.CI == nil || subject.CI.Case != want.ciCase {
			g.fail(assertion, "%s gives k3 at %.12s the subject %+v (ci %+v), want %s (%q) with the CI case %s",
				read.route, head, subject, subject.CI, want.answer, want.reason, want.ciCase)
		}
	}
	if first, second := reads.routes[0], reads.routes[1]; *first.check.CI != *second.check.CI {
		g.fail(assertion, "%s gives k3 the ci member %+v and %s gives %+v: the routes read one answer", first.route, *first.check.CI, second.route, *second.check.CI)
	}
	index := slices.IndexFunc(reads.daemon.PassStands.Subjects, func(subject dispatch.PassStandsSubject) bool { return subject.Basis.Commit == head })
	if index < 0 {
		g.fail(assertion, "the daemon's client reads k3 with no subject at %.12s: %+v", head, reads.daemon.PassStands)
	}
	if subject := reads.daemon.PassStands.Subjects[index]; subject.Answer != want.answer || subject.Reason != want.reason {
		g.fail(assertion, "the daemon's client reads k3 at %.12s %s (%q), want %s (%q)", head, subject.Answer, subject.Reason, want.answer, want.reason)
	}
	ci := reads.routes[0].check.CI
	g.note("read back: both routes read k3 at %.12s %s (%s), result %q: %s; the daemon's client reads it %s (%q)",
		head, ci.State, ci.Case, ci.Result, ci.Detail, want.answer, want.reason)
}

// requireDerived ends the row at assertion unless both routes give k3 the result derived from run
// at head: a fail or a pass as verdict says, of the role ci, by the actor github_app
// github-actions, made when run completed, whose observed text is observed.
func (g *ciEventsRows) requireDerived(reads ciEventsReads, head string, run statesRun, verdict, observed, assertion string) {
	g.t.Helper()
	id := "ci-run:" + strconv.FormatInt(run.id, 10)
	completed := run.completedAt.UTC().Truncate(time.Second)
	for _, read := range reads.routes {
		index := slices.IndexFunc(read.check.Results, func(result ciEventsResult) bool { return result.ID == id })
		if index < 0 {
			g.fail(assertion, "%s gives k3 the results %+v, want among them %s", read.route, read.check.Results, id)
		}
		derived := read.check.Results[index]
		switch {
		case derived.Verdict != verdict || derived.Role != "ci" || derived.CommitSHA != head:
			g.fail(assertion, "%s gives %s as a %s of role %q at %.12s, want a %s of role ci at %.12s", read.route, id, derived.Verdict, derived.Role, derived.CommitSHA, verdict, head)
		case derived.Actor.Kind != "github_app" || derived.Actor.ID != "github-actions":
			g.fail(assertion, "%s gives %s the actor %s %s, want github_app github-actions", read.route, id, derived.Actor.Kind, derived.Actor.ID)
		case !derived.CreatedAt.Equal(completed):
			g.fail(assertion, "%s gives %s the time %s, want the run's completion %s", read.route, id, derived.CreatedAt.UTC().Format(time.RFC3339), completed.Format(time.RFC3339))
		case derived.Observed != observed:
			g.fail(assertion, "%s gives %s the observed text %q, want %q", read.route, id, derived.Observed, observed)
		}
	}
	g.note("read back: both routes give k3 the result %s, a %s by github_app github-actions at %s, observed %q", id, verdict, completed.Format(time.RFC3339), observed)
}

// requireState waits up to statesWait for an event of k3 at head of issue, read at or after from,
// in state for reason with the CI case ciCase, which Dispatch's check_states must then hold, and
// ends the row at assertion where none comes. It answers that event.
func (g *ciEventsRows) requireState(issue *statesIssue, head string, from time.Time, after, assertion, state, reason, ciCase string) statesEvent {
	g.t.Helper()
	event := g.awaitState(issue, head, from, after, assertion, func(event statesEvent) bool {
		return event.state == state && event.reason == reason && event.ciCase == ciCase
	})
	if held, heldReason, heldCase, found := g.publishedState(issue.key, "k3", head); !found || held != state || heldReason != reason || heldCase != ciCase {
		g.fail(assertion, "Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t) after it published %s", head, held, heldReason, heldCase, found, event)
	}
	g.note("read back: %s, %s after %s; Dispatch's check_states holds the same", event, event.at.Sub(from).Round(time.Millisecond), after)
	return event
}

// requireNeverYes ends the row at assertion where k3 at head of issue was published yes since from.
func (g *ciEventsRows) requireNeverYes(issue *statesIssue, head string, from time.Time, assertion string) {
	g.t.Helper()
	if events := g.bus.statesOf(issue.key, "k3", head, from); isYesAny(events) {
		g.fail(assertion, "k3 at %.12s was published yes: %s", head, eventLines(events))
	}
}

// feedingReads is each read of head's CI evidence since from by a process whose answer can reach
// Dispatch's record or its states: the CI repair and the backfill, which publish what they read on
// the lane, and Dispatch's API client, which the settler and the results routes share. The CI
// reconcile pass's reads are left out: it writes only the listener's record, which no reader of
// this group reads.
func (g *ciEventsRows) feedingReads(head string, from time.Time) []statesLoggedRequest {
	var out []statesLoggedRequest
	for _, read := range g.github.readsOf(head, from) {
		if read.maker != statesMakerReconcile {
			out = append(out, read)
		}
	}
	return out
}

// requireLaneOnly ends the row at lane-only unless no read whose answer can reach Dispatch
// (feedingReads) read head since from and before event, so event came from the deliveries the
// lane carried; it notes each read of head since from, by any process.
func (g *ciEventsRows) requireLaneOnly(head string, from time.Time, event statesEvent) {
	g.t.Helper()
	for _, read := range g.feedingReads(head, from) {
		if read.at.Before(event.at) {
			g.fail("lane-only", "%.12s was read from GitHub (%s) before %s, so the state does not show the deliveries alone: %s",
				head, read, event, requestLines(g.github.readsOf(head, from)))
		}
	}
	g.note("read back: no CI repair, backfill or API-client read of %.12s before %s (reads of it since the row began, by any process: %s)",
		head, event, requestLines(g.github.readsOf(head, from)))
}

// requireLaneOrRepairOnly is requireLaneOnly but for reads by the CI repair, whose answers travel on
// the lane to the CI intake as a delivery's copy does: it ends the row at lane-only where the
// backfill or Dispatch's API client read head since from and before event.
func (g *ciEventsRows) requireLaneOrRepairOnly(head string, from time.Time, event statesEvent) {
	g.t.Helper()
	for _, read := range g.feedingReads(head, from) {
		if read.at.Before(event.at) && read.maker != statesMakerRepair {
			g.fail("lane-only", "%.12s was read from GitHub (%s) before %s by a process whose answer does not travel on the lane: %s",
				head, read, event, requestLines(g.github.readsOf(head, from)))
		}
	}
	g.note("read back: no backfill or API-client read of %.12s before %s (reads of it since the row began, by any process: %s)",
		head, event, requestLines(g.github.readsOf(head, from)))
}

// daemonHoldsState holds that the daemon took event, a state of k3 of issue: its store holds the
// event's state, reason and CI case at its head, and its engine logged that it holds the state. It
// waits up to statesWait and ends the row at daemon-holds where it does not.
func (g *ciEventsRows) daemonHoldsState(issue *statesIssue, event statesEvent) {
	g.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		held, ok := g.daemonHolds(issue.key, event.repo, event.head, "k3")
		lines := g.engineHeld(issue.key, "k3", event.head, event.state)
		if ok && held.State == event.state && held.Reason == event.reason && held.CICase == event.ciCase && len(lines) > 0 {
			g.note("read back: the daemon holds k3 at %.12s of %s %s (%s/%s) at Dispatch's sequence %d, and its engine logged %q", event.head, issue.key, held.State, held.Reason, held.CICase, held.Seq, statesHeldLine)
			return
		}
		if time.Now().After(deadline) {
			g.fail("daemon-holds", "within %s of %s the daemon holds k3 at %.12s of %s as %+v (held %t) and its engine logged %d %q lines of %s",
				statesWait, event, event.head, issue.key, held, ok, len(lines), statesHeldLine, event.state)
		}
		time.Sleep(200 * time.Millisecond)
	}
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

// postHooked sends one GitHub webhook delivery of event to the listener's /webhook/github under a
// delivery id of its own, signed with the run's secret as GitHub signs it, as the webhook of hook
// target targetType and id targetID sends it (X-GitHub-Hook-Installation-Target-Type and -ID), and
// requires its 200, which the listener answers a delivery it ignores as well.
func (g *ciEventsRows) postHooked(event string, body map[string]any, targetType, targetID string) {
	g.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		g.t.Fatalf("encode the %s delivery: %v", event, err)
	}
	mac := hmac.New(sha256.New, []byte(statesWebhookSecret))
	mac.Write(encoded)
	delivery := "check-states-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatInt(g.listener.deliveries.Add(1), 10)
	request, err := http.NewRequest(http.MethodPost, g.listener.base+"/webhook/github", bytes.NewReader(encoded))
	if err != nil {
		g.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", targetType)
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", targetID)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		g.t.Fatalf("post the %s delivery %s to the Envoy listener: %v", event, delivery, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		g.t.Fatalf("the Envoy listener answered the %s delivery %s of hook target %s %s %d %s, want 200", event, delivery, targetType, targetID, response.StatusCode, answer)
	}
}

// statesStatusRow is one row of Dispatch's record of commit statuses (ci_commit_statuses): its
// context, its state and its creator, "" and 0 for an unknown one.
type statesStatusRow struct {
	context, state, creatorLogin string
	creatorID                    int64
}

// statusRows is each row of Dispatch's record of commit statuses at head of liveRepo, by context.
func (g *ciEventsRows) statusRows(head string) []statesStatusRow {
	g.t.Helper()
	rows, err := g.dispatchDB.Query(context.Background(), `select context, coalesce(state, ''), coalesce(creator_login, ''), coalesce(creator_id, 0)
		from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 order by context`, liveRepo, head)
	if err != nil {
		g.t.Fatalf("read Dispatch's record of the statuses of %s: %v", head, err)
	}
	defer rows.Close()
	var out []statesStatusRow
	for rows.Next() {
		var row statesStatusRow
		if err := rows.Scan(&row.context, &row.state, &row.creatorLogin, &row.creatorID); err != nil {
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
	g.postHooked("status", statusHook(pull, head, status), "repository", strconv.Itoa(statesRepositoryID))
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
	g.postHooked("status", statusHook(pull, head, status), "integration", strconv.Itoa(statesWindowAppID))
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
	absent := g.requireState(issue, head, appPosted, "the App webhook's status", "app-hook-recorded", "no", "no_result", "absent")
	want := []statesStatusRow{{context: status.context, state: status.state, creatorLogin: status.sender, creatorID: status.senderID}}
	if rows := g.statusRows(head); !slices.Equal(rows, want) {
		g.fail("status-row", "Dispatch's record holds the statuses %+v of %.12s, want %+v: the status with its sender as its creator", rows, head, want)
	}
	g.note("read back: Dispatch's record holds the status %s of %s at %.12s, created by %s (%d)", status.state, status.context, head, status.sender, status.senderID)
	g.requireNeverYes(issue, head, from, "app-hook-recorded")
	g.requireLaneOnly(head, from, absent)
	g.requireReads(g.reads(issue, "routes-read-absent"), head, "routes-read-absent", ciEventsWant{
		state: "no_result", ciCase: "absent", detail: []string{fmt.Sprintf("No CI run named %s is on %s", statesCIJob, head)},
		answer: "no", reason: "no_result",
	})
	g.daemonHoldsState(issue, absent)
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
