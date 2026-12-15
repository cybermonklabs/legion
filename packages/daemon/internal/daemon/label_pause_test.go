package daemon

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// waitingRoot is a root handed to Legion that waits in the line for a slot while the rig's root
// runs, and takes the slot the root's pause gives back.
const waitingRoot = "LEGION-20"

// superviseRunningRoot puts the rig's root's claims under the supervisor as a boot takes them up,
// each on a process the runtime launched: the architect ready and then in a turn of its session,
// the implementer idle with its phase's task. It answers the architect's claim.
func superviseRunningRoot(t *testing.T, rig *childArchitectRig) supervise.Claim {
	t.Helper()
	st := rig.sup.deps.Store.(*store.Store)
	var claims []supervise.Claim
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		token := mustClaimToken(t, doorRoot, role)
		stored, found, err := st.ReadClaim(rig.ctx, token)
		if err != nil || !found {
			t.Fatalf("read the root's %s claim: found %t, %v", role, found, err)
		}
		locator, err := rig.rt.Spawn(rig.ctx, runtime.SpawnSpec{Claim: token, Role: role, Issue: doorRoot})
		if err != nil {
			t.Fatalf("launch the root's %s: %v", role, err)
		}
		stored.Locator, stored.PluginContract, stored.State = &locator, api.DaemonAPIVersion(), supervise.StateIdle
		if role == claim.RoleArchitect {
			stored.State = supervise.StateReady
		}
		if err := st.PutClaim(rig.ctx, stored); err != nil {
			t.Fatalf("store the root's %s on its process: %v", role, err)
		}
		rig.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
		claims = append(claims, stored)
	}
	if _, err := rig.sup.restore(rig.ctx, claims); err != nil {
		t.Fatalf("supervise the root's claims: %v", err)
	}
	architect := rig.machine(doorRoot, claim.RoleArchitect)
	handleAll(t, architect, supervise.StreamTurnStart{Claim: architect.Claim().Token})
	return architect.Claim()
}

// rootPause is what a person's move of the rig's running root left, once its architect's turn
// ended and every row that waited for its stop ran again.
type rootPause struct {
	issue     record.Issue
	architect supervise.Claim
	ended     []string
	saved     bool
}

// pauseRunningRoot runs the rig's root as a daemon runs it, its architect in a turn over a
// workspace that holds work origin does not hold, every slot taken and waitingRoot waiting for
// one, applies move, a person's Dispatch event of the root, and ends the architect's turn.
func pauseRunningRoot(t *testing.T, move intake.DispatchIssue) (before record.Issue, working supervise.Claim, after rootPause) {
	t.Helper()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	saver, run, remote, unpushed := backlogWorkOnRealShim(t, pods, doorRoot)
	rig.sup.deps.Runtime = saver
	working = superviseRunningRoot(t, rig)
	// Two roots of trees of their own fill the cap with the rig's root: a stop of the rig's root
	// stops every issue below it, so the issues that keep their slots stand in no tree of it.
	st := rig.sup.deps.Store.(*store.Store)
	for _, key := range []string{"LEGION-5", "LEGION-6"} {
		rig.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
			Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "T", HandedOver: true, LastDispatchSeq: 1})
		holdSlot(t, rig.pool, key)
		if _, err := st.OpenTreeLifecycle(rig.ctx, "legion", key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", key, err)
		}
	}
	rig.apply("waiting-root", intake.DispatchIssue{Key: waitingRoot, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: waitingRoot, Rank: "W", HandedOver: true, Labels: []string{dispatch.LegionLabel}})
	rig.drain()
	if slotHeld(t, rig.pool, waitingRoot) || !slotHeld(t, rig.pool, doorRoot) {
		t.Fatalf("before the move, %s holds a slot %t and %s %t; want the running root holding its slot and %s waiting",
			waitingRoot, slotHeld(t, rig.pool, waitingRoot), doorRoot, slotHeld(t, rig.pool, doorRoot), waitingRoot)
	}
	before = *readIssue(t, rig.pool, doorRoot)

	rig.apply("person-move", move)
	rig.drain()
	handleAll(t, rig.machine(doorRoot, claim.RoleArchitect), supervise.StreamTurnEnd{Claim: working.Token})
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorRoot); err != nil {
		t.Fatal(err)
	}
	rig.drain()

	savedRef := "refs/heads/legion-saved/" + doorRoot + "/" + strings.ToLower(doorRoot)
	saved := false
	if _, err := run.Try(filepath.Dir(remote), "git", "--git-dir="+remote, "merge-base", "--is-ancestor", unpushed, savedRef); err == nil {
		saved = run.Out(filepath.Dir(remote), "git", "--git-dir="+remote, "show", savedRef+":edit.txt") == "uncommitted edit\n"
	}
	after = rootPause{issue: *readIssue(t, rig.pool, doorRoot), architect: rig.machine(doorRoot, claim.RoleArchitect).Claim(),
		ended: pods.endedPods(), saved: saved}
	if !slotHeld(t, rig.pool, waitingRoot) || slotHeld(t, rig.pool, doorRoot) {
		t.Errorf("after the move, %s holds a slot %t and %s %t; want the root's slot given back and taken by %s",
			waitingRoot, slotHeld(t, rig.pool, waitingRoot), doorRoot, slotHeld(t, rig.pool, doorRoot), waitingRoot)
	}
	for _, key := range []string{"LEGION-5", "LEGION-6"} {
		if !slotHeld(t, rig.pool, key) {
			t.Errorf("the working issue %s lost its slot", key)
		}
	}
	return before, working, after
}

