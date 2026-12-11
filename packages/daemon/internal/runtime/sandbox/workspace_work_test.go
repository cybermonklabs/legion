package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The workspace read is asked of the shim of the named claim, over that claim's connection, and
// only where the claim's recorded process runs in the issue's own running pod: a claim with no
// process, one whose recorded pod is not the running one, and one with no connection are each a
// refusal naming why, never an answer of no work, and no shim is asked. The answer the shim gives
// is the runtime's, asked within the runtime's slow-command budget (Options.SlowCommandTimeout),
// and names the pod the claim records.
func TestWorkspaceWorkAsksTheRoleOfTheRunningPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	stale := sandboxLocator(workerToken, "uid-pod-stale")
	stored := func(locator *runtime.Locator) {
		g.store.mu.Lock()
		defer g.store.mu.Unlock()
		g.store.claims = []supervise.Claim{{
			Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: locator,
		}}
	}
	conn := fake.NewConn()
	want := runtime.WorkspaceWork{Head: strings.Repeat("a", 40), Changed: true, Commits: []string{strings.Repeat("b", 40)}, Count: 1}
	conn.SetWorkspaceWork(want)

	for _, refusal := range []struct {
		name     string
		locator  *runtime.Locator
		register bool
		says     string
	}{
		{name: "a claim with no process", locator: nil, register: true, says: "holds no role process to read it"},
		{name: "a claim whose recorded pod is not the running one", locator: &stale, register: true, says: "is not in its running issue pod"},
		{name: "a claim with no connection", locator: &loc, register: false, says: "has no connection to ask over"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			stored(refusal.locator)
			g.conns.Remove(workerToken)
			if refusal.register {
				g.conns.Register(workerToken, conn)
			}
			got, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
			if err == nil || !strings.Contains(err.Error(), refusal.says) {
				t.Fatalf("WorkspaceWork = %+v, %v; want a refusal saying %q", got, err, refusal.says)
			}
			if reads := conn.WorkspaceWorkReads(); len(reads) != 0 {
				t.Fatalf("the shim was asked %+v for a claim the runtime refuses", reads)
			}
		})
	}

	stored(&loc)
	g.conns.Register(workerToken, conn)
	got, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != want.Head || got.Changed != want.Changed || !slices.Equal(got.Commits, want.Commits) || got.Count != want.Count ||
		got.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("WorkspaceWork = %+v, want the shim's reading %+v in pod %s", got, want, loc.Sandbox.PodUID)
	}
	reads := conn.WorkspaceWorkReads()
	if len(reads) != 1 || reads[0].Issue != testTree || reads[0].Timeout != testSlowCommandTimeout {
		t.Fatalf("the shim was asked %+v, want one read of %s within %v, the runtime's SlowCommandTimeout", reads, testTree, testSlowCommandTimeout)
	}
}

