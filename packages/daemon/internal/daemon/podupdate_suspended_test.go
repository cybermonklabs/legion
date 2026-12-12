package daemon

// A claim the daemon suspended holds no pod update round (dispatch://INFRA-4109 R1, R3,
// verification's c-suspended-asked). Such a claim, suspended by the daemon's own rule, by a
// root's exit, by an idle release, by the work hold or by an unknown source (supervise's
// Claim.PassedOverByRound), runs no process and no turn in the pod. The round does not ask it,
// wait for its answer, wake it or resume it. Before replacing the pod, the daemon reads the
// workspace through a role process or the pod's launcher (R6 and R7 of #5285). A read that finds
// work or fails keeps the pod and ends a round that does not break the pod, which since
// dispatch://INFRA-4754 is the round the project's controller asks for alone. A breaking-drift
// round replaces the pod and tells the architect what it took, unless the work hold stopped a
// claim that can have work on the pod's disk. That hold can keep a breaking round open past its
// bound, as an operator's suspension can.
//
// These cases drive the pod-update rig of podupdate_test.go. The suspended claims are seeded in
// the store and restored as a boot restores them (newPodUpdateRig's sup.restore).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// passedOverHead is the working-copy commit every read these tests script answers.
	passedOverHead = "3f9a0c4e1b7d52a8c6e0f1d2b3a4c5d6e7f80912"
	// passedOverCommit is the one commit that no branch or tag on origin holds, where a read
	// finds one.
	passedOverCommit = "8c2e4a6b0d1f3e5a7c9b1d3f5a7c9e1b3d5f7a9c"
)

// errPassedOverRead is a read of the workspace that fails, as the Sandbox runtime answers a read
// the role's shim refused.
var errPassedOverRead = errors.New("the shim refused workspace-work: jj log: the working copy is stale")

var (
	// passedOverWorkers are the two ready workers of R3's round, each with a process in the pod.
	passedOverWorkers = []claim.Role{claim.RoleImplementer, claim.RoleTester}
	// passedOverSuspended are its two claims the daemon suspended: the planner by the daemon's
	// own rule and the reviewer by an idle release (replacedOverPassedOverClaims).
	passedOverSuspended = []claim.Role{claim.RolePlanner, claim.RoleReviewer}
)

// suspendedRole is a claim with a session that by suspended, as the store holds it and a boot
// restores it: the session is kept, and no process runs.
func suspendedRole(role claim.Role, by supervise.SuspendSource) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateSuspended, session: true, contract: api.DaemonAPIVersion(), suspendedBy: by}
}

// replacedOverPassedOverClaims carries R3's round to its replacement: two ready workers and two
// claims the daemon suspended (passedOverSuspended). script gives the issue's workspace what the
// read finds there, and drift is what the round is opened over. The round opens, both workers are
// asked and answer, and the sweep replaces the pod. What every such round shows whatever the read
// found is held here, and the replacement's line is returned:
//
//   - the pod is replaced once, at the held clock the round opened at, long before its bound;
//   - the workspace is read once, through the worker whose process the pod is replaced through,
//     and the replacement made comes straight after that read, with no refusal between;
//   - neither suspended claim is asked (no update-ask row, no publish to its topic), woken or
//     resumed (no Resume call), and each is still suspended once the round is over;
//   - no decline is recorded: the round replaced the pod, so it kept none.
func replacedOverPassedOverClaims(t *testing.T, drift string, script func(*podUpdateRig)) (*podUpdateRig, map[string]any) {
	t.Helper()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
		suspendedRole(claim.RolePlanner, supervise.SuspendedByDaemon),
		suspendedRole(claim.RoleReviewer, supervise.SuspendedByReleased),
	)
	script(rig)
	clocks := rig.replacementClocks()
	rig.drifts(drift)

	rig.tick()
	for _, role := range passedOverWorkers {
		rig.awaitAsked(role, podUpdateRound)
	}
	for _, role := range passedOverSuspended {
		rig.awaitRound(role, podUpdateRound)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before either worker answered", len(calls))
	}
	for _, role := range passedOverWorkers {
		rig.signal(role, "a1b2c3d")
	}
	// Nothing is deciding when the sweep reads the claims, so the first sweep after the answers
	// is the one that replaces the pod, and the read cannot be followed by a refusal that a
	// machine mid-decision would cause (masked).
	rig.settleAll()
	replaced := rig.awaitReplacement(1, "once both workers answered")

	at := clocks()
	if len(at) == 0 {
		t.Fatal("the runtime was never asked to replace the pod")
	}
	for _, when := range at {
		if !when.Equal(podUpdateStart) {
			t.Fatalf("the replacement was asked at %s, want %s, when the round opened: the bound %s holds nothing", when, podUpdateStart, podUpdateBound)
		}
	}
	var order []string
	for _, call := range rig.rt.Calls() {
		switch call.Method {
		case "WorkspaceWork", "ReplacePod", "ReplacePodNotDue", "ReplacePodNoPod":
			order = append(order, call.Method)
		}
	}
	if !slices.Equal(order, []string{"WorkspaceWork", "ReplacePod"}) {
		t.Fatalf("the runtime was asked %v, want one read of the workspace and then the replacement it stood in front of", order)
	}
	if replaced[0].Pod.Locator == nil || podOf(replaced[0].Pod.Locator) != podUpdatePod {
		t.Fatalf("the pod was replaced through %+v, want a process in pod %s", replaced[0].Pod, podUpdatePod)
	}
	slot, _ := replaced[0].Pod.Claim.Slot()
	through := claim.Role(slot)
	reads := rig.rt.CallsOf("WorkspaceWork")
	if reads[0].Issue != podUpdateIssue || reads[0].Token != replaced[0].Pod.Claim || !slices.Contains(passedOverWorkers, through) {
		t.Fatalf("the workspace was read as %+v, want the issue %s read through the %s, whose process the pod is replaced through",
			reads[0], podUpdateIssue, through)
	}

	for _, role := range append(slices.Clone(passedOverWorkers), passedOverSuspended...) {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	for _, role := range passedOverSuspended {
		if n := rig.askedOf(role); n != 0 {
			t.Errorf("the round wrote %d update-ask rows for the %s, want none: the daemon suspended it", n, role)
		}
		if n := rig.deliveredTo(role); n != 0 {
			t.Errorf("the %s's topic was published %d asks, want none: a publish to a role no session holds wakes it", role, n)
		}
		if c := rig.claimOf(role); c.State != supervise.StateSuspended {
			t.Errorf("the %s is %s after the round, want it still suspended", role, c.State)
		}
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Errorf("the round resumed %d processes, want none", len(resumes))
	}
	var declines int
	if err := rig.pool.QueryRow(rig.ctx, "select count(*) from idle_release_declines").Scan(&declines); err != nil {
		t.Fatalf("read the idle release declines: %v", err)
	}
	if declines != 0 {
		t.Errorf("the round recorded %d idle release declines, want none: it replaced the pod and kept none", declines)
	}

	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
	}
	line := lines[0]
	if line["atTheBound"] != false {
		t.Errorf("the replacement's line says atTheBound=%v, want false: both workers answered long before the bound", line["atTheBound"])
	}
	wantField(t, line, "notWaitedFor", passedOverSuspended...)
	if line["workspaceReadBy"] != string(through) {
		t.Errorf("the replacement's line names the read made by %v, want the %s", line["workspaceReadBy"], through)
	}
	return rig, line
}

