package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain(t *testing.T) {
	t.Parallel()
	t.Run("a reopen inside the linger", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		admitChildBeforeTheTreeStops(rig)
		wantFirstStartHeldByLinger(rig)

		called := len(rig.rt.Calls())
		reopenTheRoot(rig, token)
		resumeTheChild(rig)
		registerTheRootsGateAgain(rig)
		wantAdmittedChild(rig)
		wantSlot(rig, doorChild, true)
		wantTheWaitingStartToAct(rig, token, called)
	})

	t.Run("a linger that has run out", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		admitChildBeforeTheTreeStops(rig)
		root := readIssue(t, rig.pool, doorRoot)
		expired := time.Now().Add(-time.Minute)
		root.LingerUntil = &expired
		if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return recordtest.WriteIssue(ctx, tx, rig.records, *root)
		}); err != nil {
			t.Fatalf("expire the root's linger without moving its tasks: %v", err)
		}
		wantFirstStartHeldByLinger(rig)
		if attempts := architectStartAttempts(rig); attempts == 0 {
			t.Fatal("the outbox never tried the start of the child's architect after the linger ran out")
		}

		called := len(rig.rt.Calls())
		reopenTheRoot(rig, token)
		resumeTheChild(rig)
		registerTheRootsGateAgain(rig)
		wantAdmittedChild(rig)
		wantSlot(rig, doorChild, true)
		wantTheWaitingStartToAct(rig, token, called)
	})

	t.Run("a re-admitted root waiting for its slot", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		admitChildBeforeTheTreeStops(rig)
		wantFirstStartHeldByLinger(rig)

		var held int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from slots`).Scan(&held); err != nil || held != 0 {
			t.Fatalf("the stopped tree holds %d slots (%v), want the stop to have given back every one", held, err)
		}
		others := fillSlotsWithOtherTrees(rig)

		called := len(rig.rt.Calls())
		reopenTheRoot(rig, token)
		if root := readIssue(t, rig.pool, doorRoot); root.Lingers() || root.Status != "todo" || root.Phase != phase.Admitted {
			t.Fatalf("the root after its todo under a full cap = %s at %s lingering until %v, want it re-admitted and waiting in the line at admitted in todo",
				root.Status, root.Phase, root.LingerUntil)
		}
		wantSlot(rig, doorRoot, false)
		closeRigRoot(rig, others[0], others[0], "W")
		wantSlot(rig, doorRoot, true)
		if root := readIssue(t, rig.pool, doorRoot); root.Phase != phase.Admitted || root.Status != "in_progress" {
			t.Fatalf("the root after a slot came free stands at %s/%s, want admitted/in_progress", root.Phase, root.Status)
		}
		rig.drain()
		wantChildHeldByTheRootsStop(rig)

		resumeTheChild(rig)
		wantSlot(rig, doorChild, false)
		registerTheRootsGateAgain(rig)
		waitForTheHeldStartsNextTry(rig)
		if starts := childArchitectStartsIn(rig, readIssue(t, rig.pool, doorChild).Generation); len(starts) != 0 {
			t.Fatalf("the slotless child has current architect starts %+v, want none until admission grants the child a slot", starts)
		}
		if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
			t.Fatalf("the child's architect was launched %+v while the child waits for a slot, want no launch", launches)
		}

		closeRigRoot(rig, others[1], others[1], "X")
		wantAdmittedChild(rig)
		wantSlot(rig, doorChild, true)
		wantOneStartOfTheChildsRun(rig)
		wantTheWaitingStartToAct(rig, token, called)
	})
}

func TestANewsOnlyStartOfAChildsArchitectWithNoClaimFinishesWhileItsTreeDoesNotRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		root       func(*record.Issue)
		readmitted bool
		says       string
	}{
		{"a lingering tree", func(root *record.Issue) {
			until := time.Now().Add(time.Hour)
			root.Phase, root.Status, root.LingerUntil = phase.Done, "backlog", &until
		}, false, "outbox start of a member of a lingering tree; finished without acting"},
		{"a re-admitted root waiting in the line", func(root *record.Issue) {
			root.Phase, root.Status = phase.Admitted, "todo"
		}, true, "outbox news-only start reaches no claim; finished without acting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			var logged testlog.Buffer
			rig.runner.log, rig.runner.gatedSteps = slog.New(slog.NewTextHandler(&logged, nil)), config.DesignGateRootIssues.Steps()
			root := readIssue(t, rig.pool, doorRoot)
			tc.root(root)
			rig.put(*root, rig.member(doorChild, doorRoot, phase.Accepting, "needs_review", "V"))
			if tc.readmitted {
				if _, err := rig.pool.Exec(rig.ctx, `delete from design_gates where issue = $1`, doorRoot); err != nil {
					t.Fatalf("clear the design gate of the re-admitted %s: %v", doorRoot, err)
				}
				if !record.QueuedRoot(*root, treelifecycle.Lifecycle{}, record.TreeGate{Steps: rig.runner.gatedSteps}) {
					t.Fatalf("the re-admitted root %+v with no gate does not wait in the line, want it waiting (record.QueuedRoot)", root)
				}
			}
			row, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: 1, News: true}, time.Now())
			if err != nil {
				t.Fatalf("build the news-only start of %s's architect: %v", doorChild, err)
			}

			if err := rig.runner.execute(rig.ctx, row); err != nil {
				t.Fatalf("the news-only start of %s's architect, with no claim, under %s = %v, want it finished without acting", doorChild, tc.name, err)
			}
			if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
				t.Fatalf("the news-only start of %s's architect created its claim, want none created", doorChild)
			}
			if !strings.Contains(logged.String(), tc.says) {
				t.Fatalf("the outbox logged %q, want %q", logged.String(), tc.says)
			}
		})
	}
}

// admitChildBeforeTheTreeStops admits the child and writes its admission to Dispatch, so that the
// child's first architect start is queued and has not run. A person's close of the root is then
// refused (closeRefusedOverTheOpenChild), and the person stops the tree through the root instead
// (stopTheTreeThroughTheRoot).
func admitChildBeforeTheTreeStops(rig *childArchitectRig) {
	rig.t.Helper()
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	wantAdmittedChild(rig)
	rows, err := rig.runner.listDue(rig.ctx, doorChild, []record.OutboxKind{record.OutboxKindDispatchStatus}, time.Now().UTC())
	if err != nil || len(rows) != 1 {
		rig.t.Fatalf("read the child's queued admission write = %+v, %v, want one status row", rows, err)
	}
	if err := rig.runner.runRow(rig.ctx, rows[0]); err != nil {
		rig.t.Fatalf("write the child's admission to Dispatch: %v", err)
	}
	if got := rig.board.statusOf(doorChild); got != "in_progress" {
		rig.t.Fatalf("Dispatch shows the child as %s after its admission write, want in_progress", got)
	}
	starts := roleStartRows(rig.t, rig.pool, doorChild, claim.RoleArchitect)
	if len(starts) != 1 || starts[0].request.Phase != "" || starts[0].request.Task != "" {
		rig.t.Fatalf("the child's admission queued %+v architect starts, want one ordinary first start", starts)
	}
	closeRefusedOverTheOpenChild(rig)
	stopTheTreeThroughTheRoot(rig)
}

// closeRefusedOverTheOpenChild has a person close the root while the child is open. Dispatch refuses
// the close of an issue with an open child (R41; the board's closeRefused) and commits no event, so
// the root runs on and the open child, which no stop holds, keeps its admission and its slot (R58).
func closeRefusedOverTheOpenChild(rig *childArchitectRig) {
	rig.t.Helper()
	revision, refused := rig.board.revision(doorRoot), len(rig.board.refusedCloses)
	closeRoot := rootMoved(rig, doorRoot, "root", "U", record.DoneStatus)
	closeRoot.Type = "issue.closed"
	rig.apply(doorRoot+"-close-refused", closeRoot)
	if got := rig.board.revision(doorRoot); got != revision || len(rig.board.refusedCloses) != refused+1 {
		rig.t.Fatalf("Dispatch took a person's close of %s over its open child %s (revision %d, was %d), want the close refused",
			doorRoot, doorChild, got, revision)
	}
	if root := readIssue(rig.t, rig.pool, doorRoot); root == nil || root.Lingers() || root.Status == record.DoneStatus {
		rig.t.Fatalf("the root after its refused close = %+v, want it still running", root)
	}
	wantAdmittedChild(rig)
	wantSlot(rig, doorChild, true)
}

// stopTheTreeThroughTheRoot has a person move the root to the backlog: the stop Dispatch commits
// through the parent, with a stop notice on each open descendant (R36). The root's tree lingers, the
// root's stop holds the child, and the stop gives back the child's slot (R58).
func stopTheTreeThroughTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-backlog", rootMoved(rig, doorRoot, "root", "U", "backlog"))
	if root := readIssue(rig.t, rig.pool, doorRoot); root == nil || !root.Lingers() || root.Status != "backlog" {
		rig.t.Fatalf("the root after a person's backlog = %+v, want its tree lingering in the backlog", root)
	}
	wantChildHeldByTheRootsStop(rig)
	wantSlot(rig, doorChild, false)
}

func rootMoved(rig *childArchitectRig, key, title, rank, status string) intake.DispatchIssue {
	rig.t.Helper()
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: rig.board.revision(key) + 1,
		Type: "issue.updated", Status: status, StatusChanged: true, HandedOver: true,
		Title: title, Rank: rank, PersonActor: "a-person"}
}

// closeRigRoot has a person close key, a root with no open child, which Dispatch takes: the root's
// tree lingers at done with no stop.
func closeRigRoot(rig *childArchitectRig, key, title, rank string) {
	rig.t.Helper()
	closed := rootMoved(rig, key, title, rank, record.DoneStatus)
	closed.Type = "issue.closed"
	rig.apply(key+"-closed", closed)
	if root := readIssue(rig.t, rig.pool, key); root == nil || !root.Lingers() || root.Status != record.DoneStatus || root.StoppedBy != "" {
		rig.t.Fatalf("the manually closed root = %+v, want it lingering at done without a stop", root)
	}
}

func wantFirstStartHeldByLinger(rig *childArchitectRig) {
	rig.t.Helper()
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(rig.t, doorChild, claim.RoleArchitect)); found {
		rig.t.Fatal("the lingering tree's child got an architect claim, want its first start held")
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		rig.t.Fatalf("the lingering tree's outbox left %d starts of the child's architect queued, want its first start waiting", starts)
	}
}

// reopenTheRoot has a person move the root back to todo. The root runs again at a new generation,
// and the root's stop still holds the child, whose architect nothing launches: resuming a parent does
// not resume its descendants (R36).
func reopenTheRoot(rig *childArchitectRig, architect claim.Token) {
	rig.t.Helper()
	before, called := readIssue(rig.t, rig.pool, doorRoot), len(rig.rt.Calls())
	rig.apply("root-todo", rootMoved(rig, doorRoot, "root", "U", "todo"))
	if root := readIssue(rig.t, rig.pool, doorRoot); root.Lingers() || root.Generation <= before.Generation {
		rig.t.Fatalf("the root after its reopen = %+v, want a new generation after %d without a linger", root, before.Generation)
	}
	rig.drain()
	wantChildHeldByTheRootsStop(rig)
	if launches := launchesSince(rig.rt, architect, called); len(launches) != 0 {
		rig.t.Fatalf("the root's reopen launched the child's architect %+v, want nothing launched while the root's stop holds the child", launches)
	}
}

// registerReopenedRootGate opens the gate in the historical close fixture while capacity is full.
func registerReopenedRootGate(rig *childArchitectRig) {
	rig.t.Helper()
	root := readIssue(rig.t, rig.pool, doorRoot)
	approval := dispatch.Approval{
		IssueKey: doorRoot, State: "approved", LatestVersion: 1, Version: new(1),
		At: time.Now().UTC(), Seq: 1, By: dispatch.Actor{Kind: "user", ID: "a-person"},
	}
	rig.dispatch.approval = approval
	seq := rig.board.revision(doorRoot)
	read := intake.ReadApproval(approval, seq, time.Now().UTC(), false)
	rig.apply("register-reopened-root-gate", intake.GateRegistered{
		Issue: doorRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-1",
		Generation: root.Generation, By: mustClaimToken(rig.t, doorRoot, claim.RoleArchitect),
		Version: 1, DispatchVersion: approval.LatestVersion, Since: record.EventMark{Seq: seq},
		ApprovedVersion: read.Version, ApprovedMark: read.Mark, ReviewedBy: read.Actor,
	})
}

func fillSlotsWithOtherTrees(rig *childArchitectRig) []string {
	rig.t.Helper()
	others, ranks := []string{"LEGION-20", "LEGION-21", "LEGION-22"}, []string{"W", "X", "Y"}
	for i, key := range others {
		rig.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
			Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: ranks[i], HandedOver: true, LastDispatchSeq: 1})
		openTree(rig.t, rig.pool, "LEGION", key)
	}
	holdSlot(rig.t, rig.pool, others...)
	return others
}

func childArchitectStartsIn(rig *childArchitectRig, generation uint64) []record.SuperviseRequest {
	rig.t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range roleStartRows(rig.t, rig.pool, doorChild, claim.RoleArchitect) {
		if start.request.Generation == generation {
			starts = append(starts, start.request)
		}
	}
	return starts
}

// resumeTheChild ends the root's stop when a person moves the child to todo (R36). The
// child comes back at a new generation. Dispatch's admission rule and a free
// slot decide when it runs (R48, R58).
func resumeTheChild(rig *childArchitectRig) {
	rig.t.Helper()
	stopped := readIssue(rig.t, rig.pool, doorChild)
	if status := rig.board.statusOf(doorChild); status != "in_progress" {
		rig.t.Fatalf("Dispatch shows the stopped child at %q, want in_progress so the person's todo changes its status", status)
	}
	rig.apply("child-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: rig.board.revision(doorChild) + 1,
		Type: "issue.updated", Status: "todo", StatusChanged: true, HandedOver: true, Title: doorChild, Parent: doorRoot, Rank: "V",
		PersonActor: "a-person"})
	rig.drain()
	if got := readIssue(rig.t, rig.pool, doorChild); got.StoppedBy != "" || got.Generation <= stopped.Generation {
		rig.t.Fatalf("the child after a person's todo = %+v, want the root's stop ended at a generation past %d", got, stopped.Generation)
	}
}

// registerTheRootsGateAgain does what the re-admitted root's architect is asked to do, and what a
// person then does: re-admission cleared the root's design gate with its old generation, so its
// architect registers the spec again and a person approves it. Until that gate opens the resumed
// child stands in todo without a slot; its first phase starts only once the gate is open again.
func registerTheRootsGateAgain(rig *childArchitectRig) {
	rig.t.Helper()
	if gate := rootSpecGate(rig); gate != nil {
		rig.t.Fatalf("the root's design gate after its re-admission = %+v, want it cleared with the old generation", *gate)
	}
	if child := readIssue(rig.t, rig.pool, doorChild); child.Status == "in_progress" {
		rig.t.Fatalf("the child stands in %s at %s before the root's design gate opens again, want it held until then", child.Status, child.Phase)
	}
	wantSlot(rig, doorChild, false)
	rig.apply("root-gate-again", intake.GateRegistered{Issue: doorRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-1",
		Version: 1, DispatchVersion: 1})
	rig.apply("root-gate-approved-again", intake.DispatchArtifact{Key: doorRoot, ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 1, Actor: dispatch.Actor{Kind: "user", ID: "a-person"}})
	if gate := rootSpecGate(rig); gate == nil || !record.GateOpen(*gate) {
		rig.t.Fatalf("the root's design gate after its registration and approval = %+v, want it open", gate)
	}
}

func rootSpecGate(rig *childArchitectRig) *record.DesignGate {
	rig.t.Helper()
	var gate *record.DesignGate
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := rig.records.GatesOf(ctx, tx, doorRoot)
		gate = record.SpecGate(gates)
		return err
	}); err != nil {
		rig.t.Fatalf("read the design gate of %s: %v", doorRoot, err)
	}
	return gate
}

// waitForTheHeldStartsNextTry drains until the start of the child's architect held from before the
// root's stop is tried again, so that a launch check after it covers a try of that start. The start's
// retry falls due by the clock: an earlier drain can have made that try, which ends a start of the
// child's earlier run and leaves no row.
func waitForTheHeldStartsNextTry(rig *childArchitectRig) {
	rig.t.Helper()
	var id int64
	var attempts int
	err := rig.pool.QueryRow(rig.ctx, `select id, attempts from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, doorChild).Scan(&id, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		rig.t.Fatalf("read the held start of %s's architect: %v", doorChild, err)
	}
	testwait.Eventually(rig.t, "another try of the held start of the child's architect while the child waits for a slot", func() bool {
		rig.drain()
		var now int
		err := rig.pool.QueryRow(rig.ctx, `select attempts from outbox where id = $1`, id).Scan(&now)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			rig.t.Fatalf("read the held start %d of %s's architect: %v", id, doorChild, err)
		}
		return err != nil || now > attempts
	})
}

