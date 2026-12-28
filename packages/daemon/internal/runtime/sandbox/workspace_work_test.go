package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

var (
	mixedFormatHeads = []string{strings.Repeat("a1", 20), strings.Repeat("c3", 32), strings.Repeat("b2", 20)}
	sha1FormatHeads  = []string{strings.Repeat("a1", 20), strings.Repeat("b2", 20)}
)

type olderReaderCase struct {
	name    string
	heads   []string
	refusal string
	again   string
	sent    [][]string
}

var olderReaderCases = []olderReaderCase{
	{name: "a mixed list", heads: mixedFormatHeads, sent: [][]string{mixedFormatHeads, sha1FormatHeads}},
	{name: "a list of SHA-256 heads alone", heads: mixedFormatHeads[1:2], sent: [][]string{mixedFormatHeads[1:2], {}}},
	{name: "a second ask that fails", heads: mixedFormatHeads, again: "jj: the workspace is locked by another operation", sent: [][]string{mixedFormatHeads, sha1FormatHeads}},
	{name: "control: a refusal of another position", heads: mixedFormatHeads, refusal: fmt.Sprintf("mergedHeads 0, %q, is not a commit id", mixedFormatHeads[1]), sent: [][]string{mixedFormatHeads}},
	{name: "control: a refusal of a malformed head", heads: mixedFormatHeads, refusal: fmt.Sprintf("mergedHeads 1, %q, is not a commit id", mixedFormatHeads[1][:63]), sent: [][]string{mixedFormatHeads}},
	{name: "control: a refusal of a head the read did not send", heads: mixedFormatHeads, refusal: fmt.Sprintf("mergedHeads 1, %q, is not a commit id", strings.Repeat("d4", 32)), sent: [][]string{mixedFormatHeads}},
	{name: "control: a refusal of another field", heads: mixedFormatHeads, refusal: "timeoutMs is 0", sent: [][]string{mixedFormatHeads}},
}

func (tc olderReaderCase) refuse(kind string, heads []string) string {
	for i, head := range heads {
		if len(head) != 40 {
			return "shimwire: malformed frame: " + kind + " " + cmp.Or(tc.refusal, fmt.Sprintf("mergedHeads %d, %q, is not a commit id", i, head))
		}
	}
	return tc.again
}

func (tc olderReaderCase) launcher(answer shimwire.WorkspaceWorkResult) func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
	return func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
		if refusal := tc.refuse(shimwire.TypeWorkspaceWork, request.MergedHeads); refusal != "" {
			return shimwire.WorkspaceWorkResult{Error: refusal}
		}
		return answer
	}
}

func (tc olderReaderCase) wantSent(t *testing.T, sent [][]string, budgets []time.Duration, budget time.Duration) {
	t.Helper()
	if !slices.EqualFunc(sent, tc.sent, slices.Equal) || !slices.Equal(budgets, slices.Repeat([]time.Duration{budget}, len(tc.sent))) {
		t.Fatalf("the reader was asked with the merged heads %q within %v, want %q, each within %v", sent, budgets, tc.sent, budget)
	}
}

func (tc olderReaderCase) failed(t *testing.T, err error) bool {
	t.Helper()
	want := cmp.Or(tc.refusal, tc.again)
	if (err != nil) != (want != "") || (err != nil && !strings.Contains(err.Error(), want)) {
		t.Fatalf("the read's error = %v, want %q (\"\" for a read made)", err, want)
	}
	return err != nil
}

type olderShim struct {
	*fake.Conn
	refuse  func(kind string, heads []string) string
	ended   error
	budgets []time.Duration
}

func (c *olderShim) WorkspaceWork(ctx context.Context, issue string, timeout time.Duration, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := c.Conn.WorkspaceWork(ctx, issue, timeout, mergedHeads)
	if refused := c.refused(shimwire.TypeWorkspaceWork, timeout, mergedHeads); refused != nil {
		return runtime.WorkspaceWork{}, refused
	}
	return work, err
}