// R3's first round: a claim suspended by the daemon's own rule and one an idle release
// suspended, beside two ready workers, over a workspace whose read finds no work. The pod is
// replaced once both workers answered and no turn ran, long before the bound, and neither
// suspended claim is asked, woken or resumed (replacedOverPassedOverClaims). The replacement's
// line names both suspended roles as the claims it did not wait for, and a read that found no
// work. Nobody is told: nothing the read found went with the pod.
//
// The negative control is main at fd1f52f1, BET-1182's pod on 2026-11-16: the round waited for
// every claim with a session, asked only a ready one, and held the pod to its bound.
func TestAnUpdateRoundDoesNotWaitForAClaimTheDaemonSuspended(t *testing.T) {
	t.Parallel()
	rig, line := replacedOverPassedOverClaims(t, podUpdateDrift, func(rig *podUpdateRig) {
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
	})

	if line["workspaceRead"] != "found no work" || line["workspaceHead"] != passedOverHead || line["workspaceCommitCount"] != float64(0) {
		t.Errorf("the replacement's line names the read %+v, want one that found no work at the working copy %s", line, passedOverHead)
	}
	if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
		t.Fatalf("the issue was written %q and the architect told %+v, want nothing: the read found no work", messages, told)
	}
}

// A work hold stop does not make the round wait for an answer (dispatch://INFRA-4109 R1). A claim the
// hold stopped (supervise.SuspendedByHold) runs no process and no turn in the pod, and only the
// hold's end or an operator starts it (supervise's Machine.EndHold). So the round passes it over
// as it passes over a claim the daemon suspended (supervise's Claim.PassedOverByRound): it does
// not ask it, wait for it, wake it or resume it. Once the claims the round asks have answered and
// no turn runs, a clean read lets the breaking-drift round replace the pod before the bound.
// The read goes through a worker in the pod, and the replacement's line names the held claim
// as the one it did not wait for. Once the round is over, the claim is still the hold's.
//
// The control is a worker whose work hold stop still waits for the turn that its close message
// starts (supervise.RequestSuspend.TurnAfter). Its agent runs in the pod and can answer, so the
// round asks it and does not replace the pod before it answers. The tree's record of the hold
// stands, as the close wrote it, so no decision of the round drops that stop.
func TestWorkHoldAnUpdateRoundPassesOverAClaimTheHoldStopped(t *testing.T) {
	t.Parallel()
	const held, stopping = claim.RolePlanner, claim.RoleTester
	workers := []claim.Role{claim.RoleImplementer, stopping}
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer), readyWorker(stopping),
		suspendedRole(held, supervise.SuspendedByHold),
	)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
	if c := rig.claimOf(held); c.State != supervise.StateSuspended || !c.WorkHeld() {
		t.Fatalf("the restored %s is %s, suspended by %q; want it held by the work hold", held, c.State, c.SuspendedBy)
	}
	// The tree's record of the hold, as the close writes it (workflow's workHoldClose). The hold's
	// stop and each decision of the tester while the stop waits for the turn read its row for
	// share, and a decision that finds no row makes no stop (supervise's readHoldForStop).
	if err := store.Transact(rig.ctx, rig.pool, func(_ context.Context, tx pgx.Tx) error {
		return rig.records.PutWorkHold(rig.ctx, tx, record.WorkHold{Project: "LEGION", Tree: podUpdateIssue, RootGeneration: 1,
			Step: record.DesignStepSpec, ArtifactID: "artifact-484", Version: 2, ClosedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("record the work hold of %s: %v", podUpdateIssue, err)
	}
	// The tester's stop as the outbox posts it: the close message reached the tester now, and the
	// stop waits for the turn that message starts, up to its deadline 2 minutes later.
	messageAt := rig.clock.Now()
	m, _ := rig.sup.Machine(rig.tokens[stopping])
	stop := supervise.RequestSuspend{Claim: rig.tokens[stopping], By: supervise.SuspendedByHold,
		Reason: "the design gate of LEGION-208 closed", TurnAfter: messageAt, Deadline: messageAt.Add(2 * time.Minute)}
	if err := m.Handle(rig.ctx, stop); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("the work hold's stop of the ready %s answered %v, want it held for the turn its message starts", stopping, err)
	}
	if c := rig.claimOf(stopping); c.State != supervise.StateReady || !c.WorkHeld() || c.PassedOverByRound() {
		t.Fatalf("the %s is %s, WorkHeld %v, PassedOverByRound %v; want it ready, its hold stop held for its turn and not passed over",
			stopping, c.State, c.WorkHeld(), c.PassedOverByRound())
	}
	clocks := rig.replacementClocks()
	rig.drifts(roundBreakingDrift)

	rig.tick()
	for _, role := range workers {
		rig.awaitAsked(role, podUpdateRound)
	}
	if c := rig.claimOf(stopping); !c.WorkHeld() {
		t.Fatalf("after the round asked it the %s is %s, suspended by %q, with no hold stop; want its hold stop still held for its turn",
			stopping, c.State, c.SuspendedBy)
	}
	rig.awaitRound(held, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the %s, whose hold stop waits for its turn, answered", len(calls), stopping)
	}
	rig.signal(stopping, "a1b2c3d")
	rig.settleAll()
	replaced := rig.awaitReplacement(1, "once both workers answered")

	for _, when := range clocks() {
		if !when.Equal(podUpdateStart) {
			t.Fatalf("the replacement was asked at %s, want %s, when the round opened: the bound %s holds nothing", when, podUpdateStart, podUpdateBound)
		}
	}
	var order []string
	for _, call := range rig.rt.Calls() {
		switch call.Method {
		case "WorkspaceWork", "ReplacePod", "ReplacePodNotDue", "ReplacePodNoPod":
			order = append(order, call.Method)
		}
	}
	if !slices.Equal(order, []string{"WorkspaceWork", "ReplacePod"}) {
		t.Fatalf("the runtime was asked %v, want one read of the workspace and then the replacement it stood in front of", order)
	}
	slot, _ := replaced[0].Pod.Claim.Slot()
	through := claim.Role(slot)
	if reads := rig.rt.CallsOf("WorkspaceWork"); reads[0].Token != replaced[0].Pod.Claim || !slices.Contains(workers, through) {
		t.Fatalf("the workspace was read as %+v, want it read through the %s, whose process the pod is replaced through", reads[0], through)
	}

	c := rig.awaitClaim(held, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByHold {
		t.Errorf("the %s is %s, suspended by %q, after the round; want it still held by the work hold", held, c.State, c.SuspendedBy)
	}
	if n := rig.askedOf(held); n != 0 {
		t.Errorf("the round wrote %d update-ask rows for the %s, want none: the work hold stopped it", n, held)
	}
	if n := rig.deliveredTo(held); n != 0 {
		t.Errorf("the %s's topic was published %d asks, want none: a publish to a role no session holds wakes it", held, n)
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Errorf("the round resumed %d processes, want none", len(resumes))
	}

	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
	}
	line := lines[0]
	if line["atTheBound"] != false {
		t.Errorf("the replacement's line says atTheBound=%v, want false: both workers answered long before the bound", line["atTheBound"])
	}
	wantField(t, line, "notWaitedFor", held)
	if line["workspaceReadBy"] != string(through) || line["workspaceRead"] != "found no work" {
		t.Errorf("the replacement's line names the read %+v, want one by the %s that found no work", line, through)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q, want nothing: the read found no work", messages)
	}
}

// heldWorkKeepsLine is the line of a replacement that a claim the work hold stopped holds back
// while the issue workspace can hold its unpushed work (heldWorkKeepsPod).
const heldWorkKeepsLine = "supervise: the work hold stopped a claim of this update round, and the issue workspace can hold its unpushed work; nothing was replaced and the round stays open"

// A breaking-drift round that passed over a claim the work hold stopped. The stopped worker
// cannot push, and the daemon keeps no copy of its work. The round reads through the role the pod is
// replaced through, as an idle release's check does, and where the read finds work that origin
// does not hold it does not replace the pod: a line names the issue, the held claim and what the
// read found, and the round stays open. Each worker that answered is told once, on its role's
// topic, that the round waits for the hold, and its answer holds none of its tasks from then on.
// The next sweep reads again, and once a read finds nothing unpushed the round asks each such
// worker again, since its earlier answer says nothing of the work it did since, and replaces the
// pod only once each has answered again.
func TestWorkHoldAnUpdateRoundKeepsThePodWhileTheWorkspaceHoldsTheHeldWork(t *testing.T) {
	t.Parallel()
	const held = claim.RolePlanner
	workers := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
		suspendedRole(held, supervise.SuspendedByHold),
	)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	rig.drifts(roundBreakingDrift)

	rig.tick()
	for _, role := range workers {
		rig.awaitAsked(role, podUpdateRound)
	}
	rig.awaitRound(held, podUpdateRound)
	for _, role := range workers {
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()

	testwait.Eventually(t, "a sweep to reach the replacement and keep the pod for the held claim's work", func() bool {
		rig.tick()
		return len(loggedLines(t, rig.logs.String(), heldWorkKeepsLine)) > 0
	})
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times though the workspace holds the held claim's work, want none", len(calls))
	}
	kept := loggedLines(t, rig.logs.String(), heldWorkKeepsLine)[0]
	if kept["issue"] != podUpdateIssue || kept["workspaceRead"] != "found work" {
		t.Fatalf("the kept replacement logged %+v, want a line naming %s and the read that found work", kept, podUpdateIssue)
	}
	wantField(t, kept, "held", held)
	if c := rig.claimOf(held); c.UpdateRound != podUpdateRound {
		t.Fatalf("after the kept replacement the %s is in round %q, want the round still open", held, c.UpdateRound)
	}

	var told []string
	for _, row := range rig.rows(record.OutboxKindRoleMessage) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode role message %d: %v", row.ID, err)
		}
		if message := payload.(record.RoleMessage); message.Body == heldRoundWaits {
			told = append(told, message.Role)
		}
	}
	if want := []string{string(rig.tokens[workers[0]]), string(rig.tokens[workers[1]])}; !slices.Equal(slices.Sorted(slices.Values(told)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("the round told %v that it waits for the hold, want each worker that answered once: %v", told, want)
	}

	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
	for _, role := range workers {
		rig.awaitSwept(role, "its answer taken back once a read found the held claim's work pushed", func(c supervise.Claim) bool {
			return c.UpdateRound == podUpdateRound && c.UpdateSignalledAt == nil
		})
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the workers answered the round again, want none", len(calls))
	}
	for _, role := range workers {
		rig.awaitAsked(role, podUpdateRound)
	}
	rig.signal(workers[0], "a1b2c3d")
	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the %s answered the round again, want none", len(calls), workers[1])
	}
	rig.signal(workers[1], "a1b2c3d")
	replaced := rig.awaitReplacement(1, "once a read found the held claim's work pushed and each worker answered again")
	slot, _ := replaced[0].Pod.Claim.Slot()
	through := claim.Role(slot)
	if !slices.Contains(workers, through) {
		t.Fatalf("the pod was replaced through %+v, want a worker's process", replaced[0].Pod)
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["workspaceRead"] != "found no work" {
		t.Fatalf("the replacement was logged %+v, want one line naming a read that found no work", lines)
	}
	if c := rig.claimOf(held); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByHold {
		t.Fatalf("the %s is %s, suspended by %q, after the round; want it still held by the work hold", held, c.State, c.SuspendedBy)
	}
}