// The reviewer works in a clone of its own (workspace.ReviewLocation), and a role's shim reads the
// workspace its LEGION_WORKSPACE names, so the reviewer's shim cannot see the working copy or the
// local commits of the issue workspace that every other role shares. A read of that workspace
// through the reviewer — the idle release's and a left pod's close in reviewing, whose phase
// worker is the reviewer, and a pod round's through a reviewer's process — is made by the launcher
// of the pod the reviewer's process runs in, which reads the issue workspace. Here the tester left
// a change in the issue's working copy and the reviewer's own clone is clean: the read through the
// reviewer finds the change and names the reviewer's pod, so a release that reads it declines, and
// the reviewer's shim is asked nothing.
// The control is the read through the tester, which the tester's own shim makes.
func TestAReadThroughTheReviewerIsItsPodLauncherReadOfTheIssueWorkspace(t *testing.T) {
	t.Parallel()
	issueHead, cloneHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: issueHead, Changed: true}))
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the reviewer runs in pod %s and the tester in %s, want the issue's one pod", reviewer.Sandbox.PodUID, tester.Sandbox.PodUID)
	}
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &tester},
		{Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer},
	}
	g.store.mu.Unlock()
	clone, shared := fake.NewConn(), fake.NewConn()
	clone.SetWorkspaceWork(runtime.WorkspaceWork{Head: cloneHead})
	shared.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(otherToken, clone)
	g.conns.Register(workerToken, shared)

	work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, nil)
	if err != nil {
		t.Fatalf("the read through the reviewer: %v", err)
	}
	if !work.HoldsWork() || !work.Changed || work.Head != issueHead || work.PodUID != reviewer.Sandbox.PodUID {
		t.Fatalf("the read through the reviewer = %+v, want the tester's change in the issue workspace at %s, read in pod %s",
			work, issueHead, reviewer.Sandbox.PodUID)
	}
	if reads := clone.WorkspaceWorkReads(); len(reads) != 0 {
		t.Fatalf("the reviewer's shim, which reads only its own clone, was asked %+v", reads)
	}

	work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil || !work.Changed || work.Head != issueHead {
		t.Fatalf("control: the read through the tester = %+v, %v; want its shim's reading of the change at %s", work, err, issueHead)
	}
	if reads := shared.WorkspaceWorkReads(); len(reads) != 1 {
		t.Fatalf("control: the tester's shim was asked %+v, want one read", reads)
	}
}

// The project release's read for unpushed work is never made through the reviewer: its shim reads
// its own clone of the issue (workspace.ReviewLocation), and would answer none of the unpushed
// work of the issue workspace every other role shares. ReadUnpushed refuses the reviewer before it
// makes any connection, though the reviewer's process runs in the issue's pod and its shim is
// connected, and the reviewer's shim is asked nothing. The control is the read through the tester,
// which the tester's own shim answers.
func TestReadUnpushedRefusesTheReviewer(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &tester},
		{Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer},
	}
	g.store.mu.Unlock()
	clone, shared := fake.NewConn(), fake.NewConn()
	shared.SetUnpushedWork(runtime.UnpushedWork{Commits: 1, WorkingCopyChanged: true})
	g.conns.Register(otherToken, clone)
	g.conns.Register(workerToken, shared)
	read := runtime.UnpushedRead{Issue: testTree, Sessions: []string{"ses_tester"}}

	work, err := g.r.ReadUnpushed(g.ctx, read, otherToken)
	want := "read " + testTree + "'s workspace for unpushed work: the reviewer's shim reads its own clone of the issue, not the issue workspace"
	if err == nil || err.Error() != want || work != (runtime.UnpushedWork{}) {
		t.Fatalf("the read through the reviewer = %+v, %v; want the refusal %q", work, err, want)
	}
	if reads := clone.UnpushedReads(); len(reads) != 0 {
		t.Fatalf("the reviewer's shim, which reads only its own clone, was asked %+v", reads)
	}

	work, err = g.r.ReadUnpushed(g.ctx, read, workerToken)
	if err != nil || work.Commits != 1 || !work.WorkingCopyChanged {
		t.Fatalf("control: the read through the tester = %+v, %v; want its shim's count of one commit", work, err)
	}
	if reads := shared.UnpushedReads(); len(reads) != 1 || reads[0].Issue != testTree {
		t.Fatalf("control: the tester's shim was asked %+v, want one read of %s", reads, testTree)
	}
}

