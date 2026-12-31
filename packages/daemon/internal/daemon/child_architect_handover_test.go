package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAHandedOverChildKeepsItsArchitectsSession(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)

	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	first := launchesSince(rig.rt, token, 0)
	if len(first) != 1 || first[0].Method != "Spawn" {
		t.Fatalf("the child's admission launched its architect %+v, want one spawn", first)
	}
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	admission, _, err := rig.board.latest(doorChild)
	if err != nil || admission == nil || admission.Payload.Status != "in_progress" {
		t.Fatalf("Dispatch's child admission event = %+v, %v, want in_progress", admission, err)
	}
	applyBoardStatus(rig, "admission-event", *admission)
	before, started := machine.Claim(), readIssue(t, rig.pool, doorChild)
	if before.Tree != doorRoot || before.Session != "ses-child-architect" {
		t.Fatalf("the child's architect before the hand-over = %+v, want it in the tree of %s on its session", before, doorRoot)
	}

	closeRefusedOverTheOpenChild(rig)
	closeRootOverItsOpenChildAsAnEarlierDispatchDid(rig)
	rig.drain()
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Session != before.Session {
		t.Fatalf("the child's architect while its tree lingers = %+v, want it suspended with its session", got)
	}

	called := len(rig.rt.Calls())
	beforeHandover := rig.board.revision(doorChild)
	rig.apply("linger-end", intake.LingerExpired{Issue: doorRoot, Generation: 1})
	rig.drain()
	if !slices.ContainsFunc(rig.dispatch.handOvers, func(written string) bool { return strings.HasPrefix(written, doorChild+" todo") }) {
		t.Fatalf("the linger's end wrote the hand-overs %v, want %s handed to Legion as todo", rig.dispatch.handOvers, doorChild)
	}
	var handover *childArchitectBoardEvent
	for _, event := range rig.board.decoded(doorChild) {
		if event.Seq == beforeHandover+1 {
			handover = &event
			break
		}
	}
	if handover == nil || handover.Payload.Status != "todo" || handover.Actor.ID != dispatch.DaemonSession(doorChild) ||
		!dispatch.CarriesLegionLabel(handover.Payload.Labels) {
		t.Fatalf("Dispatch's hand-over event = %+v, want the daemon's todo with the Legion label at revision %d", handover, beforeHandover+1)
	}
	applyBoardStatus(rig, "handover-event", *handover)
	handed := readIssue(t, rig.pool, doorChild)
	if handed.Tree != doorChild || handed.Generation <= started.Generation || handed.HandedOverFrom != "" {
		t.Fatalf("the handed-over child = %#v, want it admitted as a root of its own at a generation past %d", handed, started.Generation)
	}
	rig.drain()
	after := rig.machine(doorChild, claim.RoleArchitect).Claim()
	if after.Tree != doorChild || after.Issue != doorChild || after.Session != before.Session || after.SessionFile != before.SessionFile {
		t.Fatalf("the child's architect after the hand-over = %+v, want it re-pointed at the tree of %s with its session %s kept", after, doorChild, before.Session)
	}
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != before.SessionFile {
		t.Fatalf("the hand-over launched the child's architect %+v, want one resume of the session file %s", launches, before.SessionFile)
	}
}

func applyBoardStatus(rig *childArchitectRig, id string, event childArchitectBoardEvent) {
	rig.t.Helper()
	fact, err := intake.ReadTaskIssueFact(rig.ctx, rig.board.IssueEvent, intake.IssueHint{
		Issue: doorChild, Kind: event.Type, Event: event.ID, Revision: event.Seq, Lifecycle: true,
	})
	if err != nil || fact == nil {
		rig.t.Fatalf("read the board's status event %d for %s: %v", event.ID, doorChild, err)
	}
	rig.apply(id, fact)
}

// closeRootOverItsOpenChildAsAnEarlierDispatchDid delivers a person's close of the root that a
// Dispatch without R41's refusal committed over the open child. This is the older inconsistent
// record the test exercises on purpose: Dispatch refuses that close today (closeRefusedOverTheOpenChild
// shows it), and a root closed so before the refusal lingers in the daemon at done with its open
// child, which the linger's end hands to Legion (unfinishedHandOvers). The board commits the close as
// commitMove does, without the refusal.
func closeRootOverItsOpenChildAsAnEarlierDispatchDid(rig *childArchitectRig) {
	rig.t.Helper()
	closed := rootMoved(rig, doorRoot, "root", "U", record.DoneStatus)
	closed.Type = "issue.closed"
	rig.deliver(closed, rig.board.commit(closed))
	rig.settle()
	if root := readIssue(rig.t, rig.pool, doorRoot); root == nil || !root.Lingers() || root.Status != record.DoneStatus || root.StoppedBy != "" {
		rig.t.Fatalf("the root an earlier Dispatch closed over its open child = %+v, want it lingering at done without a stop", root)
	}
}