// A round that does not break the pod uses the R7 decline even if the work hold stopped a worker.
// Ending the round releases every answered role's task without a hold notice or a re-ask. A drift
// that only drains opens no round (dispatch://INFRA-4754), so the round here is the one the
// project's controller asks for (answerControllersRound).
func TestWorkHoldANonBreakingUpdateRoundKeepsThePodAndEnds(t *testing.T) {
	t.Parallel()
	const held = claim.RolePlanner
	roles := []claim.Role{claim.RoleArchitect, claim.RoleReviewer}
	rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]),
		suspendedRole(held, supervise.SuspendedByHold))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.answerControllersRound(roles...)
	rig.awaitRound(held, podUpdateRound)
	for _, role := range roles {
		rig.handle(role, supervise.RequestDeliver{Claim: rig.tokens[role], ID: roundHeldTask, Task: "Continue your work.", Generation: 1})
		rig.settle(role)
		if len(promptsOf(rig.workers[role], roundHeldTask)) != 0 {
			t.Fatalf("the %s received its task before the round ended", role)
		}
	}

	rig.roundEndsKept("over the held claim's unpushed commit", append(roles, held)...)
	if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
		t.Fatalf("the decline records %q for pod %q, want unpushed_work for %s", reason, pod, podUpdatePod)
	}
	for _, role := range roles {
		rig.settle(role)
		if len(promptsOf(rig.workers[role], roundHeldTask)) == 0 {
			t.Fatalf("the %s did not receive the task that the round held", role)
		}
		if slices.Contains(rig.roleMessagesTo(role), heldRoundWaits) || rig.askedOf(role) != 1 {
			t.Fatalf("the %s received a work-hold message or another ask in a non-breaking round", role)
		}
	}
	if c := rig.claimOf(held); c.State != supervise.StateSuspended || !c.WorkHeld() {
		t.Fatalf("the stopped claim is %s by %q, want it still stopped by the work hold", c.State, c.SuspendedBy)
	}
	if lines := loggedLines(t, rig.logs.String(), heldWorkKeepsLine); len(lines) != 0 {
		t.Fatalf("the daemon used the breaking-drift keep: %+v", lines)
	}
}

