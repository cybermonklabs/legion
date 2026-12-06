package main

import (
	"cmp"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The repository and workflow of the merge-group cancel's process tests, and the two GitHub Apps
// both processes hold: the primary App, the one every other part of Dispatch calls GitHub as
// (DISPATCH_APP_*), and the cancel App, the merge-group cancel's own (DISPATCH_CANCEL_APP_*). Each
// App is installed on the repository under an installation of its own, so a request the fake
// records names its App by its installation as well as by the key that signed for it.
const (
	groupCancelOwner    = "acme"
	groupCancelName     = "widgets"
	groupCancelRepo     = groupCancelOwner + "/" + groupCancelName
	groupCancelRepoPath = "/repos/" + groupCancelRepo
	groupCancelRepoID   = 5150
	groupCancelWorkflow = "ci.yaml"

	groupCancelPrimaryClientID     = "Iv1.group-cancel-primary"
	groupCancelPrimaryAppID        = 101
	groupCancelPrimaryInstallation = 111
	groupCancelAppClientID         = "Iv1.group-cancel"
	groupCancelAppID               = 202
	groupCancelAppInstallation     = 222

	// groupCancelSigningKey is DISPATCH_SIGNING_KEY for both processes, which serve one database at
	// once: a process refuses to join a live peer whose key set it does not share (registry.go).
	groupCancelSigningKey = "merge-group-cancel-signing-key"
	// groupCancelCommit is the commit both processes' binary is stamped with, as the image build
	// stamps one, so the cancel's start line names a build commit (buildCommit).
	groupCancelCommit = "6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c"
	// groupCancelRateLimit is the X-RateLimit-Limit the fake answers every request with. Each
	// answer's X-RateLimit-Remaining is one less than the one before, so the remaining count a
	// request line names is the one request the fake answered with it.
	groupCancelRateLimit = 15000
	// groupCancelLookupLatency is how late the fake answers the lookup of B's run, as a slow GitHub
	// answers: long enough that both processes, woken by B's record, look for a claim on B while the
	// one that took it still works it.
	groupCancelLookupLatency = time.Second
)

// The base branches' commits: every group of the tests is queued onto main but F, onto release, so
// the two removals' base reads are told apart by their path.
var (
	groupCancelMainSHA    = strings.Repeat("9a", 20)
	groupCancelReleaseSHA = strings.Repeat("9b", 20)
)

// groupCancelGroup is one merge group of the repository: its pull request, its head commit, the
// commit it was queued on and the branch it merges into.
type groupCancelGroup struct {
	pr           int
	head, parent string
	base         string
}

// branch is the group's gh-readonly-queue branch, as a run names it (no refs/heads/).
func (g groupCancelGroup) branch() string {
	return "gh-readonly-queue/" + g.base + "/pr-" + strconv.Itoa(g.pr) + "-" + g.parent
}

// The groups. A, B and B2 are three groups of pull request 7, each newer than the one before; the
// others are groups of pull requests of their own.
var (
	groupA     = groupCancelGroup{pr: 7, head: strings.Repeat("a1", 20), parent: strings.Repeat("a0", 20), base: "main"}
	groupB     = groupCancelGroup{pr: 7, head: strings.Repeat("b1", 20), parent: strings.Repeat("b0", 20), base: "main"}
	groupB2    = groupCancelGroup{pr: 7, head: strings.Repeat("b3", 20), parent: strings.Repeat("b2", 20), base: "main"}
	groupOther = groupCancelGroup{pr: 8, head: strings.Repeat("e1", 20), parent: strings.Repeat("e0", 20), base: "main"}
	groupC     = groupCancelGroup{pr: 9, head: strings.Repeat("c1", 20), parent: strings.Repeat("c0", 20), base: "main"}
	groupD     = groupCancelGroup{pr: 11, head: strings.Repeat("d1", 20), parent: strings.Repeat("d0", 20), base: "main"}
	groupF     = groupCancelGroup{pr: 13, head: strings.Repeat("f1", 20), parent: strings.Repeat("f0", 20), base: "release"}
)

// groupCancelEvent is one merge_group webhook: its delivery GUID, its action, GitHub's reason ("" for
// a payload that carries none) and its group.
type groupCancelEvent struct {
	delivery, action, reason string
	group                    groupCancelGroup
}

// The webhooks both tests publish: B asks checks of the newer group of pull request 7; D, C and F
// are destroyed, D because it merged, C dequeued, and F with no reason, as an older listener's
// payload carries none; B2 asks checks of a group newer still.
var (
	eventB  = groupCancelEvent{delivery: "group-cancel-b-checks-requested", action: "checks_requested", group: groupB}
	eventD  = groupCancelEvent{delivery: "group-cancel-d-merged", action: "destroyed", reason: "merged", group: groupD}
	eventC  = groupCancelEvent{delivery: "group-cancel-c-dequeued", action: "destroyed", reason: "dequeued", group: groupC}
	eventF  = groupCancelEvent{delivery: "group-cancel-f-destroyed", action: "destroyed", group: groupF}
	eventB2 = groupCancelEvent{delivery: "group-cancel-b2-checks-requested", action: "checks_requested", group: groupB2}
)

// envelope is the one envelope the listener publishes of the webhook: contracts' normalize output
// for a merge_group event, on the repository's merge_group topic.
func (e groupCancelEvent) envelope(t *testing.T) contracts.Envelope {
	t.Helper()
	body := map[string]any{
		"action": e.action,
		"merge_group": map[string]any{
			"head_sha": e.group.head, "head_ref": "refs/heads/" + e.group.branch(),
			"base_sha": e.group.parent, "base_ref": "refs/heads/" + e.group.base,
		},
		"repository": map[string]any{"full_name": groupCancelRepo, "name": groupCancelName, "owner": map[string]any{"login": groupCancelOwner}},
	}
	if e.reason != "" {
		body["reason"] = e.reason
	}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "merge_group", Delivery: e.delivery, EventID: "event-" + e.delivery, TraceID: "trace-" + e.delivery, Body: body,
	}, "@legion")
	if topic := contracts.GithubSubject(groupCancelOwner, groupCancelName, "merge_group"); len(envelopes) != 1 || envelopes[0].Topic != topic {
		t.Fatalf("the merge group %s of %s published %+v, want one envelope on %s", e.action, e.delivery, envelopes, topic)
	}
	return envelopes[0]
}

// groupCancelRuns are the workflow's runs before B2 is queued: A's merge-group run and its
// replacement dispatch, both unfinished; B's run, the run B's event asks for; an unfinished run of
// every other group; and a dispatch on main that is no replacement and no queue branch's run.
func groupCancelRuns(now time.Time) []groupCancelRun {
	return []groupCancelRun{
		{ID: 7001, Branch: groupA.branch(), Head: groupA.head, Status: "in_progress", Created: now.Add(-20 * time.Minute)},
		{ID: 7002, Event: "workflow_dispatch", Branch: groupA.branch(), Head: groupA.head, Status: "queued", Created: now.Add(-15 * time.Minute),
			Title: "CI replacement: run 7001, work ci, attempt 1, head " + groupA.head, Actor: "github-actions[bot]"},
		{ID: 7003, Branch: groupB.branch(), Head: groupB.head, Status: "in_progress", Created: now.Add(-time.Minute)},
		{ID: 8001, Branch: groupOther.branch(), Head: groupOther.head, Status: "in_progress", Created: now.Add(-30 * time.Minute)},
		{ID: 9001, Branch: groupC.branch(), Head: groupC.head, Status: "in_progress", Created: now.Add(-5 * time.Minute)},
		{ID: 11001, Branch: groupD.branch(), Head: groupD.head, Status: "in_progress", Created: now.Add(-4 * time.Minute)},
		{ID: 13001, Branch: groupF.branch(), Head: groupF.head, Status: "in_progress", Created: now.Add(-3 * time.Minute)},
		{ID: 5001, Event: "workflow_dispatch", Branch: "main", Head: groupCancelMainSHA, Status: "in_progress", Created: now.Add(-2 * time.Minute),
			Title: "CI", Actor: "octocat"},
	}
}

