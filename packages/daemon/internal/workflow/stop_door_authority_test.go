package workflow

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// These tests hold each door of authorizedStopDoors (stop_door_census_test.go) to its authority
// through the operation itself. The refused writer's Dispatch event, decoded as the daemon reads
// it, goes through intake.ApplyFact and the engine, and what the stop would reach is read before
// and after it. Each test runs the authorized writer's move on the same rig as its control, so a
// refusal cannot pass because the rig could show no stop at all.

// doorTrace is what a stop leaves on one issue: its mark, its phase, status and generation, its
// outbox rows of the kinds a stop queues (supervise, issue_suspend, claim_release), and how many of
// those are a released end of a session.
type doorTrace struct {
	stoppedBy, status, rows string
	at                      phase.Phase
	generation              uint64
	releases                int
}

func doorTraceOf(t *testing.T, pool *pgxpool.Pool, key string) doorTrace {
	t.Helper()
	got := issueRecord(t, pool, key)
	if got == nil {
		t.Fatalf("%s is not recorded", key)
	}
	trace := doorTrace{stoppedBy: got.StoppedBy, status: got.Status, at: got.Phase, generation: got.Generation}
	if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(kind || ':' || coalesce(payload->>'op', ''), ',' order by id), ''),
			count(*) filter (where kind = 'supervise' and payload->>'op' = 'end_session' and payload->>'release' = 'true')
		from outbox where issue = $1 and kind in ('supervise', 'issue_suspend', 'claim_release')`, key).Scan(&trace.rows, &trace.releases); err != nil {
		t.Fatalf("read the stop rows of %s: %v", key, err)
	}
	return trace
}

// doorUntouched runs move and fails for each key whose trace it changed.
func doorUntouched(t *testing.T, pool *pgxpool.Pool, move func(), keys ...string) {
	t.Helper()
	before := map[string]doorTrace{}
	for _, key := range keys {
		before[key] = doorTraceOf(t, pool, key)
	}
	move()
	for _, key := range keys {
		if got := doorTraceOf(t, pool, key); got != before[key] {
			t.Errorf("%s after the refused move = %+v, want it as it stood, %+v", key, got, before[key])
		}
	}
}

// doorStopped fails unless key stands stopped by by, with a stop row and a released end of a
// session queued for it since before.
func doorStopped(t *testing.T, pool *pgxpool.Pool, key, by string, before doorTrace) {
	t.Helper()
	if got := doorTraceOf(t, pool, key); got.stoppedBy != by || got.rows == before.rows || got.releases <= before.releases {
		t.Errorf("%s after the authorized move = %+v, want it stopped by %s with a new stop row and a new released end; before it, %+v",
			key, got, by, before)
	}
}

// doorEvent is Dispatch's issue.updated of issue by the actor kind and id, with status_role role
// where Dispatch names one, decoded as the daemon reads it. The event carries the issue's legion
// label as it stands, except on a change of labels, which is the label's removal.
func doorEvent(t *testing.T, issue record.Issue, kind, id, role, status, changed string) intake.DispatchIssue {
	t.Helper()
	labels := []string{}
	if issue.HandedOver && changed != "labels" {
		labels = []string{dispatch.LegionLabel}
	}
	payload, err := json.Marshal(map[string]any{"key": issue.Key, "title": issue.Title, "status": status, "parent": issue.Parent,
		"rank": issue.Rank, "labels": labels, "changed": []string{changed}, "resolved_repo": issue.Repo, "status_role": role})
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":%q,"type":"issue.updated","notify":true,"actor":{"kind":%q,"id":%q},"payload":%s}`,
		issue.LastDispatchSeq+100, issue.LastDispatchSeq+1, issue.Key, kind, id, payload)
	fact, unread, err := intake.DecodeDispatchEvent(issue.Project, issue.Key, []byte(raw))
	decoded, ok := fact.(intake.DispatchIssue)
	if err != nil || !ok || len(unread) != 0 {
		t.Fatalf("decode the move of %s by %s %s: %#v, unread %q, %v", issue.Key, kind, id, fact, unread, err)
	}
	return decoded
}

