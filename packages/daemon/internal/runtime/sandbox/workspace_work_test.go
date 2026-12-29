package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

func TestAReadThroughTheReviewerCountsItsLocalWorkspaceEdits(t *testing.T) {
	t.Parallel()
	issueHead, shimHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: issueHead}))
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the reviewer runs in pod %s and the tester in %s, want the issue's one pod", reviewer.Sandbox.PodUID, tester.Sandbox.PodUID)
	}
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &tester, PluginContract: testContracts.Daemon},
		{Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer, PluginContract: testContracts.Daemon},
	}
	g.store.mu.Unlock()
	reviewerShim, shared := fake.NewConn(), fake.NewConn()
	reviewerShim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead, Changed: true})
	shared.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(otherToken, reviewerShim)
	g.conns.Register(workerToken, shared)

	work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, nil)
	if err != nil {
		t.Fatalf("the read through the reviewer: %v", err)
	}
	if !work.HoldsWork() || !work.Changed || work.Head != shimHead {
		t.Fatalf("the read through the reviewer = %+v, want its local change at %s", work, shimHead)
	}
	if reads := reviewerShim.WorkspaceWorkReads(); len(reads) != 1 {
		t.Fatalf("the reviewer's shim was asked %+v, want one read", reads)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 0 {
		t.Fatalf("the launcher was sent %+v, want no read through it while the reviewer runs", sent)
	}

	work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil || !work.Changed || work.Head != issueHead {
		t.Fatalf("control: the read through the tester = %+v, %v; want its shim's reading of the change at %s", work, err, issueHead)
	}
	if reads := shared.WorkspaceWorkReads(); len(reads) != 1 {
		t.Fatalf("control: the tester's shim was asked %+v, want one read", reads)
	}
}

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
	want := "read " + testTree + "'s workspace for unpushed work: a reviewer an earlier own-clone deployment started may still work in its private clone of the issue, not the issue workspace"
	if err == nil || err.Error() != want || work != (runtime.UnpushedWork{}) {
		t.Fatalf("the read through the reviewer = %+v, %v; want the refusal %q", work, err, want)
	}
	if reads := clone.UnpushedReads(); len(reads) != 0 {
		t.Fatalf("the reviewer's shim was asked %+v, want nothing", reads)
	}

	work, err = g.r.ReadUnpushed(g.ctx, read, workerToken)
	if err != nil || work.Commits != 1 || !work.WorkingCopyChanged {
		t.Fatalf("control: the read through the tester = %+v, %v; want its shim's count of one commit", work, err)
	}
	if reads := shared.UnpushedReads(); len(reads) != 1 || reads[0].Issue != testTree {
		t.Fatalf("control: the tester's shim was asked %+v, want one read of %s", reads, testTree)
	}
}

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
	want := "read " + testTree + "'s workspace for unpushed work: a reviewer an earlier own-clone deployment started may still work in its private clone of the issue, not the issue workspace"
	if err == nil || err.Error() != want || work != (runtime.UnpushedWork{}) {
		t.Fatalf("the read through keyed reviewer %s = %+v, %v; want the refusal %q", secondReviewer, work, err, want)
	}
	if reads := clone.UnpushedReads(); len(reads) != 0 {
		t.Fatalf("the keyed reviewer's shim was asked %+v, want nothing", reads)
	}
}

func TestACustomReviewRolesCleanWorkspaceReadNeedsNoFallback(t *testing.T) {
	t.Parallel()
	launcherHead, shimHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	heads := []string{strings.Repeat("b", 40)}
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
			defined := plan.PlanRole{Name: string(role), Type: plan.TypeReview}
			g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: launcherHead, Changed: true}),
				withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, plannedApps(defined)))
			g.store.plan(testTree, map[claim.Agent]claim.Role{claim.Agent(role): role})
			token, err := claim.NewToken(testProject, testTree, role)
			if err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, token, role, testTree)
			spec.PlanRole = true
			spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase(role, &defined)}
			loc := g.spawn(spec)
			g.store.mu.Lock()
			g.store.claims = []supervise.Claim{{Token: token, Project: testProject, Tree: testTree, Issue: testTree, Role: role, Locator: &loc}}
			g.store.mu.Unlock()
			shim := fake.NewConn()
			shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})
			g.conns.Register(token, shim)
			work, err := g.r.WorkspaceWork(g.ctx, testTree, token, heads)
			if err != nil || work.HoldsWork() || work.Head != shimHead || work.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("%s's workspace read = %+v, %v, want its clean shim answer in pod %s", role, work, err, loc.Sandbox.PodUID)
			}
			if got := shim.WorkspaceWorkReads(); len(got) != 1 || !slices.Equal(got[0].MergedHeads, heads) {
				t.Fatalf("%s's shim was asked %+v, want one read that carries the merged heads %q", role, got, heads)
			}
			if sent := g.workspaceReadsSent(); len(sent) != 0 {
				t.Fatalf("%s's pod's launcher was sent %+v, want no fallback read", role, sent)
			}
		})
	}
}