// Two real Dispatch binaries serve one Postgres and one NATS, each with the merge window off and
// DISPATCH_MERGE_GROUP_CANCELS naming the one workflow, beside the primary App and the cancel App,
// both on one loopback GitHub that records every request with the App and installation it went as.
// The test publishes the listener's merge_group envelopes on the stream and reads what each process
// asked GitHub and what each logged:
//
//   - B asks checks of a newer group of pull request 7, and the older group A's run and its
//     replacement are force-cancelled, each once across both processes, after one process alone
//     looked for B's run; every read and write of the cancel goes as the cancel App, on its
//     installation, never as the primary App, whose own webhook redelivery sweep still goes as the
//     primary App.
//   - D, destroyed because it merged, makes no request at all.
//   - C (dequeued) and F (no reason) are destroyed with their branches already gone. Once each has
//     its first snapshot persisted, the process that took C's is stopped, mid-wait; the other takes
//     C's second snapshot ten seconds after the first, and F's, from the persisted state, repeating
//     no read the first snapshot made, and force-cancels each group's run once.
//   - B2 asks checks of a newer group still, after the stop: the process left force-cancels B's run
//     and asks nothing for A's two runs, whose force-cancels the durable record holds accepted
//     already, whichever process made them.
//
// Each process logs the cancel's start line with the entry, the cancel App's ID and the build
// commit. Across both processes the cancel logs one decision line for each run an event judged and
// one outcome line for each event, and each process one request line for each request the fake
// answered it as the cancel App, with the rate headers it answered with. Both processes start with
// the lease pool's reservations exactly its 33 connections: a process whose reservations were not
// (store.LeaseCallers.Complete) refuses to serve.
func TestMergeGroupCancelInTwoDispatchProcesses(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, true, groupCancelProcesses...)
	if store.LeasePoolSize != 33 || store.ConnectionsPerProcess != 124 {
		t.Errorf("store.LeasePoolSize = %d and store.ConnectionsPerProcess = %d, want 33 and 124: the cancel's worker takes no lease",
			store.LeasePoolSize, store.ConnectionsPerProcess)
	}
	for _, name := range groupCancelProcesses {
		run.requireStarted(t, name)
	}

	// B and D, with both processes serving. GitHub answers the lookup of B's run a second late
	// (groupCancelLookupLatency), so both processes are woken by B's record while one of them holds
	// it: the other looks for a claim and must make no request for B.
	run.publish(t, eventB, eventD)
	run.awaitEvents(t, "B and D decided", func(rows map[string]groupCancelEventRow) bool {
		return rows[eventB.delivery].decided != nil && rows[eventD.delivery].decided != nil
	})
	askedB := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "list" && r.Query.Get("branch") == groupB.branch() })
	if len(askedB) != 1 {
		t.Errorf("B's run was looked for %d times, want once across both processes: %v", len(askedB), askedB)
	}
	for _, id := range []int64{7001, 7002} {
		if posts := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "cancel" && r.Run == id }); len(posts) != 1 {
			t.Errorf("once B was decided, run %d had been force-cancelled %d times, want once across both processes: %v", id, len(posts), posts)
		}
	}

	// C and F, until both hold their first snapshot, each waiting for its second under the claim of
	// the process that took the first; then the process that took C's first snapshot stops,
	// mid-wait.
	run.publish(t, eventC, eventF)
	rows := run.awaitEvents(t, "C's and F's first snapshots persisted", func(rows map[string]groupCancelEventRow) bool {
		for _, event := range []groupCancelEvent{eventC, eventF} {
			if row := rows[event.delivery]; row.first == nil || row.decided != nil {
				return false
			}
		}
		return true
	})
	if second := rows[eventC.delivery].second; second != nil {
		t.Fatalf("C held its second snapshot (%s) before the stop, so no stop could come between its two snapshots", second)
	}
	firstReads := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "ref" && r.branch() == groupC.branch() })
	if len(firstReads) != 1 {
		t.Fatalf("C's branch was read %d times before the stop, want once, by the first snapshot: %v", len(firstReads), firstReads)
	}
	stoppedName := firstReads[0].Process
	if !slices.Contains(groupCancelProcesses, stoppedName) {
		t.Fatalf("C's first branch read came from no process the fake knows: %s", firstReads[0])
	}
	survivorName := groupCancelProcesses[0]
	if stoppedName == survivorName {
		survivorName = groupCancelProcesses[1]
	}
	stopped, survivor := run.processes[stoppedName], run.processes[survivorName]
	stoppedAt := stopped.Terminate(t)
	stopped.WaitExit(t, "SIGTERM")
	t.Logf("%s took C's first snapshot and was stopped at %s; %s carries on", stoppedName, stoppedAt.Format(time.RFC3339Nano), survivorName)

	// B2, published once only the process left serves, so that process alone can work it.
	run.github.add(groupCancelRun{ID: 7004, Branch: groupB2.branch(), Head: groupB2.head, Status: "in_progress", Created: time.Now().Add(-time.Second)})
	run.publish(t, eventB2)
	rows = run.awaitEvents(t, "B2, C and F decided", func(rows map[string]groupCancelEventRow) bool {
		return rows[eventB2.delivery].decided != nil && rows[eventC.delivery].decided != nil && rows[eventF.delivery].decided != nil
	})
	select {
	case <-survivor.Exited:
		t.Fatalf("%s exited while it finished the events:\n%s", survivorName, survivor.Output.String())
	default:
	}

	for event, want := range map[groupCancelEvent]string{eventB: "cancelled", eventD: "kept", eventC: "cancelled", eventF: "cancelled", eventB2: "cancelled"} {
		if got := rows[event.delivery].outcome; got != want {
			t.Errorf("%s was decided %q, want %q", event.delivery, got, want)
		}
	}

	sent := run.github.sent()
	t.Logf("GitHub was sent %d requests", len(sent))

	// Each run the decisions give was force-cancelled once across both processes, and no other run
	// was.
	posts := map[int64][]groupCancelRequest{}
	for _, r := range sent {
		if r.Kind == "cancel" {
			posts[r.Run] = append(posts[r.Run], r)
		}
	}
	for _, id := range []int64{7001, 7002, 7003, 9001, 13001} {
		if len(posts[id]) != 1 {
			t.Errorf("run %d was force-cancelled %d times, want once across both processes: %v", id, len(posts[id]), posts[id])
		}
	}
	if len(posts) != 5 {
		t.Errorf("the force-cancels named runs %v, want 7001, 7002, 7003, 9001 and 13001 alone", slices.Sorted(maps.Keys(posts)))
	}

	// B2's run was looked for by one process alone, as B's was: a second process working the event
	// would have looked again.
	askedB2 := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "list" && r.Query.Get("branch") == groupB2.branch() })
	if len(askedB2) != 1 {
		t.Errorf("B2's run was looked for %d times, want once: %v", len(askedB2), askedB2)
	}
	if len(askedB) == 1 {
		for _, id := range []int64{7001, 7002} {
			if len(posts[id]) == 1 && posts[id][0].Process != askedB[0].Process {
				t.Errorf("run %d was force-cancelled by %s, but %s looked for B's run", id, posts[id][0].Process, askedB[0].Process)
			}
		}
		t.Logf("%s worked B and force-cancelled A's two runs", askedB[0].Process)
	}
	if len(posts[7003]) == 1 && posts[7003][0].Process != survivorName {
		t.Errorf("B's run was force-cancelled by %s, which had stopped; want %s", posts[7003][0].Process, survivorName)
	}

	// Every request of the cancel went as the cancel App, on its installation, with the token its
	// route needs, and none as the primary App.
	for _, r := range sent {
		switch r.Kind {
		case "list", "run", "ref", "compare", "cancel":
			want := "read"
			if r.Kind == "cancel" {
				want = "write"
			}
			if r.App != "cancel" || r.Installation != groupCancelAppInstallation || r.Auth != "installation_token" || r.Set != want {
				t.Errorf("%s went as %s %s on installation %d with a %q token, want the cancel App's %s token on installation %d",
					r, r.App, r.Auth, r.Installation, r.Set, want, groupCancelAppInstallation)
			}
		case "installation", "grant", "mint":
			if r.App == "primary" {
				t.Errorf("%s went as the primary App, which the cancel never calls as", r)
			}
			if r.App == "cancel" && r.Kind != "installation" && r.Installation != groupCancelAppInstallation {
				t.Errorf("%s went as the cancel App for installation %d, want its own, %d", r, r.Installation, groupCancelAppInstallation)
			}
		}
		if r.App == "cancel" && !slices.Contains([]string{"installation", "grant", "mint", "list", "run", "ref", "compare", "cancel"}, r.Kind) {
			t.Errorf("%s went as the cancel App, which only reads the runs, refs and compares of its repository and force-cancels", r)
		}
	}

	// The primary App stays configured, and its webhook redelivery sweep still goes as the primary
	// App.
	sweeps := run.awaitRequests(t, "the webhook redelivery sweep's listing", func(r groupCancelRequest) bool { return r.Kind == "sweep" })
	for _, r := range sweeps {
		if r.App != "primary" || r.Auth != "app_jwt" {
			t.Errorf("%s went as %s %s, want the primary App's JWT", r, r.App, r.Auth)
		}
	}
	for _, name := range groupCancelProcesses {
		if line := `msg="dispatch: redelivering the GitHub App webhook's failed deliveries" client_id=` + groupCancelPrimaryClientID; !strings.Contains(run.processes[name].Output.String(), line) {
			t.Errorf("%s did not log %s", name, line)
		}
	}

	// D merged: no request named its branch or its head (checkLogs reads that no line of the cancel
	// named its delivery but its outcome).
	for _, r := range sent {
		if r.Query.Get("branch") == groupD.branch() || r.Query.Get("head_sha") == groupD.head ||
			strings.Contains(r.Path, groupD.branch()) || strings.Contains(r.Path, groupD.head) {
			t.Errorf("%s names the merged group D", r)
		}
	}

	// C was force-cancelled after both snapshots, the second ten seconds after the first, each
	// reading the branch gone and the base at main's commit.
	c := rows[eventC.delivery]
	if c.first == nil || c.second == nil || c.second.Sub(*c.first) < 10*time.Second {
		t.Errorf("C's snapshots were taken at %v and %v, want the second at least ten seconds after the first", c.first, c.second)
	}
	if c.firstBranch != "" || c.secondBranch != "" || c.firstBase != groupCancelMainSHA || c.secondBase != groupCancelMainSHA {
		t.Errorf("C's snapshots read the branch at %q and %q and the base at %q and %q, want the branch gone and the base at %s both times",
			c.firstBranch, c.secondBranch, c.firstBase, c.secondBase, groupCancelMainSHA)
	}

	// The process left finished C and F from their persisted state: each branch and each base was
	// read twice in all, once by each snapshot, the first by the process stopped before its stop
	// (F's by whichever took it) and the second by the process left, which alone listed the group's
	// runs, compared its head with the base and force-cancelled its run.
	for _, removed := range []struct {
		event groupCancelEvent
		run   int64
	}{{eventC, 9001}, {eventF, 13001}} {
		group := removed.event.group
		branchReads := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "ref" && r.branch() == group.branch() })
		baseReads := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "ref" && r.branch() == group.base })
		for what, reads := range map[string][]groupCancelRequest{"branch": branchReads, "base": baseReads} {
			if len(reads) != 2 {
				t.Errorf("%s's %s was read %d times, want twice, once by each snapshot: %v", removed.event.delivery, what, len(reads), reads)
				continue
			}
			if !reads[0].At.Before(stoppedAt) || reads[1].Process != survivorName || reads[1].At.Before(stoppedAt) {
				t.Errorf("%s's %s reads were %v, want the first before %s stopped and the second after it, by %s",
					removed.event.delivery, what, reads, stoppedName, survivorName)
			}
			if removed.event == eventC && reads[0].Process != stoppedName {
				t.Errorf("C's first %s read was %s's, want %s's", what, reads[0].Process, stoppedName)
			}
		}
		if len(branchReads) == 2 && len(posts[removed.run]) == 1 && !posts[removed.run][0].At.After(branchReads[1].At) {
			t.Errorf("run %d was force-cancelled at %s, before the second snapshot's read at %s", removed.run, posts[removed.run][0].At, branchReads[1].At)
		}
		later := run.github.where(func(r groupCancelRequest) bool {
			return (r.Kind == "list" && r.Query.Get("head_sha") == group.head) || (r.Kind == "compare" && strings.Contains(r.Path, group.head)) ||
				(r.Kind == "cancel" && r.Run == removed.run)
		})
		if len(later) != 4 {
			t.Errorf("%s's runs were listed, compared and force-cancelled in %d requests, want 4 (two listings, a compare and a force-cancel): %v",
				removed.event.delivery, len(later), later)
		}
		for _, r := range later {
			if r.Process != survivorName {
				t.Errorf("%s was %s's, want every request after the second snapshot to be %s's", r, r.Process, survivorName)
			}
		}
	}

	// The durable record of the force-cancels: each run once, under the delivery whose pass asked,
	// GitHub's 202 recorded.
	wantCalls := map[int64]string{
		7001: eventB.delivery + " answered 202", 7002: eventB.delivery + " answered 202", 7003: eventB2.delivery + " answered 202",
		9001: eventC.delivery + " answered 202", 13001: eventF.delivery + " answered 202",
	}
	if calls := groupCancelCalls(t, run.database); !maps.Equal(calls, wantCalls) {
		t.Errorf("the recorded force-cancels are %v, want %v", calls, wantCalls)
	}

	run.checkLogs(t, stoppedName, survivorName, stoppedAt)
}