// ReadUnpushed reads through the picked claim's own locator and connection, not the role's own
// token: a keyed claim (`implementer-2`) answers the read while `implementer`'s own token holds no
// claim, and a keyed claim whose role is the reviewer is still refused before any connection.
func TestReadUnpushedReadsThroughAKeyedClaim(t *testing.T) {
	t.Parallel()
	secondReviewer := claim.Token("legion-legion-legion-208-reviewer-2")
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
		"implementer-2": claim.RoleImplementer,
		"reviewer-2":    claim.RoleReviewer,
	}))
	keyed := g.spawn(testSpec(t, secondImplementer, claim.RoleImplementer, testTree))
	reviewer := g.spawn(testSpec(t, secondReviewer, claim.RoleReviewer, testTree))
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: secondImplementer, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleImplementer, Locator: &keyed},
		{Token: secondReviewer, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer},
	}
	g.store.mu.Unlock()
	shared, clone := fake.NewConn(), fake.NewConn()
	shared.SetUnpushedWork(runtime.UnpushedWork{Commits: 2, WorkingCopyChanged: true})
	g.conns.Register(secondImplementer, shared)
	g.conns.Register(secondReviewer, clone)
	read := runtime.UnpushedRead{Issue: testTree, Sessions: []string{"ses_impl_2"}}

	work, err := g.r.ReadUnpushed(g.ctx, read, secondImplementer)
	if err != nil || work.Commits != 2 || !work.WorkingCopyChanged {
		t.Fatalf("the read through keyed claim %s = %+v, %v; want 2 commits and a changed working copy", secondImplementer, work, err)
	}
	if reads := shared.UnpushedReads(); len(reads) != 1 || reads[0].Issue != testTree {
		t.Fatalf("the keyed claim's shim was asked %+v, want one read of %s", reads, testTree)
	}

	work, err = g.r.ReadUnpushed(g.ctx, read, secondReviewer)
	want := "read " + testTree + "'s workspace for unpushed work: the reviewer's shim reads its own clone of the issue, not the issue workspace"
	if err == nil || err.Error() != want || work != (runtime.UnpushedWork{}) {
		t.Fatalf("the read through keyed reviewer %s = %+v, %v; want the refusal %q", secondReviewer, work, err, want)
	}
	if reads := clone.UnpushedReads(); len(reads) != 0 {
		t.Fatalf("the keyed reviewer's shim was asked %+v, want nothing", reads)
	}
}

// cannotRead is the error a role's connection answers a workspace read with where its shim was
// built before the read, as internal/stream's Conn.WorkspaceWork answers it: an error that is
// runtime.ErrShimCannotReadWorkspace and carries Oh My Pi's words (runtime.RefusalReason).
type cannotRead struct{ reason string }

func (e cannotRead) Error() string         { return "worker-stream: refused workspace-work: " + e.reason }
func (e cannotRead) RefusalReason() string { return e.reason }
func (e cannotRead) Is(target error) bool  { return target == runtime.ErrShimCannotReadWorkspace }

// unknownCommand is Oh My Pi's words for the workspace read a shim built before it sent on.
const unknownCommand = "Unknown command: workspace-work"

// recordClaims has the rig's store hold a claim of testTree for each of locs, with the role its
// token names, each recording its process at that locator.
func recordClaims(t *testing.T, g *rig, locs ...runtime.Locator) {
	t.Helper()
	claims := make([]supervise.Claim, 0, len(locs))
	for _, loc := range locs {
		slot, ok := loc.Claim.Slot()
		if !ok {
			t.Fatalf("%s names no role", loc.Claim)
		}
		claims = append(claims, supervise.Claim{Token: loc.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.Role(slot), Locator: &loc})
	}
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	g.store.claims = claims
}

// launcherReads is each workspace read the rig's fake launcher of token was sent.
func launcherReads(g *rig, token claim.Token) []shimwire.WorkspaceWork {
	var reads []shimwire.WorkspaceWork
	for _, frame := range g.sent(token) {
		if read, ok := frame.(shimwire.WorkspaceWork); ok {
			reads = append(reads, read)
		}
	}
	return reads
}