func TestAReviewerFallbackCanReadThroughACustomReviewRolesShim(t *testing.T) {
	t.Parallel()
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	defined := plan.PlanRole{Name: "critic", Type: plan.TypeReview}
	g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, plannedApps(defined)))
	g.store.plan(testTree, map[claim.Agent]claim.Role{"critic": "critic"})
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	critic, err := claim.NewToken(testProject, testTree, "critic")
	if err != nil {
		t.Fatal(err)
	}
	criticSpec := testSpec(t, critic, "critic", testTree)
	criticSpec.PlanRole = true
	criticSpec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase("critic", &defined)}
	criticLoc := g.spawn(criticSpec)
	recordClaims(t, g, reviewer, criticLoc)
	head := strings.Repeat("a", 40)
	shared := fake.NewConn()
	shared.SetWorkspaceWork(runtime.WorkspaceWork{Head: head, Changed: true})
	g.conns.Register(critic, shared)
	legacy := fake.NewConn()
	legacy.SetWorkspaceWork(runtime.WorkspaceWork{Head: strings.Repeat("c", 40)})
	g.conns.Register(otherToken, legacy)
	heads := []string{strings.Repeat("b", 40)}
	work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
	if err != nil || work.Head != head || !work.Changed || work.PodUID != reviewer.Sandbox.PodUID {
		t.Fatalf("the reviewer fallback = %+v, %v, want the custom review role's shared work in pod %s", work, err, reviewer.Sandbox.PodUID)
	}
	if got := legacy.WorkspaceWorkReads(); len(got) != 1 {
		t.Fatalf("the built-in reviewer's shim was asked %+v, want one read", got)
	}
	if got := shared.WorkspaceWorkReads(); len(got) != 1 || !slices.Equal(got[0].MergedHeads, heads) {
		t.Fatalf("the custom review shim's reads = %+v, want one with the merged heads %q", got, heads)
	}
}

type cannotRead struct{ reason string }

func (e cannotRead) Error() string         { return "worker-stream: refused workspace-work: " + e.reason }
func (e cannotRead) RefusalReason() string { return e.reason }
func (e cannotRead) Is(target error) bool  { return target == runtime.ErrShimCannotReadWorkspace }

const unknownCommand = "Unknown command: workspace-work"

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

func launcherReads(g *rig, token claim.Token) []shimwire.WorkspaceWork {
	var reads []shimwire.WorkspaceWork
	for _, frame := range g.sent(token) {
		if read, ok := frame.(shimwire.WorkspaceWork); ok {
			reads = append(reads, read)
		}
	}
	return reads
}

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
	if reads := launcherReads(g, workerToken); len(reads) != 1 || reads[0].Issue != testTree || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the pod's launcher was sent %+v, want one read of %s with the merged heads %q", reads, testTree, heads)
	}
}

func TestALegacyShimFallsBackToItsPodsLauncherRead(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("e", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{
		OK: true, Head: head, Count: 1, Commits: []string{head},
	}))
	loc := g.spawn(workerSpec(t))
	recordClaims(t, g, loc)
	conn := fake.NewConn()
	conn.FailWorkspaceWork(runtime.ErrWorkspaceSideHeadsNotRead)
	g.conns.Register(workerToken, conn)
	heads := []string{strings.Repeat("b", 40)}
	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads)
	if err != nil || work.Count != 1 || work.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("legacy shim fallback = %+v, %v; want the launcher's work in the same pod", work, err)
	}
	reads := launcherReads(g, workerToken)
	if len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("launcher reads = %+v; want one read with %q", reads, heads)
	}
}