func (c *olderShim) ReadUnpushed(ctx context.Context, read runtime.UnpushedRead, timeout time.Duration) (runtime.UnpushedWork, error) {
	work, err := c.Conn.ReadUnpushed(ctx, read, timeout)
	if refused := c.refused(shimwire.TypeReadUnpushed, timeout, read.MergedHeads); refused != nil {
		return runtime.UnpushedWork{}, refused
	}
	return work, err
}

func (c *olderShim) refused(kind string, timeout time.Duration, heads []string) error {
	c.budgets = append(c.budgets, timeout)
	if reason := c.refuse(kind, heads); reason != "" {
		refusal := &stream.RefusedError{Claim: workerToken, Command: kind, Reason: reason}
		if c.ended != nil {
			return fmt.Errorf("%w: %w", c.ended, refusal)
		}
		return refusal
	}
	return nil
}

func (c *olderShim) workspaceHeads() [][]string {
	var heads [][]string
	for _, read := range c.WorkspaceWorkReads() {
		heads = append(heads, read.MergedHeads)
	}
	return heads
}

func TestAnOlderShimIsAskedOnceMoreWithoutTheSHA256HeadsItRefuses(t *testing.T) {
	t.Parallel()
	head, unpushed := strings.Repeat("e", 40), strings.Repeat("f", 40)
	for _, tc := range olderReaderCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			recordClaims(t, g, loc)
			shim := &olderShim{Conn: fake.NewConn(), refuse: tc.refuse}
			shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: head, Changed: true, Commits: []string{unpushed}, Count: 1})
			g.conns.Register(workerToken, shim)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, tc.heads)
			tc.wantSent(t, shim.workspaceHeads(), shim.budgets, testSlowCommandTimeout)
			if tc.failed(t, err) {
				if work.HoldsWork() {
					t.Fatalf("the failed read answered work %+v, want none", work)
				}
				return
			}
			if work.Head != head || !work.Changed || !slices.Equal(work.Commits, []string{unpushed}) || work.Count != 1 || work.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the read = %+v, want the shim's change at %s and commit %s in pod %s", work, head, unpushed, loc.Sandbox.PodUID)
			}
			if want := tc.sent[len(tc.sent)-1]; work.MergedHeads == nil || !slices.Equal(work.MergedHeads, want) {
				t.Fatalf("the read says it sent the merged heads %#v, want %#v, those of the ask that was answered", work.MergedHeads, want)
			}
		})
	}
}

func TestAnOlderShimsUnpushedReadIsAskedOnceMoreWithoutTheSHA256HeadsItRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range olderReaderCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			recordClaims(t, g, g.spawn(workerSpec(t)))
			shim := &olderShim{Conn: fake.NewConn(), refuse: tc.refuse}
			found := runtime.UnpushedWork{Commits: 2, WorkingCopyChanged: true}
			shim.SetUnpushedWork(found)
			g.conns.Register(workerToken, shim)

			work, err := g.r.ReadUnpushed(g.ctx, runtime.UnpushedRead{Issue: testTree, Sessions: []string{"ses_tester"}, MergedHeads: tc.heads}, workerToken)
			var sent [][]string
			for _, read := range shim.UnpushedReads() {
				if read.Issue != testTree || read.Merged || !slices.Equal(read.Sessions, []string{"ses_tester"}) {
					t.Fatalf("the shim was asked %+v, want each read to keep the issue %s and its one session", read, testTree)
				}
				sent = append(sent, read.MergedHeads)
			}
			tc.wantSent(t, sent, shim.budgets, runtime.UnpushedReadTimeout)
			if tc.failed(t, err) {
				found = runtime.UnpushedWork{}
			}
			if work != found {
				t.Fatalf("the read = %+v, want %+v", work, found)
			}
		})
	}
}