// With DISPATCH_MERGE_GROUP_CANCELS unset, and no cancel App, a process of the harness takes the
// envelopes: once the delivery intake has acknowledged every one, the fake was sent no request on
// a route the cancel reads or writes, the cancel's tables hold no row, and the process logged
// neither the cancel's start line nor any line of the cancel.
func TestMergeGroupCancelDisabledMakesNoCalls(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, false, "p1")
	last := run.publish(t, eventB, eventD, eventC, eventF, eventB2)
	testwait.Until(t, "the delivery intake to acknowledge every merge group envelope", func() (withOutput[string], bool) {
		info, err := run.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return readWith(err.Error(), run.outputs()), false
		}
		return readWith(fmt.Sprintf("ack floor %d, %d pending, last published %d", info.AckFloor.Stream, info.NumAckPending, last), run.outputs()),
			info.AckFloor.Stream >= last && info.NumAckPending == 0
	})

	for _, r := range run.github.sent() {
		if slices.Contains([]string{"list", "run", "ref", "compare", "cancel"}, r.Kind) {
			t.Errorf("%s reached GitHub with the cancel off", r)
		}
	}
	for _, table := range []string{"merge_group_cancel_events", "merge_group_cancel_calls"} {
		var rows int
		if err := run.database.Pool.QueryRow(t.Context(), `select count(*) from `+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		if rows != 0 {
			t.Errorf("%s holds %d rows with the cancel off, want none", table, rows)
		}
	}
	for _, name := range run.names {
		if lines := run.processes[name].Output.Lines("merge group cancel"); lines != "" {
			t.Errorf("%s logged lines of the merge-group cancel with the cancel off:\n%s", name, lines)
		}
	}
}