// rootMoved is a person's Dispatch event of the rig's root at seq showing status and labels.
func rootMoved(seq int64, status string, labels ...string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
		Title: "root", Rank: "U", HandedOver: dispatch.CarriesLegionLabel(labels), Labels: labels, PersonActor: "alice"}
}

// A person who takes the legion label off a running root stops its work as a move to backlog
// does (R36; the owner, 2026-12-15T15:50:09Z, dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639:
// "If you want to stop a task, move it to the backlog or remove the legion label"): the work its
// workspace holds, a commit origin does not hold and an uncommitted edit, is saved to origin
// through its role's shim while its architect is in a turn; once the turn ends its agents stop with
// their sessions kept, its pod goes and its slot goes to the root waiting in the line. The root
// keeps its phase and generation, its tree does not linger, and it keeps the status Dispatch shows.
func TestTakingTheLabelOffARunningRootPausesItAsAMoveToBacklogDoes(t *testing.T) {
	t.Parallel()
	var backlog supervise.Claim
	for _, tc := range []struct {
		name   string
		move   intake.DispatchIssue
		status string
	}{
		{name: "a move to backlog", move: rootMoved(2, record.BacklogStatus, dispatch.LegionLabel), status: record.BacklogStatus},
		{name: "the label taken off", move: rootMoved(2, "in_progress"), status: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, working, got := pauseRunningRoot(t, tc.move)
			if got.issue.Backlog == nil || got.issue.Backlog.SavedAt == nil || got.issue.Lingers() || got.issue.Phase != before.Phase ||
				got.issue.Generation != before.Generation || got.issue.Status != tc.status {
				t.Fatalf("the root after the move = %s at generation %d, status %s, pause %+v, linger %v; want a saved pause at %s and %d, status %s, no linger",
					got.issue.Phase, got.issue.Generation, got.issue.Status, got.issue.Backlog, got.issue.LingerUntil, before.Phase, before.Generation, tc.status)
			}
			if !got.saved {
				t.Error("origin's saved ref of the root holds neither the unpushed commit nor the uncommitted edit")
			}
			if got.architect.State == working.State || got.architect.Session != working.Session {
				t.Errorf("the root's architect after the move = %+v, want it stopped with its session %s kept", got.architect, working.Session)
			}
			if backlog.Token == "" {
				backlog = got.architect
			} else if got.architect.State != backlog.State {
				t.Errorf("the root's architect stands %s, want %s, where the move to backlog left it", got.architect.State, backlog.State)
			}
			if !slices.Equal(got.ended, []string{doorRoot}) {
				t.Errorf("the pods ended = %v, want the root's alone", got.ended)
			}
		})
	}
}