var refusedLabelWriters = []struct{ name, kind, id string }{
	{"an agent's session", "session", "ses-" + stopChild + "-implementer"},
	{"a replaced controller's session", "session", "ses-replaced-controller"},
	{"an app", "app", "legion-github-app"},
}

// TestOnlyAPersonOrTheControllerStopsByRemovingTheLegionLabel is the labelRemoved door. R36: only a
// person or the project's controller can remove the legion label, and Dispatch refuses other
// writers with HTTP 403. The legion label of a running child comes off. Removed by another writer
// (an agent's session, a session Dispatch no longer names the controller, so its event carries no
// status_role, or an app), it stops nothing: the root, the child and the grandchild beneath it keep
// their mark, standing and stop rows. Removed by a person or by the controller's session
// (status_role controller), on the same rig, it stops the child and the grandchild, each stopped by
// the child.
func TestOnlyAPersonOrTheControllerStopsByRemovingTheLegionLabel(t *testing.T) {
	t.Parallel()
	removal := func(t *testing.T) (*stopRig, record.Issue) {
		rig := newStopRig(t, phase.Implementing, "in_progress", true)
		rig.claimOf(stopChild, claim.RoleImplementer)
		rig.claimOf(stopGrandchild, claim.RoleImplementer)
		return rig, *issueRecord(t, rig.pool, stopChild)
	}
	for _, writer := range refusedLabelWriters {
		t.Run("refused: "+writer.name, func(t *testing.T) {
			t.Parallel()
			rig, child := removal(t)
			doorUntouched(t, rig.pool, func() {
				rig.apply("unlabel", doorEvent(t, child, writer.kind, writer.id, "", child.Status, "labels"))
			}, stopRoot, stopChild, stopGrandchild)
		})
	}
	for _, writer := range []struct{ name, kind, id, role string }{
		{"a person", "user", "a-person", ""},
		{"the controller's session", "session", "ses-controller", "controller"},
	} {
		t.Run("control: "+writer.name, func(t *testing.T) {
			t.Parallel()
			rig, child := removal(t)
			before := doorTraceOf(t, rig.pool, stopGrandchild)
			rig.apply("unlabel", doorEvent(t, child, writer.kind, writer.id, writer.role, child.Status, "labels"))
			doorStopped(t, rig.pool, stopGrandchild, stopChild, before)
			if got := issueRecord(t, rig.pool, stopChild); got.StoppedBy != stopChild {
				t.Errorf("%s after %s removed its label is stopped by %q, want %s", stopChild, writer.name, got.StoppedBy, stopChild)
			}
		})
	}
}

type statusWriter struct {
	name string
	move func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue
}

var personStatusWriter = statusWriter{"a person", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
	return doorEvent(t, issue, "user", "a-person", "", status, "status")
}}

var controllerStatusWriters = []statusWriter{
	{"the daemon's own write for the controller", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		fact := doorEvent(t, issue, "session", dispatch.DaemonSession(issue.Key), "", status, "status")
		fact.Requester, fact.StatusMoveSeq = claim.RoleController, fact.Seq
		return fact
	}},
	{"the controller's session", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		return doorEvent(t, issue, "session", "ses-controller", "controller", status, "status")
	}},
}

var sessionParkWriters = []struct{ name, id string }{
	{"an agent's session", "ses-" + stopChild + "-implementer"},
	{"a replaced controller's session", "ses-replaced-controller"},
}

func sessionStatusWriter(name, id string) statusWriter {
	return statusWriter{name, func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		return doorEvent(t, issue, "session", id, "", status, "status")
	}}
}

var movesThatAreNoPark = []statusWriter{
	{"an app's move", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		return doorEvent(t, issue, "app", "legion-github-app", "", status, "status")
	}},
	{"a session's edit that carries a park it did not make", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		return doorEvent(t, issue, "session", "ses-"+stopChild+"-implementer", "", status, "title")
	}},
	{"a person's edit that carries a park it did not make", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		return doorEvent(t, issue, "user", "a-person", "", status, "title")
	}},
}

