package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Two real Dispatch binaries serve one Postgres and one NATS, each with the merge window off and
// DISPATCH_MERGE_GROUP_CANCELS naming the one workflow, beside the primary App and the cancel App,
// both on one loopback GitHub that records every request with the App and installation it went as.
// The test publishes the listener's workflow_run envelopes of the workflow's runs, which the
// delivery intake records for the cancel, and its merge_group envelopes, on the stream, and reads
// what each process asked GitHub and what each logged:
//
//   - B asks checks of a newer group of pull request 7, and the older group A's run and its
//     replacement are force-cancelled, each once across both processes, after one process alone
//     read B's run by its ID; no process lists the workflow's runs, since every run's delivery was
//     recorded. Every read and write of the cancel goes as the cancel App, on its installation,
//     never as the primary App, whose own webhook redelivery sweep still goes as the primary App.
//   - D, destroyed because it merged, makes no request at all.
//   - C (dequeued) and F (no reason) are destroyed with their branches already gone. Once each has
//     its first snapshot persisted, the process that took C's is stopped, mid-wait; the other takes
//     C's second snapshot ten seconds after the first, and F's, from the persisted state, repeating
//     no read the first snapshot made, reads the group's recorded run by its ID and force-cancels it
//     once.
//   - B2 asks checks of a newer group still, after the stop: the process left force-cancels B's run
//     and asks nothing for A's two runs, whose force-cancels the durable record holds accepted
//     already, whichever process made them.
//
// Each process logs the cancel's start line with the entry, the cancel App's ID and the build
// commit. Across both processes the cancel logs one decision line for each run an event judged and
// one outcome line for each event, and each process one request line for each request the fake
// answered it as the cancel App, with the rate headers it answered with. Both processes start with
// the lease pool's reservations exactly its connections: a process whose reservations were not
// (store.LeaseCallers.Complete) refuses to serve. The pool has 36 connections, and the process
// 128, beside the callers search upkeep's and the embedding queue's holds reserve
// (upkeep.ReserveLeases, embedqueue.ReserveLeases): the cancel's worker reserves none.
func TestMergeGroupCancelInTwoDispatchProcesses(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, true, groupCancelProcesses...)
	var holds store.LeaseCallers
	if _, err := upkeep.ReserveLeases(&holds); err != nil {
		t.Fatal(err)
	}
	if _, err := embedqueue.ReserveLeases(&holds); err != nil {
		t.Fatal(err)
	}
	if added := len(holds.Reserved()); store.LeasePoolSize != 36+added || store.ConnectionsPerProcess != 128+added {
		t.Errorf("store.LeasePoolSize = %d and store.ConnectionsPerProcess = %d, want %d and %d (36 and 128 with the %d callers of search upkeep's and the embedding queue's holds: %s): the cancel's worker takes no lease",
			store.LeasePoolSize, store.ConnectionsPerProcess, 36+added, 128+added, added, strings.Join(holds.Reserved(), ", "))
	}
	for _, name := range groupCancelProcesses {
		run.requireStarted(t, name)
	}

	// The workflow_run deliveries of the workflow's runs, each recorded for the cancel but the
	// dispatch on main, which is no queue branch's run.
	run.awaitRecordedRuns(t, []int64{7001, 7002, 7003, 8001, 9001, 11001, 13001}, run.github.workflowRuns()...)

	// B and D, with both processes serving. GitHub answers the lookup of B's run a second late
	// (groupCancelLookupLatency), so both processes are woken by B's record while one of them holds
	// it: the other looks for a claim and must make no request for B.
	run.publish(t, eventB, eventD)
	run.awaitEvents(t, "B and D decided", func(rows map[string]groupCancelEventRow) bool {
		return rows[eventB.delivery].decided != nil && rows[eventD.delivery].decided != nil
	})
	askedB := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "run" && r.Run == groupBRun })
	if len(askedB) != 1 {
		t.Errorf("B's run was read %d times, want once across both processes: %v", len(askedB), askedB)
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

	// B2, published once only the process left serves, so that process alone can work it, after
	// its run's delivery is recorded.
	b2Run := groupCancelRun{ID: 7004, Branch: groupB2.branch(), Head: groupB2.head, Status: "in_progress", Created: time.Now().Add(-time.Second)}
	run.github.add(b2Run)
	run.awaitRecordedRuns(t, []int64{7001, 7002, 7003, 7004, 8001, 9001, 11001, 13001}, b2Run)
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

	// B2's run was read by one process alone, as B's was: a second process working the event would
	// have read it again. No process listed the workflow's runs.
	askedB2 := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "run" && r.Run == b2Run.ID })
	if len(askedB2) != 1 {
		t.Errorf("B2's run was read %d times, want once: %v", len(askedB2), askedB2)
	}
	if lists := run.github.where(func(r groupCancelRequest) bool { return r.Kind == "list" }); len(lists) != 0 {
		t.Errorf("the workflow's runs were listed %v, want never: every run's delivery was recorded", lists)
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
	// (F's by whichever took it) and the second by the process left, which alone read the group's
	// recorded run, compared its head with the base and force-cancelled the run.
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
			return (r.Kind == "run" && r.Run == removed.run) || (r.Kind == "compare" && strings.Contains(r.Path, group.head)) ||
				(r.Kind == "cancel" && r.Run == removed.run)
		})
		if len(later) != 3 {
			t.Errorf("%s's run was read, compared and force-cancelled in %d requests, want 3 (a read of the recorded run, a compare and a force-cancel): %v",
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
// envelopes, the workflow_run ones of the workflow's runs among them: once the delivery intake has
// acknowledged every one, the fake was sent no request on a route the cancel reads or writes, the
// cancel's tables hold no row, and the process logged neither the cancel's start line nor any line
// of the cancel.
func TestMergeGroupCancelDisabledMakesNoCalls(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, false, "p1")
	run.publishRuns(t, run.github.workflowRuns()...)
	last := run.publish(t, eventB, eventD, eventC, eventF, eventB2)
	testwait.Until(t, "the delivery intake to acknowledge every envelope", func() (withOutput[string], bool) {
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
	for _, table := range []string{"merge_group_cancel_events", "merge_group_cancel_calls", "merge_group_cancel_runs"} {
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
// intakes are idle and record no merge group event, and the CI record watch runs alone, so the
// cancel is off: the process logs the cancel's off line, naming its entry and why, and never its
// start line, and starts no worker, so an event already due in its table stays unclaimed and the
// fake is sent no request as the cancel App and none on a route the cancel reads or writes.
func TestMergeGroupCancelOffWithoutThePrimaryAppKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	keys := groupCancelAppKeys(t)
	github := startGroupCancelGitHub(t, &keys.primary.PublicKey, &keys.cancel.PublicKey)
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
		Env: map[string]string{
			"DISPATCH_GITHUB_API_BASE":      github.server.URL + "/p1",
			"DISPATCH_MERGE_GROUP_CANCELS":  groupCancelRepo + "/" + groupCancelWorkflow,
			"DISPATCH_CANCEL_APP_CLIENT_ID": groupCancelAppClientID,
			"DISPATCH_CANCEL_APP_ID":        strconv.Itoa(groupCancelAppID),
			"DISPATCH_CANCEL_APP_PEM_B64":   keys.cancelPEM,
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
	// The CI record watch runs alone: the process takes the watch's own hold and neither delivery
	// intake's, each of which an intake takes on its durable. The names are package delivery's
	// (ciRecordWatchHoldName, and intakeHoldName of bus.DispatchDeliveryDurable and
	// bus.DispatchJobDurable), written out since that package keeps them unexported.
	holdNames := []string{"dispatch-ci-record-watch", "delivery-intake-delivery-events", "delivery-intake-delivery-jobs"}
	held := testwait.Until(t, "the process to take the CI record watch's hold", func() (withOutput[[]string], bool) {
		var names []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(name order by name), '{}') from duty_holds where expires_at > now() and name = any($1)`,
			holdNames).Scan(&names); err != nil {
			t.Fatalf("read the holds: %v", err)
		}
		return readWith(names, process.Output), slices.Contains(names, holdNames[0])
	}).read
	for _, name := range holdNames[1:] {
		if slices.Contains(held, name) {
			t.Errorf("the process holds %s without the primary App key, want neither delivery intake's hold: it holds %v", name, held)
		}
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