// The launcher reads a processless pod both before a replacement by issue and at a launch.
// An unread workspace keeps this breaking-drift round open for the held claim, even past the
// bound. Once the tester runs in the kept pod, a clean read lets the sweep re-ask it under
// a new bound and replace the pod after its new answer.
func TestWorkHoldAnUpdateRoundKeepsAPodWithNoProcessToReadTheHeldWork(t *testing.T) {
	t.Parallel()
	const held, worker = claim.RolePlanner, claim.RoleTester
	stopped := podlessMember(held, supervise.StateSuspended, supervise.SuspendedByHold, false)
	tester := answeredThenSuspended(worker)
	stopped.reasons, tester.reasons = roundBreakingDrift, roundBreakingDrift
	rig := newPodUpdateRig(t, stopped, tester)
	rig.rt.FailWorkspaceWork(podUpdateIssue, errPassedOverRead)
	rig.drifts(roundBreakingDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

	rig.wantPodKept("the launcher can read the held claim's work")
	kept := loggedLines(t, rig.logs.String(), heldWorkKeepsLine)
	if len(kept) == 0 || kept[0]["issue"] != podUpdateIssue ||
		kept[0]["workspaceRead"] != "failed" || kept[0]["workspaceReadBy"] != "launcher" {
		t.Fatalf("the kept replacement logged %+v, want a failed launcher read of %s", kept, podUpdateIssue)
	}
	wantField(t, kept[0], "held", held)
	if n := rig.askedOf(held); n != 0 {
		t.Fatalf("the round wrote %d update-ask rows for the %s, want none: the work hold stopped it", n, held)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the operator's side was told %+v before the round's bound, want nothing", notices)
	}

	rig.clockAt(podUpdateBound)
	rig.wantPodKept("the launcher can read the workspace, whatever the round's bound")
	if notices := rig.notices(); len(notices) != 1 || !strings.Contains(notices[0].Reason, "The work hold stopped") ||
		!strings.Contains(notices[0].Reason, errPassedOverRead.Error()) {
		t.Fatalf("past the bound the operator's side was told %+v, want one notice naming the held work", notices)
	}

	launcherReadsBefore := len(rig.rt.CallsOf("PodWorkspaceWork"))
	rig.intoRoundPod(worker)
	rig.handle(worker, supervise.RequestResume{Claim: rig.tokens[worker], By: supervise.SuspendedByOperator})
	rig.registerInto(worker, podUpdatePod)
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
		t.Fatalf("the tester's launch replaced the round's pod %+v, want the pod kept for the held work", replaced)
	}
	if got := len(rig.rt.CallsOf("PodWorkspaceWork")); got != launcherReadsBefore+1 {
		t.Fatalf("the launcher read %d times before the launch and %d after it, want a fresh read at launch", launcherReadsBefore, got)
	}
	rig.rt.FailWorkspaceWork(podUpdateIssue, nil)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
	rig.signal(worker, "a1b2c3d")
	rig.settleAll()
	rig.awaitSwept(worker, "its answer taken back once the read through it found nothing unpushed", func(c supervise.Claim) bool {
		return c.UpdateRound == podUpdateRound && c.UpdateSignalledAt == nil
	})
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the %s answered the round again, want none", len(calls), worker)
	}
	rig.awaitAsked(worker, podUpdateRound)
	asks := rig.asks()
	if want := "The round ends at " + podUpdateBound.Add(podUpdateGrace).UTC().Format(time.RFC3339); len(asks) == 0 ||
		asks[len(asks)-1].Role != worker || !strings.Contains(asks[len(asks)-1].Text, want) {
		t.Fatalf("the round's asks are %+v, want the last one the %s's, saying %q: a bound of the round's own length from the ask again", asks, worker, want)
	}
	rig.signal(worker, "a1b2c3d")
	rig.settleAll()
	rig.awaitReplacement(1, "once a role process runs in the pod to read the held work and the tester answered again")
	if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) == 0 || reads[len(reads)-1].Token != rig.tokens[worker] {
		t.Fatalf("the workspace was read %+v, want a read through the %s before the replacement", reads, worker)
	}
	if asked := rig.byIssueAsks(); len(asked) != 0 {
		t.Fatalf("the runtime was asked to replace the pod by issue %+v, want none", asked)
	}
	if c := rig.claimOf(held); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByHold {
		t.Fatalf("the %s is %s, suspended by %q, after the round; want it still held by the work hold", held, c.State, c.SuspendedBy)
	}
}