func stopActorOf(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var actor string
	if err := pool.QueryRow(t.Context(), `select stop_actor from issues where key = $1`, key).Scan(&actor); err != nil {
		t.Fatalf("read the stop actor of %s: %v", key, err)
	}
	return actor
}

// TestTheEngineHoldsWhatIsBeneathEachParkDispatchCommitted is the status door of dispatchIssue's
// leaveHolding. A running child moves to backlog, icebox or triage. Dispatch decides who may write
// that move (R35, R36, R38) and refuses other writers with HTTP 403; the engine does not check the
// writer again. It holds what is beneath each park Dispatch committed: the grandchild is stopped by
// the child, and the child by itself. A person's or the controller's park holds as it did. A
// session's park holds as that session's own stop: its actor names the session, and it gains no
// controller authority. An app's move, and a person's or a session's edit that only carries a status
// its writer did not move, are no park: the child leaves the workflow with no mark, and the grandchild
// and the root keep their mark, standing and stop rows. Dispatch stops work only at the move into a
// parked status (api/core issue_stop_fanout.go stopCauseOf); an edit that carries the status shows no
// such move and no sequence of it to fence a stop with. The status itself is the mirror's to record
// (recordTheStatusAMoveShows), not the engine's.
func TestTheEngineHoldsWhatIsBeneathEachParkDispatchCommitted(t *testing.T) {
	t.Parallel()
	moving := func(t *testing.T) (*stopRig, record.Issue) {
		rig := newStopRig(t, phase.Implementing, "in_progress", false)
		rig.claimOf(stopGrandchild, claim.RoleImplementer)
		return rig, *issueRecord(t, rig.pool, stopChild)
	}
	held := func(t *testing.T, writer statusWriter, status string) *stopRig {
		t.Helper()
		rig, child := moving(t)
		before := doorTraceOf(t, rig.pool, stopGrandchild)
		rig.apply("move", writer.move(t, child, status))
		doorStopped(t, rig.pool, stopGrandchild, stopChild, before)
		if got := issueRecord(t, rig.pool, stopChild); got.StoppedBy != stopChild || record.InWorkflow(*got) {
			t.Errorf("%s after %s's %s stands at %s/%s, stopped by %q; want it out of the workflow, stopped by %s",
				stopChild, writer.name, status, got.Phase, got.Status, got.StoppedBy, stopChild)
		}
		return rig
	}
	for _, status := range []string{"backlog", "icebox", "triage"} {
		for _, writer := range movesThatAreNoPark {
			t.Run(status+"/no park: "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig, child := moving(t)
				doorUntouched(t, rig.pool, func() { rig.apply("move", writer.move(t, child, status)) }, stopRoot, stopGrandchild)
				if got := issueRecord(t, rig.pool, stopChild); got.StoppedBy != "" || record.InWorkflow(*got) {
					t.Errorf("%s after %s to %s stands at %s/%s, stopped by %q; want it out of the workflow with no mark",
						stopChild, writer.name, status, got.Phase, got.Status, got.StoppedBy)
				}
			})
		}
		for _, writer := range sessionParkWriters {
			t.Run(status+"/holds: "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig := held(t, sessionStatusWriter(writer.name, writer.id), status)
				if got, want := stopActorOf(t, rig.pool, stopChild), "session:"+writer.id; got != want {
					t.Errorf("the stop of %s after %s's %s keeps the actor %q, want %q", stopChild, writer.name, status, got, want)
				}
			})
		}
		for _, writer := range append([]statusWriter{personStatusWriter}, controllerStatusWriters...) {
			t.Run(status+"/holds: "+writer.name, func(t *testing.T) {
				t.Parallel()
				held(t, writer, status)
			})
		}
	}
}