// With DISPATCH_MERGE_GROUP_CANCELS and the cancel App set but no primary App key, the delivery
// intakes are idle and record no merge group event, so the cancel is off: the process logs the
// cancel's off line, naming its entry and why, and never its start line, and starts no worker, so
// an event already due in its table stays unclaimed and the fake is sent no request as the cancel
// App and none on a route the cancel reads or writes.
func TestMergeGroupCancelOffWithoutThePrimaryAppKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	primaryKey, _ := githubapptest.Key(t)
	cancelKey, cancelPEM := githubapptest.Key(t)
	github := startGroupCancelGitHub(t, &primaryKey.PublicKey, &cancelKey.PublicKey)
	due := mergecancel.Delivery{
		Key: "github." + eventB.delivery, GUID: eventB.delivery, Repo: groupCancelRepo, Workflow: groupCancelWorkflow,
		Action: mergecancel.ChecksRequested, HeadRef: "refs/heads/" + groupB.branch(), HeadSHA: groupB.head,
		BaseRef: "refs/heads/" + groupB.base, BaseSHA: groupB.parent, IssuedAt: time.Now(),
	}
	if _, err := mergecancel.RecordEvent(t.Context(), database.Pool, due, time.Now()); err != nil {
		t.Fatalf("record an event due at once: %v", err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, SigningKey: groupCancelSigningKey,
		Binary: cmdtest.BuildStamped(t, "envoy-dispatch-merge-group-cancel", groupCancelCommit),
		Env: map[string]string{
			"DISPATCH_GITHUB_API_BASE":      github.server.URL + "/p1",
			"DISPATCH_MERGE_GROUP_CANCELS":  groupCancelRepo + "/" + groupCancelWorkflow,
			"DISPATCH_CANCEL_APP_CLIENT_ID": groupCancelAppClientID,
			"DISPATCH_CANCEL_APP_ID":        strconv.Itoa(groupCancelAppID),
			"DISPATCH_CANCEL_APP_PEM_B64":   cancelPEM,
		},
	})
	process.waitHealthy(t)

	output := process.Output.String()
	off := groupCancelLines(output, "dispatch: merge group cancel off: the delivery intake that records its events needs the GitHub App private key")
	if want := map[string]string{"entries": "[" + groupCancelRepo + "/" + groupCancelWorkflow + "]"}; len(off) != 1 || !groupCancelHolds(off[0], want) {
		t.Errorf("the cancel's off lines are %v, want one holding %v", off, want)
	}
	if started := groupCancelLines(output, "dispatch: merge group cancel on"); len(started) != 0 {
		t.Errorf("the process logged the cancel's start without the primary App key: %v", started)
	}
	if idle := groupCancelLines(output, "dispatch delivery: no GitHub App key — the intakes are idle"); len(idle) != 1 {
		t.Errorf("the process logged %d lines of idle intakes, want one", len(idle))
	}
	var owner string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(owner_token, '') from merge_group_cancel_events where source_guid = $1`, due.GUID).Scan(&owner); err != nil || owner != "" {
		t.Errorf("the due event is held by %q (%v), want by none: no worker claims it", owner, err)
	}
	for _, r := range github.sent() {
		if r.App == "cancel" || slices.Contains([]string{"list", "run", "ref", "compare", "cancel"}, r.Kind) {
			t.Errorf("%s reached GitHub with the cancel off", r)
		}
	}
}

// groupCancelProcesses names the two processes of the two-process test. Each process's
// DISPATCH_GITHUB_API_BASE is the fake's address under its name, a path a GitHub Enterprise base
// keeps and every client of the process asks under, so the fake records which process sent each
// request.
var groupCancelProcesses = []string{"p1", "p2"}

// groupCancelHarness is Dispatch processes on one database and one NATS, the fake GitHub each
// asks, and a publisher on the stream.
type groupCancelHarness struct {
	github    *groupCancelGitHub
	database  *store.Store
	publisher *bus.Client
	// names are the processes, by name, in the order they started.
	names     []string
	processes map[string]*dispatchProcess
}

// startGroupCancelRun starts a process for each of names, each with the primary App and, where
// enabled, the cancel list and the cancel App, every one serving once it returns, with the
// delivery intake bound. No process is given DISPATCH_MERGE_WINDOW_REPOS: the window is off in
// each.
func startGroupCancelRun(t *testing.T, enabled bool, names ...string) *groupCancelHarness {
	t.Helper()
	dispatchSlots.reserve(t, len(names))
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	primaryKey, primaryPEM := githubapptest.Key(t)
	cancelKey, cancelPEM := githubapptest.Key(t)
	github := startGroupCancelGitHub(t, &primaryKey.PublicKey, &cancelKey.PublicKey)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-merge-group-cancel", groupCancelCommit)
	run := &groupCancelHarness{github: github, database: database, names: names, processes: map[string]*dispatchProcess{}}
	for _, name := range names {
		env := map[string]string{
			"DISPATCH_APP_CLIENT_ID":   groupCancelPrimaryClientID,
			"DISPATCH_APP_ID":          strconv.Itoa(groupCancelPrimaryAppID),
			"DISPATCH_APP_PEM_B64":     primaryPEM,
			"DISPATCH_GITHUB_API_BASE": github.server.URL + "/" + name,
		}
		if enabled {
			env["DISPATCH_MERGE_GROUP_CANCELS"] = groupCancelRepo + "/" + groupCancelWorkflow
			env["DISPATCH_CANCEL_APP_CLIENT_ID"] = groupCancelAppClientID
			env["DISPATCH_CANCEL_APP_ID"] = strconv.Itoa(groupCancelAppID)
			env["DISPATCH_CANCEL_APP_PEM_B64"] = cancelPEM
		}
		run.processes[name] = startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL: natsURL, SigningKey: groupCancelSigningKey, Binary: binary, Env: env,
		})
	}
	for _, name := range names {
		run.processes[name].waitHealthy(t)
	}
	publisher, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the webhook publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	run.publisher = publisher
	testwait.Until(t, "a process to bind the delivery intake", func() (withOutput[string], bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return readWith(err.Error(), run.outputs()), false
		}
		return readWith(fmt.Sprintf("push bound %t", info.PushBound), run.outputs()), info.PushBound
	})
	return run
}

// outputs is every process's output, for a failure to print.
func (h *groupCancelHarness) outputs() outputs {
	var all outputs
	for _, name := range h.names {
		all = append(all, labelledProcess{label: name, process: h.processes[name]})
	}
	return all
}

// publish publishes each event's envelope on the stream, as the listener does, and answers the
// stream sequence of the last.
func (h *groupCancelHarness) publish(t *testing.T, events ...groupCancelEvent) uint64 {
	t.Helper()
	var last uint64
	for _, event := range events {
		ack, err := h.publisher.PublishAckWithin(t.Context(), event.envelope(t))
		if err != nil {
			t.Fatalf("publish the merge group %s of %s: %v", event.action, event.delivery, err)
		}
		last = ack.Sequence
	}
	return last
}

// requireStarted requires the process named name to have logged the cancel's start line with its one
// entry, the cancel App's ID and the build commit, and the merge window off.
func (h *groupCancelHarness) requireStarted(t *testing.T, name string) {
	t.Helper()
	output := h.processes[name].Output.String()
	started := groupCancelLines(output, "dispatch: merge group cancel on")
	want := map[string]string{"entries": "[" + groupCancelRepo + "/" + groupCancelWorkflow + "]", "app_id": strconv.Itoa(groupCancelAppID), "commit": groupCancelCommit}
	if len(started) != 1 || !groupCancelHolds(started[0], want) {
		t.Errorf("%s logged the cancel's start as %v, want one line holding %v", name, started, want)
	}
	if strings.Contains(output, `msg="dispatch: merge window on"`) {
		t.Errorf("%s logged the merge window on", name)
	}
}

// groupCancelEventRow is one row of merge_group_cancel_events, as the tests read it.
type groupCancelEventRow struct {
	outcome, owner                                   string
	decided, first, second                           *time.Time
	firstBranch, firstBase, secondBranch, secondBase string
}

func (r groupCancelEventRow) String() string {
	at := func(t *time.Time) string {
		if t == nil {
			return "none"
		}
		return t.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("outcome %q held %t decided %s first %s (%q, %q) second %s (%q, %q)", r.outcome, r.owner != "", at(r.decided),
		at(r.first), r.firstBranch, r.firstBase, at(r.second), r.secondBranch, r.secondBase)
}

// events reads every row of merge_group_cancel_events by its delivery GUID.
func (h *groupCancelHarness) events(t *testing.T) map[string]groupCancelEventRow {
	t.Helper()
	rows, err := h.database.Pool.Query(t.Context(), `select source_guid, coalesce(outcome, ''), coalesce(owner_token, ''), decided_at,
		first_snapshot_at, second_snapshot_at, coalesce(first_branch_sha, ''), coalesce(first_base_sha, ''),
		coalesce(second_branch_sha, ''), coalesce(second_base_sha, '') from merge_group_cancel_events`)
	if err != nil {
		t.Fatalf("read the merge group cancel's events: %v", err)
	}
	defer rows.Close()
	events := map[string]groupCancelEventRow{}
	for rows.Next() {
		var guid string
		var row groupCancelEventRow
		if err := rows.Scan(&guid, &row.outcome, &row.owner, &row.decided, &row.first, &row.second,
			&row.firstBranch, &row.firstBase, &row.secondBranch, &row.secondBase); err != nil {
			t.Fatalf("read the merge group cancel's events: %v", err)
		}
		events[guid] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the merge group cancel's events: %v", err)
	}
	return events
}

// awaitEvents waits until the events' rows satisfy enough, and answers them.
func (h *groupCancelHarness) awaitEvents(t *testing.T, what string, enough func(map[string]groupCancelEventRow) bool) map[string]groupCancelEventRow {
	t.Helper()
	var rows map[string]groupCancelEventRow
	testwait.Until(t, what, func() (withOutput[map[string]groupCancelEventRow], bool) {
		rows = h.events(t)
		return readWith(rows, h.outputs()), enough(rows)
	})
	return rows
}

// awaitRequests waits until the fake was sent a request keep holds, and answers every such request.
func (h *groupCancelHarness) awaitRequests(t *testing.T, what string, keep func(groupCancelRequest) bool) []groupCancelRequest {
	t.Helper()
	var kept []groupCancelRequest
	testwait.Until(t, what, func() (withOutput[string], bool) {
		kept = h.github.where(keep)
		return readWith(fmt.Sprintf("%d such requests", len(kept)), h.outputs()), len(kept) > 0
	})
	return kept
}

// groupCancelCalls reads every row of merge_group_cancel_calls as "<delivery GUID> <state> <status>",
// by run.
func groupCancelCalls(t *testing.T, database *store.Store) map[int64]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select run_id, delivery_guid, state, coalesce(http_status, 0) from merge_group_cancel_calls`)
	if err != nil {
		t.Fatalf("read the merge group cancel's force-cancels: %v", err)
	}
	defer rows.Close()
	calls := map[int64]string{}
	for rows.Next() {
		var (
			id          int64
			guid, state string
			status      int
		)
		if err := rows.Scan(&id, &guid, &state, &status); err != nil {
			t.Fatalf("read the merge group cancel's force-cancels: %v", err)
		}
		calls[id] = fmt.Sprintf("%s %s %d", guid, state, status)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the merge group cancel's force-cancels: %v", err)
	}
	return calls
}