// A breaking-drift round must reject a replacement if the work hold stops a claim after the
// workspace read (replacementDue). The claim can leave work on disk that the read did not see.
// The next sweep reads the workspace again and replaces the pod only over a clean read.
//
// Here the tester has not answered when the round's bound comes, so the bound lets the
// replacement through, and the hold stops the tester while the runtime waits for the launch turn.
func TestWorkHoldAnUpdateRoundReadsAgainForAClaimTheHoldStopsBeforeTheLastWord(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleTester
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(stopped))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
	// The tree's record of the hold, as the close writes it (workflow's workHoldClose). The hold's
	// stop reads it, and a stop that finds no record makes no stop (supervise's readHoldForStop).
	if err := store.Transact(rig.ctx, rig.pool, func(_ context.Context, tx pgx.Tx) error {
		return rig.records.PutWorkHold(rig.ctx, tx, record.WorkHold{Project: "LEGION", Tree: podUpdateIssue, RootGeneration: 1,
			Step: record.DesignStepSpec, ArtifactID: "artifact-484", Version: 2, ClosedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("record the work hold of %s: %v", podUpdateIssue, err)
	}
	rig.drifts(roundBreakingDrift)

	rig.tick()
	for _, role := range passedOverWorkers {
		rig.awaitAsked(role, podUpdateRound)
	}
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		rig.handle(stopped, supervise.RequestSuspend{Claim: rig.tokens[stopped], By: supervise.SuspendedByHold,
			Reason: "the design gate of LEGION-208 closed", Deadline: rig.clock.Now().Add(2 * time.Minute)})
	})
	testwait.Eventually(t, "a sweep past the bound to reach the replacement", func() bool {
		rig.tick()
		return len(rig.notDue())+len(rig.replacements()) > 0
	})
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times with no read made for the %s, which the hold stopped after the sweep's read", len(calls), stopped)
	}
	if c := rig.claimOf(stopped); c.State != supervise.StateSuspended || !c.WorkHeld() {
		t.Fatalf("the %s is %s, suspended by %q; want it stopped by the work hold", stopped, c.State, c.SuspendedBy)
	}
	readsBefore := len(rig.rt.CallsOf("WorkspaceWork"))

	rig.awaitReplacement(1, "once a read made with the stopped claim held found nothing unpushed")
	if reads := len(rig.rt.CallsOf("WorkspaceWork")); reads <= readsBefore {
		t.Fatalf("the workspace was read %d times by the replacement, %d before the refusal; want a read made after the hold stopped the %s",
			reads, readsBefore, stopped)
	}
}

