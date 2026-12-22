package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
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

// A read through the reviewer uses its own shim, as the tester's does. The reviewer has local edits
// in the issue workspace, while the launcher's stand-in would report no change. Reading through
// the reviewer must count its edits so a release does not discard them.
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

// The project release's read for unpushed work is never made through the reviewer: a reviewer an
// earlier own-clone deployment started may still work in its private clone of the issue, and would answer none
// of the unpushed work of the issue workspace every other role shares. ReadUnpushed refuses the reviewer before it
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
	want := "read " + testTree + "'s workspace for unpushed work: a reviewer an earlier own-clone deployment started may still work in its private clone of the issue, not the issue workspace"
	if err == nil || err.Error() != want || work != (runtime.UnpushedWork{}) {
		t.Fatalf("the read through keyed reviewer %s = %+v, %v; want the refusal %q", secondReviewer, work, err, want)
	}
	if reads := clone.UnpushedReads(); len(reads) != 0 {
		t.Fatalf("the keyed reviewer's shim was asked %+v, want nothing", reads)
	}
}

// A deployment review role already reads the shared workspace, even when its plugin contract is
// unrecorded. Its clean shim answer returns directly, without consulting the launcher.
func TestACustomReviewRolesCleanWorkspaceReadNeedsNoFallback(t *testing.T) {
	t.Parallel()
	launcherHead, shimHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	heads := []string{strings.Repeat("b", 40)}
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
			deployment.Roles[string(role)] = plan.RoleDef{Name: string(role), Type: plan.TypeReview}
			g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: launcherHead, Changed: true}),
				withOptions(func(o *Options) { o.RoleApps.Deployed = appauth.DeploymentApps{role: appauth.Review} }),
				withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}))
			token, err := claim.NewToken(testProject, testTree, role)
			if err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, token, role, testTree)
			spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase(role, nil)}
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

// A legacy built-in reviewer's clean answer needs another reader of the shared workspace.
// A deployment review role's shim is a valid fallback because it never used a private clone.
func TestAReviewerFallbackCanReadThroughACustomReviewRolesShim(t *testing.T) {
	t.Parallel()
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["critic"] = plan.RoleDef{Name: "critic", Type: plan.TypeReview}
	g := newRig(t, nil, withOptions(func(o *Options) { o.RoleApps.Deployed = appauth.DeploymentApps{"critic": appauth.Review} }),
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	critic, err := claim.NewToken(testProject, testTree, "critic")
	if err != nil {
		t.Fatal(err)
	}
	criticSpec := testSpec(t, critic, "critic", testTree)
	criticSpec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase("critic", nil)}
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

// A legacy role shim's clean reply cannot prove there is no side head. The runtime asks the same
// pod's launcher for its wider all-head read, keeping any work that read finds.
func TestALegacyShimFallsBackToItsPodsAllHeadRead(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("e", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{
		OK: true, Head: head, Count: 1, Commits: []string{head}, AllHeads: true,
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
	if len(reads) != 1 || !reads[0].AllHeads || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("launcher reads = %+v; want one all-head read with %q", reads, heads)
	}
}

// A partial read from an old shim is not a no-reader decline: an operator confirmation must not
// turn the shim's unexamined side heads into permission to release the pod.
func TestALegacyShimWithoutAnAllHeadReaderIsNotANoReaderDecline(t *testing.T) {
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

// A reviewer whose plugin contract is not recorded may still run a shim from an earlier own-clone
// deployment, which reads its retired clone, so its clean answer is not the answer. Where no
// launcher of the pod reads a workspace, here a pod whose launchers said nothing of it, the shim of
// another role in the pod reads the issue workspace, with the merged heads the read was given, and
// its answer names the pod. The reviewer's shim is asked once, with the same merged heads.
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

// A clean answer from a reviewer whose plugin contract is not recorded is checked by another reader
// of the pod, so where no other shim of the pod refused the read by its frame, only the shims the
// runtime could ask say whether the pod's shims read.
// While another role's claim records a process in the pod whose shim cannot be asked (here no
// connection, as after a reconnect that has not come yet), the runtime cannot tell yet: an
// ordinary error that names that claim, never runtime.ErrNoWorkspaceReader, though every launcher
// of the pod is silent. One shim's refusal by its frame speaks for the pod's one image, so with the
// tester's refusal the pod has no reader, though the implementer is still unasked, and the error
// says a shim refused (ShimRefused). So does a pod in which no other role's claim records a
// process, whose error says no shim was asked. The reviewer's own shim is asked once at each read,
// and its clean answer decides none of them.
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

// A read through any role's claim sends the merged heads to its shim, which leaves them out with
// their ancestors (fake.WorkspaceWorkRead, the stream's frame). More heads than
// shimwire.MaxWorkspaceWorkMergedHeads is the read's error, the frame's own refusal, and neither
// shim is sent a frame. Dropping the heads through either role fails this test.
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

// An already-running reviewer generation from an earlier own-clone deployment can still hold
// LEGION_WORKSPACE pointed at its private clone, so a clean reply from its shim cannot clear the
// pod without the launcher also reading the ordinary issue workspace in the same recorded pod. A
// work-bearing or failed read keeps the pod directly without fabricating counts across stores, and
// a known-current reviewer stays on the ordinary one-read shim path.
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
		if sent := g.workspaceReadsSent(); len(sent) != 1 || sent[0].AllHeads || !slices.Equal(sent[0].MergedHeads, heads) {
			t.Fatalf("the launcher was sent %+v, want one ordinary read carrying %q", sent, heads)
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