func TestALegacyShimWithoutALauncherReaderIsNotANoReaderDecline(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	recordClaims(t, g, loc)
	conn := fake.NewConn()
	conn.FailWorkspaceWork(runtime.ErrWorkspaceSideHeadsNotRead)
	g.conns.Register(workerToken, conn)

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if !errors.Is(err, runtime.ErrWorkspaceSideHeadsNotRead) || errors.Is(err, runtime.ErrNoWorkspaceReader) || work.HoldsWork() {
		t.Fatalf("the partial read = %+v, %v; want an ordinary failed read, not a no-reader decline", work, err)
	}
}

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
	if reads := clone.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the reviewer's shim was asked %+v, want one read that carries the merged heads %q", reads, heads)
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

func TestRoundReadBudgetReachesTheFallbackShim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	recordClaims(t, g, tester, reviewer)
	first, fallback := fake.NewConn(), fake.NewConn()
	first.SetWorkspaceWork(runtime.WorkspaceWork{Head: strings.Repeat("a", 40)})
	fallback.SetWorkspaceWork(runtime.WorkspaceWork{Head: strings.Repeat("b", 40), Changed: true})
	g.conns.Register(otherToken, first)
	g.conns.Register(workerToken, fallback)
	ctx := runtime.WithWorkspaceReadBudget(g.ctx, 2*testSlowCommandTimeout)
	work, err := g.r.WorkspaceWork(ctx, testTree, otherToken, nil)
	if err != nil || !work.HoldsWork() {
		t.Fatalf("the fallback read = %+v, %v; want the issue workspace's edit", work, err)
	}
	for _, conn := range []*fake.Conn{first, fallback} {
		if reads := conn.WorkspaceWorkReads(); len(reads) != 1 || reads[0].Timeout != 2*testSlowCommandTimeout {
			t.Fatalf("the shim was asked %+v, want one read with the round's budget", reads)
		}
	}
}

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
	if reads := clone.WorkspaceWorkReads(); len(reads) != 3 {
		t.Fatalf("the reviewer's shim was asked %+v, want one read at each of the three reads, whose answers its clean answer decides none of", reads)
	}
}

func TestAReadThroughARoleSendsTheMergedHeadsItIsGiven(t *testing.T) {
	t.Parallel()
	issueHead := strings.Repeat("a", 40)
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &tester, PluginContract: testContracts.Daemon},
		{Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer, PluginContract: testContracts.Daemon},
	}
	g.store.mu.Unlock()
	shim := fake.NewConn()
	shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(workerToken, shim)
	reviewerShim := fake.NewConn()
	reviewerShim.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(otherToken, reviewerShim)
	heads := []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads)
	if err != nil || !work.Changed {
		t.Fatalf("the read through the tester = %+v, %v; want its shim's change", work, err)
	}
	if reads := shim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the tester's shim was asked %+v, want one read that carries the merged heads %q", reads, heads)
	}

	work, err = g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
	if err != nil || !work.Changed || work.Head != issueHead {
		t.Fatalf("the read through the reviewer = %+v, %v; want its shim's reading", work, err)
	}
	if reads := reviewerShim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the reviewer's shim was asked %+v, want one read that carries the merged heads %q", reads, heads)
	}

	over := headsOverTheBound()
	for _, token := range []claim.Token{workerToken, otherToken} {
		if work, err := g.r.WorkspaceWork(g.ctx, testTree, token, over); !errors.Is(err, shimwire.ErrMalformedFrame) || work.HoldsWork() {
			t.Fatalf("a read through %s with %d merged heads = %+v, %v; want the frame's own refusal and no work", token, len(over), work, err)
		}
	}
	if reads, reviewerReads := shim.WorkspaceWorkReads(), reviewerShim.WorkspaceWorkReads(); len(reads) != 1 || len(reviewerReads) != 1 {
		t.Fatalf("after the reads over the bound the tester was asked %d reads and the reviewer %d, want the one each before", len(reads), len(reviewerReads))
	}
}