// wantOneStartOfTheChildsRun wants the child's architect start queued exactly once for the child's
// current run. The start held from the child's earlier run does not carry over its re-admission.
func wantOneStartOfTheChildsRun(rig *childArchitectRig) {
	rig.t.Helper()
	child := readIssue(rig.t, rig.pool, doorChild)
	starts := childArchitectStartsIn(rig, child.Generation)
	if len(starts) != 1 || starts[0].Readmission == nil ||
		starts[0].Readmission.Issue != doorChild || starts[0].Readmission.Seq != child.ReadmittedSeq {
		rig.t.Fatalf("the child's architect starts after readmission = %+v, want one for generation %d at Dispatch revision %d",
			starts, child.Generation, child.ReadmittedSeq)
	}
}

func wantAdmittedChild(rig *childArchitectRig) {
	rig.t.Helper()
	if got := readIssue(rig.t, rig.pool, doorChild); got == nil || got.Phase != phase.Admitted || got.Status != "in_progress" ||
		got.Tree != doorRoot || got.StoppedBy != "" {
		root := readIssue(rig.t, rig.pool, doorRoot)
		var slots []string
		var lifecycles, gates string
		if err := rig.pool.QueryRow(rig.ctx, `select coalesce(array_agg(issue order by issue), '{}'),
			(select coalesce(json_agg(l)::text, '[]') from tree_lifecycles l where l::text like '%' || $1::text || '%'),
			(select coalesce(json_agg(g)::text, '[]') from design_gates g where g.issue = $1::text) from slots`, doorRoot).Scan(&slots, &lifecycles, &gates); err != nil {
			rig.t.Fatalf("read the slots: %v", err)
		}
		view, err := rig.board.WorkflowSnapshot(rig.ctx, doorChild)
		rig.t.Fatalf("the child = %+v, want admitted/in_progress in the tree of %s without a stop (the root stands %s/%s at generation %d, lingers until %v, stopped by %q, members owed %t; slots %v; lifecycles %s; gates %s; Dispatch's workflow of the child %+v, %v)",
			got, doorRoot, root.Phase, root.Status, root.Generation, root.LingerUntil, root.StoppedBy, root.MembersOwed, slots, lifecycles, gates, view.Admission, err)
	}
}

