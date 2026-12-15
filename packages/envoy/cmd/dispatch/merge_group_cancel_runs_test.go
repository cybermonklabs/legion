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
//     X's run reads X's branch and head; GitHub lists the run once that read is answered, so the
//     second pass, 15 s on, finds it there, with no second read of the forged run. The decision
//     lists the unfinished runs once and force-cancels the older group's run 21001.
//   - Y asks checks of a new group of pull request 22 right after, its run's workflow_run envelope
//     recorded first, as is that of run 22003, a run of the group Y1 that GitHub created after X's
//     listing. Y's pass takes X's listing, under 30 seconds old, in place of listing again: it
//     confirms Y's run by its ID, lists Y's branch and head once, since X's listing predates them,
//     reads run 22003 by its ID, and force-cancels it and the older group's run 22001, which X's
//     listing named, with no listing of the unfinished runs of its own.
func TestMergeGroupCancelUsesWorkflowRuns(t *testing.T) {
	t.Parallel()
	run := startGroupCancelRun(t, true, "p1")
	run.requireStarted(t, "p1")
	run.github.add(
		groupCancelRun{ID: 21001, Branch: groupX0.branch(), Head: groupX0.head, Status: "in_progress", Created: time.Now().Add(-10 * time.Minute)},
		groupCancelRun{ID: 22001, Branch: groupY0.branch(), Head: groupY0.head, Status: "in_progress", Created: time.Now().Add(-10 * time.Minute)},
	)
	eventX := groupCancelEvent{delivery: "group-cancel-x-checks-requested", action: "checks_requested", group: groupX}
	eventY := groupCancelEvent{delivery: "group-cancel-y-checks-requested", action: "checks_requested", group: groupY}
	lookupsOf := func(group groupCancelGroup) []groupCancelRequest {
		return run.github.where(func(r groupCancelRequest) bool { return r.Kind == "list" && r.Query.Get("branch") == group.branch() })
	}
	statusListings := func() []groupCancelRequest {
		return run.github.where(func(r groupCancelRequest) bool { return r.Kind == "list" && r.Query.Has("status") })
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
	testwait.Until(t, "GitHub's answer to X's first read of its branch and head", func() (withOutput[string], bool) {
		answered := slices.ContainsFunc(lookupsOf(groupX), func(lookup groupCancelRequest) bool { return lookup.Status != 0 })
		return readWith(fmt.Sprintf("X's reads %v", lookupsOf(groupX)), run.outputs()), answered
	})
	run.github.add(groupCancelRun{ID: 21002, Branch: groupX.branch(), Head: groupX.head, Status: "queued", Created: time.Now()})
	run.awaitEvents(t, "X decided", func(rows map[string]groupCancelEventRow) bool { return rows[eventX.delivery].decided != nil })

	if reads := readsOf(21999); len(reads) != 1 {
		t.Errorf("the forged run 21999 was read %d times, want once: %v", len(reads), reads)
	}
	lookups := lookupsOf(groupX)
	if len(lookups) != 2 {
		t.Fatalf("X's branch and head were read %d times, want twice, at receipt and 15 s on: %v", len(lookups), lookups)
	}
	if gap := lookups[1].At.Sub(lookups[0].At); gap < 14*time.Second {
		t.Errorf("X's second read came %s after its first, want 15 s with no evidence of the run: %v", gap, lookups)
	}
	listedForX := statusListings()
	if len(listedForX) != 10 {
		t.Errorf("X's decision listed the unfinished runs in %d requests, want ten, one of each event and status: %v", len(listedForX), listedForX)
	}
	if posts := postsOf(21001); len(posts) != 1 {
		t.Errorf("run 21001 was force-cancelled %d times, want once: %v", len(posts), posts)
	}

	created := time.Now()
	y1 := groupCancelRun{ID: 22003, Branch: groupY1.branch(), Head: groupY1.head, Status: "in_progress", Created: created.Add(-2 * time.Second)}
	y := groupCancelRun{ID: 22002, Branch: groupY.branch(), Head: groupY.head, Status: "queued", Created: created}
	run.github.add(y1, y)
	run.publishRun(t, "group-cancel-y1-in-progress", "in_progress", y1)
	run.publishRun(t, "group-cancel-y-requested", "requested", y)
	run.awaitRunRecords(t, 22002, 22003)
	published := time.Now()
	run.publish(t, eventY)
	rows := run.awaitEvents(t, "Y decided", func(rows map[string]groupCancelEventRow) bool { return rows[eventY.delivery].decided != nil })
	if decided := rows[eventY.delivery].decided; decided.Sub(listedForX[0].At) >= 30*time.Second {
		t.Fatalf("Y was decided %s after X's listing began, past the 30 seconds a listing is taken for", decided.Sub(listedForX[0].At))
	}

	if later := statusListings()[len(listedForX):]; len(later) != 0 {
		t.Errorf("Y's decision listed the unfinished runs again in %d requests, want none: %v", len(later), later)
	}
	if lookups := lookupsOf(groupY); len(lookups) != 1 {
		t.Errorf("Y's branch and head were read %d times, want once, since X's listing predates Y's runs: %v", len(lookups), lookups)
	}
	if reads := readsOf(22002); len(reads) != 1 {
		t.Errorf("Y's run 22002 was read %d times, want once, by its ID: %v", len(reads), reads)
	}
	if reads := readsOf(22003); len(reads) != 1 || reads[0].At.Before(published) {
		t.Errorf("run 22003 was read %v, want once, by Y's pass", reads)
	}
	for _, id := range []int64{22001, 22003} {
		if posts := postsOf(id); len(posts) != 1 {
			t.Errorf("run %d was force-cancelled %d times, want once: %v", id, len(posts), posts)
		}
	}
	output := run.processes["p1"].Output.String()
	unfinished := groupCancelLines(output, "dispatch: merge group cancel: the unfinished runs")
	sources := map[string]string{}
	for _, line := range unfinished {
		sources[line["delivery_guid"]] = line["source"] + " " + line["recorded_reads"]
	}
	if want := map[string]string{eventX.delivery: "listing 0", eventY.delivery: "recent_listing 1"}; !maps.Equal(sources, want) {
		t.Errorf("the unfinished-runs lines are %v, want %v", sources, want)
	}
	if outcomes := groupCancelLines(output, "dispatch: merge group cancel outcome"); !slices.ContainsFunc(outcomes, func(line map[string]string) bool {
		return line["delivery_guid"] == eventY.delivery && line["outcome"] == "cancelled"
	}) {
		t.Errorf("no outcome line decides Y cancelled: %v", outcomes)
	}
}