// R3's second and third rounds, over a drift that breaks the pod (roundBreakingDrift, R7 of
// #5285): the same claims over a read that finds an unpushed commit, and over a
// read that fails. Such a round replaces its pod whatever the read found, at the same point as
// over a read that finds no work (replacedOverPassedOverClaims). Its line names both suspended
// roles and the commit or the error, and one workspace-taken notice to the issue's architect names
// both roles, each with its state, and the commit or the error. The sweeps after the round's end
// tell nobody again.
//
// Where the work is, as the line and the notice say it, is roundKeptVolume's answer (#4550). On
// a kept volume made before the round opened, which the issue's next pod mounts, the notice says
// the work is still on that volume rather than lost, and the line says the volume is kept: nothing
// went with the pod. Over any other disk — an ephemeral one, or a kept volume made after the round
// opened — the line names no kept volume, and the notice says the pod and its disk are gone and
// the work is lost, whatever the read found. A notice that calls lost work safe tells a role not
// to do that work again.
func TestAnUpdateRoundNamesTheWorkItsSuspendedClaimsLeft(t *testing.T) {
	t.Parallel()
	// commitRead scripts a read that finds one unpushed commit, and foundCommit holds the
	// replacement's line to that read, whatever the disk.
	commitRead := func(rig *podUpdateRig) {
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	}
	foundCommit := func(t *testing.T, line map[string]any) {
		commits, _ := line["workspaceCommits"].([]any)
		if line["workspaceRead"] != "found work" || len(commits) != 1 || commits[0] != passedOverCommit || line["workspaceCommitCount"] != float64(1) {
			t.Errorf("the replacement's line names the read %+v, want one that found the commit %s", line, passedOverCommit)
		}
	}
	// madeBefore and madeAfter are when the issue's Sandbox made its kept volume: before the
	// round opened, and after it.
	madeBefore, madeAfter := podUpdateStart.Add(-time.Hour), podUpdateStart.Add(time.Minute)
	for _, tc := range []struct {
		name   string
		script func(*podUpdateRig)
		// line holds the replacement's line to what the read found.
		line func(t *testing.T, line map[string]any)
		// says is what the message must carry of the read.
		says string
		// keptVolumeAt is when the issue's Sandbox made the kept volume that is the pod's disk, as
		// roundKeptVolume reads it. nil is an ephemeral disk, which goes with the pod. Only a kept
		// volume made before the round opened is one that the issue's next pod mounts.
		keptVolumeAt *time.Time
	}{
		{name: "an unpushed commit", script: commitRead, line: foundCommit, says: passedOverCommit},
		{name: "an unpushed commit on a kept volume", script: commitRead, line: foundCommit, says: passedOverCommit, keptVolumeAt: &madeBefore},
		// A Sandbox made after the round opened holds a new volume, which holds nothing of the
		// round's pod.
		{name: "an unpushed commit on a kept volume made after the round opened", script: commitRead, line: foundCommit, says: passedOverCommit, keptVolumeAt: &madeAfter},
		{
			name:   "a read that fails",
			script: func(rig *podUpdateRig) { rig.rt.FailWorkspaceWork(podUpdateIssue, errPassedOverRead) },
			line: func(t *testing.T, line map[string]any) {
				if line["workspaceRead"] != "failed" || line["workspaceReadError"] != errPassedOverRead.Error() {
					t.Errorf("the replacement's line names the read %+v, want one that failed with %q", line, errPassedOverRead)
				}
			},
			says: errPassedOverRead.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, line := replacedOverPassedOverClaims(t, roundBreakingDrift, func(rig *podUpdateRig) {
				tc.script(rig)
				if tc.keptVolumeAt != nil {
					rig.rt.ScriptKeptVolume(podUpdateIssue, *tc.keptVolumeAt)
				}
			})
			tc.line(t, line)

			var messages []string
			for _, notice := range rig.architectNotices(record.WorkspaceTakenNotice) {
				messages = append(messages, notice.Reason)
			}
			if len(messages) != 1 {
				t.Fatalf("the architect was told %d times, want once: %q", len(messages), messages)
			}
			for _, want := range []string{"planner (suspended)", "reviewer (suspended)", tc.says} {
				if !strings.Contains(messages[0], want) {
					t.Errorf("the message does not name %q:\n%s", want, messages[0])
				}
			}
			// kept is whether the disk is a kept volume that the issue's next pod mounts
			// (roundKeptVolume): one made before the round opened.
			kept := tc.keptVolumeAt != nil && tc.keptVolumeAt.Before(podUpdateStart)
			if kept {
				if line["keptVolume"] != true {
					t.Errorf("the replacement's line says keptVolume=%v, want true: the disk is a kept volume that the issue's next pod mounts", line["keptVolume"])
				}
				for _, want := range []string{"Its disk is a kept volume, and the volume is still there.", "Work that is not on a branch at origin is on that volume."} {
					if !strings.Contains(messages[0], want) {
						t.Errorf("the message does not say %q:\n%s", want, messages[0])
					}
				}
				if strings.Contains(messages[0], "is lost") {
					t.Errorf("the message calls work lost on a kept volume that the issue's next pod mounts:\n%s", messages[0])
				}
			} else {
				if value, named := line["keptVolume"]; named {
					t.Errorf("the replacement's line says keptVolume=%v, want no kept volume: the disk went with the pod", value)
				}
				for _, want := range []string{"The pod and its disk are gone.", "Work that is not on a branch at origin is lost."} {
					if !strings.Contains(messages[0], want) {
						t.Errorf("the message does not say %q:\n%s", want, messages[0])
					}
				}
				if strings.Contains(messages[0], "kept volume") {
					t.Errorf("the message names a kept volume over a disk that went with the pod:\n%s", messages[0])
				}
			}

			rig.tick()
			rig.tick()
			if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 1 {
				t.Fatalf("the architect was told %d times after two more sweeps, want the once: %+v", len(told), told)
			}
		})
	}
}