func TestAStaleReviewerCannotHideIssueWorkspaceWork(t *testing.T) {
	t.Parallel()
	issueHead, shimHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	issueCommit, localCommit := strings.Repeat("b", 40), strings.Repeat("e", 40)
	heads := []string{strings.Repeat("d", 40)}
	staleContract := testContracts.Daemon - 1

	setup := func(t *testing.T, contract int, launcherAnswer shimwire.WorkspaceWorkResult) (*rig, runtime.Locator, *fake.Conn) {
		t.Helper()
		g := newRig(t, nil, withWorkspaceRead(launcherAnswer))
		reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
		g.store.mu.Lock()
		g.store.claims = []supervise.Claim{{
			Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree,
			Role: claim.RoleReviewer, Locator: &reviewer, PluginContract: contract,
		}}
		g.store.mu.Unlock()
		shim := fake.NewConn()
		g.conns.Register(otherToken, shim)
		return g, reviewer, shim
	}

	t.Run("clean legacy shim plus dirty issue copy", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{
			OK: true, Head: issueHead, Changed: true, Commits: []string{issueCommit}, Count: 1,
		})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want the dirty issue workspace read", err)
		}
		if !work.HoldsWork() || !work.Changed || work.Head != issueHead || work.Count != 1 ||
			!slices.Equal(work.Commits, []string{issueCommit}) || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, want dirty issue workspace at %s in pod %s", work, issueHead, reviewer.Sandbox.PodUID)
		}
		if reads := shim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
			t.Fatalf("the reviewer's shim was asked %+v, want one read carrying %q", reads, heads)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 1 || !slices.Equal(sent[0].MergedHeads, heads) {
			t.Fatalf("the launcher was sent %+v, want one read carrying %q", sent, heads)
		}
	})

	t.Run("clean unrecorded-contract shim plus dirty issue copy", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, 0, shimwire.WorkspaceWorkResult{
			OK: true, Head: issueHead, Changed: true,
		})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want the dirty issue workspace read", err)
		}
		if !work.HoldsWork() || !work.Changed || work.Head != issueHead || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, want dirty issue workspace at %s in pod %s", work, issueHead, reviewer.Sandbox.PodUID)
		}
		if reads, sent := shim.WorkspaceWorkReads(), g.workspaceReadsSent(); len(reads) != 1 || len(sent) != 1 {
			t.Fatalf("shim reads %d, launcher reads %d; want one each", len(reads), len(sent))
		}
	})

	t.Run("legacy reviewer-local work plus clean issue copy", func(t *testing.T) {
		t.Parallel()
		g, _, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: true, Head: issueHead})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead, Changed: true, Commits: []string{localCommit}, Count: 1})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want the reviewer's local work", err)
		}
		if !work.HoldsWork() || !work.Changed || work.Head != shimHead || work.Count != 1 || !slices.Equal(work.Commits, []string{localCommit}) {
			t.Fatalf("WorkspaceWork = %+v, want reviewer-local work at %s", work, shimHead)
		}
		if reads := shim.WorkspaceWorkReads(); len(reads) != 1 {
			t.Fatalf("the reviewer's shim was asked %+v, want one read", reads)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 0 {
			t.Fatalf("the launcher was sent %+v, want no supplement read when the shim already reported work", sent)
		}
	})

	t.Run("legitimate all-clean legacy reviewer", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: true, Head: issueHead})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want clean read", err)
		}
		if work.HoldsWork() || work.Changed || work.Count != 0 || work.Head != issueHead || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, want clean issue workspace at %s in pod %s", work, issueHead, reviewer.Sandbox.PodUID)
		}
		if reads, sent := shim.WorkspaceWorkReads(), g.workspaceReadsSent(); len(reads) != 1 || len(sent) != 1 {
			t.Fatalf("shim reads %d, launcher reads %d; want one each", len(reads), len(sent))
		}
	})

	t.Run("failed legacy shim read", func(t *testing.T) {
		t.Parallel()
		g, _, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: true, Head: issueHead})
		shim.FailWorkspaceWork(errors.New("shim jj failed"))

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err == nil || !strings.Contains(err.Error(), "shim jj failed") || work.HoldsWork() {
			t.Fatalf("WorkspaceWork = %+v, %v; want shim read failure", work, err)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 0 {
			t.Fatalf("the launcher was sent %+v after a shim failure, want none", sent)
		}
	})

	t.Run("failed launcher supplement read", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: false, Error: "launcher jj failed"})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err == nil || !strings.Contains(err.Error(), "launcher jj failed") || work.HoldsWork() || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, %v; want launcher refusal naming pod %s", work, err, reviewer.Sandbox.PodUID)
		}
		if reads, sent := shim.WorkspaceWorkReads(), g.workspaceReadsSent(); len(reads) != 1 || len(sent) != 1 {
			t.Fatalf("shim reads %d, launcher reads %d; want one each", len(reads), len(sent))
		}
	})

	t.Run("current reviewer uses ordinary shim read", func(t *testing.T) {
		t.Parallel()
		g, _, shim := setup(t, testContracts.Daemon, shimwire.WorkspaceWorkResult{
			OK: true, Head: issueHead, Changed: true,
		})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want ordinary clean shim read", err)
		}
		if work.HoldsWork() || work.Head != shimHead {
			t.Fatalf("WorkspaceWork = %+v, want clean shim read at %s", work, shimHead)
		}
		if reads := shim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
			t.Fatalf("the reviewer's shim was asked %+v, want one read carrying %q", reads, heads)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 0 {
			t.Fatalf("the launcher was sent %+v for a known-current reviewer, want none", sent)
		}
	})
}