// TestTheManagingParentsParkHoldsWhatIsBeneathTheChildAndLeavesTheChildUnmarked is the
// managingParentPark door. A running child moves out of the workflow. Dispatch names the managing
// parent (status_role managing_parent) only on the move to backlog it verified for that parent's
// session (R35). That park holds the grandchild, stopped by the child, and leaves the child itself
// unmarked. A park Dispatch committed without that role, an unrelated session's backlog or the
// managing parent's session moving the child to icebox, holds as that session's own stop, which
// marks the child too. An app's backlog that carries the role is no park: the child takes no mark,
// and the grandchild and the root keep their mark, standing and stop rows.
func TestTheManagingParentsParkHoldsWhatIsBeneathTheChildAndLeavesTheChildUnmarked(t *testing.T) {
	t.Parallel()
	const managing = "ses-current-managing-architect"
	for _, tc := range []struct {
		name, kind, id, role, status, childStop string
		holds                                   bool
	}{
		{name: "holds as its own stop: an unrelated session's backlog", kind: "session", id: "ses-unrelated-agent", status: "backlog",
			childStop: stopChild, holds: true},
		{name: "holds as its own stop: the managing parent's session on icebox", kind: "session", id: managing, role: "managing_parent",
			status: "icebox", childStop: stopChild, holds: true},
		{name: "no park: an app's backlog with the managing parent's role", kind: "app", id: "legion-github-app", role: "managing_parent",
			status: "backlog"},
		{name: "the managing parent's park", kind: "session", id: managing, role: "managing_parent", status: "backlog", holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStopRig(t, phase.Implementing, "in_progress", false)
			rig.claimOf(stopGrandchild, claim.RoleImplementer)
			child := *issueRecord(t, rig.pool, stopChild)
			move := func() { rig.apply("move", doorEvent(t, child, tc.kind, tc.id, tc.role, tc.status, "status")) }
			if tc.holds {
				before := doorTraceOf(t, rig.pool, stopGrandchild)
				move()
				doorStopped(t, rig.pool, stopGrandchild, stopChild, before)
			} else {
				doorUntouched(t, rig.pool, move, stopRoot, stopGrandchild)
			}
			if got := issueRecord(t, rig.pool, stopChild); got.StoppedBy != tc.childStop || record.InWorkflow(*got) {
				t.Errorf("%s after the move stands at %s/%s, stopped by %q; want it out of the workflow, stopped by %q", stopChild,
					got.Phase, got.Status, got.StoppedBy, tc.childStop)
			}
		})
	}
}

type heldStop struct {
	by, actor string
	seq       int64
	seen      string
}

func heldStopOf(t *testing.T, pool *pgxpool.Pool, key string) heldStop {
	t.Helper()
	var held heldStop
	if err := pool.QueryRow(t.Context(), `select stopped_by, stop_actor, stop_seq from issues where key = $1`, key).Scan(
		&held.by, &held.actor, &held.seq); err != nil {
		t.Fatalf("read the stop that holds %s: %v", key, err)
	}
	held.seen = fmt.Sprint(ccStopsSeen(t, pool, key))
	return held
}

func recordTheMove(t *testing.T, pool *pgxpool.Pool, key, status string, seq int64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update issues set status = $2, dispatch_status = $2,
		last_dispatch_seq = greatest(last_dispatch_seq, $3) where key = $1`, key, status, seq); err != nil {
		t.Fatalf("record the move of %s to %s at %d: %v", key, status, seq, err)
	}
}

func runAgain(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update issues set stopped_by = '', stop_actor = '', stop_seq = 0,
		phase = 'implementing', status = 'in_progress', dispatch_status = 'todo' where key = $1`, key); err != nil {
		t.Fatalf("run %s again: %v", key, err)
	}
	if got := issueRecord(t, pool, key); got.StoppedBy != "" || !record.InWorkflow(*got) {
		t.Fatalf("premise: %s run again stands at %s/%s, stopped by %q; want it in the workflow with no stop", key, got.Phase, got.Status, got.StoppedBy)
	}
}

type parkedStanding struct {
	trace doorTrace
	held  heldStop
}