// The round passed over the implementer, a claim the daemon suspended, and the implementer answers
// the round while the sweep decides the replacement: its machine decides the answer and waits on
// the store's write of it, which the test holds with a lock on the claim's row. A machine
// publishes a decision's claim only once that decision's write has answered (supervise's
// publishAnswered), so the view the sweep reads holds no answer yet, and the claim reads as one the
// round passed over that had not answered. The round waits for no answer of a claim it passed over,
// but before the round's bound the replacement names no claim whose machine is deciding something,
// since that decision may be its answer (replaceForRound): that sweep replaces nothing and reads
// nothing, as a masked claim costs a sweep (masked). Once the write lands, the next sweep makes the
// replacement. The read of the workspace is made before every replacement (readPodWorkspace, R7 of
// #5285), through the tester, and it finds work; the round is over a drift that breaks the pod, so
// the replacement takes the pod all the same. The keep, the line and the architect's notice read
// the claim as it holds its answer (noticeGroup): the implementer answered the round, so it pushed
// its work, and no claim is left that the round did not wait for and that had not answered. So the
// line names no claim under notWaitedFor, the architect's workspace-taken notice names no role, and
// the issue is written nothing.
func TestPodUpdateNamesNoPassedOverClaimThatAnsweredWhileItsMachineDecides(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon), readyWorker(claim.RoleTester))
	token := rig.tokens[claim.RoleImplementer]
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	rig.drifts(roundBreakingDrift)

	rig.tick()
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleTester, "c0ffee")
	rig.settleAll()
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times before the sweep the test holds the implementer's answer at, want none", n)
	}

	// The lock is taken on a context the pool sees no hold on, as a second session of the
	// database takes it, and it is let go before the rig stops the machines.
	lock, err := rig.pool.BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the locking transaction: %v", err)
	}
	unlock := func() { _ = lock.Rollback(context.Background()) }
	t.Cleanup(unlock)
	if _, err := lock.Exec(context.Background(), "select 1 from claims where token = $1 for update", string(token)); err != nil {
		t.Fatalf("lock the implementer's claim row: %v", err)
	}
	answering := rig.claimOf(claim.RoleImplementer)
	rig.sup.post(token, supervise.PodUpdateSignalled{Claim: token, Generation: answering.Generation, Session: answering.Session,
		Round: answering.UpdateRound, Head: "c0ffee"})
	m, _ := rig.sup.Machine(token)
	testwait.Eventually(t, "the implementer's machine to decide its answer and wait on the store's write of it", func() bool {
		_, deciding := m.Deciding().(supervise.PodUpdateSignalled)
		return deciding && waitingOnARowLock(t, rig.pool)
	})
	rig.tick()
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times at the sweep that read the implementer's machine deciding its answer, want none before the round's bound: "+
			"the replacement would name the implementer as a claim that had not answered", n)
	}
	unlock()

	rig.awaitClaim(claim.RoleImplementer, "its answer written", func(c supervise.Claim) bool {
		return c.UpdateSignalledAt != nil
	})
	rig.settleAll()
	rig.tick()
	if n := len(rig.replacements()); n != 1 {
		t.Fatalf("the pod was replaced %d times at the sweep after the answer's write, want once: the tester answered and the round passed over the implementer", n)
	}
	rig.awaitClaim(claim.RoleImplementer, "the round's end taken", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %+v, want one line", lines)
	}
	wantReadThroughTheTester(t, rig, lines[0], "found work")
	wantField(t, lines[0], "notWaitedFor")
	wantToldTaken(t, rig)
}

// R3's last round: a claim an operator suspended, restored as a boot restores it, beside a worker
// that answered. A person's hold is not the daemon's, so the round still asks for it and waits
// for it whatever its bound (dispatch://INFRA-2981 R5): the pod is not replaced before the bound
// or an hour past it, and the operator's side is told once, at the bound, naming the suspension.
// Once the operator resumes the claim and it answers, the pod is replaced, and nobody is told
// again.
func TestAnUpdateRoundStillWaitsPastItsBoundForAnOperatorSuspension(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), suspendedRole(claim.RoleTester, supervise.SuspendedByOperator))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")

	for _, at := range []time.Time{podUpdateStart, podUpdateBound.Add(-time.Minute), podUpdateBound, podUpdateBound.Add(time.Hour)} {
		rig.clockAt(at)
		rig.tick()
		rig.tick()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("at %s the pod was replaced %d times under the operator's suspension of the tester (bound %s)", at, len(calls), podUpdateBound)
		}
		if notices := rig.notices(); at.Before(podUpdateBound) && len(notices) != 0 {
			t.Fatalf("at %s, before the bound, the controller was told %+v", at, notices)
		}
	}
	notices := rig.notices()
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, "An operator suspended") {
		t.Fatalf("the controller was told %+v, want one notice naming the operator's suspension", notices)
	}
	wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: true, claim.RoleTester: false})

	rig.resumeInPod(claim.RoleTester)
	rig.signal(claim.RoleTester, "e4f5a6b")
	rig.awaitReplacement(1, "once the operator resumed the tester and it answered")
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times, want the one notice: %+v", len(notices), notices)
	}
}