type mergedWidthRefusal string

func (e mergedWidthRefusal) Error() string         { return string(e) }
func (e mergedWidthRefusal) RefusalReason() string { return string(e) }

type framedRefusal struct{ frame, reason string }

func (e framedRefusal) Error() string         { return e.reason }
func (e framedRefusal) RefusalReason() string { return e.reason }
func (e framedRefusal) RefusalFrame() string  { return e.frame }

func widthRefusal(kind string, index int, head string) string {
	return fmt.Sprintf("shimwire: malformed frame: %s mergedHeads %d, %q, is not a commit id", kind, index, head)
}

type olderMergedReader struct {
	*fake.Conn
	reads   []runtime.UnpushedRead
	heads   [][]string
	budgets []time.Duration
	issues  []string
	fail    error
	again   error
	clean   bool
}

func (c *olderMergedReader) ReadUnpushed(_ context.Context, read runtime.UnpushedRead, budget time.Duration) (runtime.UnpushedWork, error) {
	c.reads = append(c.reads, read)
	c.budgets = append(c.budgets, budget)
	if len(c.reads) == 1 && c.fail != nil {
		return runtime.UnpushedWork{}, c.fail
	}
	if len(c.reads) > 1 && c.again != nil {
		return runtime.UnpushedWork{}, c.again
	}
	return runtime.UnpushedWork{Commits: 2, WorkingCopyChanged: true}, nil
}

func (c *olderMergedReader) WorkspaceWork(_ context.Context, issue string, budget time.Duration, heads []string) (runtime.WorkspaceWork, error) {
	c.heads = append(c.heads, slices.Clone(heads))
	c.budgets = append(c.budgets, budget)
	c.issues = append(c.issues, issue)
	if len(c.heads) == 1 && c.fail != nil {
		return runtime.WorkspaceWork{}, c.fail
	}
	if len(c.heads) > 1 && c.again != nil {
		return runtime.WorkspaceWork{}, c.again
	}
	if c.clean {
		return runtime.WorkspaceWork{Head: strings.Repeat("c", 40), SideHeadsRead: true}, nil
	}
	return runtime.WorkspaceWork{Head: strings.Repeat("c", 40), Commits: []string{strings.Repeat("d", 40)}, Count: 1, Changed: true}, nil
}

func TestFirstShimReadsRetryOnlyTheirExactMergedHeadWidthRefusal(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, kind := range []string{"read-unpushed", "workspace-work"} {
		for _, tc := range []struct {
			name  string
			fail  error
			retry bool
		}{
			{"old reader", framedRefusal{kind + "-result", widthRefusal(kind, 1, long)}, true},
			{"generic response with the same words", framedRefusal{shimwire.TypeResponse, widthRefusal(kind, 1, long)}, false},
			{"refusal that names no frame", mergedWidthRefusal(widthRefusal(kind, 1, long)), false},
			{"result frame of another request", framedRefusal{shimwire.TypeModelTotalsResult, widthRefusal(kind, 1, long)}, false},
			{"generic error with the same words", errors.New(widthRefusal(kind, 1, long)), false},
			{"timeout", context.DeadlineExceeded, false},
			{"unrelated refusal", framedRefusal{kind + "-result", "the workspace is locked"}, false},
			{"wrong index", framedRefusal{kind + "-result", widthRefusal(kind, 0, long)}, false},
			{"wrong head", framedRefusal{kind + "-result", widthRefusal(kind, 1, strings.Repeat("e", 64))}, false},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn := &olderMergedReader{Conn: fake.NewConn(), fail: tc.fail}
				g.conns.Register(workerToken, conn)
				heads := []string{short, long}
				var err error
				if kind == "read-unpushed" {
					request := runtime.UnpushedRead{Issue: testTree, Merged: true, Sessions: []string{"session-a"}, MergedHeads: heads}
					var work runtime.UnpushedWork
					work, err = g.r.ReadUnpushed(g.ctx, request, workerToken)
					if tc.retry && (work.Commits != 2 || !work.WorkingCopyChanged) {
						t.Errorf("retry answered %+v; want the actual changed-work answer", work)
					}
					if tc.retry && (len(conn.reads) != 2 || conn.reads[1].Issue != request.Issue || !conn.reads[1].Merged ||
						!slices.Equal(conn.reads[1].Sessions, request.Sessions) || !slices.Equal(conn.reads[1].MergedHeads, []string{short})) {
						t.Fatalf("unpushed requests = %+v; want full list then the same request with SHA-1 heads only", conn.reads)
					}
					if !tc.retry && len(conn.reads) != 1 {
						t.Fatalf("unpushed requests = %+v; want one", conn.reads)
					}
				} else {
					var work runtime.WorkspaceWork
					work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads)
					if tc.retry && (work.Count != 1 || !work.Changed || work.PodUID != loc.Sandbox.PodUID || !slices.Equal(work.MergedHeads, []string{short})) {
						t.Errorf("retry answered %+v; want changed work in the same pod with SHA-1 merged heads", work)
					}
					want := [][]string{heads}
					if tc.retry {
						want = append(want, []string{short})
					}
					if !slices.EqualFunc(conn.heads, want, slices.Equal) {
						t.Fatalf("workspace requests = %q; want %q", conn.heads, want)
					}
				}
				if (err == nil) != tc.retry {
					t.Fatalf("read error = %v; want retry success=%t", err, tc.retry)
				}
			})
		}
	}
}