// checkLogs holds both processes' lines of the cancel to what the fake recorded: one decision line
// for each run each event judged and one outcome line for each event, across both processes; one
// request line for each request the fake answered a process as the cancel App, in that process's
// own output, naming the App, installation, authentication, call, method, path template, answer
// and the rate headers the fake answered with; the merged group's delivery in its outcome line
// alone; C's outcome in the process left, with the first snapshot the stopped process took; B2's
// skip of A's runs, whose force-cancels were recorded accepted; and no token in any line.
func (h *groupCancelHarness) checkLogs(t *testing.T, stoppedName, survivorName string, stoppedAt time.Time) {
	t.Helper()
	outputs := map[string]string{}
	for _, name := range groupCancelProcesses {
		outputs[name] = h.processes[name].Output.String()
		if strings.Contains(outputs[name], "ghs_") {
			t.Errorf("%s logged an installation token", name)
		}
	}
	both := outputs[groupCancelProcesses[0]] + outputs[groupCancelProcesses[1]]

	// One decision line for each run each event judged, with its verdict. B and B2 judge every
	// unfinished merge-group run of the workflow and every unfinished dispatch on a queue branch;
	// C and F judge the runs of their own branch and head; D, merged, judges none.
	judged := map[string]map[string]string{}
	for _, line := range groupCancelLines(both, "dispatch: merge group cancel decision") {
		guid := line["delivery_guid"]
		if judged[guid] == nil {
			judged[guid] = map[string]string{}
		}
		if _, again := judged[guid][line["run_id"]]; again {
			t.Errorf("run %s of %s was judged twice: %v", line["run_id"], guid, line)
		}
		judged[guid][line["run_id"]] = line["verdict"]
	}
	keepAll := func(verdicts map[string]string, runs ...string) map[string]string {
		for _, id := range runs {
			verdicts[id] = "keep"
		}
		return verdicts
	}
	wantJudged := map[string]map[string]string{
		eventB.delivery:  keepAll(map[string]string{"7001": "cancel", "7002": "cancel"}, "7003", "8001", "9001", "11001", "13001"),
		eventB2.delivery: keepAll(map[string]string{"7001": "cancel", "7002": "cancel", "7003": "cancel"}, "7004", "8001", "9001", "11001", "13001"),
		eventC.delivery:  {"9001": "cancel"},
		eventF.delivery:  {"13001": "cancel"},
	}
	if !maps.EqualFunc(judged, wantJudged, maps.Equal) {
		t.Errorf("the decision lines judged %v, want %v", judged, wantJudged)
	}

	// One outcome line for each event.
	outcomes := map[string][]map[string]string{}
	for _, line := range groupCancelLines(both, "dispatch: merge group cancel outcome") {
		outcomes[line["delivery_guid"]] = append(outcomes[line["delivery_guid"]], line)
	}
	for event, want := range map[groupCancelEvent]map[string]string{
		eventB:  {"outcome": "cancelled", "action": "checks_requested", "reason": "absent", "answers": "[7001=202 7002=202]", "asking_run_id": "7003"},
		eventD:  {"outcome": "kept", "action": "destroyed", "reason": "merged", "first_snapshot": "none", "second_snapshot": "none"},
		eventC:  {"outcome": "cancelled", "action": "destroyed", "reason": "dequeued", "answers": "[9001=202]"},
		eventF:  {"outcome": "cancelled", "action": "destroyed", "reason": "absent", "answers": "[13001=202]"},
		eventB2: {"outcome": "cancelled", "action": "checks_requested", "reason": "absent", "answers": "[7001=202 recorded 7002=202 recorded 7003=202]", "asking_run_id": "7004"},
	} {
		if lines := outcomes[event.delivery]; len(lines) != 1 || !groupCancelHolds(lines[0], want) {
			t.Errorf("the outcome lines of %s are %v, want one holding %v", event.delivery, lines, want)
		}
	}
	if len(outcomes) != 5 {
		t.Errorf("outcome lines name %d deliveries, want the five events'", len(outcomes))
	}

	// C's outcome is the process left's, with both snapshots: the first the stopped process took
	// before its stop, the second the process left took.
	cOutcome := groupCancelLines(outputs[survivorName], "dispatch: merge group cancel outcome")
	cOutcome = slices.DeleteFunc(cOutcome, func(line map[string]string) bool { return line["delivery_guid"] != eventC.delivery })
	if len(cOutcome) != 1 {
		t.Errorf("%s logged %d outcome lines of C, want its one", survivorName, len(cOutcome))
	} else {
		line := cOutcome[0]
		first, err := time.Parse(time.RFC3339Nano, line["first_snapshot.at"])
		snapshots := map[string]string{"first_snapshot.branch": "gone", "first_snapshot.base": groupCancelMainSHA,
			"second_snapshot.branch": "gone", "second_snapshot.base": groupCancelMainSHA}
		if err != nil || !first.Before(stoppedAt) || !groupCancelHolds(line, snapshots) {
			t.Errorf("C's outcome line is %v, want its first snapshot from before %s stopped at %s and both snapshots holding %v",
				line, stoppedName, stoppedAt.Format(time.RFC3339Nano), snapshots)
		}
	}
	waited := slices.DeleteFunc(groupCancelLines(outputs[stoppedName], "dispatch: merge group cancel waits"),
		func(line map[string]string) bool { return line["delivery_guid"] != eventC.delivery })
	if len(waited) != 1 {
		t.Errorf("%s logged %d lines of C waiting for its second snapshot, want one", stoppedName, len(waited))
	}

	// B2 asked nothing for A's two runs, whose force-cancels were recorded accepted under B.
	skipped := map[string]string{}
	for _, line := range groupCancelLines(outputs[survivorName], "dispatch: merge group cancel: the run's force-cancel is recorded as accepted already; no call is made") {
		if line["delivery_guid"] == eventB2.delivery {
			skipped[line["run_id"]] = line["by_delivery_guid"]
		}
	}
	if want := map[string]string{"7001": eventB.delivery, "7002": eventB.delivery}; !maps.Equal(skipped, want) {
		t.Errorf("B2's pass skipped %v as recorded accepted, want %v", skipped, want)
	}

	// D, merged, made no request: no request line names its delivery.
	for _, line := range groupCancelLines(both, "dispatch: merge group cancel request") {
		if line["delivery_guid"] == eventD.delivery {
			t.Errorf("a request line names the merged group D: %v", line)
		}
	}

	// One request line for each request the fake answered the process as the cancel App.
	templates := map[string]string{
		"installation": "/repos/{owner}/{repo}/installation", "grant": "/app/installations/{installation}",
		"mint": "/app/installations/{installation}/access_tokens", "list": "/repos/{owner}/{repo}/actions/workflows/{workflow}/runs",
		"run": "/repos/{owner}/{repo}/actions/runs/{id}", "ref": "/repos/{owner}/{repo}/git/ref/heads/{branch}",
		"compare": "/repos/{owner}/{repo}/compare/{range}", "cancel": "/repos/{owner}/{repo}/actions/runs/{id}/force-cancel",
	}
	calls := map[string][]string{
		"installation": {"token"}, "grant": {"token"}, "mint": {"token"}, "list": {"asking_lookup", "run_list"}, "run": {"run_read"},
		"ref": {"branch_ref", "base_ref"}, "compare": {"compare"}, "cancel": {"force_cancel"},
	}
	for _, name := range groupCancelProcesses {
		lines := map[string][]map[string]string{}
		requestLines := groupCancelLines(outputs[name], "dispatch: merge group cancel request")
		for _, line := range requestLines {
			lines[line["rate_remaining"]] = append(lines[line["rate_remaining"]], line)
		}
		answered := h.github.where(func(r groupCancelRequest) bool { return r.Process == name && r.App == "cancel" })
		if len(requestLines) != len(answered) {
			t.Errorf("%s logged %d request lines, and the fake answered it %d requests as the cancel App", name, len(requestLines), len(answered))
		}
		for _, r := range answered {
			remaining := strconv.FormatInt(r.Remaining, 10)
			installation := "unknown"
			if r.Installation != 0 {
				installation = strconv.FormatInt(r.Installation, 10)
			}
			want := map[string]string{
				"app_id": strconv.Itoa(groupCancelAppID), "installation": installation, "auth": r.Auth, "method": r.Method,
				"template": templates[r.Kind], "answer": strconv.Itoa(r.Status), "rate_resource": "core",
				"rate_limit": strconv.Itoa(groupCancelRateLimit), "rate_remaining": remaining,
				"rate_used": strconv.FormatInt(groupCancelRateLimit-r.Remaining, 10), "rate_reset": strconv.FormatInt(h.github.reset, 10),
			}
			if matched := lines[remaining]; len(matched) != 1 || !groupCancelHolds(matched[0], want) || !slices.Contains(calls[r.Kind], matched[0]["call"]) {
				t.Errorf("%s's request lines naming rate_remaining=%s are %v; want one for %s, holding %v and a call among %v",
					name, remaining, matched, r, want, calls[r.Kind])
			}
		}
		if scope := groupCancelLines(outputs[name], "dispatch: merge group cancel token scope"); len(answered) > 0 && len(scope) == 0 {
			t.Errorf("%s made requests as the cancel App and logged no token scope line", name)
		}
	}
}