// The read of the workspace is made before every replacement the round asks for (R7 of
// #5285), afresh each time, through the role whose process the pod is replaced
// through: a turn after a read voids it, so no read is kept for a later sweep.
func TestAnUpdateRoundReadsTheWorkspaceBeforeEachReplacement(t *testing.T) {
	t.Parallel()
	// No claim is passed over: two workers that answer, and a failed claim the round does not
	// wait for either. The line names the failed claim and the read, which found nothing.
	t.Run("no claim passed over", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
			podUpdateRole{role: claim.RolePlanner, state: supervise.StateFailed, session: true, contract: api.DaemonAPIVersion()})
		rig.drifts(podUpdateDrift)

		rig.tick()
		for _, role := range passedOverWorkers {
			rig.awaitAsked(role, podUpdateRound)
			rig.signal(role, "a1b2c3d")
		}
		rig.awaitReplacement(1, "once both workers answered")

		if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 {
			t.Fatalf("the workspace was read %+v, want one read before the replacement", reads)
		}
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || lines[0]["workspaceRead"] != "found no work" {
			t.Fatalf("the replacement was logged %+v, want one line that names the read that found no work", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RolePlanner)
	})

	// A claim the daemon suspended, the architect, sorts first in the group and has no process.
	// The one worker, the implementer, runs in the pod. Nothing is read while the implementer has
	// not answered. Once it answers, the last word refuses the replacement three times, each time
	// over a turn that starts while the replacement waits for the pod's launch turn, and then the
	// runtime fails the replacement once. The workspace is read before each of the five asks,
	// through the implementer, and nobody is told: each read found nothing.
	t.Run("before each of the sweeps that replace nothing", func(t *testing.T) {
		rig := newPodUpdateRig(t, suspendedRole(claim.RoleArchitect, supervise.SuspendedByDaemon), readyWorker(claim.RoleImplementer))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
		rig.drifts(podUpdateDrift)

		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.awaitRound(claim.RoleArchitect, podUpdateRound)
		for range 3 {
			rig.tick()
		}
		if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 0 {
			t.Fatalf("the workspace was read %+v while the implementer had not answered, want no read", reads)
		}

		token := rig.tokens[claim.RoleImplementer]
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		for refused := 1; refused <= 3; refused++ {
			rig.rt.HoldReplacePod(func() {
				rig.rt.HoldReplacePod(nil)
				rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
			})
			testwait.Eventually(t, fmt.Sprintf("the last word to refuse the replacement %d times", refused), func() bool {
				if len(rig.notDue()) < refused {
					rig.tick()
				}
				return len(rig.notDue()) >= refused
			})
			rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
		}
		rig.rt.FailReplacePod(errors.New("the Sandbox API refused the suspension"))
		rig.awaitReplacement(1, "that the runtime fails")

		rig.rt.FailReplacePod(nil)
		rig.awaitReplacement(2, "once the runtime replaces it")
		reads := rig.rt.CallsOf("WorkspaceWork")
		if asks := len(rig.notDue()) + len(rig.replacements()); len(reads) != asks {
			t.Fatalf("the workspace was read %d times over %d asks for the replacement, want one read before each", len(reads), asks)
		}
		for _, read := range reads {
			if read.Token != mustClaimToken(t, podUpdateIssue, claim.RoleImplementer) {
				t.Fatalf("the workspace was read %+v, want every read through the implementer, the one role whose process is in the pod", reads)
			}
		}
		if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
			t.Fatalf("the issue was written %q and the architect told %+v, want nothing: each read found nothing", messages, told)
		}
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || lines[0]["workspaceRead"] != "found no work" {
			t.Fatalf("the replacement was logged %+v, want one line naming the read that found nothing", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RoleArchitect)
	})

	// The round's bound lets the replacement through over a worker that never answered. The read
	// is made all the same, past the bound, and it found nothing, so nobody is told.
	t.Run("at the bound over a claim that has not answered", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
			suspendedRole(claim.RolePlanner, supervise.SuspendedByDaemon))
		rig.drifts(podUpdateDrift)

		rig.tick()
		for _, role := range passedOverWorkers {
			rig.awaitAsked(role, podUpdateRound)
		}
		rig.awaitRound(claim.RolePlanner, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.tick()
		rig.tick()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced %d times before the bound with the tester unanswered", len(calls))
		}

		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "at the bound, with the tester unanswered")
		if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 {
			t.Fatalf("the workspace was read %+v, want one read past the bound before the replacement", reads)
		}
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || lines[0]["atTheBound"] != true || lines[0]["workspaceRead"] != "found no work" {
			t.Fatalf("the replacement was logged %+v, want one line of a bounded end that names the read that found nothing", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RolePlanner)
		if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
			t.Fatalf("the issue was written %q and the architect told %+v, want nothing: the read found nothing", messages, told)
		}
	})
}