// A shim built before the workspace read cannot make it (runtime.ErrShimCannotReadWorkspace), and
// the read of its role goes to a launcher of the same pod whose hello said it reads a workspace.
// The shim is asked once, the launcher once with the ordinary scope and the merged heads the shim
// was sent, and the answer is the launcher's reading, which names the role's pod.
func TestAShimThatCannotReadFallsBackToItsPodsReadingLauncher(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("e", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: head, Changed: true}))
	tester := g.spawn(workerSpec(t))
	recordClaims(t, g, tester)
	conn := fake.NewConn()
	conn.FailWorkspaceWork(cannotRead{unknownCommand})
	g.conns.Register(workerToken, conn)
	heads := []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads)
	if err != nil || work.Head != head || !work.Changed || work.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the read through the tester = %+v, %v; want the launcher's reading of the change at %s in pod %s", work, err, head, tester.Sandbox.PodUID)
	}
	if reads := conn.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the tester's shim was asked %+v, want one read that carries the merged heads %q", reads, heads)
	}
	if reads := launcherReads(g, workerToken); len(reads) != 1 || reads[0].Issue != testTree || reads[0].AllHeads || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the pod's launcher was sent %+v, want one read of %s with the ordinary scope and the merged heads %q", reads, testTree, heads)
	}
}

// A pod whose role shims cannot read and whose connected launchers all said nothing of reading a
// workspace has no reader: the read is a *runtime.NoWorkspaceReaderError, also through the wrap of
// a caller, that names the issue, the pod and each reader the runtime could not use, and says that
// a shim refused the read (ShimRefused). The tester's shim refuses by its frame. Every role of a
// pod runs one image, so the shim of the implementer, the other role in the pod, refuses too, and
// the runtime does not ask it. The tester's shim is asked once, the implementer's not at all, and
// no launcher is sent a read.
func TestAPodWithNoReaderIsANoWorkspaceReaderError(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	implementer := g.spawn(testSpec(t, implementerToken, claim.RoleImplementer, testTree))
	pod := tester.Sandbox.PodUID
	if implementer.Sandbox.PodUID != pod {
		t.Fatalf("the implementer runs in pod %s and the tester in %s, want the issue's one pod", implementer.Sandbox.PodUID, pod)
	}
	recordClaims(t, g, tester, implementer)
	shims := map[claim.Token]*fake.Conn{}
	for _, token := range []claim.Token{workerToken, implementerToken} {
		conn := fake.NewConn()
		conn.FailWorkspaceWork(cannotRead{unknownCommand})
		g.conns.Register(token, conn)
		shims[token] = conn
	}

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if work.HoldsWork() || work.PodUID != pod {
		t.Fatalf("the read = %+v, want no work, in pod %s", work, pod)
	}
	for name, got := range map[string]error{"the runtime's error": err, "a caller's wrap": fmt.Errorf("outbox: check the release: %w", err)} {
		var noReader *runtime.NoWorkspaceReaderError
		if !errors.As(got, &noReader) || !errors.Is(got, runtime.ErrNoWorkspaceReader) {
			t.Fatalf("%s = %v, want a NoWorkspaceReaderError", name, got)
		}
		if noReader.Issue != testTree || noReader.PodUID != pod || len(noReader.Evidence) != 3 || !noReader.ShimRefused {
			t.Fatalf("%s = %+v, want issue %s, pod %s, three readers as evidence and a shim's refusal", name, noReader, testTree, pod)
		}
		evidence := strings.Join(noReader.Evidence, "\n")
		for _, says := range []string{"shim of " + string(workerToken), unknownCommand,
			"launcher " + string(workerToken), "launcher " + string(implementerToken)} {
			if !strings.Contains(evidence, says) {
				t.Fatalf("%s's evidence %q does not say %q", name, noReader.Evidence, says)
			}
		}
		if strings.Contains(evidence, "shim of "+string(implementerToken)) {
			t.Fatalf("%s's evidence %q names the implementer's shim, which the runtime does not ask", name, noReader.Evidence)
		}
		for _, says := range []string{testTree, pod} {
			if !strings.Contains(got.Error(), says) {
				t.Fatalf("%s = %v, want its text to name %s", name, got, says)
			}
		}
	}
	for token, conn := range shims {
		want := 0
		if token == workerToken {
			want = 1
		}
		if reads := conn.WorkspaceWorkReads(); len(reads) != want {
			t.Fatalf("the shim of %s was asked %+v, want %d reads", token, reads, want)
		}
		if reads := launcherReads(g, token); len(reads) != 0 {
			t.Fatalf("the launcher of %s, which reads no workspace, was sent %+v", token, reads)
		}
	}
}

