package raw

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// capturedDir holds samples of each system's output, each read once from the real system and
// neutralized; its CAPTURED.md says how each file was captured.
const capturedDir = "testdata/captured"

// capturedRow is what the parsers read from one captured file: the route of Routes the file holds
// (empty for a daemon log line, whose route is its msg, and for the provider's record, which no
// route reads), the reading of the file with the route's parser, and the reading written out by
// hand from the file.
type capturedRow struct {
	route string
	read  func(data []byte) (any, error)
	want  any
}

// The routes of the captured files, as Routes names them.
const (
	issuesRoute         = "/api/v1/issues?project={project}&limit={limit}&offset={offset}"
	issueRoute          = "/api/v1/issues/{key}"
	issueEventsRoute    = "/api/v1/issues/{key}/events?limit={limit}&after={seq}"
	eventLogRoute       = "/api/v1/events/log?after={id}&limit={limit}"
	repositoryRoute     = "/repos/{owner}/{repo}"
	commitsRoute        = "/repos/{owner}/{repo}/commits?sha={branch}&since={time}"
	commitPullsRoute    = "/repos/{owner}/{repo}/commits/{sha}/pulls"
	pullRoute           = "/repos/{owner}/{repo}/pulls/{number}"
	timelineRoute       = "/repos/{owner}/{repo}/issues/{number}/timeline"
	mergeGroupRunsRoute = "/repos/{owner}/{repo}/actions/runs?event=merge_group&created={range}"
	pullRunsRoute       = "/repos/{owner}/{repo}/actions/runs?event=pull_request&created={range}"
	branchRulesRoute    = "/repos/{owner}/{repo}/rules/branches/{branch}"
	rulesetRoute        = "/repos/{owner}/{repo}/rulesets/{id}"
	historyRoute        = "/repos/{owner}/{repo}/rulesets/{id}/history"
	versionRoute        = "/repos/{owner}/{repo}/rulesets/{id}/history/{version}"
)

// The captured files are read once from the systems a window is collected from, so the parsers are
// held to real samples rather than to shapes this package wrote: one of every daemon log line kind
// the reader keeps and every Dispatch and GitHub route the collector reads, with the launcher's
// memory guard lines. The inventory fails for a captured file that has no reading in
// TestTheParsersReadEveryCapturedShape, for a reading of a file that is not captured, for a
// reading of a route the collector's table does not hold, for a log file whose line is of no kind
// the reader keeps, and for each entry of the table, Routes, that no captured file holds.
func TestEveryCapturedShapeHasItsReading(t *testing.T) {
	t.Parallel()
	rows := capturedRows(t)
	files := capturedFiles(t)
	for _, name := range files {
		if _, ok := rows[name]; !ok {
			t.Errorf("%s/%s is captured, and TestTheParsersReadEveryCapturedShape holds no reading of it", capturedDir, name)
		}
	}
	held := make(map[Route]bool)
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		row := rows[name]
		if !slices.Contains(files, name) {
			t.Errorf("TestTheParsersReadEveryCapturedShape holds a reading of %s/%s, which is not captured", capturedDir, name)
			continue
		}
		if !strings.HasPrefix(name, "log/") {
			if row.route == "" {
				continue
			}
			i := slices.IndexFunc(Routes, func(r Route) bool { return r.Pattern == row.route })
			if i < 0 {
				t.Errorf("%s/%s is read as of the route %s, which Routes does not hold", capturedDir, name, row.route)
				continue
			}
			held[Routes[i]] = true
			continue
		}
		msg := capturedMsg(t, name)
		i := slices.IndexFunc(Routes, func(r Route) bool {
			return r.System == DaemonLog && (r.Pattern == msg || (r.Prefix && strings.HasPrefix(msg, r.Pattern)))
		})
		if i < 0 {
			t.Errorf("%s/%s holds a line of %q, a kind the reader does not keep", capturedDir, name, msg)
			continue
		}
		held[Routes[i]] = true
	}
	for _, route := range Routes {
		if !held[route] {
			t.Errorf("no captured file holds the %s route %q", route.System, route.Pattern)
		}
	}
}

// Each captured file is read with the parser of its route and the reading is held to the one
// written out by hand from the file: a daemon line's type, msg, time and every field of it; an
// event's envelope, the claim its actor's session title names and the part of its payload its type
// fills; a page's or a listing's items with the fields the reader takes; a refusal's status,
// message and the permissions GitHub names. A timeline is held to every event of a kind the
// reader keeps but its commits, which it holds by their count and by the commits named. It fails
// for a file a parser refuses or misreads.
func TestTheParsersReadEveryCapturedShape(t *testing.T) {
	t.Parallel()
	rows := capturedRows(t)
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		row := rows[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := row.read(capturedFile(t, name))
			if err != nil {
				t.Fatalf("the parser of %s refuses %s: %v", cmp.Or(row.route, "its line"), name, err)
			}
			if timeline, ok := row.want.(timelineReading); ok {
				timeline.check(t, got.([]TimelineEvent))
				return
			}
			if !sameReading(got, row.want) {
				t.Errorf("%s reads as\n  %s\nwant\n  %s", name, describeReading(got), describeReading(row.want))
			}
		})
	}
}

// capturedRows is the reading of each captured file, by its slash-separated path under
// capturedDir, written out by hand from the file.
func capturedRows(t *testing.T) map[string]capturedRow {
	t.Helper()
	rows := make(map[string]capturedRow)
	for name, want := range capturedLineReadings(t) {
		rows["log/"+name] = capturedRow{read: readLogFile, want: want}
	}
	for name, want := range capturedEventReadings(t) {
		rows["events/"+name] = capturedRow{route: issueEventsRoute, read: readOneEvent, want: want}
	}
	for name, row := range capturedDispatchRows(t) {
		rows["dispatch/"+name] = row
	}
	for name, row := range capturedGitHubRows(t) {
		rows["github/"+name] = row
	}
	rows["launcher/memory-guard.json"] = capturedRow{route: memoryGuardPrefix, read: readLauncherFile, want: launcherReadings(t)}
	rows["provider/minutes.jsonl"] = capturedRow{read: readProviderFile, want: providerReadings(t)}
	return rows
}

// at is the time stamp writes in RFC 3339, with its fraction of a second.
func at(t *testing.T, stamp string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("the time %q of a reading: %v", stamp, err)
	}
	return parsed
}

