package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The groups of TestMergeGroupCancelUsesWorkflowRuns: X0 and X, an older and a newer group of pull
// request 21; Y0, Y1 and Y, three groups of pull request 22, each newer than the one before.
var (
	groupX0 = groupCancelGroup{pr: 21, head: strings.Repeat("21", 20), parent: strings.Repeat("20", 20), base: "main"}
	groupX  = groupCancelGroup{pr: 21, head: strings.Repeat("23", 20), parent: strings.Repeat("22", 20), base: "main"}
	groupY0 = groupCancelGroup{pr: 22, head: strings.Repeat("31", 20), parent: strings.Repeat("30", 20), base: "main"}
	groupY1 = groupCancelGroup{pr: 22, head: strings.Repeat("33", 20), parent: strings.Repeat("32", 20), base: "main"}
	groupY  = groupCancelGroup{pr: 22, head: strings.Repeat("35", 20), parent: strings.Repeat("34", 20), base: "main"}
)

// publishRun publishes the listener's one envelope of a workflow_run webhook of the repository's
// workflow, delivery guid, action, naming run as it stands, as the listener does.
func (h *groupCancelHarness) publishRun(t *testing.T, guid, action string, run groupCancelRun) {
	t.Helper()
	body := map[string]any{
		"action": action,
		"workflow_run": map[string]any{
			"id": float64(run.ID), "name": "CI", "path": ".github/workflows/" + groupCancelWorkflow, "event": run.event(),
			"head_branch": run.Branch, "head_sha": run.Head, "status": run.Status, "run_attempt": float64(1), "pull_requests": []any{},
		},
		"repository": map[string]any{"full_name": groupCancelRepo, "name": groupCancelName, "owner": map[string]any{"login": groupCancelOwner}},
	}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "workflow_run", Delivery: guid, EventID: "event-" + guid, TraceID: "trace-" + guid, Body: body,
	}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the workflow run of %s published %+v, want one envelope", guid, envelopes)
	}
	if _, err := h.publisher.PublishAckWithin(t.Context(), envelopes[0]); err != nil {
		t.Fatalf("publish the workflow run of %s: %v", guid, err)
	}
}

// awaitRunRecords waits until the cancel's record of the runs holds every one of ids.
func (h *groupCancelHarness) awaitRunRecords(t *testing.T, ids ...int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the runs %v recorded for the cancel", ids), func() (withOutput[string], bool) {
		var count int
		err := h.database.Pool.QueryRow(t.Context(), `select count(*) from merge_group_cancel_run_hints where run_id = any($1)`, ids).Scan(&count)
		return readWith(fmt.Sprintf("%d recorded, %v", count, err), h.outputs()), err == nil && count == len(ids)
	})
}

