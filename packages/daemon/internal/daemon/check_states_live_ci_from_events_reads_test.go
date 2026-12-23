//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// What the rows of the case group ci-from-events (check_states_live_ci_from_events_test.go) read
// and require: every message the broker carries under the CI kind of GitHub's lane (statesCILane),
// k3 as both results routes and the daemon's own client read it (reads, requireReads,
// requireDerived), the states Dispatch publishes and holds (requireState, requireNeverYes), the
// reads of GitHub whose answer can reach Dispatch (requireLaneOnly), and the daemon's hold of a
// state (daemonHoldsState).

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