// Only a connected, ready launcher of the pod tells the runtime that the pod has no reader. With
// none, the runtime cannot tell yet: the read is an ordinary error that names the shim's refusal,
// never runtime.ErrNoWorkspaceReader, and the caller asks again later. A shim that knows the read
// and fails it, by its refusal in its own result frame or with no answer in time, is an ordinary
// failed read too, and no other reader is asked, the pod's reading launcher included.
func TestAnUnknownLauncherStateIsAnOrdinaryFailedRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: strings.Repeat("e", 40)}))
	tester := g.spawn(workerSpec(t))
	recordClaims(t, g, tester)
	conn := fake.NewConn()
	g.conns.Register(workerToken, conn)

	for _, failed := range []struct {
		name string
		err  error
	}{
		{"the shim's refusal in its result frame", errors.New("worker-stream: legion-legion-legion-208-tester refused workspace-work: jj: the working copy is stale")},
		{"no answer in time", fmt.Errorf("worker-stream: legion-legion-legion-208-tester workspace-work: %w", runtime.ErrNoAnswer)},
	} {
		conn.FailWorkspaceWork(failed.err)
		work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
		if !errors.Is(err, failed.err) || errors.Is(err, runtime.ErrNoWorkspaceReader) || work.HoldsWork() {
			t.Fatalf("%s: the read = %+v, %v; want the shim's failed read, not ErrNoWorkspaceReader", failed.name, work, err)
		}
	}
	if reads := launcherReads(g, workerToken); len(reads) != 0 {
		t.Fatalf("the pod's launcher was sent %+v after the shim's ordinary failures, want none", reads)
	}

	conn.FailWorkspaceWork(cannotRead{unknownCommand})
	launcherSessionOf(g, workerToken).close()
	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || !strings.Contains(err.Error(), "cannot tell yet") ||
		!strings.Contains(err.Error(), unknownCommand) || work.HoldsWork() || work.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the read with no launcher of the pod connected = %+v, %v; want an ordinary error that names the shim's refusal and pod %s",
			work, err, tester.Sandbox.PodUID)
	}
}

// The fallback reads only through a reader of the role's own pod. A launcher of the issue that
// says it reads a workspace, but runs in another pod, is never asked and never counted: with the
// pod's own launcher connected and silent, the pod has no reader, and with no launcher of the pod
// connected, the runtime cannot tell yet.
func TestAFallbackReadCannotUseAnotherPodsLauncher(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	pod := tester.Sandbox.PodUID
	recordClaims(t, g, tester)
	conn := fake.NewConn()
	conn.FailWorkspaceWork(cannotRead{unknownCommand})
	g.conns.Register(workerToken, conn)
	other := readingLauncher(t, g, rootToken, "uid-another-pod")

	_, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	var noReader *runtime.NoWorkspaceReaderError
	if !errors.As(err, &noReader) || noReader.PodUID != pod {
		t.Fatalf("the read = %v, want a NoWorkspaceReaderError of pod %s", err, pod)
	}
	if strings.Contains(err.Error(), string(rootToken)) || strings.Contains(err.Error(), "uid-another-pod") {
		t.Fatalf("the read = %v, which names the launcher of another pod", err)
	}

	launcherSessionOf(g, workerToken).close()
	_, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || !strings.Contains(err.Error(), "cannot tell yet") {
		t.Fatalf("the read with no launcher of pod %s connected = %v, want an ordinary error", pod, err)
	}
	if reads := other.Load(); reads != 0 {
		t.Fatalf("the launcher of another pod was sent %d reads, want none", reads)
	}
}

