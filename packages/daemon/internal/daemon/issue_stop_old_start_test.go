package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start queued before a stop must take no work after the resume: the row was built for the run
// the stop ended, and the issue's own todo opens a new one.
func TestAStartQueuedBeforeAStopTakesNoWorkAfterTheResume(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.personMoves("release", childAt("todo", 5), doorRootArchitect)
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's release queued %d starts of its architect, want the one first start this test holds", starts)
	}
	var held record.OutboxRow
	if err := rig.pool.QueryRow(rig.ctx, `select id, kind, issue, payload from outbox where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect'`, doorChild).
		Scan(&held.ID, &held.Kind, &held.Issue, &held.Payload); err != nil {
		t.Fatalf("read the child's first architect start before its stop: %v", err)
	}
	stopTheRootForOldStart(rig)
	resumeTheRootForOldStart(rig)
	called := len(rig.rt.Calls())
	if err := rig.runner.execute(rig.ctx, held); err != nil && !stopEnded(err) {
		t.Fatalf("the first start held from before the stop, run after the root's resume and before the child's own todo = %v, want it finished without acting", err)
	}
	if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
		t.Fatalf("the start queued before the stop launched the child's architect %+v after the root's resume, before the child's own todo, want no launch while the root's stop holds the child",
			launches)
	}
	setTheChildToTodo(rig)
	todo := childsOwnTodo(rig)

	called = len(rig.rt.Calls())
	if err := rig.runner.execute(rig.ctx, held); err != nil {
		t.Fatalf("the first start held from before the stop = %v, want it finished without acting", err)
	}
	if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
		t.Fatalf("the start queued before the stop launched the child's architect %+v after the resume, want it to take no work", launches)
	}
	if err := rig.runner.runRow(rig.ctx, held); err != nil {
		t.Fatalf("drain the first start row %d: %v", held.ID, err)
	}
	var left bool
	if err := rig.pool.QueryRow(rig.ctx, `select exists (select 1 from outbox where id = $1)`, held.ID).Scan(&left); err != nil || left {
		t.Fatalf("the first start row %d remains after draining: %t, error %v; want it finished", held.ID, left, err)
	}
	got := readIssue(t, rig.pool, doorChild)
	if got.Phase == phase.Done || got.Generation != 2 {
		t.Fatalf("the child after its own todo stands at %s, generation %d, want it re-entered at generation 2", got.Phase, got.Generation)
	}
	if got.ReadmittedSeq != todo || got.ReadmittedGeneration != got.Generation {
		t.Fatalf("the child after its own todo at %d is re-admitted in generation %d at %d, want generation %d re-admitted on that todo",
			todo, got.ReadmittedGeneration, got.ReadmittedSeq, got.Generation)
	}
	rig.drain()
	if launches := launchesSince(rig.rt, token, called); len(launches) != 1 || launches[0].Method != "Spawn" {
		t.Fatalf("the child's own todo launched its architect %+v, want one spawn for the generation its todo opened", launches)
	}
	if starts := rig.architectStarts(doorChild); starts != 0 {
		t.Fatalf("the child's own todo left %d starts of its architect queued after its launch, want none", starts)
	}
}

func childsOwnTodo(rig *childArchitectRig) int64 {
	rig.t.Helper()
	var todo int64
	for _, event := range rig.board.decoded(doorChild) {
		if event.Type == "issue.updated" && event.Payload.Status == "todo" && event.Actor.Kind == "user" && event.Actor.ID == "smoke" {
			todo = max(todo, event.Seq)
		}
	}
	if todo == 0 {
		rig.t.Fatalf("Dispatch holds no todo of %s by its person: %+v", doorChild, rig.board.decoded(doorChild))
	}
	return todo
}

// The retry half of the same case. Here the claim keeps its session through the stop, so the held
// start is a retry of a live claim rather than a first start, and it reaches the runtime by Resume
// rather than Spawn.
func TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fenced bool
	}{
		{name: "the stop's fence kept", fenced: true},
		{name: "control: the stop's fence removed", fenced: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			token := mustClaimToken(t, doorChild, claim.RoleArchitect)
			rig.personMoves("release", childAt("todo", 5), doorRootArchitect)
			rig.drain()
			rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
			held, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: 1, Task: "Continue the design."}, time.Now())
			if err != nil {
				t.Fatalf("build the start the child's architect is owed before the stop: %v", err)
			}

			stopTheRootForOldStart(rig)
			rig.drain()
			if got := rig.machine(doorChild, claim.RoleArchitect).Claim(); got.State != supervise.StateQueued || got.Session != "ses-child-architect" {
				t.Fatalf("the child's architect after the stop = %s with session %q, want it queued with its session kept, so a start of it is a retry: the case's premise",
					got.State, got.Session)
			}
			resumeTheRootForOldStart(rig)
			setTheChildToTodo(rig)

			if tc.fenced {
				called := len(rig.rt.Calls())
				if err := rig.runner.execute(rig.ctx, held); err != nil {
					t.Fatalf("the start held from before the stop = %v, want it finished without acting", err)
				}
				if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
					t.Fatalf("the start held from before the stop retried the child's architect %+v after the resume, want no launch", launches)
				}
				if got := rig.machine(doorChild, claim.RoleArchitect).Claim(); got.State != supervise.StateQueued {
					t.Fatalf("the child's architect after the held start = %s, want it still queued", got.State)
				}
			}

			var fence int64
			if err := rig.pool.QueryRow(rig.ctx, `select stopped_start_row from claims where token = $1`, string(token)).Scan(&fence); err != nil || fence <= 0 {
				t.Fatalf("the fence of the child's architect after the stop = %d, %v; want the stop's release row", fence, err)
			}
			if !tc.fenced {
				if _, err := rig.pool.Exec(rig.ctx, `update claims set stopped_start_row = 0 where token = $1`, string(token)); err != nil {
					t.Fatalf("remove the fence: %v", err)
				}
			}
			current := readIssue(t, rig.pool, doorChild).GenerationOf("start", claim.RoleArchitect)
			below, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: current, Task: "Continue the design."}, time.Now())
			if err != nil {
				t.Fatalf("build a start of the current generation: %v", err)
			}
			below.ID = fence - 1
			called := len(rig.rt.Calls())
			if err := rig.runner.execute(rig.ctx, below); err != nil && !stopEnded(err) {
				t.Fatalf("the start of generation %d at row %d, just below the fence %d = %v, want it finished", current, below.ID, fence, err)
			}
			if launched := len(launchesSince(rig.rt, token, called)) != 0; launched == tc.fenced {
				t.Fatalf("the start of generation %d at row %d, below the fence %d, launched the child's architect: %t; want %t",
					current, below.ID, fence, launched, !tc.fenced)
			}
		})
	}
}