func TestAReadThatFailsWithoutARefusalIsAskedOnce(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{"no answer in time": runtime.ErrNoAnswer, "a canceled read": context.Canceled} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			recordClaims(t, g, g.spawn(workerSpec(t)))
			shim := fake.NewConn()
			shim.FailWorkspaceWork(fmt.Errorf("worker-stream: %s %s: %w", workerToken, shimwire.TypeWorkspaceWork, failure))
			g.conns.Register(workerToken, shim)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, mixedFormatHeads)
			if !errors.Is(err, failure) || work.HoldsWork() {
				t.Fatalf("the read = %+v, %v; want the failure %v and no work", work, err, failure)
			}
			if reads := shim.WorkspaceWorkReads(); len(reads) != 1 {
				t.Fatalf("the shim was asked %+v, want one read", reads)
			}
		})
	}
}

func TestAReadThatEndedIsNotAskedAgainOverAnOlderShimsRefusal(t *testing.T) {
	t.Parallel()
	for kind, read := range map[string]func(context.Context, *rig) error{
		"workspace": func(ctx context.Context, g *rig) error {
			_, err := g.r.WorkspaceWork(ctx, testTree, workerToken, mixedFormatHeads)
			return err
		},
		"unpushed": func(ctx context.Context, g *rig) error {
			_, err := g.r.ReadUnpushed(ctx, runtime.UnpushedRead{Issue: testTree, MergedHeads: mixedFormatHeads}, workerToken)
			return err
		},
	} {
		for _, tc := range []struct {
			name  string
			ended error
		}{
			{name: "canceled", ended: context.Canceled},
			{name: "past its deadline", ended: context.DeadlineExceeded},
			{name: "with no answer in time", ended: runtime.ErrNoAnswer},
			{name: "whose caller ended as the refusal came"},
		} {
			t.Run(kind+" read "+tc.name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				recordClaims(t, g, g.spawn(workerSpec(t)))
				ctx, cancel := context.WithCancel(g.ctx)
				defer cancel()
				shim := &olderShim{Conn: fake.NewConn(), ended: tc.ended}
				shim.refuse = func(kind string, heads []string) string {
					if tc.ended == nil {
						cancel()
					}
					return olderReaderCase{}.refuse(kind, heads)
				}
				shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: strings.Repeat("e", 40), SideHeadsRead: true})
				shim.SetUnpushedWork(runtime.UnpushedWork{})
				g.conns.Register(workerToken, shim)

				err := read(ctx, g)
				if err == nil || !strings.Contains(err.Error(), "is not a commit id") || (tc.ended != nil && !errors.Is(err, tc.ended)) {
					t.Fatalf("the read's error = %v, want the shim's refusal and %v", err, tc.ended)
				}
				if len(shim.budgets) != 1 {
					t.Fatalf("the shim was asked %d times, want once: the read had ended", len(shim.budgets))
				}
			})
		}
	}
}

func olderShimOnAStream(t *testing.T, head string) (runtime.Conn, <-chan []string) {
	t.Helper()
	listener, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) {
		return workerToken, 1, false, true, nil
	}, stream.Options{RPCTimeout: 30 * time.Second, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("the worker stream: %v", err)
	}
	go func() {
		for range listener.Events() {
		}
	}()
	peer, err := net.Dial("tcp", strings.TrimPrefix(listener.Addr(), "tcp://"))
	if err != nil {
		t.Fatalf("dial the worker stream: %v", err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.Hello2{BootToken: "older-shim"}); err != nil {
		t.Fatalf("write the older shim's hello: %v", err)
	}
	older, asked := olderReaderCase{}, make(chan []string, 16)
	workspaceWork := older.launcher(shimwire.WorkspaceWorkResult{OK: true, Head: head, Changed: true, SideHeads: true})
	go func() {
		defer func() { _ = peer.Close() }()
		reader := shimwire.NewReader(peer)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			var answer shimwire.Frame
			switch request := frame.(type) {
			case shimwire.WorkspaceWork:
				asked <- request.MergedHeads
				result := workspaceWork(request)
				result.ID = request.ID
				answer = result
			case shimwire.ReadUnpushed:
				asked <- request.MergedHeads
				refusal := older.refuse(shimwire.TypeReadUnpushed, request.MergedHeads)
				answer = shimwire.ReadUnpushedResult{ID: request.ID, OK: refusal == "", WorkingCopyChanged: refusal == "", Error: refusal}
			default:
				continue
			}
			if err := writer.WriteFrame(answer); err != nil {
				return
			}
		}
	}()
	conn, err := listener.Await(t.Context(), workerToken)
	if err != nil {
		t.Fatalf("the older shim's connection: %v", err)
	}
	return conn, asked
}