func TestFirstShimReadsKeepTheirBudgetAndDoNotRetryASecondRefusal(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, kind := range []string{"read-unpushed", "workspace-work"} {
		for _, mode := range []string{"current reader", "retry refused", "malformed answer"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn := &olderMergedReader{Conn: fake.NewConn()}
				switch mode {
				case "retry refused":
					conn.fail = framedRefusal{kind + "-result", widthRefusal(kind, 1, long)}
					conn.again = conn.fail
				case "malformed answer":
					conn.fail = fmt.Errorf("%w: missing result head", shimwire.ErrMalformedFrame)
				}
				g.conns.Register(workerToken, conn)
				heads := []string{short, long}
				ctx := runtime.WithWorkspaceReadBudget(g.ctx, 2*testSlowCommandTimeout)
				var err error
				if kind == "read-unpushed" {
					_, err = g.r.ReadUnpushed(ctx, runtime.UnpushedRead{Issue: testTree, Merged: true, MergedHeads: heads}, workerToken)
				} else {
					_, err = g.r.WorkspaceWork(ctx, testTree, workerToken, heads)
				}
				wantReads := 1
				if mode == "retry refused" {
					wantReads = 2
				}
				if len(conn.budgets) != wantReads || (err == nil) != (mode == "current reader") {
					t.Fatalf("read = %v after budgets %v; want %d requests, success=%t", err, conn.budgets, wantReads, mode == "current reader")
				}
				for _, budget := range conn.budgets {
					want := 2 * testSlowCommandTimeout
					if kind == "read-unpushed" {
						want = runtime.UnpushedReadTimeout
					}
					if budget != want {
						t.Errorf("read budget = %s; want %s", budget, want)
					}
				}
				if kind == "read-unpushed" {
					if !slices.Equal(conn.reads[0].MergedHeads, heads) {
						t.Fatalf("first request = %+v; want full heads", conn.reads[0])
					}
				} else if !slices.Equal(conn.heads[0], heads) || !slices.Contains(conn.issues, testTree) {
					t.Fatalf("workspace requests = %q of %q; want the full first list for %s", conn.heads, conn.issues, testTree)
				}
			})
		}
	}
}