func wantChildHeldByTheRootsStop(rig *childArchitectRig) {
	rig.t.Helper()
	if got := readIssue(rig.t, rig.pool, doorChild); got == nil || got.StoppedBy != doorRoot || got.Tree != doorRoot {
		rig.t.Fatalf("the child = %+v, want it held in the tree of %s by that root's stop", got, doorRoot)
	}
}

func wantSlot(rig *childArchitectRig, key string, want bool) {
	rig.t.Helper()
	var got bool
	if err := rig.pool.QueryRow(rig.ctx, `select exists(select 1 from slots where issue = $1)`, key).Scan(&got); err != nil || got != want {
		rig.t.Fatalf("the slot of %s exists = %t, %v, want %t", key, got, err, want)
	}
}

func wantTheWaitingStartToAct(rig *childArchitectRig, token claim.Token, called int) {
	rig.t.Helper()
	testwait.Eventually(rig.t, "the waiting start of the child's architect to run once the child runs again", func() bool {
		rig.drain()
		return rig.architectStarts(doorChild) == 0
	})
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Spawn" {
		rig.t.Fatalf("the child running again launched its architect %+v, want one spawn of a fresh claim", launches)
	}
	rig.wantChildsArchitectToldItsIssues([]string{doorChild})
}

func architectStartAttempts(rig *childArchitectRig) int {
	rig.t.Helper()
	var attempts int
	if err := rig.pool.QueryRow(rig.ctx, `select attempts from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, doorChild).Scan(&attempts); err != nil {
		rig.t.Fatalf("read the attempts of the queued start of %s's architect, want one start waiting: %v", doorChild, err)
	}
	return attempts
}