// The legion label put back on a root its removal paused is a todo on the pause: the root comes
// back at the same generation and phase on a slot, and the worker of its phase resumes on its
// session, launching what a todo launches for a root a move to backlog paused. A todo while the
// label is off brings nothing back, since only the label hands the root to Legion.
func TestPuttingTheLabelBackOnAPausedRootResumesItAsATodoAfterABacklogDoes(t *testing.T) {
	t.Parallel()
	resumed := map[string][]string{}
	for _, tc := range []struct {
		name         string
		pause, back  intake.DispatchIssue
		labelOffTodo bool
	}{
		{name: "a todo after a move to backlog", pause: rootMoved(2, record.BacklogStatus, dispatch.LegionLabel), back: rootMoved(4, "todo", dispatch.LegionLabel)},
		{name: "the label put back", pause: rootMoved(2, "in_progress"), back: rootMoved(4, "todo", dispatch.LegionLabel), labelOffTodo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			architect := superviseRunningRoot(t, rig)
			rig.apply("pause", tc.pause)
			rig.drain()
			handleAll(t, rig.machine(doorRoot, claim.RoleArchitect), supervise.StreamTurnEnd{Claim: architect.Token})
			if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorRoot); err != nil {
				t.Fatal(err)
			}
			rig.drain()
			paused := readIssue(t, rig.pool, doorRoot)
			if paused.Backlog == nil || paused.Backlog.ReleasedAt == nil || slotHeld(t, rig.pool, doorRoot) {
				t.Fatalf("the paused root = pause %+v, slot held %t; want a pause that gave its slot back", paused.Backlog, slotHeld(t, rig.pool, doorRoot))
			}
			called := len(rig.rt.Calls())
			if tc.labelOffTodo {
				rig.apply("todo-label-off", rootMoved(3, "todo"))
				rig.drain()
				if got := readIssue(t, rig.pool, doorRoot); got.Backlog == nil || slotHeld(t, rig.pool, doorRoot) {
					t.Fatalf("the root after a todo with its label off = pause %+v, slot held %t; want it still paused with no slot", got.Backlog, slotHeld(t, rig.pool, doorRoot))
				}
				if launches := launchesOfIssueSince(rig.rt, doorRoot, called); len(launches) != 0 {
					t.Fatalf("a todo with the root's label off launched %+v, want nothing", launches)
				}
			}

			rig.apply("back", tc.back)
			rig.drain()
			got := readIssue(t, rig.pool, doorRoot)
			if got.Backlog != nil || got.Generation != paused.Generation || got.Phase != paused.Phase || !slotHeld(t, rig.pool, doorRoot) {
				t.Fatalf("the root brought back = %s at generation %d, pause %+v, slot held %t; want %s at %d, no pause, a slot",
					got.Phase, got.Generation, got.Backlog, slotHeld(t, rig.pool, doorRoot), paused.Phase, paused.Generation)
			}
			var launched []string
			for _, call := range launchesOfIssueSince(rig.rt, doorRoot, called) {
				launched = append(launched, call.Method+" "+string(call.Spec.Claim)+" "+call.Spec.ResumeSessionFile)
			}
			resumed[tc.name] = launched
			implementer := mustClaimToken(t, doorRoot, claim.RoleImplementer)
			if !slices.Contains(launched, "Resume "+string(implementer)+" /sessions/root-implementer.jsonl") {
				t.Errorf("bringing the root back launched %v, want its implementer resumed on its session", launched)
			}
		})
	}
	if backlog, label := resumed["a todo after a move to backlog"], resumed["the label put back"]; !slices.Equal(backlog, label) {
		t.Errorf("the label put back launched %v, want %v, what a todo after a move to backlog launched", label, backlog)
	}
}
