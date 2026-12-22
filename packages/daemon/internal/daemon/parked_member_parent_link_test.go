package daemon

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAParkedTreesMemberAPersonMovesUnderALiveTreeJoinsItWithTheRecordsBeneathIt(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	live, parked, member, child, sibling := r.key(801), r.key(802), r.key(803), r.key(804), r.key(805)
	const artifact = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d85"
	r.board.approve(artifact, 1, 1)
	r.seedRoot(r.rootAt(live, phase.Planning), record.DesignGate{
		Step: record.DesignStepSpec, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: new(1),
	})
	const generation = 4
	for _, row := range []struct {
		key, tree, parent, status string
		at                        phase.Phase
	}{
		{parked, parked, "", "backlog", phase.Done},
		{member, parked, parked, "in_progress", phase.Implementing},
		{child, parked, member, "todo", phase.Admitted},
		{sibling, parked, parked, "backlog", phase.Done},
	} {
		issue := r.rootAt(row.key, row.at)
		issue.Tree, issue.Parent, issue.Generation = row.tree, record.ParentOf(row.parent), generation
		issue.Status, issue.DispatchStatus, issue.HandedOver = row.status, row.status, row.key == parked
		r.board.place(row.key, issue.Status, row.parent, issue.HandedOver)
		putOutboxIssue(t, r.st.Pool(), r.records, issue)
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	r.seed("the member's original plan and finished attempt", func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: member, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "member-plan", GivenBy: "owner", GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: member, Generation: generation, Task: "build", PlanVersion: 1,
			BlockText: "Build the widget", State: record.TaskRunning, Place: place}
		step := record.PlanStep{Issue: member, Generation: generation, Task: task.Task, Position: 1,
			Role: "implementer", Type: "implementation", Agent: "implementer"}
		if err := seedRunningPlan(ctx, tx, r.records, v, []record.PlanTask{task}, []record.PlanStep{step},
			map[string]record.RunEntry{task.Task: {Entry: 1}}, nil); err != nil {
			return err
		}
		runs, err := r.records.OpenRuns(ctx, tx, []string{member})
		if err != nil {
			return err
		}
		if len(runs) != 1 {
			return fmt.Errorf("seeded %d open attempts, want 1", len(runs))
		}
		_, _, err = r.records.EndRun(ctx, tx, runs[0].Ref, "1111111111111111111111111111111111111111")
		return err
	})
	type history struct {
		plan *record.StoredPlan
		runs []record.Run
	}
	readHistory := func() (got history) {
		t.Helper()
		r.seed("a read of the member's plan and attempts", func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got.plan, err = r.records.Plan(ctx, tx, member, generation)
			if err != nil {
				return err
			}
			got.runs, err = r.records.Runs(ctx, tx, []string{member})
			return err
		})
		return got
	}
	r.boot()
	before := readHistory()
	if before.plan == nil || len(before.plan.Tasks) != 1 || before.plan.Tasks[0].Branch == "" ||
		!slices.ContainsFunc(before.runs, func(run record.Run) bool {
			return run.EndCommit == "1111111111111111111111111111111111111111" && run.Branch == before.plan.Tasks[0].Branch
		}) {
		t.Fatalf("fixture has no original branch or finished attempt: %+v", before)
	}
	recordOutboxWrites(t, r.st.Pool())
	move := parentLinkEvent(r, member, live, "in_progress", "user", "operator")
	r.store(move)
	r.handled(r.publish(move))
	r.waitProcessed(move.ID)

	for _, want := range []struct {
		key, tree, parent, shown string
		at                       phase.Phase
	}{
		{member, live, live, "in_progress", phase.Implementing},
		{child, live, member, "todo", phase.Admitted},
		{sibling, parked, parked, "backlog", phase.Done},
	} {
		got := r.recorded(want.key)
		if got.Tree != want.tree || got.Parent == nil || *got.Parent != want.parent {
			t.Fatalf("%s after the committed parent link: tree %s, parent %v; want tree %s, parent %s", want.key, got.Tree, got.Parent, want.tree, want.parent)
		}
		if got.Generation != generation || got.Phase != want.at || got.Status != "backlog" || got.DispatchStatus != want.shown || got.Repo != liveRepo {
			t.Fatalf("%s did not retain its parked generation and repository: %+v", want.key, got)
		}
	}
	if got := readHistory(); !reflect.DeepEqual(got, before) {
		t.Fatalf("the member's plan or attempts changed after placement: before %+v; after %+v", before, got)
	}
	// The outbox deletes a row once run, so the rows the move queued are read from what it wrote
	// (recordOutboxWrites), and what ran from the runtime calls and Dispatch writes. The suspends of
	// the roles the member's old tree ran are the move's own, and no launch.
	rows, err := r.st.Pool().Query(t.Context(), `select issue || ' ' || kind || ' ' || payload::text from outbox_written
		where issue = any($1) and (kind = $2 and payload->>'op' = 'start' or kind = $3) order by id`,
		[]string{member, child}, string(record.OutboxKindSupervise), string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatalf("read the outbox rows the parent link queued: %v", err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 0 {
		t.Fatalf("a parent link alone queued launches or status writes of the moved work: %v", queued)
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && (call.Spec.Issue == member || call.Spec.Issue == child) {
			t.Fatalf("a parent link alone launched %s: %+v", call.Spec.Issue, call)
		}
	}
	for _, write := range r.board.writes() {
		if (write.Issue == member || write.Issue == child) && write.Status != "" {
			t.Fatalf("the daemon wrote a status to move parked work: %+v", write)
		}
	}
	r.handled(r.publish(move))
	if notice := placementNotice(t, r, live, member); !strings.Contains(notice, "operator moved it") {
		t.Fatalf("the new parent's architect was not told this was a person's move: %s", notice)
	}
}

// The placement notice tells the new parent's architect who moved the member.
// A session's request asks the architect to decide on paused work. A person's move
// through a person-scoped token is still a person's. A catch-up after a lost event
// names no mover.
func TestParkedMemberPlacementRecognizesASessionAndCatchesUpAfterRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want, then string
		byPerson, missed bool
	}{
		{name: "session request", want: "Session architect-session requested the move", then: "Decide whether to resume"},
		{name: "person through a person-scoped token", want: "A person moved it through session architect-session",
			then: "Set paused issues to todo separately", byPerson: true},
		{name: "lost stream delivery", want: "Dispatch did not identify the mover", then: "Decide whether to resume", missed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBusRig(t)
			live, parked, member := r.key(811), r.key(812), r.key(813)
			r.seedRoot(r.rootAt(live, phase.Planning))
			for _, key := range []string{parked, member} {
				issue := r.rootAt(key, phase.Done)
				issue.Status, issue.DispatchStatus = "backlog", "backlog"
				parent := ""
				if key == member {
					parent = parked
					issue.Tree, issue.Parent, issue.HandedOver = parked, record.ParentOf(parked), false
				}
				r.board.place(key, "backlog", parent, issue.HandedOver)
				putOutboxIssue(t, r.st.Pool(), r.records, issue)
			}
			recordOutboxWrites(t, r.st.Pool())
			r.boot()
			if tc.missed {
				r.restart(func() {
					r.board.listing()
					r.board.retainIssueUpdate(member, 2, "backlog", live, false, "parent")
				})
			} else {
				move := parentLinkEvent(r, member, live, "backlog", "session", "architect-session")
				if tc.byPerson {
					move = move.with(map[string]any{"by_person": true})
				}
				r.store(move)
				r.handled(r.publish(move))
				r.waitProcessed(move.ID)
			}
			if got := r.recorded(member); got.Tree != live || got.Generation != 1 || got.Status != "backlog" {
				t.Fatalf("the parent link left %s at %+v, want it parked in %s at its original generation", member, got, live)
			}
			if notice := placementNotice(t, r, live, member); !strings.Contains(notice, tc.want) || !strings.Contains(notice, tc.then) {
				t.Fatalf("the new parent's architect did not receive the %s notice: %s", tc.name, notice)
			}
		})
	}
}

