package daemon

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

func TestAdmissionContinuationLive(t *testing.T) {
	// Not parallel: the script gives this proof one broker and one evidence directory.
	broker := os.Getenv(liveNATSURLEnv)
	if broker == "" {
		t.Skip("scripts/e2e/admission-continuation.sh supplies the proof's JetStream server")
	}
	trace := admissionTrace(t, "continuation")
	board := admissionBoard(t, broker)
	p := liveProof{t: t}
	p.step("continuations-at-a-full-ceiling", func() { admissionContinuation(t, board, broker, trace) })
	p.step("shared-rank-and-chains-longer-than-capacity", func() { admissionChains(t, board, broker, trace) })
	p.step("dispatch-levels-through-wakes-and-sandbox-pods", func() { admissionLevelPods(t, board, broker, trace) })
}

func admissionContinuation(t *testing.T, board *scratchDispatch, broker string, trace *admissionEvidence) {
	r := newAdmissionProject(t, board, broker, 1, trace, nil)
	r.bootProof()
	defer r.d.stop()
	a := r.file("Atlas continuation", "")
	r.todo(a)
	arch := r.architect(a)
	permit := r.permit(a.Key)
	b, c := r.file("Birch capacity holder", ""), r.file("Cedar forbidden contender", "")
	r.todo(b)
	r.todo(c)
	r.snapshot("A fills the ceiling", a.Key)
	r.forbidden(b.Key, c.Key)

	// There is genuinely free capacity during this wait. Cross every configured bound, one at
	// a time, and apply an actual Dispatch edit at each reading before checking forbidden starts.
	r.signals.bind(signals.Idle)
	ask := r.question(arch, a.Key)
	r.waitingForPerson(a.Key)
	r.snapshot("a person wait reserves nothing")
	for _, name := range signals.Names() {
		r.signals.bind(name)
		r.pulse(c, "binding "+name)
		r.snapshot("free capacity held only by " + name)
		r.forbidden(b.Key, c.Key)
		trace.put("signal-bound", name)
	}
	r.signals.bind("")
	r.pulse(c, "all signals clear")
	state := r.snapshot("B uses capacity released by A", b.Key)
	r.architect(b)
	held, calls := *state.Issues[b.Key].Slot, len(r.rt.Calls())
	r.on(a.Key)

	// The person's answer is the return's producer, not a synthetic admission pass. The slot
	// and processed mark must be inserted by the same transaction even though B still holds one.
	r.signals.bind(signals.Idle)
	before := arch.workedAlone()
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "Use the western region.", "expected_edited_at": nil}, nil)
	answered := r.board.newestEvent(a.Key, "ask.answered", nil)
	r.board.applied(answered)
	r.waitPhaseOf(a.Key, phase.Admitted)
	arch.awaitAlone(before + 1)
	r.snapshot("A's answer returns above the ceiling", a.Key, b.Key)
	r.samePass(a.Key, answered)
	r.keepsPermit(a.Key, permit)
	r.unchangedHolder(b.Key, held, calls)
	r.forbidden(c.Key)

	// Taking the label off a started tree does not leave the workflow. It must not revoke the
	// permit, including when that run next waits for its design's approval.
	r.patch(a.Key, map[string]any{"labels": []string{}})
	r.keepsPermit(a.Key, permit)
	r.gate(a, arch, true)
	r.waitingForPerson(a.Key)
	r.snapshot("design approval also reserves nothing", b.Key)
	r.signals.bind(signals.Provider)
	r.board.approve(a.PrimaryArtifactID)
	approved := r.board.newestEvent(a.Key, "artifact.approved", nil)
	r.board.applied(approved)
	r.waitPhaseOf(a.Key, phase.Planning)
	r.snapshot("approval resumes planning beside B", a.Key, b.Key)
	r.samePass(a.Key, approved)
	r.keepsPermit(a.Key, permit)
	r.unchangedHolder(b.Key, held, calls)
	r.forbidden(c.Key)
	r.walkTodaysLine() // Exercise the still-supported retro phase as well as the current line.
	r.finishStep(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	r.snapshot("the next phase needs no admission", a.Key, b.Key)

	x := r.file("Xenon child awaiting release", a.Key)
	r.patch(x.Key, map[string]any{"status": "backlog"})
	r.release(arch, x)
	r.waitPhaseOf(a.Key, phase.AwaitingChildren)
	r.snapshot("a parent reserves nothing for its open child", b.Key)
	r.forbidden(c.Key, x.Key)
	r.signals.bind(signals.Queue)
	xDone := r.patch(x.Key, map[string]any{"status": "done"})
	r.waitPhaseOf(a.Key, phase.Implementing)
	r.snapshot("the child's completion restores A at a full ceiling", a.Key, b.Key)
	r.samePass(a.Key, r.applied(x.Key, xDone.LastSeq))
	r.keepsPermit(a.Key, permit)
	r.unchangedHolder(b.Key, held, calls)
	imp := r.take(claim.RoleImplementer)

	prerequisite := r.board.create(asPerson, "External prerequisite", map[string]any{"force": true})
	r.patch(prerequisite.Key, map[string]any{"status": "in_progress"})
	r.patch(a.Key, map[string]any{"blocked_by": []string{prerequisite.Key}})
	r.snapshot("an unfinished prerequisite releases A's capacity", b.Key)
	r.keepsPermit(a.Key, permit)
	r.forbidden(c.Key)
	r.signals.bind(signals.Kills)
	pDone := r.patch(prerequisite.Key, map[string]any{"status": "done"})
	r.snapshot("the prerequisite's completion restores A beside B", a.Key, b.Key)
	r.samePass(a.Key, r.applied(prerequisite.Key, pDone.LastSeq))
	r.unchangedHolder(b.Key, held, calls)
	r.keepsPermit(a.Key, permit)
	r.github.open(claim.IssueBranch(a.Key), r.number)
	r.finish(imp, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	r.snapshot("testing counts once", a.Key, b.Key)
	r.finishStep(claim.RoleTester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.reviewStep(phase.Accepting)
	r.snapshot("acceptance counts once", a.Key, b.Key)

	r.signals.bind(signals.Approvals)
	code, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: arch.grant(), Issue: a.Key, To: phase.Implementing, Reason: "Acceptance requires one additional invariant."}, false)
	if code != http.StatusOK {
		t.Fatalf("send-back: %d %s", code, body)
	}
	r.waitPhaseOf(a.Key, phase.Implementing)
	r.snapshot("send-back keeps the same counted run", a.Key, b.Key)
	r.keepsPermit(a.Key, permit)
	r.unchangedHolder(b.Key, held, calls)
	r.forbidden(c.Key)
	r.finishStep(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "revised", Commit: stepRecordsHead}, phase.Testing)
	r.finishStep(claim.RoleTester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.reviewStep(phase.Accepting)
	r.accept()
	if retro := r.snapshot("retro counts once", a.Key, b.Key); retro.Issues[a.Key].Phase != phase.Retro {
		t.Fatalf("%s counted in %s, want its retro", a.Key, retro.Issues[a.Key].Phase)
	}
	r.finishStep(claim.RoleImplementer, "", r.retroCompletion(&stepRecordsRating), phase.Merging)
	r.snapshot("merging counts once", a.Key, b.Key)
	merger := r.take(claim.RoleMerger)
	merger.endTurn()
	r.keepsPermit(a.Key, permit)
	r.unchangedHolder(b.Key, held, calls)
	r.forbidden(c.Key)
	r.merge()
	r.waitPhaseOf(a.Key, phase.Done)
	r.snapshot("A finished but B still fills the ceiling", b.Key)
	r.forbidden(c.Key)
	r.signals.bind("")
	r.pulse(c, "signals and count checked together")
	r.forbidden(c.Key)
	r.endByPerson(b)
	r.architect(c)
	r.snapshot("C starts only below the ceiling", c.Key)
	r.endByPerson(c)
	r.snapshot("all runs ended")
}