// Dispatch numbers the root's moves after every event on its log, the child.status events of its
// child's moves among them, so the root's stop and resume take the next revision the board holds.
func stopTheRootForOldStart(rig *childArchitectRig) {
	rig.t.Helper()
	seq := rig.board.revision(doorRoot) + 1
	rig.apply("root-stopped", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
		Status: "backlog", HandedOver: true, Title: "root", Rank: "U", PersonActor: "smoke", StatusChanged: true, StatusMoveSeq: seq})
	for _, key := range []string{doorRoot, doorChild} {
		if got := readIssue(rig.t, rig.pool, key); got.StoppedBy != doorRoot || got.Phase != phase.Done {
			rig.t.Fatalf("a person's root backlog left %s at %s, stopped by %q; want done, stopped by %s", key, got.Phase, got.StoppedBy, doorRoot)
		}
	}
	wantTheChildsHoldAtTheNotice(rig, seq)
}

// wantTheChildsHoldAtTheNotice fails unless the daemon has recorded the child's hold at the revision
// of the notice of the root's stop that Dispatch wrote on the child's own log. The notice names the
// root's stop at rootStop (by_seq), a revision apart from the notice's own, so a hold recorded at
// by_seq fails here too. The board holds the notice even when the daemon never takes it, so only the
// daemon's record shows that the notice was delivered.
func wantTheChildsHoldAtTheNotice(rig *childArchitectRig, rootStop int64) {
	rig.t.Helper()
	var notice *childArchitectBoardEvent
	for _, stored := range rig.board.decoded(doorChild) {
		if stored.Type == intake.StopReachedEventType {
			notice = &stored
		}
	}
	if notice == nil || notice.Payload.By != doorRoot || notice.Payload.BySeq != rootStop {
		rig.t.Fatalf("premise: the child's log holds the notice %+v, want one naming %s's stop at revision %d", notice, doorRoot, rootStop)
	}
	if notice.Seq == rootStop {
		rig.t.Fatalf("premise: the notice on the child's log is at revision %d, the revision of the root's stop it names; want them apart", notice.Seq)
	}
	got := readIssue(rig.t, rig.pool, doorChild)
	if got == nil {
		rig.t.Fatalf("the daemon holds no record of %s after the notice of %s's stop at %d", doorChild, doorRoot, rootStop)
	}
	if got.StopSeq != notice.Seq {
		rig.t.Fatalf("the daemon holds the child at stop revision %d, want %d, the revision of the notice of %s's stop at %d",
			got.StopSeq, notice.Seq, doorRoot, rootStop)
	}
}

func resumeTheRootForOldStart(rig *childArchitectRig) {
	rig.t.Helper()
	seq := rig.board.revision(doorRoot) + 1
	rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
		Status: "todo", HandedOver: true, Title: "root", Rank: "U", PersonActor: "smoke", StatusChanged: true, StatusMoveSeq: seq})
	if got := readIssue(rig.t, rig.pool, doorRoot); got.StoppedBy != "" {
		rig.t.Fatalf("the root after its person's todo is stopped by %q, want the stop cleared", got.StoppedBy)
	}
	if got := readIssue(rig.t, rig.pool, doorChild); got.StoppedBy != doorRoot || got.Phase != phase.Done {
		rig.t.Fatalf("the root's resume left its child at %s, stopped by %q; want done, stopped by %s", got.Phase, got.StoppedBy, doorRoot)
	}
}

func setTheChildToTodo(rig *childArchitectRig) {
	rig.t.Helper()
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	child := readIssue(rig.t, rig.pool, doorChild)
	// The child's last revision in Dispatch counts the notice of the root's stop that Dispatch wrote
	// on the child's own log, which moves no recorded revision of the child.
	seq := rig.board.revision(doorChild)
	if child.DispatchStatus == "todo" {
		seq++
		rig.apply("child-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, PersonActor: person.ID, StatusChanged: true, StatusMoveSeq: seq})
	}
	rig.apply("child-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq + 1, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, PersonActor: person.ID, StatusChanged: true, StatusMoveSeq: seq + 1})
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase == phase.Done || got.Tree != doorRoot ||
		got.Generation != child.Generation+1 || got.StoppedBy != "" {
		rig.t.Fatalf("the child after a person's todo = %s in the tree of %s at generation %d, stopped by %q; want it re-entered and not stopped in the tree of %s",
			got.Phase, got.Tree, got.Generation, got.StoppedBy, doorRoot)
	}
}