func parkedStandings(t *testing.T, pool *pgxpool.Pool, moved string, keys ...string) map[string]parkedStanding {
	t.Helper()
	standings := map[string]parkedStanding{}
	for _, key := range keys {
		trace := doorTraceOf(t, pool, key)
		if key == moved {
			trace.status = ""
		}
		standings[key] = parkedStanding{trace: trace, held: heldStopOf(t, pool, key)}
	}
	return standings
}

func parkedStandingsKept(t *testing.T, pool *pgxpool.Pool, what, moved string, before map[string]parkedStanding) {
	t.Helper()
	keys := make([]string, 0, len(before))
	for key := range before {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	after := parkedStandings(t, pool, moved, keys...)
	for _, key := range keys {
		if after[key] != before[key] {
			t.Errorf("%s after %s = %+v, want the stop, standing and stop rows it had, %+v", key, what, after[key], before[key])
		}
	}
}

// TestAMoveBetweenParkedStatusesKeepsTheStopItFinds holds a carried park to Dispatch's stop rule
// (api/core issue_stop_fanout.go stopCauseOf, issue_patch.go ParkPlansStop): only a move into
// backlog, icebox or triage from a status outside them stops work, so a move between two of them
// stops nothing. A running child is parked by a person, a session or its managing parent, which
// holds the grandchildren beneath it. One grandchild then runs again (the rig writes it back into
// the workflow with no stop, as its own todo leaves it), and the other stays held. A move of the
// child to another parked status, by any writer, is no new stop: the child
// keeps the stop, actor, stop sequence and stops seen its park recorded (a child its managing parent
// parked stays unmarked, so that parent may still resume it, R35); the held grandchild keeps its stop
// as it stood; the grandchild that runs again and the root keep their mark, standing and stop rows.
// A person's retitle at the parked status is the control: the engine already leaves the tree as it
// stood on it, so the rig reads an untouched tree as untouched.
func TestAMoveBetweenParkedStatusesKeepsTheStopItFinds(t *testing.T) {
	t.Parallel()
	const heldGrandchild = "LEGION-211"
	type parker struct {
		writer    statusWriter
		by, actor string
	}
	const parkingSession = "ses-unrelated-agent"
	managingParent := statusWriter{"the managing parent", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		return doorEvent(t, issue, "session", "ses-current-managing-architect", "managing_parent", status, "status")
	}}
	retitle := statusWriter{"control: a person's retitle", func(t *testing.T, issue record.Issue, status string) intake.DispatchIssue {
		return doorEvent(t, issue, "user", "a-person", "", status, "title")
	}}
	movers := append([]statusWriter{personStatusWriter}, controllerStatusWriters...)
	movers = append(movers, sessionStatusWriter("an agent's session", "ses-"+stopChild+"-implementer"),
		sessionStatusWriter("the parking session", parkingSession), movesThatAreNoPark[0])
	park := func(t *testing.T, by parker, status string) *stopRig {
		t.Helper()
		rig := newStopRig(t, phase.Implementing, "in_progress", false)
		child := stopChild
		seedAt(t, rig.pool, record.Issue{Key: heldGrandchild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: stopRoot, Parent: &child, Project: "LEGION", Title: "held grandchild", Phase: phase.Implementing, Generation: 7,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "V3", LastDispatchSeq: 1}, phase.Implementing)
		rig.claimOf(stopGrandchild, claim.RoleImplementer)
		rig.claimOf(heldGrandchild, claim.RoleImplementer)
		before := doorTraceOf(t, rig.pool, stopGrandchild)
		rig.apply("park", by.writer.move(t, *issueRecord(t, rig.pool, stopChild), status))
		recordTheMove(t, rig.pool, stopChild, status, 2)
		doorStopped(t, rig.pool, stopGrandchild, stopChild, before)
		if got := heldStopOf(t, rig.pool, stopChild); got.by != by.by || got.actor != by.actor {
			t.Errorf("premise: %s after %s's %s is stopped by %q with the actor %q, want %q and %q",
				stopChild, by.writer.name, status, got.by, got.actor, by.by, by.actor)
		}
		if got := heldStopOf(t, rig.pool, heldGrandchild); got.by != stopChild {
			t.Errorf("premise: %s after %s's %s is stopped by %q, want %s", heldGrandchild, by.writer.name, status, got.by, stopChild)
		}
		runAgain(t, rig.pool, stopGrandchild)
		if t.Failed() {
			t.FailNow()
		}
		return rig
	}
	for _, pair := range [][2]string{{"backlog", "icebox"}, {"icebox", "triage"}, {"triage", "backlog"}} {
		from, to := pair[0], pair[1]
		parkers := []parker{
			{personStatusWriter, stopChild, record.StopActorOf("user", "a-person", false)},
			{sessionStatusWriter("a session", parkingSession), stopChild, record.StopActorOf("session", parkingSession, false)},
		}
		if from == "backlog" {
			parkers = append(parkers, parker{writer: managingParent})
		}
		for _, by := range parkers {
			for _, mover := range append(slices.Clone(movers), retitle) {
				status := to
				if mover.name == retitle.name {
					status = from
				}
				t.Run(fmt.Sprintf("%s's %s, then %s to %s", by.writer.name, from, mover.name, status), func(t *testing.T) {
					t.Parallel()
					rig := park(t, by, from)
					before := parkedStandings(t, rig.pool, stopChild, stopRoot, stopChild, stopGrandchild, heldGrandchild)
					rig.apply("carried", mover.move(t, *issueRecord(t, rig.pool, stopChild), status))
					parkedStandingsKept(t, rig.pool, fmt.Sprintf("%s's move of %s from %s to %s", mover.name, stopChild, from, status), stopChild, before)
				})
			}
		}
	}
}