// The reviewer's shim reads its own clone, so a read through the reviewer never asks it. Where no
// launcher of the pod reads a workspace, here a pod whose launchers said nothing of it, the shim of
// another role in the pod reads the issue workspace, with the merged heads the read was given, and
// its answer names the pod.
func TestTheReviewerFallsBackToAnotherRolesShimNotItsClone(t *testing.T) {
	t.Parallel()
	issueHead, cloneHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the reviewer runs in pod %s and the tester in %s, want the issue's one pod", reviewer.Sandbox.PodUID, tester.Sandbox.PodUID)
	}
	recordClaims(t, g, tester, reviewer)
	clone, shared := fake.NewConn(), fake.NewConn()
	clone.SetWorkspaceWork(runtime.WorkspaceWork{Head: cloneHead})
	shared.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(otherToken, clone)
	g.conns.Register(workerToken, shared)

	heads := []string{strings.Repeat("b", 40)}
	work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
	if err != nil || work.Head != issueHead || !work.Changed || work.PodUID != reviewer.Sandbox.PodUID {
		t.Fatalf("the read through the reviewer = %+v, %v; want the tester's shim's reading of the change at %s in pod %s",
			work, err, issueHead, reviewer.Sandbox.PodUID)
	}
	if reads := clone.WorkspaceWorkReads(); len(reads) != 0 {
		t.Fatalf("the reviewer's shim, which reads only its own clone, was asked %+v", reads)
	}
	if reads := shared.WorkspaceWorkReads(); len(reads) != 1 || reads[0].Issue != testTree || reads[0].Timeout != testSlowCommandTimeout ||
		!slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the tester's shim was asked %+v, want one read of %s within %v that carries the merged heads %q", reads, testTree, testSlowCommandTimeout, heads)
	}
	for _, token := range []claim.Token{workerToken, otherToken} {
		if reads := launcherReads(g, token); len(reads) != 0 {
			t.Fatalf("the launcher of %s, which reads no workspace, was sent %+v", token, reads)
		}
	}
}

// A read through the reviewer asks no shim of its own, so where no other shim of the pod refused
// the read by its frame, only the shims the runtime could ask say whether the pod's shims read.
// While another role's claim records a process in the pod whose shim cannot be asked (here no
// connection, as after a reconnect that has not come yet), the runtime cannot tell yet: an
// ordinary error that names that claim, never runtime.ErrNoWorkspaceReader, though every launcher
// of the pod is silent. One shim's refusal by its frame speaks for the pod's one image, so with the
// tester's refusal the pod has no reader, though the implementer is still unasked, and the error
// says a shim refused (ShimRefused). So does a pod in which no other role's claim records a
// process, whose error says no shim was asked. The reviewer's own shim is asked nothing.
func TestAReviewerReadWithAnUnaskableRoleIsNotANoReader(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	implementer := g.spawn(testSpec(t, implementerToken, claim.RoleImplementer, testTree))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	pod := reviewer.Sandbox.PodUID
	if tester.Sandbox.PodUID != pod || implementer.Sandbox.PodUID != pod {
		t.Fatalf("the tester runs in pod %s, the implementer in %s and the reviewer in %s, want the issue's one pod",
			tester.Sandbox.PodUID, implementer.Sandbox.PodUID, pod)
	}
	clone := fake.NewConn()
	clone.SetWorkspaceWork(runtime.WorkspaceWork{Head: strings.Repeat("c", 40)})
	g.conns.Register(otherToken, clone)
	g.conns.Remove(workerToken)
	g.conns.Remove(implementerToken)

	recordClaims(t, g, tester, implementer, reviewer)
	work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, nil)
	if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || !strings.Contains(err.Error(), "could not be asked") ||
		!strings.Contains(err.Error(), string(workerToken)) || !strings.Contains(err.Error(), string(implementerToken)) ||
		work.HoldsWork() || work.PodUID != pod {
		t.Fatalf("the read with no shim of the pod asked = %+v, %v; want an ordinary error that names the tester and the implementer, in pod %s",
			work, err, pod)
	}

	refusing := fake.NewConn()
	refusing.FailWorkspaceWork(cannotRead{unknownCommand})
	g.conns.Register(workerToken, refusing)
	_, err = g.r.WorkspaceWork(g.ctx, testTree, otherToken, nil)
	var noReader *runtime.NoWorkspaceReaderError
	if !errors.As(err, &noReader) || noReader.PodUID != pod || !strings.Contains(strings.Join(noReader.Evidence, "\n"), "shim of "+string(workerToken)) ||
		!noReader.ShimRefused {
		t.Fatalf("the read after the tester's shim refused by its frame = %v (%+v), want a NoWorkspaceReaderError of pod %s that names that shim and its refusal", err, noReader, pod)
	}

	recordClaims(t, g, reviewer)
	_, err = g.r.WorkspaceWork(g.ctx, testTree, otherToken, nil)
	if !errors.As(err, &noReader) || noReader.PodUID != pod || strings.Contains(strings.Join(noReader.Evidence, "\n"), "shim of") || noReader.ShimRefused {
		t.Fatalf("the read with no other role's process in the pod = %v (%+v), want a NoWorkspaceReaderError of pod %s whose evidence is its launchers and that asked no shim", err, noReader, pod)
	}
	if reads := clone.WorkspaceWorkReads(); len(reads) != 0 {
		t.Fatalf("the reviewer's shim, which reads only its own clone, was asked %+v", reads)
	}
}