func parentLinkEvent(r *busRig, member, parent, status, kind, actor string) busEvent {
	r.board.place(member, status, parent, false)
	return r.event(member, "issue.updated", 2, map[string]any{"kind": kind, "id": actor}, map[string]any{
		"key": member, "title": member, "status": status, "parent": parent, "rank": "A1", "last_seq": 2,
		"labels": []string{}, "resolved_repo": liveRepo, "changed": []string{"parent"}, "external_links": []any{},
	})
}

func placementNotice(t *testing.T, r *busRig, parent, member string) string {
	t.Helper()
	var architect, controller, total int
	var reason string
	if err := r.st.Pool().QueryRow(t.Context(), `select
		count(*) filter (where issue = $1 and kind = 'notice' and payload->>'role' = 'architect'),
		count(*) filter (where kind = 'controller_notice'),
		count(*), coalesce(max(payload->>'reason'), '')
		from outbox_written where payload->>'kind' = $2`,
		parent, string(record.TreeMemberMovedNotice)).Scan(&architect, &controller, &total, &reason); err != nil {
		t.Fatalf("read the placement notice of %s: %v", member, err)
	}
	if architect != 1 || controller != 0 || total != 1 || !strings.Contains(reason, member) {
		t.Fatalf("placement of %s: %d notices to the architect of %s, %d to the controller, %d total; want 1, 0, 1 with the member named: %q",
			member, architect, parent, controller, total, reason)
	}
	return reason
}