// groupCancelHolds reports whether line holds every field of want.
func groupCancelHolds(line, want map[string]string) bool {
	for key, value := range want {
		if line[key] != value {
			return false
		}
	}
	return true
}

// groupCancelLines is every line of output whose message is msg, each as its fields, oldest first.
func groupCancelLines(output, msg string) []map[string]string {
	var lines []map[string]string
	for line := range strings.Lines(output) {
		if !strings.HasPrefix(line, "time=") {
			continue
		}
		if fields := groupCancelLogFields(strings.TrimRight(line, "\n")); fields["msg"] == msg {
			lines = append(lines, fields)
		}
	}
	return lines
}

// groupCancelLogFields reads one line of the process's log as slog's text handler writes it:
// key=value pairs separated by spaces, a value quoted (strconv.Quote) where it holds a space, a
// quote, an equals sign or a byte it cannot print, and a group's keys prefixed with its name and a
// dot.
func groupCancelLogFields(line string) map[string]string {
	fields := map[string]string{}
	for rest := strings.TrimSpace(line); rest != ""; rest = strings.TrimLeft(rest, " ") {
		key, value, ok := strings.Cut(rest, "=")
		if !ok || key == "" || strings.Contains(key, " ") {
			break
		}
		if strings.HasPrefix(value, `"`) {
			quoted, err := strconv.QuotedPrefix(value)
			if err != nil {
				break
			}
			fields[key], _ = strconv.Unquote(quoted)
			rest = value[len(quoted):]
			continue
		}
		fields[key], rest, _ = strings.Cut(value, " ")
	}
	return fields
}

// groupCancelApp is one GitHub App of the fake: its name in the fake's record, the client ID its
// JWT names, its numeric ID, its installation on the repository, what that installation grants and
// the public half of the key the App signs with.
type groupCancelApp struct {
	name         string
	clientID     string
	id           int64
	installation int64
	grant        map[string]string
	key          *rsa.PublicKey
}

// groupCancelRun is one run of the fake's workflow. An empty Event is merge_group.
type groupCancelRun struct {
	ID           int64
	Event        string
	Branch, Head string
	Status       string
	Created      time.Time
	Title, Actor string
}