// A read through a role's claim sends the merged heads it is given, which the reader leaves out
// with their ancestors: through the tester, in the frame its own shim is sent
// (fake.WorkspaceWorkRead, the stream's frame), and through the reviewer, in the frame the launcher
// of the reviewer's pod is sent. More heads than shimwire.MaxWorkspaceWorkMergedHeads is the read's
// error, the frame's own refusal, through either role, and neither the shim nor the launcher is
// sent a frame. Dropping the heads on either path fails this test.
func TestAReadThroughARoleSendsTheMergedHeadsItIsGiven(t *testing.T) {
	t.Parallel()
	issueHead := strings.Repeat("a", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: issueHead, Changed: true}))
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &tester},
		{Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer},
	}
	g.store.mu.Unlock()
	shim := fake.NewConn()
	shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(workerToken, shim)
	g.conns.Register(otherToken, fake.NewConn())
	heads := []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads)
	if err != nil || !work.Changed {
		t.Fatalf("the read through the tester = %+v, %v; want its shim's change", work, err)
	}
	if reads := shim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the tester's shim was asked %+v, want one read that carries the merged heads %q", reads, heads)
	}

	work, err = g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
	if err != nil || !work.Changed || work.PodUID != reviewer.Sandbox.PodUID {
		t.Fatalf("the read through the reviewer = %+v, %v; want its pod's launcher's reading", work, err)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 1 || !slices.Equal(sent[0].MergedHeads, heads) {
		t.Fatalf("the reviewer's pod's launcher was sent %+v, want one read that carries the merged heads %q", sent, heads)
	}

	over := headsOverTheBound()
	for _, token := range []claim.Token{workerToken, otherToken} {
		if work, err := g.r.WorkspaceWork(g.ctx, testTree, token, over); !errors.Is(err, shimwire.ErrMalformedFrame) || work.HoldsWork() {
			t.Fatalf("a read through %s with %d merged heads = %+v, %v; want the frame's own refusal and no work", token, len(over), work, err)
		}
	}
	if reads, sent := shim.WorkspaceWorkReads(), g.workspaceReadsSent(); len(reads) != 1 || len(sent) != 1 {
		t.Fatalf("after the reads over the bound the shim was asked %d reads and the launcher sent %d, want the one each before", len(reads), len(sent))
	}
}