// capturedLineReadings is what ParseLogLine reads from each captured daemon line, by its file
// under log/, written out by hand from the file's jsonPayload.
func capturedLineReadings(t *testing.T) map[string]LogLine {
	t.Helper()
	head := func(msg, stamp string) LineHead { return LineHead{Msg: msg, Time: at(t, stamp)} }
	moved := func(stamp string) LineHead { return head("workflow: phase changed", stamp) }
	claimOf := func(token, issue string, role Role) ClaimRef { return ClaimRef{Token: token, Issue: issue, Role: role} }
	const (
		displaced    = "supervise: the process was displaced through no fault of its own, its pod replaced by the daemon or it another runtime's process this daemon takes over; relaunching it uncharged"
		idleRelease  = "outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake"
		leakCheck    = "daemon: the deployment leak check is configured: role pods install it from the repository at the worker image's pin, and every role is held to its manifest digest"
		childrenDone = "workflow: a parent's open children are finished, so it goes back to the step its return takes"
		noRoute      = "Dispatch has no delivery-rank route: it runs a release before the reader release"
	)
	// The heads and the base commit of the conflict lines, and the line of phases their task walks.
	headA, headB, baseCommit := strings.Repeat("1", 40), strings.Repeat("3", 40), strings.Repeat("4", 40)
	walked := []string{"implementing", "testing", "reviewing", "retro", "merging"}
	return map[string]LogLine{
		"phase-changed-gate-opened.json": PhaseChanged{LineHead: moved("2026-11-21T00:19:37.742600039Z"),
			Issue: "ACME-39", Tree: "ACME-32", From: "admitted", To: "planning", Trigger: "gate_opened", Status: "in_progress"},
		"phase-changed-planner-completed.json": PhaseChanged{LineHead: moved("2026-11-21T03:45:12.790505154Z"),
			Issue: "ACME-29", Tree: "ACME-29", From: "planning", To: "implementing", Trigger: "planner_completed", Status: "in_progress"},
		"phase-changed-implementation-ready.json": PhaseChanged{LineHead: moved("2026-11-21T05:06:10.041666133Z"),
			Issue: "ACME-28", Tree: "ACME-26", From: "implementing", To: "testing", Trigger: "implementation_ready", Status: "testing"},
		"phase-changed-tester-passed.json": PhaseChanged{LineHead: moved("2026-11-21T05:01:51.066252638Z"),
			Issue: "ACME-48", Tree: "ACME-30", From: "testing", To: "reviewing", Trigger: "tester_passed", Status: "needs_review"},
		"phase-changed-tester-failed.json": PhaseChanged{LineHead: moved("2026-11-21T04:52:53.432820309Z"),
			Issue: "ACME-46", Tree: "ACME-10", From: "testing", To: "implementing", Trigger: "tester_failed", Status: "in_progress"},
		"phase-changed-review-approved.json": PhaseChanged{LineHead: moved("2026-11-21T04:55:47.676168178Z"),
			Issue: "ACME-8", Tree: "ACME-8", From: "reviewing", To: "accepting", Trigger: "review_approved", Status: "needs_review"},
		"phase-changed-review-rejected.json": PhaseChanged{LineHead: moved("2026-11-21T05:06:12.912626559Z"),
			Issue: "ACME-35", Tree: "ACME-12", From: "reviewing", To: "implementing", Trigger: "review_rejected", Status: "in_progress"},
		"phase-changed-retro-completed.json": PhaseChanged{LineHead: moved("2026-11-21T04:43:39.027997278Z"),
			Issue: "ACME-37", Tree: "ACME-37", From: "retro", To: "merging", Trigger: "retro_completed", Status: "retro"},
		"phase-changed-pull-request-merged.json": PhaseChanged{LineHead: moved("2026-11-21T03:16:06.296663903Z"),
			Issue: "ACME-47", Tree: "ACME-43", From: "merging", To: "done", Trigger: "pull_request_merged", Status: "done"},
		"phase-changed-sign-off.json": PhaseChanged{LineHead: moved("2026-11-21T04:33:31.533872396Z"),
			Issue: "ACME-37", Tree: "ACME-37", From: "accepting", To: "retro", Trigger: "sign_off", Status: "retro"},
		"phase-changed-backward.json": PhaseChanged{LineHead: moved("2026-11-21T05:01:32.767426961Z"),
			Issue: "ACME-50", Tree: "ACME-22", From: "testing", To: "implementing", Trigger: "backward", Status: "in_progress"},
		"phase-changed-conflict-window-one.json": PhaseChanged{LineHead: moved("2026-11-20T20:47:28.110303594Z"),
			Issue: "ACME-44", Tree: "ACME-33", From: "merging", To: "implementing", Trigger: "conflict", Status: "in_progress"},
		"phase-changed-ready-window-two.json": PhaseChanged{LineHead: moved("2026-11-16T22:31:54.320717187Z"),
			Issue: "ACME-34", Tree: "ACME-31", From: "merging", To: "awaiting_merge", Trigger: "ready", Status: "retro"},
		"phase-changed-checks-red-window-two.json": PhaseChanged{LineHead: moved("2026-11-16T22:23:47.448193314Z"),
			Issue: "ACME-36", Tree: "ACME-12", From: "testing", To: "implementing", Trigger: "checks_red", Status: "in_progress"},
		"workflow-parent-waits-on-children.json": PhaseChanged{LineHead: head("workflow: a parent waits on its open children", "2026-12-01T20:43:59.24098312Z"),
			Issue: "ACME-336", Tree: "ACME-337", From: "planning", To: PhaseAwaitingChildren, Trigger: TriggerChildrenOpen},
		"workflow-parent-children-finished.json": PhaseChanged{LineHead: head(childrenDone, "2026-12-01T18:58:51.571328977Z"),
			Issue: "ACME-334", Tree: "ACME-127", From: PhaseAwaitingChildren, To: "planning", Trigger: TriggerChildrenDone},
		"admission-slot-taken.json": SlotTaken{LineHead: head("admission: slot taken", "2026-11-21T04:55:47.676326318Z"),
			Issue: "ACME-14", Slots: 157, Cap: 157},
		"admission-slot-released.json": SlotReleased{LineHead: head("admission: slot released", "2026-11-21T04:55:47.676285947Z"),
			Issue: "ACME-8", Slots: 156, Cap: 157},
		"admission-pass-moved-slots.json": PassMovedSlots{LineHead: head("admission: a pass moved slots", "2026-12-02T05:12:25.443811553Z"),
			Slots: 1, Cap: 1, Given: []PassGiven{{Issue: "ACME-5", Kind: "queued_root"}},
			Passed: []PassPassed{{Issue: "ACME-6", Kind: "queued_root", Place: 2, Reason: "waits"}, {Issue: "ACME-7", Kind: "queued_root", Place: 3, Reason: "cap"},
				{Issue: "ACME-8", Kind: "queued_root", Place: 4, Reason: "held_key"}}},
		"admission-pass-children-wait.json": PassMovedSlots{LineHead: head("admission: a pass moved slots", "2026-12-02T05:12:26.468226667Z"),
			Slots: 0, Cap: 1, Taken: []PassTaken{{Issue: "ACME-13", Reason: "children_wait"}}},
		"admission-pass-root-readmitted.json": PassMovedSlots{LineHead: head("admission: a pass moved slots", "2026-12-02T09:58:46.066383149Z"),
			Slots: 0, Cap: 1, Taken: []PassTaken{{Issue: "LEGION-300", Reason: "root_readmitted"}, {Issue: "LEGION-301", Reason: "root_readmitted"}}},
		"admission-pass-p0-bound.json": PassMovedSlots{LineHead: head("admission: a pass moved slots", "2026-12-02T09:58:46.201040787Z"),
			Slots: 3, Cap: 1, Given: []PassGiven{{Issue: "LEGION-90", Kind: "queued_root"}},
			Passed: []PassPassed{{Issue: "LEGION-91", Kind: "queued_root", Place: 2, Reason: "p0_bound"},
				{Issue: "LEGION-80", Kind: "queued_root", Place: 3, Reason: "cap"}}},
		"admission-waits-on-blockers.json": WaitsOnIssues{LineHead: head("admission waits for what this issue waits on", "2026-11-21T05:08:03.917770662Z"),
			Issue: "ACME-45", Blockers: []string{"ACME-2"}},
		"admission-slot-back-work-came-back.json": SlotBackWorkReturned{LineHead: head("admission gives a slot back to an issue whose work came back", "2026-11-21T04:55:47.564647172Z"),
			Issue: "ACME-14", Phase: "implementing"},
		"admission-slot-back-wait-ended.json": SlotBackWaitEnded{LineHead: head("admission gives a slot back to an issue whose wait ended", "2026-11-21T03:20:50.606323131Z"),
			Issue: "ACME-40", Phase: "planning"},
		"admission-waits-for-children.json": WaitsForChildren{LineHead: head("admission: an issue waits for the Dispatch children under it", "2026-11-21T00:52:05.903683936Z"),
			Issue: "ACME-56", Tree: "ACME-56", Generation: 1, Children: 5},
		"admission-reconcile-holding.json": ReconcileHolding{LineHead: head("admission reconcile: holding roots for the Dispatch consumer to reach a stream position", "2026-11-21T01:58:06.102382984Z"),
			Count: 2174, Target: 7496674, AckFloor: 7496142},
		"admission-consumer-caught-up.json": ConsumerCaughtUp{LineHead: head("admission: the Dispatch consumer has caught up; releasing held roots", "2026-11-21T02:04:04.400314433Z"),
			Count: 2174, AckFloor: 7496814, Idle: false, Admitted: 2},
		"root-waits-on-person.json": WaitsOnPerson{LineHead: head("workflow: root waits on a person and keeps its admission slot", "2026-11-21T02:22:11.47949729Z"),
			Issue: "ACME-13", Tree: "ACME-13", Reason: "spec version 20 is awaiting a person's review", SinceSeq: 111},
		"admission-handover.json": RootHandedOver{LineHead: head("admission hand-over", "2001-03-05T10:00:00Z"),
			Issue: "ACME-1", From: "ACME-9"},
		"admission-orphan.json": RootHandedOver{LineHead: head("admission orphan", "2001-03-05T10:00:00Z"),
			Issue: "ACME-1"},
		"workflow-queued-person-decision.json": QueuedDecision{
			LineHead: head("workflow: a person's decision on a tree waiting for its slot is kept for its architect's start", "2026-11-15T01:10:38.614911227Z"),
			Issue:    "ACME-1", Root: "ACME-1", Ask: "00000000-0000-4000-8000-000000000001", Decision: "ask-answered",
			Ref: "dispatch://ACME-1/ask/00000000-0000-4000-8000-000000000001", Actor: "user:person-1@example.invalid"},
		"workflow-queued-session-decision.json": QueuedDecision{
			LineHead: head("workflow: a session's decision on a tree waiting for its slot is not kept", "2026-11-15T01:14:39.17302213Z"),
			Issue:    "ACME-1", Root: "ACME-1", Ask: "00000000-0000-4000-8000-000000000001", Decision: "ask-reply",
			Ref: "dispatch://ACME-1/comment/00000000-0000-4000-8000-000000000003", Actor: "session:00000000-0000-4000-8000-000000000002"},
		"design-gate-opened.json": GateOpened{LineHead: head("workflow: design gate opened", "2026-11-21T03:40:14.32409794Z"),
			Issue: "ACME-11", Artifact: "00000000-0000-4000-8000-000000000002", Event: "approved", Version: 100},
		"design-gate-closed.json": GateClosed{LineHead: head("workflow: design gate closed", "2026-11-21T03:22:07.596160896Z"),
			Issue: "ACME-4", Artifact: "00000000-0000-4000-8000-000000000001", Event: "version", Version: 74},
		"design-gate-registered.json": GateRegistered{LineHead: head("workflow: design gate registered", "2026-11-21T07:59:33.665464267Z"),
			Issue: "ACME-4", Artifact: "00000000-0000-4000-8000-000000000001", Step: "spec", Version: 78, GatedSteps: []string{"spec"}},
		"design-gate-registered-one-step.json": GateRegistered{LineHead: head("workflow: design gate registered", "2026-11-10T12:03:11.417914384Z"),
			Issue: "ACME-5", Artifact: "00000000-0000-4000-8000-000000000002", Step: DesignStepSpec, Version: 7},
		"design-gate-registered-before-steps.json": GateRegistered{LineHead: head("workflow: design gate registered", "2026-10-27T13:52:13.728012177Z"),
			Issue: "ACME-2", Artifact: "00000000-0000-4000-8000-000000000001", Step: DesignStepSpec, Version: 23},
		"held-phase-released.json": HoldReleased{LineHead: head("workflow: a held phase is released", "2026-11-20T00:10:01.999737953Z"),
			Issue: "ACME-16", Phase: "merging", Reason: "the operator retried this phase's worker"},
		"issue-left-workflow.json": LeftWorkflow{LineHead: head("workflow: issue left the workflow", "2026-11-21T04:17:17.416684718Z"),
			Issue: "ACME-57", Tree: "ACME-3", Status: "backlog"},
		"tree-lingers.json": TreeLingers{LineHead: head("workflow: tree lingers", "2026-11-20T20:38:12.539056207Z"),
			Tree: "ACME-18", Generation: 1, Until: at(t, "2026-11-23T20:38:12.260483847Z")},
		"linger-closed-tree.json": LingerClosed{LineHead: head("workflow: linger closed the tree", "2026-11-21T04:11:33.472588175Z"),
			Tree: "ACME-5", Generation: 1, Issues: 1},
		"root-joined-live-tree.json": RootJoined{LineHead: head("workflow: a queued root joined a live tree", "2026-11-17T09:11:21.164178694Z"),
			Issue: "ACME-6", Tree: "ACME-8", Generation: 2},
		"supervise-turn-started.json": TurnStarted{LineHead: head("supervise: a turn started", "2026-11-21T05:09:23.248994112Z"),
			Claim: claimOf("legion-acme-acme-6-architect", "ACME-6", "architect"), Generation: 192, Delivery: "outbox:424751"},
		"supervise-turn-ended.json": TurnEnded{LineHead: head("supervise: a turn ended", "2026-11-21T05:09:40.803838475Z"),
			Claim: claimOf("legion-acme-acme-14-architect", "ACME-14", "architect"), Generation: 59},
		"supervise-turn-ended-outcome.json": TurnEnded{LineHead: head("supervise: a turn ended", "2026-11-21T08:06:02.659521763Z"),
			Claim: claimOf("legion-acme-acme-51-merger", "ACME-51", "merger"), Generation: 8, Outcome: true},
		"supervise-launched.json": Launched{LineHead: head("supervise: launched", "2026-11-21T05:08:53.046995199Z"),
			Claim: claimOf("legion-acme-acme-51-tester", "ACME-51", "tester"), Generation: 3, Resumed: true,
			Incarnation: "00000000-0000-4000-8000-000000000003/3"},
		"supervise-suspended.json": Suspended{LineHead: head("supervise: suspended", "2026-11-21T05:08:35.479252159Z"),
			Claim: claimOf("legion-acme-acme-7-architect", "ACME-7", "architect"), By: "released", Reason: "the issue's pod has been idle for the release period"},
		"supervise-claim-failed.json": ClaimFailed{LineHead: head("supervise: claim failed", "2026-11-18T10:37:34.716550893Z"),
			Claim: claimOf("legion-acme-acme-41-implementer", "ACME-41", "implementer"), Cause: "launch_refused",
			Why: "launch failures ran out: launch legion-acme-acme-41-implementer: start through its authenticated launcher: the shared public leak check could not be installed: the served check could not be run: waitid: no child processes"},
		"supervise-claim-failed-no-cause.json": ClaimFailed{LineHead: head("supervise: claim failed", "2026-11-16T18:01:58.038220213Z"),
			Claim: claimOf("legion-acme-acme-10-tester", "ACME-10", "tester"), Cause: CauseUnrecorded, Why: "deaths with work outstanding ran out"},
		"supervise-process-died.json": ProcessEnded{LineHead: head("supervise: process died", "2026-11-21T06:18:17.149745489Z"),
			Claim: claimOf("legion-acme-acme-1-architect", "ACME-1", "architect"), By: ProcessDied,
			DeathCause: "gone: pod legion-acme-acme-1 (uid 00000000-0000-4000-8000-000000000006) Failed: OutOfcpu: Pod was rejected: Node didn't have enough resource: cpu, requested: 2000, used: 7654, capacity: 7910; last lines of architect:\n(the log could not be read: container \"roles\" in pod \"legion-acme-acme-1\" is not available)"},
		"supervise-displaced-uncharged.json": ProcessEnded{LineHead: head(displaced, "2026-11-19T18:00:14.314641023Z"),
			Claim: claimOf("legion-acme-acme-7-architect", "ACME-7", "architect"), By: ProcessDisplaced},
		"supervise-relaunch-ended-work.json": ProcessEnded{LineHead: head("supervise: the relaunch ended work the agent had running", "2026-11-21T06:01:02.075455815Z"),
			Claim: claimOf("legion-acme-acme-4-merger", "ACME-4", "merger"), By: ProcessLetGo},
		"supervise-launch-failed.json": StartFailure{LineHead: head("supervise: launch failed", "2026-12-01T14:41:35.049810914Z"),
			Claim: claimOf("legion-acme-acme-311-merger", "ACME-311", "merger"),
			Error: "launch legion-acme-acme-311-merger: write its launcher secrets: write the github credential for implementer: read the owners the implement App is installed on for implementer: GitHub App installation discovery failed (500)"},
		"supervise-pod-started.json": PodStarted{LineHead: head("supervise: started a role's process in its issue pod", "2026-12-01T20:46:42.084008033Z"),
			Claim: claimOf("legion-acme-acme-333-architect", "ACME-333", "architect"), Generation: 3, Pod: "legion-acme-acme-333"},
		"outbox-idle-pod-released.json": PodReleased{LineHead: head(idleRelease, "2026-12-01T20:45:10.597179089Z"),
			Issue: "ACME-1", Tree: "ACME-2", Generation: 2},
		"outbox-idle-pod-released-recorded-releases.json": PodReleased{LineHead: head(
			"outbox: released the idle pod of an issue; its roles resume in the same sessions at the next wake", "2001-03-05T10:30:05Z"),
			Issue: "ACME-4", Tree: "ACME-3", Generation: 3},
		"outbox-pod-no-role-can-use-released.json": PodReleased{LineHead: head(
			"outbox: released the pod of an issue no role can use; the release suspended no role, so no session is waiting for a wake", "2001-03-05T11:00:00Z"),
			Issue: "ACME-5", Tree: "ACME-3", Generation: 2},
		"outbox-pod-no-role-can-use-released-later.json": PodReleased{LineHead: head(
			"outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod", "2001-03-05T12:00:00Z"),
			Issue: "ACME-6", Tree: "ACME-3", Generation: 4},
		"runtime-pod-replaced.json": PodGone{LineHead: head("sandbox runtime: the pod of a finished update round is replaced", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"runtime-issue-pod-replaced.json": PodGone{LineHead: head("sandbox runtime: the pod of a finished update round is replaced", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-pod-absent.json": PodGone{LineHead: head("supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-pod-replaced.json": PodGone{LineHead: head("supervise: the pod of this update round is replaced and the round is over", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-pod-replaced-earlier.json": PodGone{LineHead: head("supervise: every worker of this update round has answered; the pod is replaced and the round is over", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-pod-gone.json": PodGone{LineHead: head("supervise: the pod this issue's update round was opened over is gone; the round is over", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-pod-gone-earlier.json": PodGone{LineHead: head("supervise: the pod this issue's update round was opened over is gone, and the pod in its place has drifted from nothing; the round is over", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-sandbox-pod-gone.json": PodGone{LineHead: head("supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-pod-lost-work.json": PodGone{LineHead: head("supervise: the pod of an open update round is gone; the roles that had not answered lost what they had not pushed", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-pod-kept-volume.json": PodGone{LineHead: head("supervise: the pod of an open update round is gone; its disk is a kept volume, so what the roles that had not answered did not push is still on it", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"supervise-round-pod-all-answered.json": PodGone{LineHead: head("supervise: the pod of this issue's update round is not there, and every claim of the round had answered; nothing was lost and the round is over", "2001-03-05T10:30:00Z"),
			Issue: "ACME-1", Pod: podA},
		"workflow-guard-kill-told.json": GuardKill{LineHead: head("workflow: the role whose process the memory guard ended is told why", "2026-12-01T20:36:09.416298696Z"),
			Issue: "ACME-189", Claim: claimOf("legion-acme-acme-189-implementer", "ACME-189", "implementer"), PID: 7648},
		"workflow-production-check-closed.json": CheckClosed{LineHead: head("workflow: production check closed", "2026-12-01T20:44:15.778513429Z"),
			Issue: "ACME-293", MergeCommit: "31ea1907d1ff42fd6ee162e8dee7961df6b980bc"},
		"daemon-first-line-stale-plugin.json": ProcessStart{LineHead: head("daemon: stale-plugin relaunches install", "2026-11-21T01:54:55.881009799Z")},
		"daemon-opening-store.json":           ProcessStart{LineHead: head("daemon: opening the store; a connection error that the next attempt can clear is tried again", "2026-12-01T19:45:09.069880466Z")},
		"daemon-leak-check.json":              ProcessStart{LineHead: head(leakCheck, "2026-12-01T19:45:08.20456391Z")},
		"daemon-boot-stage-prompts.json": BootStage{LineHead: head("legion workflow boot stage", "2026-11-21T01:54:55.884463509Z"),
			Stage: "prompts"},
		"daemon-started.json": DaemonStarted{LineHead: head("legion daemon started", "2026-11-21T02:01:27.894781099Z"),
			Project: "ACME", AdmissionCap: 157},
		"daemon-stopping.json": ProcessStop{LineHead: head("legion daemon stopping", "2026-11-21T01:54:46.606831688Z"), Project: "ACME"},
		"daemon-stopped.json":  ProcessStop{LineHead: head("legion daemon stopped", "2026-11-21T01:54:47.064170219Z"), Project: "ACME"},
		"pause-began.json": PauseBegan{LineHead: head("pause: the project is paused", "2026-11-29T03:27:57.932602881Z"),
			Pause: 5, Reason: "text 1"},
		"pause-ended.json": PauseEnded{LineHead: head("pause: the project is resumed", "2026-11-29T03:30:45.205810097Z"), Pause: 5},
		"merge-queue-left-nothing-read.json": QueueLeftNothingRead{LineHead: head("workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read", "2026-11-21T04:45:24.375465813Z"),
			Issue: "ACME-49", PullRequest: 5367, HeadSHA: "aa593efa160f8338f94e0b8dfc358aeabefd2e3c", Why: "the issue stands in done, not merging"},
		"merge-queue-left-read-once.json": QueueLeftReadOnce{LineHead: head("workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once", "2026-11-21T03:19:56.094165169Z"),
			Issue: "ACME-38", PullRequest: 4547, HeadSHA: "c3b2e84ddc994f14b179f99243a9490806e2df1b"},
		"workflow-merge-forward-asked.json": MergeForwardAsked{LineHead: head("workflow: merge forward asked", "2026-11-21T19:27:15.063200483Z"),
			Issue: "ACME-2", Phase: "implementing"},
		"workflow-merge-forward-landed.json": MergeForwardLanded{LineHead: head("workflow: the merge forward landed", "2026-11-21T19:34:32.405321293Z"),
			Issue: "ACME-1"},
		"workflow-merged-close-waits.json": MergedCloseWaits{LineHead: head("workflow: a merged issue's close waits for the issues beneath it", "2026-11-21T19:26:26.873257581Z"),
			Issue: "ACME-1", Tree: "ACME-1", PullRequest: 2377, WaitingFor: []string{"ACME-2"}},
		"workflow-merge-state-read.json": MergeStateRead{LineHead: head("workflow: GitHub's merge state of a pull request was read", "2026-12-01T20:23:35.831475422Z"),
			Issue: "LEGION-208", Repo: "cybermonklabs/legion", PullRequest: 42, HeadSHA: "3333333333333333333333333333333333333333",
			RecordedHead: "1111111111111111111111111111111111111111", Base: "main", BaseSHA: "4444444444444444444444444444444444444444",
			Mergeable: "MERGEABLE", MergeState: "clean", ReadAt: at(t, "2026-11-19T01:02:00Z")},
		"workflow-conflict-rule-evaluated.json": ConflictRuleEvaluated{
			LineHead: head("workflow: the conflict rule was evaluated", "2001-03-05T10:15:00.000002Z"), Site: "merge-state-read",
			ConflictSubject: ConflictSubject{Issue: "ACME-1", Generation: 2, Task: "a", Phase: "reviewing",
				PullRequest: &ConflictPullRequest{Repo: "acme/repo-1", Number: 10, State: "open", Head: headA, Base: "main", ConflictingHead: headA,
					MergeForward: &window.ConflictAsk{Head: headB, Base: "main", Role: "implementer", Phase: "implementing",
						AskedAt: at(t, "2001-03-05T09:30:00Z"), Landed: headA},
					StateReadAt: at(t, "2001-03-05T10:15:00Z")},
				Line: walked, Place: &window.ConflictPlace{Kind: "step", Position: 3}},
			Read:  &MergeStateAnswer{Head: headA, BaseSHA: baseCommit, ReadAt: at(t, "2001-03-05T10:15:00Z")},
			Rules: &window.ConflictRules{Required: []string{"ci"}}, HeadChecks: "concluded",
			CheckRuns: []ConflictCheckRun{{Name: "ci", Head: headA}, {Name: "lint", Head: headB}},
			Statuses:  []ConflictStatus{{Context: "deploy", Head: headA}}, Green: []string{"deploy"},
			Reviewer: &window.ConflictReviewer{HandoffRecord: "review-1", HandoffCommit: headA, Decision: "changes_requested"}},
		"workflow-phase-entry-conflict-state.json": PhaseEntryConflict{
			LineHead: head("workflow: the conflict state at a phase entry", "2001-03-05T11:00:00.000001Z"),
			ConflictSubject: ConflictSubject{Issue: "ACME-1", Generation: 2, Task: "a", Phase: "merging",
				PullRequest: &ConflictPullRequest{Repo: "acme/repo-1", Number: 10, State: "open", Head: headA, Base: "main",
					ConflictRead: &window.ConflictFirstRead{Head: headA, Base: "main", At: at(t, "2001-03-05T10:40:00Z")},
					MergeForward: &window.ConflictAsk{Head: headB, Base: "main", Role: "implementer", Phase: "implementing",
						AskedAt: at(t, "2001-03-05T10:20:00Z"), Landed: headA, Withdrawn: true},
					StateReadAt: at(t, "2001-03-05T10:40:00Z")},
				Line: walked, Place: &window.ConflictPlace{Kind: "merge"}, TreeLingers: true}},
		"admission-rank-decision-taken.json": RankTaken{LineHead: head("admission: a delivery rank decision was taken", "2001-03-05T09:30:00.000003Z"),
			Project: "ACME", TakenAt: at(t, "2001-03-05T09:30:00Z"), Decision: window.RankDecision{Project: "ACME", Setting: "priority_first",
				Bands: []window.RankBand{{Band: "P1", Returned: []string{"ACME-4"}, Starting: []string{"ACME-2", "ACME-1"}}}, First: "ACME-2",
				Holders:      []window.RankHolder{{Issue: "ACME-3", BelowFirst: true}},
				ReadSet:      window.RankReadSet{Issues: map[string]int64{"ACME-1": 4, "ACME-2": 9}, Projects: map[string]int64{"ACME": 2}},
				HiddenInputs: true, ReadAt: at(t, "2001-03-05T09:29:59Z"), RequestedAt: at(t, "2001-03-05T09:29:58Z"),
				Waiting: []string{"ACME-1", "ACME-2"}, Returned: []string{"ACME-4"}}},
		"admission-rank-unread.json": RankUnread{LineHead: head("admission: the delivery rank is unread", "2001-03-05T10:30:00.000004Z"),
			Project: "ACME", At: at(t, "2001-03-05T10:30:00Z"), Reason: noRoute, Written: true},
		"admission-rank-state-at-start.json": RankAtStart{LineHead: head("admission: the delivery rank state at the daemon's start", "2001-03-05T11:30:01.000005Z"),
			Project: "ACME", At: at(t, "2001-03-05T11:30:01Z"), Unread: noRoute},
	}
}

// capturedEventReadings is what ParseDispatchEvent reads from each captured event of an issue's
// log, by its file under events/, written out by hand from the event: its envelope, the claim its
// actor's session title names (`Legion <role> · <KEY>`), and the part of its payload its type fills.
func capturedEventReadings(t *testing.T) map[string]DispatchEvent {
	t.Helper()
	person := Actor{Kind: "user", ID: "person-1@example.invalid"}
	daemon := Actor{Kind: "session", ID: "legion-daemon:ACME"}
	session := func(id string) Actor { return Actor{Kind: "session", ID: id} }
	runs := func(key string, role Role) *SessionClaim { return &SessionClaim{Issue: key, Role: role} }
	// Each captured rank is a run of z's and a short tail, Dispatch's fractional keys at the end of
	// a long project's order.
	rank := func(zs int, tail string) string { return strings.Repeat("z", zs) + tail }
	const spec = "00000000-0000-4000-8000-000000000009"
	return map[string]DispatchEvent{
		"issue-created.json": {ID: 410494, Seq: 1, Key: "ACME-29", Project: "ACME", Type: "issue.created",
			Actor: session("00000000-0000-4000-8000-000000000011"), At: at(t, "2026-11-12T02:33:45.794899Z"),
			Issue: &DispatchIssueState{Changed: []string{"title", "status", "rank", "priority", "assignee", "labels", "repo"},
				Status: "triage", Rank: rank(95, "k"), Labels: []string{"legion"}, Priority: P2}, ClaimShown: true},
		"issue-updated-status.json": {ID: 411144, Seq: 2, Key: "ACME-29", Project: "ACME", Type: "issue.updated",
			Actor: daemon, At: at(t, "2026-11-12T02:48:18.305772Z"),
			Issue:      &DispatchIssueState{Changed: []string{"status"}, Status: "todo", Rank: rank(95, "k"), Labels: []string{"legion"}, Priority: P2},
			ClaimShown: true},
		"issue-updated-blocked-by.json": {ID: 891022, Seq: 3, Key: "ACME-58", Project: "ACME", Type: "issue.updated",
			Actor: session("00000000-0000-4000-8000-000000000015"), ActorClaim: runs("ACME-15", "architect"),
			At: at(t, "2026-11-21T01:54:00.399322Z"),
			Issue: &DispatchIssueState{Changed: []string{"components", "blocked_by"}, Status: "triage",
				BlockedBy: []string{"ACME-42", "ACME-52", "ACME-53"}, Parent: "ACME-15", Rank: rank(145, "Z")}, ClaimShown: true},
		"issue-updated-parent.json": {ID: 868069, Seq: 3, Key: "ACME-55", Project: "ACME", Type: "issue.updated",
			Actor: session("00000000-0000-4000-8000-000000000013"), At: at(t, "2026-11-20T17:44:47.764822Z"),
			Issue: &DispatchIssueState{Changed: []string{"status", "parent", "external_links"}, Status: "in_progress",
				Parent: "ACME-54", Rank: rank(142, "j")}, Claim: "session:00000000-0000-4000-8000-000000000013", ClaimShown: true},
		"issue-updated-rank.json": {ID: 701064, Seq: 11, Key: "ACME-29", Project: "ACME", Type: "issue.updated",
			Actor: session("00000000-0000-4000-8000-000000000012"), At: at(t, "2026-11-18T00:12:10.182106Z"),
			Issue:      &DispatchIssueState{Changed: []string{"rank"}, Status: "todo", Rank: rank(113, "fzzU"), Labels: []string{"legion"}, Priority: P2},
			ClaimShown: true},
		"issue-updated-resolved-priority.json": {ID: 1619076, Seq: 2, Key: "ACME-338", Project: "ACME", Type: "issue.updated",
			Actor: session("00000000-0000-4000-8000-000000000003"), ActorClaim: runs("ACME-339", "architect"),
			At: at(t, "2026-11-30T19:28:43.881736Z"),
			Issue: &DispatchIssueState{Changed: []string{"resolved_priority", "priority_from", "parent", "repo", "components", "advances"},
				Status: "triage", Parent: "ACME-339", Rank: rank(202, "g"), Resolved: P1, ShowsResolved: true, ResolvedFrom: "ACME-339"},
			ClaimShown: true},
		"issue-closed.json": {ID: 502249, Seq: 99, Key: "ACME-27", Project: "ACME", Type: "issue.closed",
			Actor: daemon, At: at(t, "2026-11-13T21:26:48.67625Z"),
			Issue:      &DispatchIssueState{Changed: []string{"status", "closed_at"}, Status: "done", Parent: "ACME-24", Rank: rank(93, "r")},
			ClaimShown: true},
		"artifact-approved.json": {ID: 886533, Seq: 58, Key: "ACME-29", Project: "ACME", Type: "artifact.approved",
			Actor: person, At: at(t, "2026-11-21T00:17:12.362358Z"),
			Verdict: &DispatchVerdict{Artifact: spec, Name: "spec.md", Version: 5}},
		"artifact-changes-requested.json": {ID: 880496, Seq: 41, Key: "ACME-29", Project: "ACME", Type: "artifact.changes_requested",
			Actor: person, At: at(t, "2026-11-20T22:07:57.233851Z"),
			Verdict: &DispatchVerdict{Artifact: spec, Name: "spec.md", Version: 4, Reason: "text 3"}},
		"ask-opened.json": {ID: 877110, Seq: 23, Key: "ACME-29", Project: "ACME", Type: "ask.opened",
			Actor: session("00000000-0000-4000-8000-00000000000c"), ActorClaim: runs("ACME-29", "architect"),
			At:  at(t, "2026-11-20T20:47:49.424239Z"),
			Ask: &DispatchAsk{ID: "00000000-0000-4000-8000-00000000000e", Kind: "question", State: "open"}},
		"ask-opened-asked-of.json": {ID: 1754699, Seq: 107, Key: "ACME-337", Project: "ACME", Type: "ask.opened",
			Actor: session("00000000-0000-4000-8000-000000000005"), ActorClaim: runs("ACME-337", "architect"),
			At:  at(t, "2026-12-01T19:12:23.202419Z"),
			Ask: &DispatchAsk{ID: "00000000-0000-4000-8000-000000000006", Kind: "question", State: "open"}},
		"ask-asked-of.json": {ID: 1758218, Seq: 125, Key: "ACME-337", Project: "ACME", Type: "ask.asked_of",
			Actor: Actor{Kind: "user", ID: "person-2@example.invalid"}, At: at(t, "2026-12-01T19:43:59.911445Z"),
			Ask: &DispatchAsk{ID: "00000000-0000-4000-8000-000000000006", Kind: "question", State: "open", AskedOf: "person-1@example.invalid"}},
		"ask-answered.json": {ID: 880495, Seq: 40, Key: "ACME-29", Project: "ACME", Type: "ask.answered",
			Actor: person, At: at(t, "2026-11-20T22:07:57.233851Z"),
			Ask: &DispatchAsk{ID: "00000000-0000-4000-8000-00000000000a", Kind: "approval", State: "answered", Artifact: spec}},
		"handoff-recorded.json": {ID: 890146, Seq: 70, Key: "ACME-29", Project: "ACME", Type: "handoff.recorded",
			Actor: session("00000000-0000-4000-8000-00000000000f"), ActorClaim: runs("ACME-29", "planner"),
			At:      at(t, "2026-11-21T01:35:18.01727Z"),
			Handoff: &DispatchHandoff{ID: "00000000-0000-4000-8000-000000000010", Phase: "plan", Version: 1}},
	}
}

// eventLogReading is what a page of Dispatch's event log reads as: each event's id, project and
// type, and the settings event among them as ParseSettingsEvent reads it.
type eventLogReading struct {
	Events   []LoggedEvent
	Settings []SettingsEvent
}

// capturedDispatchRows is the reading of each captured file under dispatch/: two pages and one
// issue of Dispatch's API, and events the replay read from the event log and from issues' logs.
func capturedDispatchRows(t *testing.T) map[string]capturedRow {
	t.Helper()
	person := Actor{Kind: "user", ID: "person-1@example.invalid"}
	issue := func(key, rank, created, updated string) Issue {
		return Issue{Key: key, Project: "ACME", Status: "triage", Parent: "ACME-343", Resolved: P1, ResolvedFrom: "ACME-337", Rank: rank,
			Created: at(t, created), Updated: at(t, updated), LastSeq: 5}
	}
	return map[string]capturedRow{
		"issues-page.json": {route: issuesRoute, read: func(data []byte) (any, error) { return ParseIssuePage(data) },
			want: IssuePage{Offset: 0, Limit: 2, Total: 7312, Issues: []Issue{
				issue("ACME-342", "sVUONUIdVV", "2026-12-01T19:29:24.136134Z", "2026-12-01T19:54:39.471157Z"),
				issue("ACME-344", "sVUONUIdVW", "2026-12-01T19:30:15.718889Z", "2026-12-01T19:54:40.432779Z"),
			}}},
		"issue.json": {route: issueRoute, read: func(data []byte) (any, error) { return ParseIssue(data) },
			want: issue("ACME-342", "sVUONUIdVV", "2026-12-01T19:29:24.136134Z", "2026-12-01T19:54:39.471157Z")},
		"events-log-page.json": {route: eventLogRoute, read: readEventLogPage,
			want: eventLogReading{
				Events: []LoggedEvent{{ID: 767167, Project: "ACME", Type: "settings.repo_project.updated"}, {ID: 767168, Project: "ACME", Type: "artifact.approved"}},
				Settings: []SettingsEvent{{ID: 767167, Seq: 5351, Project: "ACME", Type: "settings.repo_project.updated",
					Actor: Actor{Kind: "session", ID: "00000000-0000-4000-8000-00000000000f"}, At: at(t, "2026-11-19T03:20:40.956454Z")}},
			}},
		"settings-events.json": {route: eventLogRoute, read: readEach(func(event []byte) (any, error) { return ParseSettingsEvent(event) }),
			want: []any{
				SettingsEvent{ID: 217024, Seq: 1380, Project: "ACME", Type: "settings.architecture_source.updated", Actor: person,
					At: at(t, "2026-11-05T22:32:34.687384Z")},
				SettingsEvent{ID: 563443, Seq: 4225, Project: "ACME", Type: "settings.project_default_assignee.updated", Actor: person,
					At: at(t, "2026-11-15T07:01:29.499724Z"), DefaultAssignee: "person-1@example.invalid"},
				SettingsEvent{ID: 767167, Seq: 5351, Project: "ACME", Type: "settings.repo_project.updated",
					Actor: Actor{Kind: "session", ID: "00000000-0000-4000-8000-000000000003"}, At: at(t, "2026-11-19T03:20:40.956454Z")},
			}},
		"attribution-events.json": {route: issueEventsRoute, read: readEach(func(event []byte) (any, error) {
			parsed, err := ParseDispatchEvent(event)
			return attributionReading{Key: parsed.Key, At: parsed.At, Attribution: parsed.Attribution}, err
		}),
			want: []any{
				attributionReading{Key: "ACME-1", At: at(t, "2026-11-24T11:12:07.653247Z"),
					Attribution: &DispatchAttribution{Repo: "cybermonklabs/legion", Number: 5293, To: "ACME-1", Source: "branch"}},
				attributionReading{Key: "ACME-2", At: at(t, "2026-11-24T11:13:47.507781Z"),
					Attribution: &DispatchAttribution{Repo: "cybermonklabs/legion", Number: 5330, To: "ACME-2", Source: "external_link"}},
			}},
	}
}

// attributionReading is what an attribution event reads as: its issue, its time and the move of
// the pull request it carries.
type attributionReading struct {
	Key         string
	At          time.Time
	Attribution *DispatchAttribution
}

// timelineReading is what a timeline reads as: every event of a kind the reader keeps but its
// commits, in the timeline's order, the count of its commits, and the commits named of them, each
// read whole.
type timelineReading struct {
	others  []TimelineEvent
	commits int
	named   []TimelineEvent
}

// check fails t where got, a timeline's events, do not read as r.
func (r timelineReading) check(t *testing.T, got []TimelineEvent) {
	t.Helper()
	var others, commits []TimelineEvent
	for _, event := range got {
		if event.Kind == EventCommitted {
			commits = append(commits, event)
		} else {
			others = append(others, event)
		}
	}
	if !sameReading(others, r.others) {
		t.Errorf("the timeline's events but its commits read as\n  %s\nwant\n  %s", describeReading(others), describeReading(r.others))
	}
	if len(commits) != r.commits {
		t.Errorf("the timeline holds %d commits, want %d", len(commits), r.commits)
	}
	for _, want := range r.named {
		if !slices.ContainsFunc(commits, func(c TimelineEvent) bool { return sameReading(c, want) }) {
			t.Errorf("the timeline's commits %s hold no %s", describeReading(commits), describeReading(want))
		}
	}
}

// capturedGitHubRows is the reading of each captured file under github/.
func capturedGitHubRows(t *testing.T) map[string]capturedRow {
	t.Helper()
	const agent, implementer, reviewer, queue = "person-agent[bot]", "legion-implementer[bot]", "legion-reviewer[bot]", MergeQueueApp
	event := func(kind string, id int64, stamp, actor, commit, state string) TimelineEvent {
		return TimelineEvent{Kind: kind, ID: id, At: at(t, stamp), Actor: actor, Commit: commit, State: state}
	}
	commit := func(sha, stamp string) TimelineEvent {
		return TimelineEvent{Kind: EventCommitted, At: at(t, stamp), Commit: sha}
	}
	// dismissed is a review a review_dismissed event of its timeline names: dismissed at stamp,
	// from the state given.
	dismissed := func(review TimelineEvent, stamp, state string) TimelineEvent {
		review.Dismissed, review.DismissedState = at(t, stamp), state
		return review
	}
	merge := func(sha, stamp string, pr int) Merge {
		return Merge{SHA: sha, At: at(t, stamp), Branch: "main", PR: pr}
	}
	run := func(id int64, name, event, branch, head, conclusion, created, started, updated string, group *QueueGroup) Run {
		return Run{ID: id, Name: name, Event: event, HeadBranch: branch, HeadSHA: head, Status: "completed", Conclusion: conclusion, Attempt: 1,
			Created: at(t, created), Started: at(t, started), Updated: at(t, updated), Group: group}
	}
	pull := PullRequest{Number: 6366, State: "closed", Author: agent, HeadRef: "fix/search-timeout-fallback",
		HeadSHA: "6f42a9a65dba5050eb19d746daaff2e3052dcaed", BaseRef: "main", BaseSHA: "8773a08a80d36dd85c6b00adf70fd9ef13771135",
		BaseRepo: "cybermonklabs/legion", DefaultBranch: "main", Created: at(t, "2026-11-30T01:23:35Z"), Closed: at(t, "2026-11-30T11:56:35Z"),
		Merged: at(t, "2026-11-30T11:56:35Z"), MergeCommit: "29147baa110ec2af7cc33300446281efa97c303d"}
	params := QueueParams{MergeMethod: "SQUASH", MaxEntriesToBuild: 5, MinEntriesToMerge: 1, MaxEntriesToMerge: 4, GroupingStrategy: "ALLGREEN",
		CheckResponseTimeoutMinutes: 180}
	const pullHead = "6f42a9a65dba5050eb19d746daaff2e3052dcaed"
	readTimeline := func(data []byte) (any, error) { return ParseTimeline(data) }
	return map[string]capturedRow{
		"repository-renamed.json": {route: repositoryRoute, read: func(data []byte) (any, error) {
			return ParseRepositoryName(data)
		}, want: "acme/repo-1"},
		"commits.json": {route: commitsRoute, read: func(data []byte) (any, error) {
			merges, _, err := ParseMerges("main", data)
			return merges, err
		}, want: []Merge{
			merge("282a49f20ac5b24d9c30925646c9d0438905fd0e", "2026-11-20T04:56:30Z", 4577),
			merge("6d50ef31bf220fb231e46d9264eddd77ef921078", "2026-11-20T05:15:42Z", 4541),
			merge("0d1bfb2da6a03ee24cd7f9d6a9bd6e2ad56bb79a", "2026-11-20T05:29:02Z", 4552),
			merge("e967604ded2c6bcd03d676ad64e449f7275991c0", "2026-11-20T05:34:11Z", 4551),
			merge("651db8d54c55d5e78e092ece50a047c09108ebd7", "2026-11-20T05:36:33Z", 4516),
		}},
		"commit-pulls.json": {route: commitPullsRoute, read: func(data []byte) (any, error) { return ParsePulls(data) }, want: []PullRequest{pull}},
		"pull.json":         {route: pullRoute, read: func(data []byte) (any, error) { return ParsePullRequest(data) }, want: pull},
		"timeline-5150.json": {route: timelineRoute, read: readTimeline, want: timelineReading{commits: 4,
			named: []TimelineEvent{commit("67c96560ace4e693ce820c38359d2261c0799a7f", "2026-11-23T01:25:23Z")},
			others: []TimelineEvent{
				event(EventReviewed, 6015896910, "2026-11-23T02:23:05Z", reviewer, "67c96560ace4e693ce820c38359d2261c0799a7f", "approved"),
				event(EventAddedToQueue, 36963393320, "2026-11-23T02:27:46Z", agent, "", ""),
				event(EventMerged, 37043365149, "2026-11-23T18:25:55Z", agent, "df18d9beddb21e3a2755887f68a13318f68b4659", ""),
				event(EventRemovedFromQueue, 37043365837, "2026-11-23T18:25:55Z", queue, "", ""),
			}}},
		"timeline-4922.json": {route: timelineRoute, read: readTimeline, want: timelineReading{commits: 5,
			named: []TimelineEvent{commit("5ef687f16d6e9bfc0749fb343261def931c9b6e7", "2026-11-23T18:04:48Z")},
			others: []TimelineEvent{
				event(EventReviewed, 6009198109, "2026-11-22T00:36:15Z", reviewer, "bb06069ddf258a9fcf1bd76d0bfa6689eae3f506", "approved"),
				event(EventReviewed, 6009306139, "2026-11-22T01:08:02Z", reviewer, "d65a26898a1047b7803ced500a65035f5f7e0592", "approved"),
				event(EventAddedToQueue, 36963821391, "2026-11-23T02:36:07Z", agent, "", ""),
				event(EventRemovedFromQueue, 37040372393, "2026-11-23T17:55:05Z", agent, "", ""),
				event(EventReviewed, 6028750489, "2026-11-23T20:13:30Z", reviewer, "5ef687f16d6e9bfc0749fb343261def931c9b6e7", "approved"),
			}}},
		"timeline-4910.json": {route: timelineRoute, read: readTimeline, want: timelineReading{commits: 52,
			named: []TimelineEvent{commit("17a3a2b4aaf18fdc90ac0665796e99ae95b0084f", "2026-11-22T18:03:11Z")},
			others: []TimelineEvent{
				event(EventReviewed, 6008589875, "2026-11-21T22:22:56Z", agent, "68422be1c779dda98a305c8813bedc1eb1e3bdda", "commented"),
				event(EventReviewed, 6009054242, "2026-11-22T00:05:03Z", agent, "189fdc29262a6bd83ce9182b2f7af6b5b46da390", "commented"),
				event(EventReviewed, 6009319468, "2026-11-22T01:10:10Z", agent, "50542e19047c44998c9021706fa88ca31d5d5e74", "commented"),
				event(EventReviewed, 6009399922, "2026-11-22T01:33:43Z", reviewer, "50542e19047c44998c9021706fa88ca31d5d5e74", "changes_requested"),
				event(EventReviewed, 6009905826, "2026-11-22T02:56:56Z", agent, "8e55bdff3fbfc84c5c077fca3cad5a6a564d6eca", "commented"),
				event(EventReviewed, 6010060199, "2026-11-22T03:32:41Z", agent, "5c2d8e6aa564e74f44c16ef0251cc275dc5b1e27", "commented"),
				event(EventReviewed, 6010151742, "2026-11-22T03:48:32Z", reviewer, "5c2d8e6aa564e74f44c16ef0251cc275dc5b1e27", "approved"),
				event(EventReviewed, 6013040631, "2026-11-22T15:34:05Z", agent, "dbd5a3831666b206381864bd51d869872ed51d43", "commented"),
				event(EventReviewed, 6013335180, "2026-11-22T16:46:10Z", agent, "fc6fa5ca5d7f70cad29e82d024613b65f42d17ca", "commented"),
				event(EventReviewed, 6013630459, "2026-11-22T17:59:18Z", reviewer, "fc6fa5ca5d7f70cad29e82d024613b65f42d17ca", "approved"),
				event(EventReviewed, 6013790260, "2026-11-22T18:40:09Z", agent, "17a3a2b4aaf18fdc90ac0665796e99ae95b0084f", "commented"),
				event(EventReviewed, 6014056841, "2026-11-22T19:34:01Z", reviewer, "17a3a2b4aaf18fdc90ac0665796e99ae95b0084f", "approved"),
				event(EventAddedToQueue, 36943955399, "2026-11-22T19:51:26Z", agent, "", ""),
				event(EventRemovedFromQueue, 36960903624, "2026-11-23T01:39:21Z", agent, "", ""),
				event(EventAddedToQueue, 36960905107, "2026-11-23T01:39:23Z", agent, "", ""),
				event(EventRemovedFromQueue, 36964362297, "2026-11-23T02:46:55Z", queue, "", ""),
				event(EventMerged, 36964364704, "2026-11-23T02:46:58Z", agent, "08af61f72c1e54f0b07901bbc343a5571d66a68d", ""),
			}}},
		"timeline-6366.json": {route: timelineRoute, read: readTimeline, want: timelineReading{commits: 8,
			named: []TimelineEvent{commit(pullHead, "2026-11-30T07:52:49Z")},
			others: []TimelineEvent{
				event(EventReviewed, 6107624140, "2026-11-30T06:12:08Z", reviewer, "d81d8bb2e50e6fc77b80ea5952792c9f1e8bb85e", "changes_requested"),
				event(EventReviewed, 6108176679, "2026-11-30T07:16:08Z", reviewer, "1b3a3475ae8574bb63bd25e6f11d71e6f56c1045", "approved"),
				event(EventAddedToQueue, 37669026501, "2026-11-30T07:26:04Z", agent, "", ""),
				event(EventRemovedFromQueue, 37671125799, "2026-11-30T07:53:17Z", agent, "", ""),
				event(EventReviewed, 6108699921, "2026-11-30T08:11:09Z", reviewer, pullHead, "approved"),
				event(EventAddedToQueue, 37672629414, "2026-11-30T08:11:49Z", agent, "", ""),
				event(EventRemovedFromQueue, 37676950841, "2026-11-30T09:01:03Z", queue, "", ""),
				event(EventAddedToQueue, 37677184267, "2026-11-30T09:03:43Z", agent, "", ""),
				event(EventMerged, 37693746119, "2026-11-30T11:56:35Z", agent, "29147baa110ec2af7cc33300446281efa97c303d", ""),
				event(EventRemovedFromQueue, 37693747940, "2026-11-30T11:56:35Z", queue, "", ""),
			}}},
		"timeline-6469.json": {route: timelineRoute, read: readTimeline, want: timelineReading{commits: 2,
			named: []TimelineEvent{commit("f1c042e865f88ff4947023252d07a3fcfb7b8b52", "2026-11-30T13:12:21Z")},
			others: []TimelineEvent{
				event(EventReviewed, 6114859077, "2026-11-30T15:18:55Z", reviewer, "f1c042e865f88ff4947023252d07a3fcfb7b8b52", "approved"),
				event(EventAddedToQueue, 37720826067, "2026-11-30T16:11:47Z", implementer, "", ""),
				event(EventRemovedFromQueue, 37726692729, "2026-11-30T17:05:26Z", "person-1", "", ""),
				event(EventAddedToQueue, 37726695399, "2026-11-30T17:05:29Z", "person-1", "", ""),
				event(EventMerged, 37731160655, "2026-11-30T17:48:31Z", "person-1", "1aa86112d7b1cc7bb2f93a987cda88cd490b9ab0", ""),
				event(EventRemovedFromQueue, 37731161175, "2026-11-30T17:48:31Z", queue, "", ""),
			}}},
		// The review_dismissed event of 16:37:18 names the approval #5894675092 of 16:36:55, which
		// GitHub's REST answer calls dismissed: the review keeps that time and the state the event
		// says it was dismissed from. No other review of the timeline, nor of the timelines above,
		// has a review_dismissed event, so none of them holds a time of dismissal.
		"timeline-3769.json": {route: timelineRoute, read: readTimeline, want: timelineReading{commits: 38,
			named: []TimelineEvent{commit("f3467fea5262afd4b88573b6871a762beecb69ab", "2026-11-13T16:09:49Z")},
			others: []TimelineEvent{
				event(EventReviewed, 5872780419, "2026-11-12T10:24:13Z", reviewer, "2d26c58c06f142d22c03489f6a843c943e250fd3", "changes_requested"),
				event(EventReviewed, 5881040984, "2026-11-12T19:50:11Z", reviewer, "c493d388859487665ac4827e6b0ace0e451e57a2", "changes_requested"),
				event(EventReviewed, 5882657392, "2026-11-12T21:58:34Z", reviewer, "092d8bb39e1a023a2bda6ad9af182f93ba705a7a", "changes_requested"),
				event(EventReviewed, 5884366299, "2026-11-13T00:44:41Z", reviewer, "30895367c7a7d54f70b2701a97ff61a401c191fd", "changes_requested"),
				event(EventReviewed, 5885493346, "2026-11-13T03:17:48Z", reviewer, "bcf27c220e1bd59925b91518e7f83069e1ddd5a4", "changes_requested"),
				event(EventReviewed, 5887258313, "2026-11-13T06:51:07Z", reviewer, "8e32b2c46b2f604761768a93364ff0daedf6ae23", "changes_requested"),
				event(EventReviewed, 5888728479, "2026-11-13T09:22:38Z", reviewer, "bc3eb067314ec693f7ecf3f3e1ea5021c770aa3f", "changes_requested"),
				event(EventReviewed, 5891971839, "2026-11-13T13:39:36Z", reviewer, "977114376ea463fed267e8a5537198783d2e6924", "changes_requested"),
				dismissed(event(EventReviewed, 5894675092, "2026-11-13T16:36:55Z", reviewer, "f3467fea5262afd4b88573b6871a762beecb69ab", "dismissed"),
					"2026-11-13T16:37:18Z", "approved"),
				event(EventReviewed, 5894921034, "2026-11-13T16:55:10Z", reviewer, "f3467fea5262afd4b88573b6871a762beecb69ab", "approved"),
				event(EventAddedToQueue, 36055102420, "2026-11-13T17:20:05Z", implementer, "", ""),
				event(EventRemovedFromQueue, 36057685262, "2026-11-13T17:49:15Z", queue, "", ""),
				event(EventMerged, 36057684797, "2026-11-13T17:49:16Z", implementer, "b601d25b3fa1966a1ee66f4be948e613164a5a8b", ""),
			}}},
		"runs-merge-group.json": {route: mergeGroupRunsRoute, read: readRuns, want: runsReading{Total: 2, Runs: []Run{
			run(45202263114, "CI", "merge_group", "gh-readonly-queue/main/pr-5138-2d5812de99b232492a140828dd02214d425aec22",
				"a723c682776ba807d5f468c212932e900b759a70", "success", "2026-11-23T15:10:40Z", "2026-11-23T15:10:40Z", "2026-11-23T15:22:06Z",
				&QueueGroup{Base: "main", PullRequest: 5138, BaseSHA: "2d5812de99b232492a140828dd02214d425aec22"}),
			run(45201944529, "CI", "merge_group", "gh-readonly-queue/main/pr-4956-5a5837c2008981b30d0cb062f21c7c1ffde894a5",
				"2d5812de99b232492a140828dd02214d425aec22", "failure", "2026-11-23T15:09:01Z", "2026-11-23T15:09:01Z", "2026-11-23T15:42:53Z",
				&QueueGroup{Base: "main", PullRequest: 4956, BaseSHA: "5a5837c2008981b30d0cb062f21c7c1ffde894a5"}),
		}}},
		"runs-pull-request.json": {route: pullRunsRoute, read: readRuns, want: runsReading{Total: 5, Runs: []Run{
			run(46378149238, "Large PR label", "pull_request", "fix/search-timeout-fallback", pullHead, "skipped",
				"2026-11-30T08:00:57Z", "2026-11-30T08:00:57Z", "2026-11-30T08:00:58Z", nil),
			run(46378149429, "PR Title", "pull_request", "fix/search-timeout-fallback", pullHead, "success",
				"2026-11-30T08:00:57Z", "2026-11-30T08:00:57Z", "2026-11-30T08:01:56Z", nil),
			run(46377229589, "Large PR label", "pull_request", "fix/search-timeout-fallback", pullHead, "skipped",
				"2026-11-30T07:53:38Z", "2026-11-30T07:53:38Z", "2026-11-30T07:53:45Z", nil),
			run(46377229800, "CI", "pull_request", "fix/search-timeout-fallback", pullHead, "success",
				"2026-11-30T07:53:38Z", "2026-11-30T07:53:38Z", "2026-11-30T08:07:51Z", nil),
			run(46377229639, "CodeQL", "pull_request", "fix/search-timeout-fallback", pullHead, "success",
				"2026-11-30T07:53:38Z", "2026-11-30T07:53:38Z", "2026-11-30T08:10:34Z", nil),
		}}},
		"rules-branch-main.json": {route: branchRulesRoute, read: func(data []byte) (any, error) {
			queue, found, err := ParseBranchRules(data)
			if err == nil && !found {
				err = fmt.Errorf("the rules of the branch hold no merge queue rule")
			}
			return queue, err
		}, want: BranchQueue{RulesetID: 12331919, Params: params}},
		"ruleset.json": {route: rulesetRoute, read: func(data []byte) (any, error) { return ParseRuleset(data) },
			want: Ruleset{ID: 12331919, Name: "main", Updated: at(t, "2026-11-30T20:51:01.699Z"), MergeQueue: &params}},
		"ruleset-history-refused.http": {route: historyRoute, read: func(data []byte) (any, error) { return ParseRefusal(data) },
			want: Refusal{Status: 403, Message: "Resource not accessible by integration", Permissions: "administration=write"}},
		"ruleset-version-refused.http": {route: versionRoute, read: func(data []byte) (any, error) { return ParseRefusal(data) },
			want: Refusal{Status: 403, Message: "Resource not accessible by integration", Permissions: "administration=write"}},
	}
}

// runsReading is what a page of workflow runs reads as: the listing's count and its runs.
type runsReading struct {
	Total int
	Runs  []Run
}

// readRuns reads a page of workflow runs (ParseRuns).
func readRuns(data []byte) (any, error) {
	total, runs, err := ParseRuns(data)
	return runsReading{Total: total, Runs: runs}, err
}

// guardReading is what a launcher's entry reads as: the launcher's line, and the memory guard's
// line its text is.
type guardReading struct {
	Line  LauncherLine
	Guard MemoryGuardLine
}

// launcherReadings is what each entry of launcher/memory-guard.json reads as, written out by hand
// from the file: one ended line, the record of a kill, one stopped for this rise and one started.
func launcherReadings(t *testing.T) []any {
	t.Helper()
	return []any{
		guardReading{LauncherLine{Time: at(t, "2026-11-25T01:36:21.123091849Z"), Pod: "legion-acme-acme-1",
			Text: `launcher: memory guard: ended pid=56126 role=implementer size=2315661312 reading=7305846784 counter=8205848576 shmem=466944 limit=8589934592 executable="node"`},
			MemoryGuardLine{Kind: "ended", Fields: map[string]string{"pid": "56126", "role": "implementer", "size": "2315661312",
				"reading": "7305846784", "counter": "8205848576", "shmem": "466944", "limit": "8589934592", "executable": "node"}}},
		guardReading{LauncherLine{Time: at(t, "2026-11-25T01:41:29.753880822Z"), Pod: "legion-acme-acme-2",
			Text: "launcher: memory guard: stopped for this rise reason=nothing to end reading=7303979008 endable=0 protected=7429586944 unread=0 unheld=-125607936 limit=8589934592 left_out=0"},
			MemoryGuardLine{Kind: "stopped for this rise", Fields: map[string]string{"reason": "nothing to end", "reading": "7303979008",
				"endable": "0", "protected": "7429586944", "unread": "0", "unheld": "-125607936", "limit": "8589934592", "left_out": "0"}}},
		guardReading{LauncherLine{Time: at(t, "2026-11-25T01:42:28.744419695Z"), Pod: "legion-acme-acme-3",
			Text: "launcher: memory guard: started act_percent=85 floor_percent=10 wait=5s interval=100ms limit=8589934592 reading=23052288"},
			MemoryGuardLine{Kind: "started", Fields: map[string]string{"act_percent": "85", "floor_percent": "10", "wait": "5s",
				"interval": "100ms", "limit": "8589934592", "reading": "23052288"}}},
	}
}

// providerReadings is what each line of provider/minutes.jsonl reads as, written out by hand from
// the file: one minute's uncached tokens are below zero.
func providerReadings(t *testing.T) []any {
	t.Helper()
	limit := func(n int64) *int64 { return &n }
	text := func(s string) *string { return &s }
	minute := func(stamp string, uncached int64, limitIn *int64, source, scope *string, own, provider int64) ProviderMinute {
		return ProviderMinute{Minute: at(t, stamp), Uncached: uncached, Limit: limitIn, LimitSource: source, LimitScope: scope, Own: own, Provider: provider}
	}
	opus, claude, deploymentLog, recorded := text("claude-opus-5-5"), text("Claude"), text("deployment-log"), text("dispatch")
	return []any{
		minute("2026-11-16T14:30:00Z", 2825036, limit(5500000), deploymentLog, opus, 23, 0),
		minute("2026-11-16T14:31:00Z", 2408497, limit(5500000), deploymentLog, opus, 0, 0),
		minute("2026-11-16T14:32:00Z", 4331774, limit(5500000), deploymentLog, opus, 16, 0),
		minute("2026-11-17T17:46:00Z", 2716348, limit(0), recorded, nil, 0, 0),
		minute("2026-11-17T17:47:00Z", 9908111, limit(0), recorded, nil, 0, 0),
		minute("2026-11-17T17:48:00Z", -3935516, limit(0), recorded, nil, 0, 0),
		minute("2026-11-17T17:49:00Z", 2497361, limit(0), recorded, nil, 0, 0),
		minute("2026-11-23T16:28:00Z", 5089823, limit(6000000), deploymentLog, claude, 0, 70),
		minute("2026-11-23T16:29:00Z", 7979594, limit(6000000), deploymentLog, claude, 14, 55),
		minute("2026-11-23T16:30:00Z", 5224805, limit(6000000), deploymentLog, claude, 127, 53),
	}
}

// capturedEntry is one entry of a captured log file: a Cloud Logging entry cut to the daemon's line
// itself, or a line the daemon's JSON handler wrote in a test, which no log store took in.
type capturedEntry struct {
	JSONPayload json.RawMessage `json:"jsonPayload"`
}

// readLogFile reads the one line of a captured log file (ParseLogLine), refusing a line the
// reader does not keep.
func readLogFile(data []byte) (any, error) {
	entry, err := one[capturedEntry](data)
	if err != nil {
		return nil, err
	}
	line, err := ParseLogLine(entry.JSONPayload)
	if err == nil && line == nil {
		err = fmt.Errorf("ParseLogLine drops the line %s, of no kind it keeps", entry.JSONPayload)
	}
	return line, err
}

// readOneEvent reads the one event of a captured event file (ParseDispatchEvent).
func readOneEvent(data []byte) (any, error) {
	event, err := one[json.RawMessage](data)
	if err != nil {
		return nil, err
	}
	return ParseDispatchEvent(event)
}

// readEventLogPage reads a page of the event log (ParseEventLogPage) and each settings event on it
// (ParseSettingsEvent). The events read keep no raw bytes, which the reading holds by their ids.
func readEventLogPage(data []byte) (any, error) {
	events, err := ParseEventLogPage(data)
	if err != nil {
		return nil, err
	}
	var reading eventLogReading
	for _, event := range events {
		if strings.HasPrefix(event.Type, "settings.") {
			settings, err := ParseSettingsEvent(event.Event)
			if err != nil {
				return nil, err
			}
			reading.Settings = append(reading.Settings, settings)
		}
		event.Event = nil
		reading.Events = append(reading.Events, event)
	}
	return reading, nil
}

// readEach reads each element of a JSON array with read.
func readEach(read func([]byte) (any, error)) func([]byte) (any, error) {
	return func(data []byte) (any, error) {
		var elements []json.RawMessage
		if err := json.Unmarshal(data, &elements); err != nil {
			return nil, err
		}
		readings := make([]any, 0, len(elements))
		for i, element := range elements {
			reading, err := read(element)
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", i+1, err)
			}
			readings = append(readings, reading)
		}
		return readings, nil
	}
}

// readLauncherFile reads each Cloud Logging entry of the launcher's file (ParseLauncherEntry) and
// its text as the memory guard's line (ParseMemoryGuard).
func readLauncherFile(data []byte) (any, error) {
	return readEach(func(element []byte) (any, error) {
		line, err := ParseLauncherEntry(element)
		if err != nil {
			return nil, err
		}
		guard, ok, err := ParseMemoryGuard(line.Text)
		if err == nil && !ok {
			err = fmt.Errorf("the text %q is no memory guard line", line.Text)
		}
		return guardReading{Line: line, Guard: guard}, err
	})(data)
}

// readProviderFile reads each line of the provider's record (ParseProviderMinute).
func readProviderFile(data []byte) (any, error) {
	var readings []any
	for i, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		minute, err := ParseProviderMinute(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		readings = append(readings, minute)
	}
	return readings, nil
}

// one is the one element of data, a JSON array of one, the shape CAPTURED.md gives a log or an
// event file.
func one[T any](data []byte) (T, error) {
	var elements []T
	var zero T
	if err := json.Unmarshal(data, &elements); err != nil {
		return zero, fmt.Errorf("the file is no JSON array: %w", err)
	}
	if len(elements) != 1 {
		return zero, fmt.Errorf("the file holds %d elements, want 1", len(elements))
	}
	return elements[0], nil
}

// capturedMsg is the msg of the line of the captured log file name.
func capturedMsg(t *testing.T, name string) string {
	t.Helper()
	entry, err := one[capturedEntry](capturedFile(t, name))
	if err != nil {
		t.Fatalf("%s/%s: %v", capturedDir, name, err)
	}
	var line struct {
		Msg string `json:"msg"`
	}
	if err := json.Unmarshal(entry.JSONPayload, &line); err != nil || line.Msg == "" {
		t.Fatalf("%s/%s holds a line with no msg", capturedDir, name)
	}
	return line.Msg
}

// capturedFiles is every captured file by its slash-separated path under capturedDir, but the
// directory's CAPTURED.md, which says how they were captured.
func capturedFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(capturedDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(capturedDir, path)
		if err != nil {
			return err
		}
		if name = filepath.ToSlash(name); name != "CAPTURED.md" {
			files = append(files, name)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("list %s: %v", capturedDir, err)
	}
	if len(files) == 0 {
		t.Fatalf("%s holds no captured file", capturedDir)
	}
	return files
}

// capturedFile is the bytes of the captured file name, a slash-separated path under capturedDir.
func capturedFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(capturedDir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s/%s: %v", capturedDir, name, err)
	}
	return data
}

// sameReading says whether two readings say the same thing: deeply equal once each is canonical
// (canonicalReading).
func sameReading(got, want any) bool {
	return reflect.DeepEqual(canonicalReading(reflect.ValueOf(got)).Interface(), canonicalReading(reflect.ValueOf(want)).Interface())
}

// canonicalReading is v with every time in UTC and every empty slice or map nil, through pointers,
// interfaces, slices and structs, so the way a reader built a value does not tell two readings
// apart: a reader may decode an empty JSON array to an empty slice or to none, and a time in any
// location.
func canonicalReading(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(canonicalReading(v.Elem()))
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(canonicalReading(v.Elem()))
		return out
	case reflect.Slice:
		if v.Len() == 0 {
			return reflect.Zero(v.Type())
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(canonicalReading(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.Len() == 0 {
			return reflect.Zero(v.Type())
		}
		return v
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return reflect.ValueOf(v.Interface().(time.Time).UTC())
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			if field := out.Field(i); field.CanSet() {
				field.Set(canonicalReading(v.Field(i)))
			}
		}
		return out
	}
	return v
}

// describeReading is a reading as a failure prints it: its type and its fields as JSON, so a
// reading's nested parts print as values rather than as addresses.
func describeReading(v any) string {
	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%T %+v", v, v)
	}
	return fmt.Sprintf("%T %s", v, body)
}
