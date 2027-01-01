package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// If this test fails because it is brittle, delete it.
func TestMergeGroupCancelInTwoDispatchProcesses(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, true, groupCancelProcesses...)
	if callers := jobs[jobMergeGroupCancel].callers; len(callers) != 0 {
		t.Errorf("the merge-group cancel's job declares the lease callers %v, want none: the cancel's worker takes no lease", callers)
	}
	for _, name := range groupCancelProcesses {
		run.requireStarted(t, name)
	}

	run.awaitRecordedRuns(t, []int64{7001, 7002, 7003, 8001, 9001, 11001, 13001}, run.github.workflowRuns()...)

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

	needed := map[bool]map[string]string{false: {}, true: {}}
	uses := map[string]map[bool]bool{}
	held := map[string]map[string]string{}
	for _, r := range sent {
		permission, level, gated := groupCancelNeed(r.Kind)
		if !gated {
			continue
		}
		if r.App != "cancel" || r.Installation != groupCancelAppInstallation || r.Auth != "installation_token" || !groupCancelGrants(r.Permissions, permission, level) {
			t.Errorf("%s went as %s %s on installation %d with a token of %q, want the cancel App's token on installation %d that grants %s %s",
				r, r.App, r.Auth, r.Installation, groupCancelPermissionText(r.Permissions), groupCancelAppInstallation, permission, level)
			continue
		}
		write := level == "write"
		groupCancelWiden(needed[write], permission, level)
		if uses[r.Token] == nil {
			uses[r.Token] = map[bool]bool{}
		}
		uses[r.Token][write], held[r.Token] = true, r.Permissions
	}
	if len(needed[false]) == 0 || len(needed[true]) == 0 {
		t.Errorf("the cancel App's tokens were sent to reads that need %q and writes that need %q, want both", groupCancelPermissionText(needed[false]), groupCancelPermissionText(needed[true]))
	}
	for token, writes := range uses {
		allowed := map[string]string{}
		for write := range writes {
			for permission, level := range needed[write] {
				groupCancelWiden(allowed, permission, level)
			}
		}
		for permission, level := range held[token] {
			if permission != "metadata" && !groupCancelGrants(allowed, permission, level) {
				t.Errorf("a cancel App token holds %s %s, and the requests it was sent with need only %q", permission, level, groupCancelPermissionText(allowed))
			}
		}
	}
	for _, r := range sent {
		switch r.Kind {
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

	sweeps := run.awaitRequests(t, "the webhook redelivery sweep's listing", func(r groupCancelRequest) bool { return r.Kind == "sweep" })
	for _, r := range sweeps {
		if r.App != "primary" || r.Auth != "app_jwt" {
			t.Errorf("%s went as %s %s, want the primary App's JWT", r, r.App, r.Auth)
		}
	}
	for _, name := range groupCancelProcesses {
		if line := logLine("dispatch: redelivering the GitHub App webhook's failed deliveries", "client_id", groupCancelPrimaryClientID); !run.processes[name].loggedLine(line) {
			t.Errorf("%s did not log %s", name, line)
		}
	}

	for _, r := range sent {
		if r.Query.Get("branch") == groupD.branch() || r.Query.Get("head_sha") == groupD.head ||
			strings.Contains(r.Path, groupD.branch()) || strings.Contains(r.Path, groupD.head) {
			t.Errorf("%s names the merged group D", r)
		}
	}

	c := rows[eventC.delivery]
	if c.first == nil || c.second == nil || c.second.Sub(*c.first) < 10*time.Second {
		t.Errorf("C's snapshots were taken at %v and %v, want the second at least ten seconds after the first", c.first, c.second)
	}
	if c.firstBranch != "" || c.secondBranch != "" || c.firstBase != groupCancelMainSHA || c.secondBase != groupCancelMainSHA {
		t.Errorf("C's snapshots read the branch at %q and %q and the base at %q and %q, want the branch gone and the base at %s both times",
			c.firstBranch, c.secondBranch, c.firstBase, c.secondBase, groupCancelMainSHA)
	}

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

	wantCalls := map[int64]string{
		7001: eventB.delivery + " answered 202", 7002: eventB.delivery + " answered 202", 7003: eventB2.delivery + " answered 202",
		9001: eventC.delivery + " answered 202", 13001: eventF.delivery + " answered 202",
	}
	if calls := groupCancelCalls(t, run.database); !maps.Equal(calls, wantCalls) {
		t.Errorf("the recorded force-cancels are %v, want %v", calls, wantCalls)
	}

	run.checkLogs(t, stoppedName, survivorName, stoppedAt)
}

func TestMergeGroupCancelDisabledMakesNoCalls(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, false, "p1")
	run.publishRuns(t, run.github.workflowRuns()...)
	last := run.publish(t, eventB, eventD, eventC, eventF, eventB2)
	testwait.Until(t, "the delivery intake to acknowledge every envelope", func() (withOutput[string], bool) {
		info, err := run.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
	holdNames := []string{"delivery-intake-" + envoybustest.DispatchCICopiesPosition, "delivery-intake-" + consumernames.DispatchDeliveryDurable, "delivery-intake-" + consumernames.DispatchJobDurable}
	held := testwait.Until(t, "the process to take the CI intake's hold", func() (withOutput[[]string], bool) {
		var names []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(name order by name), '{}') from duty_holds where expires_at > now() and name = any($1)`,
			holdNames).Scan(&names); err != nil {
			t.Fatalf("read the holds: %v", err)
		}
		return readWith(names, process.Output), slices.Contains(names, holdNames[0])
	}).read
	for _, name := range holdNames[1:] {
		if slices.Contains(held, name) {
			t.Errorf("the process holds %s without the primary App key, want no delivery intake's hold: it holds %v", name, held)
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
