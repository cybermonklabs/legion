package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	stopRoot       = "LEGION-208"
	stopChild      = "LEGION-209"
	stopGrandchild = "LEGION-210"
)

type stopRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	apply  func(id string, fact intake.Fact) intake.Result
}

func newStopRig(t *testing.T, grandchildAt phase.Phase, grandchildStatus string, childLabelled bool) *stopRig {
	t.Helper()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 4, 4, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Linger: time.Hour,
		Clock: func() time.Time { return now }}, nil, testCore)
	root, child := stopRoot, stopChild
	seedAt(t, pool, record.Issue{Key: stopRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: stopRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: stopChild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: stopRoot, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 7,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V1", LastDispatchSeq: 1, HandedOver: childLabelled}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: stopGrandchild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: stopRoot, Parent: &child, Project: "LEGION", Title: "grandchild", Phase: grandchildAt, Generation: 7,
		Status: grandchildStatus, DispatchStatus: grandchildStatus, Rank: "V2", LastDispatchSeq: 1}, grandchildAt)
	seedTreeLifecycle(t, pool, stopRoot)
	return &stopRig{t: t, pool: pool, engine: engine, apply: applyFacts(t, pool, engine)}
}

func (r *stopRig) claimOf(issue string, role claim.Role) string {
	r.t.Helper()
	token := treeRoleToken(r.t, issue, role)
	session := "ses-" + issue + "-" + string(role)
	if _, err := r.pool.Exec(r.t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, $4, 7, $5, $6, $7, 0, 0, 0, 0)`,
		string(token), stopRoot, issue, string(role), session, "/sessions/"+session+".jsonl", string(supervise.StateWorking)); err != nil {
		r.t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
	return token
}

func (r *stopRig) move(id, key, status, parent string, labelled bool, seq int64) {
	r.t.Helper()
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	r.apply(id, intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: seq, Type: kind, Status: status, Title: key,
		Parent: parent, Rank: "U", HandedOver: labelled, PersonActor: "smoke", StatusChanged: status != record.DoneStatus})
	recordTheStatusAMoveShows(r.t, r.pool, key, status)
}

func (r *stopRig) wantStopped(key, why string) {
	r.t.Helper()
	if got := issueRecord(r.t, r.pool, key); record.InWorkflow(*got) {
		r.t.Fatalf("%s stands at %s with status %s, in the workflow: %s", key, got.Phase, got.Status, why)
	}
}

func (r *stopRig) wantNoHandOver(key, why string) {
	r.t.Helper()
	if fences := handoverFences(r.t, r.pool); slices.Contains(fences, key) {
		r.t.Fatalf("the hand-over fences after the linger's end are %v, want none for %s: %s", fences, key, why)
	}
}

func TestRootStopRecordsTheReleaseRowOfEachClaimItHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, person string
		labelled, holds      bool
	}{
		{"person moves the root to backlog", "backlog", "smoke", true, true},
		{"person removes the root label", "in_progress", "smoke", false, true},
		{"unattributed park releases without holding", "backlog", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStopRig(t, phase.Implementing, "in_progress", true)
			for _, issue := range []string{stopRoot, stopChild, stopGrandchild} {
				rig.claimOf(issue, claim.RoleImplementer)
			}
			rig.apply("root-move", intake.DispatchIssue{Key: stopRoot, ResolvedRepo: "sjawhar/legion",
				Seq: 2, Type: "issue.updated", Status: tc.status, Title: "root", Rank: "U",
				HandedOver: tc.labelled, PersonActor: tc.person, StatusChanged: tc.status == "backlog",
				TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 2}})

			for _, issue := range []string{stopRoot, stopChild, stopGrandchild} {
				var stop, saved int64
				if err := rig.pool.QueryRow(t.Context(), `select o.id, c.stopped_start_row
					from outbox o join claims c on c.issue = o.issue and c.role = o.payload->>'role'
					where o.issue = $1 and o.kind = 'supervise' and o.payload->>'op' = 'end_session'
						and o.payload->>'release' = 'true' and c.role = 'implementer'`, issue).Scan(&stop, &saved); err != nil {
					t.Fatalf("read the claim and its queued release for %s: %v", issue, err)
				}
				want := int64(0)
				if tc.holds {
					want = stop
				}
				if saved != want {
					t.Errorf("%s saved stop row = %d, want %d (queued release row %d)", issue, saved, want, stop)
				}
			}
		})
	}
}

func TestOnlyAPersonsOrTheControllersParkHoldsTheMembersBeneathIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		names func(fact *intake.DispatchIssue)
		holds bool
	}{
		{name: "a person's backlog of the root", holds: true,
			names: func(fact *intake.DispatchIssue) { fact.PersonActor = "smoke" }},
		{name: "the project's controller's backlog of the root", holds: true,
			names: func(fact *intake.DispatchIssue) {
				fact.DaemonActor, fact.StatusMoveSeq, fact.Requester = true, fact.Seq, claim.RoleController
			}},
		{name: "a park Dispatch names no such writer for", names: func(*intake.DispatchIssue) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStopRig(t, phase.Implementing, "in_progress", true)
			rig.claimOf(stopChild, claim.RoleImplementer)
			fact := intake.DispatchIssue{Key: stopRoot, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
				Status: "backlog", Title: "root", Rank: "U", HandedOver: true, StatusChanged: true,
				TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 2}}
			tc.names(&fact)
			rig.apply("root-backlog", fact)
			recordTheStatusAMoveShows(t, rig.pool, stopRoot, "backlog")

			got := issueRecord(t, rig.pool, stopChild)
			if tc.holds && (got.StoppedBy != stopRoot || record.InWorkflow(*got)) {
				t.Fatalf("%s after the park = stopped by %q at %s with status %s; want %s's stop holding it out of the workflow",
					stopChild, got.StoppedBy, got.Phase, got.Status, stopRoot)
			}
			if !tc.holds && (got.StoppedBy != "" || !record.InWorkflow(*got)) {
				t.Fatalf("%s after a park no person or controller wrote = stopped by %q at %s with status %s; want its run kept for the root's return",
					stopChild, got.StoppedBy, got.Phase, got.Status)
			}
			var released bool
			for _, end := range superviseRowsOf(t, rig.pool, stopChild, "end_session") {
				released = released || end.Role == claim.RoleImplementer && end.Release
			}
			if !released {
				t.Fatalf("the ends of %s after the park = %+v, want its implementer's process released whoever wrote the park",
					stopChild, superviseRowsOf(t, rig.pool, stopChild, "end_session"))
			}
		})
	}
}

func TestARootThatLeavesEndsNoAgentOfAMemberThatHadClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, person string
		labelled             bool
	}{
		{"a person closes the root", record.DoneStatus, "smoke", true},
		{"a person moves the root to backlog", "backlog", "smoke", true},
		{"a park that names no person", "backlog", "", true},
		{"a person removes the root's label", "in_progress", "smoke", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStopRig(t, phase.Done, record.DoneStatus, true)
			rig.claimOf(stopChild, claim.RoleImplementer)
			rig.claimOf(stopGrandchild, claim.RoleRetro)
			kind := "issue.updated"
			if tc.status == record.DoneStatus {
				kind = "issue.closed"
			}
			rig.apply("root-leaves", intake.DispatchIssue{Key: stopRoot, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: kind,
				Status: tc.status, Title: "root", Rank: "U", HandedOver: tc.labelled, PersonActor: tc.person, StatusChanged: tc.labelled,
				TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 2}})
			if root := issueRecord(t, rig.pool, stopRoot); !root.Lingers() {
				t.Fatalf("premise: the root that left does not linger: %+v", root)
			}
			for issue, want := range map[string]bool{stopChild: true, stopGrandchild: false} {
				ends := supervisesSince(t, rig.pool, issue, 0)
				if suspensions := issueSuspensions(t, rig.pool, issue); (len(ends) != 0) != want || (len(suspensions) != 0) != want {
					t.Errorf("the root's leave queued %d ends of agents and %d suspensions for %s, want some: %t", len(ends), len(suspensions), issue, want)
				}
			}
		})
	}
}

func TestAMemberAStopLeftIsNotHandedOverAtADoneRootsLingerEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
		order  []string
	}{
		{name: "a grandchild at work, its parent's backlog before the root's done", at: phase.Implementing, status: "in_progress",
			order: []string{"child-backlog", "root-done"}},
		{name: "a grandchild at work, the root's done before its parent's backlog", at: phase.Implementing, status: "in_progress",
			order: []string{"root-done", "child-backlog"}},
		{name: "a grandchild that waits at admitted, its parent's backlog before the root's done", at: phase.Admitted, status: "todo",
			order: []string{"child-backlog", "root-done"}},
		{name: "a grandchild that waits at admitted, the root's done before its parent's backlog", at: phase.Admitted, status: "todo",
			order: []string{"root-done", "child-backlog"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStopRig(t, tc.at, tc.status, false)
			for _, step := range tc.order {
				switch step {
				case "child-backlog":
					rig.move("child-backlog", stopChild, "backlog", stopRoot, false, 3)
					rig.wantStopped(stopGrandchild, "its parent's backlog stops it, the fixture's own premise")
				case "root-done":
					rig.move("root-done", stopRoot, record.DoneStatus, "", true, 2)
				}
			}
			rig.apply("linger", intake.LingerExpired{Issue: stopRoot, Generation: 7})
			rig.wantNoHandOver(stopGrandchild, "its parent's stop left it, and only its own todo runs it again")
			rig.wantNoHandOver(stopChild, "the person's backlog of it holds")
		})
	}
	t.Run("control: a member still at work when the root closes done is handed over", func(t *testing.T) {
		t.Parallel()
		rig := newStopRig(t, phase.Implementing, "in_progress", false)
		rig.move("root-done", stopRoot, record.DoneStatus, "", true, 2)
		rig.apply("linger", intake.LingerExpired{Issue: stopRoot, Generation: 7})
		if fences := handoverFences(t, rig.pool); !slices.Contains(fences, stopChild) {
			t.Fatalf("the hand-over fences after the linger's end are %v, want %s, which a done close keeps running", fences, stopChild)
		}
	})
}

func TestAStopOfARootClosedDoneStopsTheMembersStillRunning(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"a person's backlog", "the removal of its legion label"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			rig := newStopRig(t, phase.Implementing, "in_progress", false)
			rig.claimOf(stopChild, claim.RoleImplementer)
			rig.move("root-done", stopRoot, record.DoneStatus, "", true, 2)
			if got := issueRecord(t, rig.pool, stopChild); !record.InWorkflow(*got) {
				t.Fatalf("premise: the root's done close stopped %s, want it kept running", stopChild)
			}
			if stop == "a person's backlog" {
				rig.move("root-backlog", stopRoot, "backlog", "", true, 3)
			} else {
				rig.apply("root-unlabelled", intake.DispatchIssue{Key: stopRoot, ResolvedRepo: "sjawhar/legion", Seq: 3, Type: "issue.updated",
					Status: record.DoneStatus, Title: "root", Rank: "U", PersonActor: "smoke"})
			}
			rig.wantStopped(stopChild, stop+" of the root stops each open member")
			var released bool
			for _, end := range superviseRowsOf(t, rig.pool, stopChild, "end_session") {
				released = released || end.Role == claim.RoleImplementer && end.CutsTurn && end.Release
			}
			if !released {
				t.Fatalf("the ends of %s after %s of the root = %+v, want its implementer's end with a cut turn and release", stopChild, stop,
					superviseRowsOf(t, rig.pool, stopChild, "end_session"))
			}
			rig.apply("linger", intake.LingerExpired{Issue: stopRoot, Generation: 7})
			rig.wantNoHandOver(stopChild, "the root's stop left it")
		})
	}
}

func TestALabelRemovalNamesNoStatusThePersonDidNotSet(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, phase.Implementing, "in_progress", true)
	rig.claimOf(stopChild, claim.RoleImplementer)
	rig.claimOf(stopGrandchild, claim.RoleImplementer)
	rig.apply("child-unlabelled", intake.DispatchIssue{Key: stopChild, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: "child", Parent: stopRoot, Rank: "V1", PersonActor: "smoke"})
	rig.wantStopped(stopChild, "the removal of its legion label stops it")
	var said []string
	for _, notice := range noticesOf(t, rig.pool, stopChild, "child-status") {
		said = append(said, notice.Reason)
	}
	for _, key := range []string{stopChild, stopGrandchild} {
		for _, end := range superviseRowsOf(t, rig.pool, key, "end_session") {
			said = append(said, end.Reason)
		}
	}
	if len(said) < 3 {
		t.Fatalf("the label removal said %q, want the child's status notice and an end of each issue's implementer", said)
	}
	for _, words := range said {
		if strings.Contains(words, stopChild+" is ") {
			t.Errorf("the label removal said %q, want it to name no status the person did not set", words)
		}
	}
}

func TestOnlyAnAttributedControllerLabelRemovalStopsTheTree(t *testing.T) {
	t.Parallel()
	for _, attributed := range []bool{false, true} {
		t.Run(fmt.Sprintf("attributed=%t", attributed), func(t *testing.T) {
			rig := newStopRig(t, phase.Implementing, "in_progress", false)
			role := ""
			if attributed {
				role = "controller"
			}
			raw := fmt.Appendf(nil, `{"id":1,"seq":2,"issue_key":%q,"type":"issue.updated","notify":true,
				"actor":{"kind":"session","id":"ses-controller"},
				"payload":{"key":%q,"title":"root","status":"in_progress","rank":"U","changed":["labels"],
				"labels":[],"resolved_repo":"sjawhar/legion","status_role":%q}}`, stopRoot, stopRoot, role)
			fact, _, err := intake.DecodeDispatchEvent("LEGION", stopRoot, raw)
			if err != nil {
				t.Fatal(err)
			}
			gotFact := fact.(intake.DispatchIssue)
			if gotFact.ActorSession != "ses-controller" || gotFact.DaemonActor || gotFact.StatusChanged {
				t.Fatalf("label-only patch decoded with status authority or lost the writer: %+v", gotFact)
			}
			gotFact.TaskRootHistory = &intake.TaskRootHistoryRead{After: 1, Through: 2}
			rig.apply("patch", gotFact)
			want := ""
			if attributed {
				want = stopRoot
			}
			if got := issueRecord(t, rig.pool, stopChild); got.StoppedBy != want {
				t.Fatalf("after controller label PATCH, child stopped by %q, want %q", got.StoppedBy, want)
			}
		})
	}
}

func TestARootReleasedForWantOfASlotStopsNoMember(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, phase.Implementing, "in_progress", false)
	root := issueRecord(t, rig.pool, stopRoot)
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.LeaveUnslotted(ctx, tx, *root)
	})
	for _, key := range []string{stopChild, stopGrandchild} {
		got := issueRecord(t, rig.pool, key)
		if got.StoppedBy != "" || got.Phase == phase.Done {
			t.Errorf("%s after its labelled root lost its slot stands at %s, stopped by %q; want its run kept for the root's return: capacity is no stop",
				key, got.Phase, got.StoppedBy)
		}
		for _, end := range superviseRowsOf(t, rig.pool, key, "end_session") {
			if end.Release {
				t.Errorf("the end of %s's %s after the root lost its slot asks for a release, want a plain stop", key, end.Role)
			}
		}
	}
}

func TestANonRootStopHoldsAnOpenMemberWaitingAtDone(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run(status, func(t *testing.T) {
			rig := newStopRig(t, phase.Implementing, "todo", false)
			onStored(t, rig.pool, rig.engine, stopGrandchild, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return rig.engine.leave(ctx, tx, issue, "backlog", "Legion's admission")
			})
			if got := issueRecord(t, rig.pool, stopGrandchild); got.Phase != phase.Done || got.Status != "todo" || got.StoppedBy != "" {
				t.Fatalf("the internal park left %s at %s/%s, stopped by %q; want done/todo with no stop", got.Key, got.Phase, got.Status, got.StoppedBy)
			}
			rig.move("child-stop", stopChild, status, stopRoot, false, 2)
			rig.move("root-done", stopRoot, record.DoneStatus, "", true, 2)
			rig.apply("expire", intake.LingerExpired{Issue: stopRoot, Generation: 7})
			rig.wantNoHandOver(stopGrandchild, "its parent's stop holds it until its own todo move")
			for _, key := range []string{stopChild, stopGrandchild} {
				if got := issueRecord(t, rig.pool, key); got.StoppedBy != stopChild {
					t.Errorf("%s stopped by %q, want %s", key, got.StoppedBy, stopChild)
				}
			}
		})
	}
}

// A step start can close while the issue's flow run stays open, so this reads flow_runs itself: a
// stop that names a non-root issue ends that issue's flow run, and leaves its root's run open.
func TestANamedNonRootStopEndsTheIssuesFlowRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop intake.Fact
	}{
		{name: "a person's backlog", stop: intake.DispatchIssue{Key: stopChild, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
			Status: "backlog", Title: "child", Parent: stopRoot, Rank: "V1", HandedOver: true, PersonActor: "smoke", StatusChanged: true}},
		{name: "a person's removal of its legion label", stop: intake.DispatchIssue{Key: stopChild, ResolvedRepo: "sjawhar/legion", Seq: 2,
			Type: "issue.updated", Status: "in_progress", Title: "child", Parent: stopRoot, Rank: "V1", PersonActor: "smoke"}},
		{name: "a stop from another project", stop: intake.StopReached{Issue: stopChild, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStopRig(t, phase.Implementing, "in_progress", true)
			runs := map[string]int64{}
			for _, key := range []string{stopRoot, stopChild} {
				var id int64
				if err := rig.pool.QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
					values ('LEGION', $1, now() - interval '1 hour', 'admission') returning id`, key).Scan(&id); err != nil {
					t.Fatalf("seed the open flow run of %s: %v", key, err)
				}
				runs[key] = id
			}
			rig.apply("child-stop", tc.stop)
			if got := issueRecord(t, rig.pool, stopChild); got.StoppedBy == "" || record.InWorkflow(*got) {
				t.Fatalf("premise: %s after %s = stopped by %q at %s with status %s; want it stopped out of the workflow",
					stopChild, tc.name, got.StoppedBy, got.Phase, got.Status)
			}
			ended := func(key string) bool {
				t.Helper()
				var ended bool
				if err := rig.pool.QueryRow(t.Context(), `select ended_at is not null from flow_runs where id = $1`, runs[key]).Scan(&ended); err != nil {
					t.Fatalf("read the flow run of %s: %v", key, err)
				}
				return ended
			}
			if !ended(stopChild) {
				t.Errorf("the flow run of %s after %s is open, want it ended with the issue's leave", stopChild, tc.name)
			}
			if ended(stopRoot) {
				t.Errorf("the flow run of %s after %s of its child is ended, want it open: the stop named the child", stopRoot, tc.name)
			}
		})
	}
}