func admissionChains(t *testing.T, board *scratchDispatch, broker string, trace *admissionEvidence) {
	r := newAdmissionProject(t, board, broker, 1, trace, func(c *config.Config) { c.Gates.Design = []record.DesignStep{} })
	r.bootProof()
	defer r.d.stop()
	holder := r.file("Rank occupant", "")
	r.todo(holder)
	r.architect(holder)
	one, two, three := r.file("First ranked candidate", ""), r.file("Second ranked candidate", ""), r.file("Third ranked candidate", "")
	// Equal numeric levels leave the shared effective rank, not creation order, decisive.
	r.patch(three.Key, map[string]any{"rank": map[string]string{"before": one.Key}})
	for _, issue := range []scratchIssue{one, two, three} {
		r.todo(issue)
	}
	admissionWait(t, "Dispatch's shared order", func() bool {
		s := r.d.state()
		return s.Admission.Rank != nil && s.Admission.Rank.ReadAt != nil && s.Admission.Rank.Unread == nil &&
			slices.Equal(s.Admission.Rank.Order, []string{three.Key, one.Key, two.Key})
	})
	r.forbidden(one.Key, two.Key, three.Key)
	r.endByPerson(holder)
	for _, issue := range []scratchIssue{three, one, two} {
		architect := r.architect(issue)
		r.gate(issue, architect, false)
		r.snapshot("shared-rank winner "+issue.Key, issue.Key)
		worker := r.take(claim.RolePlanner)
		worker.endTurn()
		r.endByPerson(issue)
	}

	// Three generations of parent/child work exceed the one-row ceiling. Every admitted child
	// receives its actual planner task; every parent returns after its own last child ends.
	root := r.file("Parent chain root", "")
	r.todo(root)
	rootArch := r.architect(root)
	r.gate(root, rootArch, false)
	child := r.file("Child chain midpoint", root.Key)
	r.patch(child.Key, map[string]any{"status": "backlog"})
	r.release(rootArch, child)
	r.waitPhaseOf(root.Key, phase.AwaitingChildren)
	r.snapshot("child takes its parent's released capacity", child.Key)
	r.on(root.Key)
	childArch := r.workerOf(child.Key, claim.RoleArchitect)
	planner := r.workerOf(child.Key, claim.RolePlanner)
	prompt := planner.take()
	trace.put("runtime-task", map[string]any{"claim": planner.token, "task": prompt.Message, "delivery": prompt.DeliveryID})
	planner.endTurn()
	grandchild := r.file("Grandchild chain endpoint", child.Key)
	r.patch(grandchild.Key, map[string]any{"status": "backlog"})
	r.release(childArch, grandchild)
	r.waitPhaseOf(child.Key, phase.AwaitingChildren)
	r.snapshot("grandchild takes its waiting ancestors' capacity", grandchild.Key)
	last := r.workerOf(grandchild.Key, claim.RolePlanner)
	prompt = last.take()
	trace.put("runtime-task", map[string]any{"claim": last.token, "task": prompt.Message, "delivery": prompt.DeliveryID})
	last.endTurn()
	r.endByPerson(grandchild)
	r.waitPhaseOf(child.Key, phase.Planning)
	r.snapshot("child returns after its child ends", child.Key)
	prompt = planner.take()
	trace.put("runtime-task", map[string]any{"claim": planner.token, "task": prompt.Message, "delivery": prompt.DeliveryID})
	planner.endTurn()
	r.endByPerson(child)
	r.waitPhaseOf(root.Key, phase.Planning)
	r.snapshot("root returns after the entire child chain", root.Key)
	r.on(root.Key)
	rootPlanner := r.take(claim.RolePlanner)
	rootPlanner.endTurn()
	r.endByPerson(root)

	// All links are actual HTTP writes to Dispatch, including the refused cycle and literal
	// self-link. A fake response or a state-only fixture cannot satisfy these assertions.
	end := r.file("Cross tree endpoint", "")
	middle := r.file("Cross tree bridge", "")
	front := r.file("Cross tree beginning", "")
	r.patch(middle.Key, map[string]any{"blocked_by": []string{end.Key}})
	r.patch(front.Key, map[string]any{"blocked_by": []string{middle.Key}})
	for _, issue := range []scratchIssue{front, middle, end} {
		r.todo(issue)
	}
	code, answer := dispatchAnswerAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+end.Key,
		map[string]any{"blocked_by": []string{front.Key}}, asPerson)
	if code < 400 || !strings.Contains(string(answer), `"code":"DEPENDENCY_CYCLE"`) || !strings.Contains(string(answer), end.Key) {
		t.Fatalf("real dependency-cycle refusal: %d %s; want DEPENDENCY_CYCLE naming %s", code, answer, end.Key)
	}
	trace.put("dependency-cycle-refused", jsonAnswer(code, answer))
	code, answer = dispatchAnswerAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+end.Key,
		map[string]any{"blocked_by": []string{end.Key}}, asPerson)
	if code < 400 || !strings.Contains(string(answer), `"code":"BLOCKED_BY_INPUT"`) {
		t.Fatalf("literal self-link: %d %s; want BLOCKED_BY_INPUT", code, answer)
	}
	trace.put("self-link-refused", jsonAnswer(code, answer))
	for _, issue := range []scratchIssue{end, middle, front} {
		architect := r.architect(issue)
		r.gate(issue, architect, false)
		r.snapshot("cross-tree dependency winner "+issue.Key, issue.Key)
		worker := r.take(claim.RolePlanner)
		worker.endTurn()
		r.endByPerson(issue)
	}
	r.snapshot("both chains finished")
	fmt.Println("   parent/child and cross-tree chains each exceed capacity 1 and reach done")
}

func jsonAnswer(code int, answer []byte) map[string]any {
	return map[string]any{"status": code, "body": string(answer)}
}