func TestAFallbackAfterAShimsRetrySendsAndReportsTheHeadsTheRetryKept(t *testing.T) {
	t.Parallel()
	short, long, head := strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 40)
	for _, tc := range []struct {
		name  string
		again error
	}{
		{"the retry reaches a shim that cannot read", cannotRead{unknownCommand}},
		{"the retry affirms no side heads", runtime.ErrWorkspaceSideHeadsNotRead},
		{"the retry refuses a 64-digit side head", framedRefusal{shimwire.TypeWorkspaceWorkResult, fmt.Sprintf("jj answered %q for a side head, not a commit id", long)}},
	} {
		for _, heads := range [][]string{{short, long}, {long}} {
			t.Run(fmt.Sprintf("%s/%d merged heads", tc.name, len(heads)), func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: head}))
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn := &olderMergedReader{Conn: fake.NewConn(), again: tc.again,
					fail: framedRefusal{shimwire.TypeWorkspaceWorkResult, widthRefusal("workspace-work", len(heads)-1, long)}}
				g.conns.Register(workerToken, conn)
				kept := heads[:len(heads)-1]
				ctx := runtime.WithWorkspaceReadBudget(g.ctx, 2*testSlowCommandTimeout)

				work, err := g.r.WorkspaceWork(ctx, testTree, workerToken, heads)
				if err != nil || work.HoldsWork() || work.Head != head || work.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("the read = %+v, %v; want the launcher's clean answer at %s in pod %s", work, err, head, loc.Sandbox.PodUID)
				}
				if work.MergedHeads == nil || !slices.Equal(work.MergedHeads, kept) {
					t.Fatalf("the read reports the merged heads %#v; want %#v, the heads its answer left out", work.MergedHeads, kept)
				}
				if want := [][]string{heads, kept}; !slices.EqualFunc(conn.heads, want, slices.Equal) {
					t.Fatalf("the shim was sent the merged heads %q; want %q", conn.heads, want)
				}
				sent := launcherReads(g, workerToken)
				if len(sent) != 1 || !slices.Equal(sent[0].MergedHeads, kept) || sent[0].TimeoutMs != int((2*testSlowCommandTimeout).Milliseconds()) {
					t.Fatalf("the launcher was sent %+v; want one read with the merged heads %q and the same budget", sent, kept)
				}
			})
		}
	}
}

func TestAReviewersFallbackShimRetriesAtMostOnceAcrossBothReads(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	full, kept := []string{short, long}, []string{short}
	older := framedRefusal{shimwire.TypeWorkspaceWorkResult, widthRefusal("workspace-work", 1, long)}
	for _, tc := range []struct {
		name                     string
		reviewer, tester         error
		wantReviewer, wantTester [][]string
		wantOK                   bool
		wantMerged               []string
	}{
		{name: "neither refuses", wantReviewer: [][]string{full}, wantTester: [][]string{full}, wantOK: true},
		{name: "the reviewer's shim refuses", reviewer: older, wantReviewer: [][]string{full, kept}, wantTester: [][]string{kept}, wantOK: true, wantMerged: kept},
		{name: "the tester's shim refuses", tester: older, wantReviewer: [][]string{full}, wantTester: [][]string{full, kept}, wantOK: true, wantMerged: kept},
		{name: "both refuse", reviewer: older, tester: older, wantReviewer: [][]string{full, kept}, wantTester: [][]string{kept}},
		{name: "a generic response refuses in the tester's place", tester: framedRefusal{shimwire.TypeResponse, older.reason},
			wantReviewer: [][]string{full}, wantTester: [][]string{full}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			tester := g.spawn(workerSpec(t))
			reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
			recordClaims(t, g, tester, reviewer)
			reviewerShim := &olderMergedReader{Conn: fake.NewConn(), fail: tc.reviewer, clean: true}
			testerShim := &olderMergedReader{Conn: fake.NewConn(), fail: tc.tester}
			g.conns.Register(otherToken, reviewerShim)
			g.conns.Register(workerToken, testerShim)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, full)
			if (err == nil) != tc.wantOK || work.HoldsWork() != tc.wantOK || work.PodUID != reviewer.Sandbox.PodUID || !slices.Equal(work.MergedHeads, tc.wantMerged) {
				t.Fatalf("the read = %+v, %v; want success=%t with the tester's work in pod %s and the merged heads %q", work, err, tc.wantOK, reviewer.Sandbox.PodUID, tc.wantMerged)
			}
			if !slices.EqualFunc(reviewerShim.heads, tc.wantReviewer, slices.Equal) || !slices.EqualFunc(testerShim.heads, tc.wantTester, slices.Equal) {
				t.Fatalf("the reviewer's shim was sent %q and the tester's %q; want %q and %q", reviewerShim.heads, testerShim.heads, tc.wantReviewer, tc.wantTester)
			}
		})
	}
}