func TestAnOlderShimsRefusalOverTheWorkerStreamLeavesItsConnectionReadable(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("e", 40)
	g := newRig(t, nil)
	recordClaims(t, g, g.spawn(workerSpec(t)))
	conn, asked := olderShimOnAStream(t, head)
	g.conns.Register(workerToken, conn)

	for range 2 {
		work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, mixedFormatHeads)
		if err != nil || !work.Changed || work.Head != head || !slices.Equal(work.MergedHeads, sha1FormatHeads) {
			t.Fatalf("the workspace read = %+v, %v; want the shim's change at %s, sent %q", work, err, head, sha1FormatHeads)
		}
	}
	unpushed, err := g.r.ReadUnpushed(g.ctx, runtime.UnpushedRead{Issue: testTree, MergedHeads: mixedFormatHeads}, workerToken)
	if err != nil || !unpushed.WorkingCopyChanged {
		t.Fatalf("the unpushed read = %+v, %v; want the shim's change", unpushed, err)
	}
	var heads [][]string
	for range len(asked) {
		heads = append(heads, <-asked)
	}
	if want := [][]string{mixedFormatHeads, sha1FormatHeads, mixedFormatHeads, sha1FormatHeads, mixedFormatHeads, sha1FormatHeads}; !slices.EqualFunc(heads, want, slices.Equal) {
		t.Fatalf("the shim read requests with the merged heads %q, want %q", heads, want)
	}
}

func TestTheSecondAskOfAnOlderShimStaysWithTheShimThatRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	recordClaims(t, g, g.spawn(workerSpec(t)))
	shim, replacement := &olderShim{Conn: fake.NewConn()}, fake.NewConn()
	shim.refuse = func(kind string, heads []string) string {
		g.conns.Register(workerToken, replacement)
		return olderReaderCase{}.refuse(kind, heads)
	}
	shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: strings.Repeat("e", 40), Changed: true})
	shim.SetUnpushedWork(runtime.UnpushedWork{WorkingCopyChanged: true})
	replacement.SetWorkspaceWork(runtime.WorkspaceWork{Head: strings.Repeat("f", 40), SideHeadsRead: true})
	replacement.SetUnpushedWork(runtime.UnpushedWork{})

	g.conns.Register(workerToken, shim)
	if work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, mixedFormatHeads); err != nil || !work.Changed {
		t.Fatalf("the workspace read = %+v, %v; want the change the shim that refused holds", work, err)
	}
	g.conns.Register(workerToken, shim)
	if work, err := g.r.ReadUnpushed(g.ctx, runtime.UnpushedRead{Issue: testTree, MergedHeads: mixedFormatHeads}, workerToken); err != nil || !work.WorkingCopyChanged {
		t.Fatalf("the unpushed read = %+v, %v; want the change the shim that refused holds", work, err)
	}
	if reads, unpushed := replacement.WorkspaceWorkReads(), replacement.UnpushedReads(); len(reads) != 0 || len(unpushed) != 0 {
		t.Fatalf("the shim that took the claim's connection was asked %+v and %+v, want nothing", reads, unpushed)
	}
}