// One Dispatch process takes the listener's workflow_run envelopes beside its merge_group ones, and
// the loopback GitHub counts what the cancel asks it:
//
//   - X asks checks of a new group of pull request 21 before GitHub lists the group's run, beside a
//     forged workflow_run envelope naming run 21999 on X's branch and head, which GitHub knows none
//     of. The first pass reads the forged run and refuses it for the event, and with no evidence of
//     X's run lists X's branch and head; GitHub lists the run once that listing is answered, so the
//     second pass, 15 s on, finds it there, with no second read of the forged run. The decision
//     lists the unfinished runs and force-cancels the older group's run 21001.
//   - Y asks checks of a new group of pull request 22, its run's workflow_run envelope recorded
//     first, beside run 22003 of pull request 22's group Y1, which GitHub completed and whose every
//     delivery is lost. Y's pass reads its hinted run by its ID and lists the completed runs of its
//     branch and head, so it makes no listing of its branch and head's unfinished runs; its
//     decision lists the unfinished runs and force-cancels 22001 and 22003.
func TestMergeGroupCancelUsesWorkflowRuns(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, true, "p1")
	run.requireStarted(t, "p1")
	run.github.add(
		groupCancelRun{ID: 21001, Branch: groupX0.branch(), Head: groupX0.head, Status: "in_progress", Created: time.Now().Add(-10 * time.Minute)},
		groupCancelRun{ID: 22001, Branch: groupY0.branch(), Head: groupY0.head, Status: "in_progress", Created: time.Now().Add(-10 * time.Minute)},
		groupCancelRun{ID: 22003, Branch: groupY1.branch(), Head: groupY1.head, Status: "in_progress", Created: time.Now().Add(-5 * time.Minute)},
	)
	eventX := groupCancelEvent{delivery: "group-cancel-x-checks-requested", action: "checks_requested", group: groupX}
	eventY := groupCancelEvent{delivery: "group-cancel-y-checks-requested", action: "checks_requested", group: groupY}
	lookupsOf := func(group groupCancelGroup) []groupCancelRequest {
		return run.github.where(func(r groupCancelRequest) bool {
			return r.Kind == "list" && r.Query.Get("branch") == group.branch() && r.Query.Get("status") == ""
		})
	}
	completedOf := func(group groupCancelGroup) []groupCancelRequest {
		return run.github.where(func(r groupCancelRequest) bool {
			return r.Kind == "list" && r.Query.Get("branch") == group.branch() && r.Query.Get("status") == "completed"
		})
	}
	statusListings := func() []groupCancelRequest {
		return run.github.where(func(r groupCancelRequest) bool { return r.Kind == "list" && r.Query.Get("branch") == "" })
	}
	readsOf := func(id int64) []groupCancelRequest {
		return run.github.where(func(r groupCancelRequest) bool { return r.Kind == "run" && r.Run == id })
	}
	postsOf := func(id int64) []groupCancelRequest {
		return run.github.where(func(r groupCancelRequest) bool { return r.Kind == "cancel" && r.Run == id })
	}

	run.publishRun(t, "group-cancel-x-forged", "requested", groupCancelRun{ID: 21999, Branch: groupX.branch(), Head: groupX.head, Status: "queued"})
	run.awaitRunRecords(t, 21999)
	run.publish(t, eventX)
	testwait.Until(t, "GitHub's answer to X's first listing of its branch and head", func() (withOutput[string], bool) {
		answered := slices.ContainsFunc(lookupsOf(groupX), func(lookup groupCancelRequest) bool { return lookup.Status != 0 })
		return readWith(fmt.Sprintf("X's listings %v", lookupsOf(groupX)), run.outputs()), answered
	})
	run.github.add(groupCancelRun{ID: 21002, Branch: groupX.branch(), Head: groupX.head, Status: "queued", Created: time.Now()})
	run.awaitEvents(t, "X decided", func(rows map[string]groupCancelEventRow) bool { return rows[eventX.delivery].decided != nil })

	if reads := readsOf(21999); len(reads) != 1 {
		t.Errorf("the forged run 21999 was read %d times, want once: %v", len(reads), reads)
	}
	lookups := lookupsOf(groupX)
	if len(lookups) != 2 {
		t.Fatalf("X's branch and head were listed %d times, want twice, at receipt and 15 s on: %v", len(lookups), lookups)
	}
	if gap := lookups[1].At.Sub(lookups[0].At); gap < 14*time.Second {
		t.Errorf("X's second listing came %s after its first, want 15 s with no evidence of the run: %v", gap, lookups)
	}
	if completed := completedOf(groupX); len(completed) != 0 {
		t.Errorf("X listed its completed runs %d times, want none: its asking run came from its own listing: %v", len(completed), completed)
	}
	listedForX := statusListings()
	if len(listedForX) != 10 {
		t.Fatalf("X's decision listed the unfinished runs in %d requests, want ten, one of each event and status: %v", len(listedForX), listedForX)
	}
	if posts := postsOf(21001); len(posts) != 1 {
		t.Errorf("run 21001 was force-cancelled %d times, want once: %v", len(posts), posts)
	}

	y := groupCancelRun{ID: 22002, Branch: groupY.branch(), Head: groupY.head, Status: "queued", Created: time.Now()}
	run.github.add(y)
	run.publishRun(t, "group-cancel-y-requested", "requested", y)
	run.awaitRunRecords(t, 22002)
	run.publish(t, eventY)
	run.awaitEvents(t, "Y decided", func(rows map[string]groupCancelEventRow) bool { return rows[eventY.delivery].decided != nil })

	if lookups := lookupsOf(groupY); len(lookups) != 0 {
		t.Errorf("Y's branch and head were listed %d times with no status, want none: its run's workflow_run envelope named it: %v", len(lookups), lookups)
	}
	if completed := completedOf(groupY); len(completed) != 1 {
		t.Errorf("Y listed the completed runs of its branch and head %d times, want once: %v", len(completed), completed)
	}
	if reads := readsOf(22002); len(reads) != 1 {
		t.Errorf("Y's run 22002 was read %d times, want once, by its ID: %v", len(reads), reads)
	}
	if reads := readsOf(22003); len(reads) != 0 {
		t.Errorf("run 22003 was read by its ID %d times, want none: the listing of the unfinished runs names it: %v", len(reads), reads)
	}
	for _, id := range []int64{22001, 22003} {
		if posts := postsOf(id); len(posts) != 1 {
			t.Errorf("run %d was force-cancelled %d times, want once: %v", id, len(posts), posts)
		}
	}
	output := run.processes["p1"].Output.String()
	sources := map[string]string{}
	for _, line := range groupCancelLines(output, "dispatch: merge group cancel: found the asking run") {
		sources[line["delivery_guid"]] = line["asking_source"]
	}
	if want := map[string]string{eventX.delivery: "listing", eventY.delivery: "hint"}; !maps.Equal(sources, want) {
		t.Errorf("the asking runs came from %v, want %v", sources, want)
	}
}