func (run groupCancelRun) event() string { return cmp.Or(run.Event, "merge_group") }

// shape is the run as GitHub's run listing writes one, limited to the fields a reader of it takes.
func (run groupCancelRun) shape() map[string]any {
	created := run.Created.UTC().Format(time.RFC3339)
	return map[string]any{
		"id": run.ID, "name": "CI", "workflow_id": 61, "path": ".github/workflows/" + groupCancelWorkflow,
		"head_branch": run.Branch, "head_sha": run.Head, "event": run.event(), "status": run.Status, "conclusion": nil,
		"display_title": cmp.Or(run.Title, "CI"), "created_at": created, "updated_at": created, "run_started_at": created,
		"actor":    map[string]any{"login": cmp.Or(run.Actor, "github-merge-queue[bot]")},
		"html_url": "https://github.com/" + groupCancelRepo + "/actions/runs/" + strconv.FormatInt(run.ID, 10),
	}
}

// groupCancelToken is a token the fake minted: the App it was minted for, on that App's
// installation, and its permission set ("read" or "write" for the cancel App's two sets, "primary"
// for a token of the primary App).
type groupCancelToken struct {
	app *groupCancelApp
	set string
}

// groupCancelRequest is one request the fake was sent: when, by which process, its method, path
// (less the process's prefix) and query, the App it went as (primary, cancel or none), how
// (app_jwt or installation_token), the installation (the token's, or the one an App route names,
// 0 for none), the token's permission set, what it asked for (Kind), the run its path names, the
// status the fake answered and the X-RateLimit-Remaining it answered with.
type groupCancelRequest struct {
	At           time.Time
	Process      string
	Method, Path string
	Query        url.Values
	App, Auth    string
	Installation int64
	Set          string
	Kind         string
	Run          int64
	Status       int
	Remaining    int64
}

func (r groupCancelRequest) String() string {
	line := fmt.Sprintf("%s %s %s %s", r.At.Format("15:04:05.000"), r.Process, r.Method, r.Path)
	if len(r.Query) > 0 {
		line += "?" + r.Query.Encode()
	}
	return line + fmt.Sprintf(" (%s %s %d %s) %d", r.App, r.Auth, r.Installation, r.Set, r.Status)
}

// branch is the branch a ref read names.
func (r groupCancelRequest) branch() string {
	return strings.TrimPrefix(r.Path, groupCancelRepoPath+"/git/ref/heads/")
}

// groupCancelGitHub is the loopback GitHub both processes ask, as both Apps. It answers each App's
// installation lookup, grant read and token mints by the key that signed the App's JWT, the run
// listing with GitHub's filters, its newest-first order and its pages, a run's read, the ref reads
// of the base branches (every queue branch reads as gone, as a destroyed group's branch is once
// GitHub has deleted it), a compare (diverged, so no head is merged), the force-cancel (202), the
// primary App's identity, its installations (none) and its webhook's deliveries (none), and 404
// to anything else. It answers every request with the rate headers GitHub sends, and records it.
// It answers the lookup of B's run groupCancelLookupLatency late and every other request at once.
type groupCancelGitHub struct {
	t      *testing.T
	server *httptest.Server
	apps   []*groupCancelApp
	// reset is the X-RateLimit-Reset every answer names, an hour past the fake's start.
	reset int64

	mu       sync.Mutex
	runs     []groupCancelRun
	tokens   map[string]groupCancelToken
	requests []groupCancelRequest
}

func startGroupCancelGitHub(t *testing.T, primary, cancel *rsa.PublicKey) *groupCancelGitHub {
	t.Helper()
	g := &groupCancelGitHub{
		t: t,
		apps: []*groupCancelApp{
			{name: "primary", clientID: groupCancelPrimaryClientID, id: groupCancelPrimaryAppID, installation: groupCancelPrimaryInstallation, key: primary,
				grant: map[string]string{"actions": "read", "checks": "read", "contents": "read", "pull_requests": "read", "metadata": "read"}},
			{name: "cancel", clientID: groupCancelAppClientID, id: groupCancelAppID, installation: groupCancelAppInstallation, key: cancel,
				grant: map[string]string{"actions": "write", "contents": "read", "metadata": "read"}},
		},
		reset:  time.Now().Add(time.Hour).Unix(),
		runs:   groupCancelRuns(time.Now()),
		tokens: map[string]groupCancelToken{},
	}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

// add adds runs to the workflow.
func (g *groupCancelGitHub) add(runs ...groupCancelRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs = append(g.runs, runs...)
}

// sent is every request the fake was sent, in order.
func (g *groupCancelGitHub) sent() []groupCancelRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// where is every request keep holds, in order.
func (g *groupCancelGitHub) where(keep func(groupCancelRequest) bool) []groupCancelRequest {
	var kept []groupCancelRequest
	for _, r := range g.sent() {
		if keep(r) {
			kept = append(kept, r)
		}
	}
	return kept
}

func (g *groupCancelGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		g.t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
	}
	req := groupCancelRequest{At: time.Now(), Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), App: "none", Auth: "none"}
	if name, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); ok && slices.Contains(groupCancelProcesses, name) {
		req.Process, req.Path = name, "/"+rest
	}
	var named int64
	req.Kind, named = groupCancelKind(req.Method, req.Path)
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	app := g.signer(bearer)
	g.mu.Lock()
	token, minted := g.tokens[bearer]
	switch {
	case app != nil:
		req.App, req.Auth = app.name, "app_jwt"
		if req.Kind == "grant" || req.Kind == "mint" {
			req.Installation = named
		}
	case minted:
		req.App, req.Auth, req.Installation, req.Set = token.app.name, "installation_token", token.app.installation, token.set
	}
	if req.Kind == "run" || req.Kind == "cancel" {
		req.Run = named
	}
	req.Remaining = groupCancelRateLimit - int64(len(g.requests)) - 1
	g.requests = append(g.requests, req)
	index := len(g.requests) - 1
	g.mu.Unlock()

	header := w.Header()
	header.Set("X-RateLimit-Limit", strconv.Itoa(groupCancelRateLimit))
	header.Set("X-RateLimit-Remaining", strconv.FormatInt(req.Remaining, 10))
	header.Set("X-RateLimit-Used", strconv.FormatInt(groupCancelRateLimit-req.Remaining, 10))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset, 10))
	header.Set("X-RateLimit-Resource", "core")
	if req.Kind == "list" && req.Query.Get("branch") == groupB.branch() {
		select {
		case <-time.After(groupCancelLookupLatency):
		case <-r.Context().Done():
		}
	}
	status, answer := g.answer(req, app, body)
	g.mu.Lock()
	g.requests[index].Status = status
	g.mu.Unlock()
	w.WriteHeader(status)
	if answer != nil {
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			g.t.Errorf("encode the answer to %s: %v", req, err)
		}
	}
}

// groupCancelKind is what a request of method to path asks for, and the installation or run its
// path names.
func groupCancelKind(method, path string) (string, int64) {
	get, post := method == http.MethodGet, method == http.MethodPost
	switch {
	case get && path == "/app":
		return "app", 0
	case get && path == "/app/installations":
		return "installations", 0
	case get && path == "/app/hook/deliveries":
		return "sweep", 0
	case get && path == groupCancelRepoPath+"/installation":
		return "installation", 0
	case get && path == groupCancelRepoPath+"/actions/workflows/"+groupCancelWorkflow+"/runs":
		return "list", 0
	case get && strings.HasPrefix(path, groupCancelRepoPath+"/git/ref/heads/"):
		return "ref", 0
	case get && strings.HasPrefix(path, groupCancelRepoPath+"/compare/"):
		return "compare", 0
	}
	if rest, ok := strings.CutPrefix(path, "/app/installations/"); ok {
		id, suffix, _ := strings.Cut(rest, "/")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			switch {
			case get && suffix == "":
				return "grant", n
			case post && suffix == "access_tokens":
				return "mint", n
			}
		}
	}
	if rest, ok := strings.CutPrefix(path, groupCancelRepoPath+"/actions/runs/"); ok {
		id, suffix, _ := strings.Cut(rest, "/")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			switch {
			case get && suffix == "":
				return "run", n
			case post && suffix == "force-cancel":
				return "cancel", n
			}
		}
	}
	return "other", 0
}