func TestAnOlderReviewersCleanAnswerStillReadsTheIssueWorkspace(t *testing.T) {
	t.Parallel()
	reviewerHead, issueHead := strings.Repeat("e", 40), strings.Repeat("f", 40)
	older := olderReaderCase{}
	asks := [][]string{mixedFormatHeads, sha1FormatHeads}
	for _, tc := range []struct {
		name    string
		options []rigOption
	}{
		{name: "through the pod's older launcher", options: []rigOption{
			withWorkspaceReading(older.launcher(shimwire.WorkspaceWorkResult{OK: true, Head: issueHead, Changed: true, SideHeads: true})),
		}},
		{name: "through another role's older shim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, tc.options...)
			tester := g.spawn(workerSpec(t))
			reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
			recordClaims(t, g, tester, reviewer)
			clean := &olderShim{Conn: fake.NewConn(), refuse: older.refuse}
			clean.SetWorkspaceWork(runtime.WorkspaceWork{Head: reviewerHead, SideHeadsRead: true})
			g.conns.Register(otherToken, clean)
			shared := &olderShim{Conn: fake.NewConn(), refuse: older.refuse}
			shared.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
			g.conns.Register(workerToken, shared)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, mixedFormatHeads)
			if err != nil || !work.Changed || work.Head != issueHead || work.PodUID != reviewer.Sandbox.PodUID || !slices.Equal(work.MergedHeads, sha1FormatHeads) {
				t.Fatalf("the read through the reviewer = %+v, %v; want the issue workspace's change at %s in pod %s, sent %q", work, err, issueHead, reviewer.Sandbox.PodUID, sha1FormatHeads)
			}
			second := shared.workspaceHeads()
			if tc.options != nil {
				second, _ = launcherAsks(g)
			}
			if first := clean.workspaceHeads(); !slices.EqualFunc(first, asks, slices.Equal) || !slices.EqualFunc(second, asks, slices.Equal) {
				t.Fatalf("the reviewer's shim was asked with %q and the issue workspace's reader with %q, want %q each", first, second, asks)
			}
		})
	}
}

func TestARecordedSHA256HeadThatIsAnOriginTipIsNoWorkThroughAnOlderShim(t *testing.T) {
	t.Parallel()
	published, unpushed, head := mixedFormatHeads[1], strings.Repeat("d4", 32), strings.Repeat("e5", 32)
	for _, tc := range []struct {
		name    string
		commits []string
		clean   bool
	}{
		{name: "alone in the workspace", commits: []string{published}, clean: true},
		{name: "control: beside a commit origin lacks", commits: []string{published, unpushed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) {
					return map[string]bool{published: true}, nil
				}
			}))
			recordClaims(t, g, g.spawn(workerSpec(t)))
			shim := &olderShim{Conn: fake.NewConn(), refuse: olderReaderCase{}.refuse}
			shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: head, Commits: tc.commits, Count: len(tc.commits), SideHeadsRead: true})
			g.conns.Register(workerToken, shim)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, mixedFormatHeads)
			if err != nil {
				t.Fatalf("the read through the older shim: %v", err)
			}
			commits, held := tc.commits, []string(nil)
			if tc.clean {
				commits, held = nil, []string{published}
			}
			if !slices.Equal(work.Commits, commits) || work.Count != len(commits) || !slices.Equal(work.OriginHeld, held) || !slices.Equal(work.MergedHeads, sha1FormatHeads) {
				t.Fatalf("the read = %+v, want the work %q, %q held by origin and the merged heads %q sent", work, commits, held, sha1FormatHeads)
			}
			asks := [][]string{mixedFormatHeads, sha1FormatHeads, slices.Concat(sha1FormatHeads, []string{published})}
			if asked := shim.workspaceHeads(); !slices.EqualFunc(asked, asks, slices.Equal) {
				t.Fatalf("the shim was asked with the merged heads %q, want %q", asked, asks)
			}
		})
	}
}