// TestAMoveBetweenParkedStatusesKeepsTheStopOfAVerificationPark holds the verification park to the
// same rule. The controller parks a merged child whose production check runs at backlog, which keeps
// it in verifying, stopped by itself. A move of it to icebox is no new stop. The controller's move
// keeps the child parked in verifying, with no new stop rows. Any other writer's move ends the park
// as before (parked_late_result_test.go), but with the stop the controller's park made. Either way
// the child keeps the stop, actor, stop sequence and stops seen that park recorded, and the root
// keeps its mark, standing and stop rows.
func TestAMoveBetweenParkedStatusesKeepsTheStopOfAVerificationPark(t *testing.T) {
	t.Parallel()
	type mover struct {
		writer statusWriter
		parked bool
	}
	movers := []mover{{writer: personStatusWriter}}
	for _, writer := range controllerStatusWriters {
		movers = append(movers, mover{writer: writer, parked: true})
	}
	for _, writer := range sessionParkWriters {
		movers = append(movers, mover{writer: sessionStatusWriter(writer.name, writer.id)})
	}
	for _, writer := range movesThatAreNoPark {
		movers = append(movers, mover{writer: writer})
	}
	for _, by := range movers {
		t.Run(by.writer.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			before := doorTraceOf(t, rig.pool, waitChild)
			rig.fact(controllerStatusWriters[0].move(t, rig.issue(waitChild), "backlog"))
			doorStopped(t, rig.pool, waitChild, waitChild, before)
			if got := rig.issue(waitChild); !record.VerificationParked(got) || got.Status != "backlog" {
				t.Fatalf("premise: %s after the controller's backlog stands at %s/%s, want it parked in verifying at backlog",
					waitChild, got.Phase, got.Status)
			}
			kept := []string{waitRoot}
			if by.parked {
				kept = append(kept, waitChild)
			}
			standings := parkedStandings(t, rig.pool, waitChild, kept...)
			held := heldStopOf(t, rig.pool, waitChild)
			what := by.writer.name + "'s move of " + waitChild + " from backlog to icebox"
			rig.fact(by.writer.move(t, rig.issue(waitChild), "icebox"))
			parkedStandingsKept(t, rig.pool, what, waitChild, standings)
			if got := heldStopOf(t, rig.pool, waitChild); got != held {
				t.Errorf("the stop of %s after %s = %+v, want the stop the controller's park made, %+v", waitChild, what, got, held)
			}
			if got := rig.issue(waitChild); record.VerificationParked(got) != by.parked {
				t.Errorf("%s after %s stands at %s/%s, parked in verifying %t; want %t", waitChild, what, got.Phase, got.Status,
					record.VerificationParked(got), by.parked)
			}
		})
	}
}