// signer is the App whose key signed bearer, an App JWT naming that App's client ID, or nil.
func (g *groupCancelGitHub) signer(bearer string) *groupCancelApp {
	for _, app := range g.apps {
		if issuer, ok := githubapptest.JWTIssuer(bearer, app.key); ok && issuer == app.clientID {
			return app
		}
	}
	return nil
}

// answer is the status and the JSON body the fake answers req with, app being the App whose JWT
// it carried.
func (g *groupCancelGitHub) answer(req groupCancelRequest, app *groupCancelApp, body []byte) (int, any) {
	notFound := map[string]any{"message": "Not Found", "documentation_url": "https://docs.github.com/rest"}
	switch req.Kind {
	case "app", "installations", "sweep", "installation", "grant", "mint":
		if app == nil {
			return http.StatusUnauthorized, map[string]any{"message": "A JSON web token could not be decoded"}
		}
	case "list", "run", "ref", "compare", "cancel":
		if req.Auth != "installation_token" {
			return http.StatusUnauthorized, map[string]any{"message": "Bad credentials"}
		}
	}
	installation := func() map[string]any {
		return map[string]any{"id": app.installation, "app_id": app.id, "app_slug": app.name, "account": map[string]any{"login": groupCancelOwner},
			"permissions": app.grant}
	}
	switch req.Kind {
	case "app":
		return http.StatusOK, map[string]any{"id": app.id, "slug": app.name, "name": app.name}
	case "installations", "sweep":
		return http.StatusOK, []any{}
	case "installation":
		return http.StatusOK, installation()
	case "grant":
		if req.Installation != app.installation {
			return http.StatusNotFound, notFound
		}
		return http.StatusOK, installation()
	case "mint":
		if req.Installation != app.installation {
			return http.StatusNotFound, notFound
		}
		return g.mint(req, app, body)
	case "list":
		return g.list(req)
	case "run", "cancel":
		g.mu.Lock()
		found := slices.IndexFunc(g.runs, func(run groupCancelRun) bool { return run.ID == req.Run })
		var run groupCancelRun
		if found >= 0 {
			run = g.runs[found]
		}
		g.mu.Unlock()
		switch {
		case found < 0:
			return http.StatusNotFound, notFound
		case req.Kind == "cancel":
			return http.StatusAccepted, nil
		}
		return http.StatusOK, run.shape()
	case "ref":
		branch := req.branch()
		sha := map[string]string{"main": groupCancelMainSHA, "release": groupCancelReleaseSHA}[branch]
		if sha == "" {
			return http.StatusNotFound, map[string]any{"message": "Not Found", "documentation_url": "https://docs.github.com/rest/git/refs#get-a-reference", "status": "404"}
		}
		return http.StatusOK, map[string]any{
			"ref": "refs/heads/" + branch, "node_id": "REF_" + branch,
			"url":    "https://api.github.com" + groupCancelRepoPath + "/git/refs/heads/" + branch,
			"object": map[string]any{"sha": sha, "type": "commit", "url": "https://api.github.com" + groupCancelRepoPath + "/git/commits/" + sha},
		}
	case "compare":
		return http.StatusOK, map[string]any{"status": "diverged", "ahead_by": 2, "behind_by": 5, "total_commits": 2}
	}
	return http.StatusNotFound, notFound
}

// mint answers a token mint of app's installation: the cancel App's must ask for exactly the read set
// (Actions read, Contents read) or the write set (Actions write) of the repository alone, by its
// name; the primary App's is answered with what it asked for, or its whole grant where it asked for
// nothing. GitHub adds metadata: read to every token.
func (g *groupCancelGitHub) mint(req groupCancelRequest, app *groupCancelApp, body []byte) (int, any) {
	var asked struct {
		Repositories  []string          `json:"repositories"`
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &asked); err != nil {
		g.t.Errorf("decode the body of %s: %v", req, err)
		return http.StatusUnprocessableEntity, map[string]any{"message": "Problems parsing JSON"}
	}
	set := "primary"
	if app.name == "cancel" {
		switch {
		case maps.Equal(asked.Permissions, map[string]string{"actions": "read", "contents": "read"}):
			set = "read"
		case maps.Equal(asked.Permissions, map[string]string{"actions": "write"}):
			set = "write"
		default:
			set = ""
		}
		if set == "" || !slices.Equal(asked.Repositories, []string{groupCancelName}) || len(asked.RepositoryIDs) != 0 {
			g.t.Errorf("%s asked for %s; the cancel App mints the read set or the write set of %s alone, by its name", req, body, groupCancelName)
			return http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"}
		}
	}
	permissions := maps.Clone(asked.Permissions)
	if len(permissions) == 0 {
		permissions = maps.Clone(app.grant)
	}
	permissions["metadata"] = "read"
	g.mu.Lock()
	token := fmt.Sprintf("ghs_%s_%s_%d", app.name, set, len(g.tokens)+1)
	g.tokens[token] = groupCancelToken{app: app, set: set}
	g.mu.Unlock()
	answer := map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"permissions": permissions, "repository_selection": "all"}
	if len(asked.Repositories) > 0 || len(asked.RepositoryIDs) > 0 {
		answer["repository_selection"] = "selected"
		answer["repositories"] = []map[string]any{{"id": groupCancelRepoID, "full_name": groupCancelRepo}}
	}
	return http.StatusCreated, answer
}

// list answers a run listing as GitHub does: the runs of its event, and its status, branch and head
// where it names them, created in its window, newest first, a page of its page size, and
// total_count all of them.
func (g *groupCancelGitHub) list(req groupCancelRequest) (int, any) {
	q := req.Query
	since, until, ok := strings.Cut(q.Get("created"), "..")
	from, fromErr := time.Parse(time.RFC3339, since)
	to, toErr := time.Parse(time.RFC3339, until)
	perPage, perPageErr := strconv.Atoi(q.Get("per_page"))
	page, pageErr := strconv.Atoi(q.Get("page"))
	if !ok || fromErr != nil || toErr != nil || perPageErr != nil || pageErr != nil || perPage < 1 || page < 1 || q.Get("event") == "" {
		g.t.Errorf("%s: a listing names its event, its creation window, its page size and its page", req)
		return http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"}
	}
	g.mu.Lock()
	var matched []groupCancelRun
	for _, run := range g.runs {
		created := run.Created.Truncate(time.Second)
		if run.event() != q.Get("event") || q.Has("status") && run.Status != q.Get("status") ||
			q.Has("branch") && run.Branch != q.Get("branch") || q.Has("head_sha") && run.Head != q.Get("head_sha") ||
			created.Before(from) || created.After(to) {
			continue
		}
		matched = append(matched, run)
	}
	g.mu.Unlock()
	slices.SortFunc(matched, func(a, b groupCancelRun) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.ID, a.ID))
	})
	start, end := min((page-1)*perPage, len(matched)), min(page*perPage, len(matched))
	runs := make([]map[string]any, 0, end-start)
	for _, run := range matched[start:end] {
		runs = append(runs, run.shape())
	}
	return http.StatusOK, map[string]any{"total_count": len(matched), "workflow_runs": runs}
}