func TestAnOlderPodsFallbackReadsRetryWithoutTheSHA256Heads(t *testing.T) {
	t.Parallel()
	sha1Head, sha1Commit := strings.Repeat("e", 40), strings.Repeat("f", 40)
	sha256Side, sha256Head := strings.Repeat("cd", 32), strings.Repeat("ef", 32)
	sideRefusal := fmt.Sprintf("jj answered %q for a side head, not a commit id", sha256Side)
	olderLauncher := olderReaderCase{}.launcher(shimwire.WorkspaceWorkResult{
		OK: true, Head: sha1Head, Changed: true, Count: 1, Commits: []string{sha1Commit}, SideHeads: true,
	})
	for _, tc := range []struct {
		name             string
		shimErr          error
		shimRefuse       func(kind string, heads []string) string
		launcher         func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult
		wantHead         string
		wantCommit       string
		shimHeads        [][]string
		launcherHeads    [][]string
		launcherAllHeads []bool
	}{
		{
			name:             "shim omits side heads",
			shimErr:          runtime.ErrWorkspaceSideHeadsNotRead,
			launcher:         olderLauncher,
			wantHead:         sha1Head,
			wantCommit:       sha1Commit,
			shimHeads:        [][]string{mixedFormatHeads},
			launcherHeads:    [][]string{mixedFormatHeads, sha1FormatHeads},
			launcherAllHeads: []bool{false, false},
		},
		{
			name:             "shim cannot read the workspace",
			shimErr:          cannotRead{unknownCommand},
			launcher:         olderLauncher,
			wantHead:         sha1Head,
			wantCommit:       sha1Commit,
			shimHeads:        [][]string{mixedFormatHeads},
			launcherHeads:    [][]string{mixedFormatHeads, sha1FormatHeads},
			launcherAllHeads: []bool{false, false},
		},
		{
			name:       "shim refuses merged head then 64-digit side head",
			shimRefuse: olderReaderCase{again: sideRefusal}.refuse,
			launcher: func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				again := sideRefusal
				if request.AllHeads {
					again = ""
				}
				return olderReaderCase{again: again}.launcher(shimwire.WorkspaceWorkResult{
					OK: true, Head: sha256Head, Changed: true, Count: 1, Commits: []string{sha256Side}, AllHeads: true,
				})(request)
			},
			wantHead:         sha256Head,
			wantCommit:       sha256Side,
			shimHeads:        [][]string{mixedFormatHeads, sha1FormatHeads},
			launcherHeads:    [][]string{mixedFormatHeads, sha1FormatHeads, sha1FormatHeads},
			launcherAllHeads: []bool{false, false, true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withWorkspaceReading(tc.launcher))
			loc := g.spawn(workerSpec(t))
			recordClaims(t, g, loc)
			base := fake.NewConn()
			var conn runtime.Conn = base
			if tc.shimRefuse != nil {
				conn = &olderShim{Conn: base, refuse: tc.shimRefuse}
			} else {
				base.FailWorkspaceWork(tc.shimErr)
			}
			g.conns.Register(workerToken, conn)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, mixedFormatHeads)
			if err != nil {
				t.Fatalf("the read through the older pod: %v", err)
			}
			if work.Head != tc.wantHead || !work.Changed || !slices.Equal(work.Commits, []string{tc.wantCommit}) ||
				work.Count != 1 || work.PodUID != loc.Sandbox.PodUID || !work.SideHeadsRead || !slices.Equal(work.MergedHeads, sha1FormatHeads) {
				t.Fatalf("the read = %+v, want the launcher's answer at %s with %s in pod %s, sent %q", work, tc.wantHead, tc.wantCommit, loc.Sandbox.PodUID, sha1FormatHeads)
			}
			var shimAsked [][]string
			for _, read := range base.WorkspaceWorkReads() {
				shimAsked = append(shimAsked, read.MergedHeads)
			}
			if !slices.EqualFunc(shimAsked, tc.shimHeads, slices.Equal) {
				t.Fatalf("the shim was asked with the merged heads %q, want %q", shimAsked, tc.shimHeads)
			}
			sent := g.workspaceReadsSent()
			gotAllHeads := make([]bool, len(sent))
			for i, read := range sent {
				gotAllHeads[i] = read.AllHeads
			}
			if heads, _ := launcherAsks(g); !slices.EqualFunc(heads, tc.launcherHeads, slices.Equal) || !slices.Equal(gotAllHeads, tc.launcherAllHeads) {
				t.Fatalf("the launcher was sent %+v, want reads with the merged heads %q and AllHeads %v", sent, tc.launcherHeads, tc.launcherAllHeads)
			}
		})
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