// TestOnlyTheControllersParkOfAVerifyingIssueKeepsItInVerificationStopped is the verificationPark
// door. A merged child whose production check runs moves to backlog or icebox. The controller's
// park, through the daemon's own write or its own session, keeps the child in verifying at the
// park's status, stopped by itself, with a released end of its sessions. A person's or a session's
// park that Dispatch committed holds the child, stopped by itself with a released end of its
// sessions, but out of the workflow rather than parked in verifying. An app's move, and a person's or
// a session's edit that only carries a status its writer did not move, are no park: the child leaves
// the workflow with no mark and is not held in verifying. Each move leaves the root's mark, standing
// and stop rows as they stood.
func TestOnlyTheControllersParkOfAVerifyingIssueKeepsItInVerificationStopped(t *testing.T) {
	t.Parallel()
	outOfVerification := []statusWriter{personStatusWriter}
	for _, writer := range sessionParkWriters {
		outOfVerification = append(outOfVerification, sessionStatusWriter(writer.name, writer.id))
	}
	for _, status := range []string{"backlog", "icebox"} {
		for _, writer := range movesThatAreNoPark {
			t.Run(status+"/no park: "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig := parkedCheckRig(t)
				child := rig.issue(waitChild)
				doorUntouched(t, rig.pool, func() { rig.fact(writer.move(t, child, status)) }, waitRoot)
				if got := rig.issue(waitChild); got.StoppedBy != "" || record.VerificationParked(got) || record.InWorkflow(got) {
					t.Errorf("%s after %s to %s stands at %s/%s, stopped by %q; want it out of the workflow, unmarked and not parked",
						waitChild, writer.name, status, got.Phase, got.Status, got.StoppedBy)
				}
			})
		}
		for _, writer := range outOfVerification {
			t.Run(status+"/holds out of verification: "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig := parkedCheckRig(t)
				child := rig.issue(waitChild)
				before := doorTraceOf(t, rig.pool, waitChild)
				doorUntouched(t, rig.pool, func() { rig.fact(writer.move(t, child, status)) }, waitRoot)
				doorStopped(t, rig.pool, waitChild, waitChild, before)
				if got := rig.issue(waitChild); record.VerificationParked(got) || record.InWorkflow(got) {
					t.Errorf("%s after %s's %s stands at %s/%s; want it out of the workflow, not parked in verifying", waitChild,
						writer.name, status, got.Phase, got.Status)
				}
			})
		}
		for _, writer := range controllerStatusWriters {
			t.Run(status+"/parks in verification: "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig := parkedCheckRig(t)
				child := rig.issue(waitChild)
				before := doorTraceOf(t, rig.pool, waitChild)
				rig.fact(writer.move(t, child, status))
				doorStopped(t, rig.pool, waitChild, waitChild, before)
				if got := rig.issue(waitChild); !record.VerificationParked(got) || got.Status != status {
					t.Errorf("%s after %s's %s stands at %s/%s, want it parked in verifying at %s", waitChild, writer.name, status,
						got.Phase, got.Status, status)
				}
			})
		}
	}
}