func TestAFirstReadOverTheWorkerStreamRetriesOnlyItsOwnResultFramesRefusal(t *testing.T) {
	t.Parallel()
	short, long, head := strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 40)
	full, kept := []string{short, long}, []string{short}
	for _, kind := range []string{shimwire.TypeReadUnpushed, shimwire.TypeWorkspaceWork} {
		result := func(id, refusal string, changed bool) shimwire.Frame {
			if kind == shimwire.TypeReadUnpushed {
				return shimwire.ReadUnpushedResult{ID: id, OK: refusal == "", Error: refusal, WorkingCopyChanged: changed}
			}
			answer := shimwire.WorkspaceWorkResult{ID: id, OK: refusal == "", Error: refusal, Changed: changed}
			if answer.OK {
				answer.Head, answer.SideHeads = head, true
			}
			return answer
		}
		for _, tc := range []struct {
			name         string
			first        func(id string) shimwire.Frame
			wantSent     [][]string
			wantLauncher int
			wantOK       bool
			wantMerged   []string
			malformed    bool
		}{
			{name: "its result frame", first: func(id string) shimwire.Frame { return result(id, widthRefusal(kind, 1, long), false) },
				wantSent: [][]string{full, kept}, wantOK: true, wantMerged: kept},
			{name: "its result frame, which also reports work", first: func(id string) shimwire.Frame { return result(id, widthRefusal(kind, 1, long), true) },
				wantSent: [][]string{full}, malformed: true},
			{name: "a generic response", first: func(id string) shimwire.Frame {
				return shimwire.Response{ID: id, Command: kind, Error: widthRefusal(kind, 1, long)}
			}, wantSent: [][]string{full}, wantOK: kind == shimwire.TypeWorkspaceWork, wantLauncher: 1},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: head}))
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn, sent := streamedShim(t, func(request int, id string) shimwire.Frame {
					if request == 1 {
						return tc.first(id)
					}
					return result(id, "", false)
				})
				g.conns.Register(workerToken, conn)

				var work runtime.WorkspaceWork
				var err error
				if kind == shimwire.TypeReadUnpushed {
					_, err = g.r.ReadUnpushed(g.ctx, runtime.UnpushedRead{Issue: testTree, MergedHeads: full}, workerToken)
				} else {
					work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, full)
				}
				if (err == nil) != tc.wantOK || errors.Is(err, shimwire.ErrMalformedFrame) != tc.malformed || work.HoldsWork() {
					t.Fatalf("the read = %+v, %v; want success=%t with no work, malformed=%t", work, err, tc.wantOK, tc.malformed)
				}
				if got := sent(); !slices.EqualFunc(got, tc.wantSent, slices.Equal) {
					t.Fatalf("the shim was sent the merged heads %q; want %q", got, tc.wantSent)
				}
				if kind == shimwire.TypeReadUnpushed {
					return
				}
				if !slices.Equal(work.MergedHeads, tc.wantMerged) {
					t.Fatalf("the read reports the merged heads %q; want %q", work.MergedHeads, tc.wantMerged)
				}
				reads := launcherReads(g, workerToken)
				if len(reads) != tc.wantLauncher || slices.ContainsFunc(reads, func(read shimwire.WorkspaceWork) bool { return !slices.Equal(read.MergedHeads, full) }) {
					t.Fatalf("the launcher was sent %+v; want %d reads with the merged heads %q", reads, tc.wantLauncher, full)
				}
			})
		}
	}
}

func streamedShim(t *testing.T, answer func(request int, id string) shimwire.Frame) (conn runtime.Conn, sent func() [][]string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) {
		return workerToken, 1, false, true, nil
	}, stream.Options{RPCTimeout: testwait.Remaining(t)})
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		for range listener.Events() {
		}
	})
	shim, err := net.DialTimeout("tcp", strings.TrimPrefix(listener.Addr(), "tcp://"), testwait.Remaining(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shim.Close() })
	writer := shimwire.NewWriter(shim)
	if err := writer.WriteFrame(shimwire.Hello2{BootToken: "boot"}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var heads [][]string
	go func() {
		reader := shimwire.NewReader(shim)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			var id string
			var merged []string
			switch request := frame.(type) {
			case shimwire.ReadUnpushed:
				id, merged = request.ID, request.MergedHeads
			case shimwire.WorkspaceWork:
				id, merged = request.ID, request.MergedHeads
			default:
				continue
			}
			mu.Lock()
			heads = append(heads, merged)
			request := len(heads)
			mu.Unlock()
			if err := writer.WriteFrame(answer(request, id)); err != nil {
				return
			}
		}
	}()
	conn, err = listener.Await(testwait.Context(t), workerToken)
	if err != nil {
		t.Fatal(err)
	}
	return conn, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(heads)
	}
}