// TestAStopOfAnotherProjectWithNoOrAnOlderSourceSequenceChangesNothing is the stopReached door.
// Another project's stop reaches this project's running member. With no source sequence (0 or -1),
// or with an older sequence of the same source than one already applied, the stop is refused: the
// member and its root keep their mark, standing and stop rows. On the same rig, the source's next
// sequence then stops the member, so neither refusal passed because no stop could.
func TestAStopOfAnotherProjectWithNoOrAnOlderSourceSequenceChangesNothing(t *testing.T) {
	t.Parallel()
	t.Run("no source sequence", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		doorUntouched(t, r.pool, func() {
			for _, seq := range []int64{0, -1} {
				if err := r.deliver(seq); err == nil {
					t.Errorf("the stop of %s by %s at source sequence %d applied without an error, want it refused", replayMember, replaySource, seq)
				}
			}
		}, replayMember, xprojRoot)
		before := doorTraceOf(t, r.pool, replayMember)
		r.mustDeliver(3)
		doorStopped(t, r.pool, replayMember, replaySource, before)
	})
	t.Run("an older sequence after a newer one", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(5)
		r.resume()
		doorUntouched(t, r.pool, func() { r.mustDeliver(4) }, replayMember, xprojRoot)
		before := doorTraceOf(t, r.pool, replayMember)
		r.mustDeliver(6)
		doorStopped(t, r.pool, replayMember, replaySource, before)
	})
}

// newDoneMemberRig is newReplayRig with the member parked by its architect: at done here, in backlog,
// which Dispatch shows too, so a stop reaches it (stopReaches) and stopReached takes its done branch,
// ApplyStop without a second leave. fenced, when above zero, is a sequence of replaySource the
// member's stop fence already holds.
func newDoneMemberRig(t *testing.T, fenced int64) *replayRig {
	t.Helper()
	pool := migratedPool(t)
	liveRootOf(t, pool, xprojRoot, 0)
	parent := xprojRoot
	seedAt(t, pool, record.Issue{Key: replayMember, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: xprojRoot, Parent: &parent, Project: "LEGION", Title: replayMember, Phase: phase.Done, Generation: 1,
		Status: "backlog", DispatchStatus: "backlog", Rank: "V", LastDispatchSeq: 7}, phase.Done)
	if got := issueRecord(t, pool, replayMember); got.Phase != phase.Done || got.Status != "backlog" || got.StoppedBy != "" {
		t.Fatalf("premise: %s stands at %s/%s stopped by %q, want it parked at done in backlog with no stop",
			replayMember, got.Phase, got.Status, got.StoppedBy)
	}
	if fenced > 0 {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().ClaimStopSeen(t.Context(), tx, replayMember, replaySource, fenced,
				time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC))
			return err
		})
	}
	r := fencedStopRig(t, pool)
	r.seq = 7
	return r
}

// TestAStopOfAnotherProjectWithNoOrAnOlderSourceSequenceLeavesADoneIssueUnmarked is the done branch
// of the stopReached door (stopReached: ApplyStop). With no source sequence (0 or -1), or with an
// older sequence of the source than its fence holds, the stop is refused before that ApplyStop: the
// member and its root keep their mark, standing and stop rows, and the fence claims nothing. On the
// same rig the source's newer sequence then marks the member where its architect parked it, so
// neither refusal passed because the branch could not apply.
func TestAStopOfAnotherProjectWithNoOrAnOlderSourceSequenceLeavesADoneIssueUnmarked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fenced  int64
		refused []int64
		asked   []stopAnswer
	}{
		{name: "no source sequence", refused: []int64{0, -1}},
		{name: "an older sequence than the fence holds", fenced: 5, refused: []int64{4}, asked: []stopAnswer{{seq: 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDoneMemberRig(t, tc.fenced)
			doorUntouched(t, r.pool, func() {
				for _, seq := range tc.refused {
					if err := r.deliver(seq); (err == nil) == (seq <= 0) {
						t.Errorf("the stop of %s by %s at source sequence %d answered error %v, want an error only for a sequence of zero or less",
							replayMember, replaySource, seq, err)
					}
				}
			}, replayMember, xprojRoot)
			r.fenceAnswered(tc.asked...)
			r.mustDeliver(6)
			if got := issueRecord(t, r.pool, replayMember); got.StoppedBy != replaySource || got.Phase != phase.Done || got.Status != "backlog" {
				t.Errorf("%s after the stop at source sequence 6 stands at %s/%s stopped by %q, want it held by %s at done in backlog",
					replayMember, got.Phase, got.Status, got.StoppedBy, replaySource)
			}
			r.fenceAnswered(append(slices.Clone(tc.asked), stopAnswer{seq: 6, claimed: true})...)
		})
	}
}
