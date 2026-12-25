package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const podUpdateKeyedPod = "6b2e9d14-3c57-4a8f-b0e1-92d4c7a5f318"

func keyedSandboxOf(t *testing.T) string {
	t.Helper()
	return sandbox.SandboxName(mustClaimToken(t, podUpdateIssue, claim.RoleArchitect)) + "-pod-" + strings.Repeat("ab", 12)
}

func keyedWorker(t *testing.T, role claim.Role) podUpdateRole {
	t.Helper()
	w := readyWorker(role)
	w.pod, w.sandbox = podUpdateKeyedPod, keyedSandboxOf(t)
	return w
}

func TestAKeyedSessionHoldsNoRoundOverItsIssuesSharedPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	rig.rt.ScriptPodDrift(rig.tokens[claim.RoleImplementer], breaking(podUpdateDrift)...)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if c := rig.claimOf(claim.RoleReviewer); c.UpdateRound != "" {
		t.Errorf("the keyed reviewer records round %q, want none: the round is over the shared pod", c.UpdateRound)
	}
}

func TestTheControllersRoundOverTheSharedPodIsNotHeldByAKeyedSession(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)

	route.answered(podUpdateIssue, requestedRound)
	rig.settleAll()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if c := rig.claimOf(claim.RoleReviewer); c.UpdateRound != "" {
		t.Errorf("the keyed reviewer records round %q, want none: the controller asked for the shared pod's round", c.UpdateRound)
	}
}

func TestAKeyedPodDoesNotTakeWaitingStartsOfTheSharedPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdateKeyedPod}}},
		keyedWorker(t, claim.RoleReviewer))
	rig.startWaits(checkerRole, checkerWaits, true)

	rig.tick()
	rig.settleAll()
	if c := rig.claimOf(claim.RoleReviewer); c.UpdateRound != "" {
		t.Errorf("the keyed reviewer records round %q for %q, want no round for a start that waits on the shared pod", c.UpdateRound, c.UpdateReasons)
	}
}

func TestAKeyedPodGetsItsOwnRoundAndIsReplacedThroughItsOwnClaim(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	keyedRound := supervise.PodRound(podUpdateKeyedPod)
	token := rig.tokens[claim.RoleReviewer]
	rig.rt.ScriptPodDrift(token, breaking(podUpdateDrift)...)

	rig.tick()
	rig.awaitRound(claim.RoleReviewer, keyedRound)
	rig.awaitAsked(claim.RoleReviewer, keyedRound)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("the shared implementer records round %q, want none: the round is over the keyed pod", c.UpdateRound)
	}
	if replaced := rig.replacements(); len(replaced) != 0 {
		t.Fatalf("replaced %+v before the keyed reviewer answered, want no replacement", replaced)
	}

	rig.signal(claim.RoleReviewer, "a1b2c3d")
	rig.settleAll()
	rig.tick()
	replaced := rig.awaitReplacement(1, "of the keyed pod once its reviewer answered")
	wantKeyedReplacement(t, replaced[0].Pod, token, keyedSandboxOf(t))
	if byIssue := rig.rt.CallsOf("ReplaceIssuePod"); len(byIssue) != 0 {
		t.Errorf("replaced a pod by issue %+v, want none", byIssue)
	}
}

func TestAKeyedPodsWaitingRelaunchGetsItsPodsOwnRoundAndThenStarts(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	token, name := rig.tokens[claim.RoleReviewer], keyedSandboxOf(t)
	rig.rt.ScriptPodDrift(token, runtime.DriftReason{Kind: runtime.DriftExchangeIdentity, Text: strings.TrimPrefix(podUpdateExchangeDrift, runtime.BreakingDrift)})
	refuse := func(method string) func(context.Context) error {
		return func(context.Context) error {
			launches := rig.rt.CallsOf(method)
			spec := launches[len(launches)-1].Spec
			if len(rig.replacements()) > 0 || spec.Claim != token {
				return nil
			}
			awaited := awaitedLocator(token, podUpdateKeyedPod, spec.Generation)
			awaited.Sandbox.Name = name
			return fmt.Errorf("launch %s: %w", token, &runtime.AwaitingPodRound{Pod: awaited,
				Reason: "pod " + name + " carries no exchange identity; its update round replaces it"})
		}
	}
	rig.rt.OnResume, rig.rt.OnSpawn = refuse("Resume"), refuse("Spawn")
	m, ok := rig.sup.Machine(token)
	if !ok {
		t.Fatal("the keyed reviewer is not supervised")
	}
	ended := rig.claimOf(claim.RoleReviewer).Locator
	if err := m.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *ended, Kind: runtime.Gone, At: rig.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the keyed reviewer's relaunch answered %v, want the runtime's wait for its pod's round", err)
	}
	if c := rig.claimOf(claim.RoleReviewer); c.Locator != nil || podOf(c.AwaitsPod) != podUpdateKeyedPod || c.AwaitsPod.Sandbox.Name != name {
		t.Fatalf("the refused keyed reviewer is at %+v waiting on %+v, want no process and a wait on its keyed pod %s", c.Locator, c.AwaitsPod, podUpdateKeyedPod)
	}

	rig.tick()
	rig.awaitRound(claim.RoleReviewer, supervise.PodRound(podUpdateKeyedPod))
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("the shared implementer records round %q, want none: the round is over the keyed pod", c.UpdateRound)
	}
	replaced := rig.awaitReplacement(1, "of the keyed pod the reviewer's relaunch waits on")
	wantKeyedReplacement(t, replaced[0].Pod, token, name)
	rig.awaitClaim(claim.RoleReviewer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })

	loc := podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)
	loc.Sandbox.Name = name
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *loc})
	rig.workers[claim.RoleReviewer] = fake.NewConn()
	rig.conns.Register(token, rig.workers[claim.RoleReviewer])
	rig.retryLaunch()
	if c := rig.claimOf(claim.RoleReviewer); podOf(c.Locator) != podUpdateReplacementPod || c.Locator.Sandbox.Name != name || c.AwaitsPod != nil {
		t.Fatalf("the keyed reviewer's launch after its round is at %+v waiting on %+v, want it in pod %s of %s and waiting on none",
			c.Locator, c.AwaitsPod, podUpdateReplacementPod, name)
	}
	rig.registerInto(claim.RoleReviewer, podUpdateReplacementPod)
}

func wantKeyedReplacement(t *testing.T, got runtime.Known, token claim.Token, name string) {
	t.Helper()
	if loc := got.Locator; got.Claim != token || podOf(loc) != podUpdateKeyedPod || loc.Sandbox.Name != name {
		t.Fatalf("replaced %+v at %+v, want the keyed pod %s of %s through claim %s", got, got.Locator, podUpdateKeyedPod, name, token)
	}
}

type keyedPodsRuntime struct {
	*fake.Runtime
	name     string
	current  string
	mu       sync.Mutex
	reads    []string
	replaced []string
}

func (r *keyedPodsRuntime) KeyedPod(issue, podUID string) (string, bool) {
	if issue != podUpdateIssue || podUID != podUpdateKeyedPod {
		return "", false
	}
	return r.name, true
}

func (r *keyedPodsRuntime) IssuePodOf(issue, podUID string) (string, bool) {
	if _, keyed := r.KeyedPod(issue, podUID); keyed {
		return r.current, true
	}
	return r.IssuePod(issue)
}

func (r *keyedPodsRuntime) PodWorkspaceWorkOf(ctx context.Context, issue, podUID string, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.mu.Lock()
	r.reads = append(r.reads, podUID)
	r.mu.Unlock()
	if _, held := r.KeyedPod(issue, podUID); held {
		return runtime.WorkspaceWork{PodUID: podUID}, nil
	}
	return r.Runtime.PodWorkspaceWork(ctx, issue, allHeads, mergedHeads)
}

func (r *keyedPodsRuntime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	if _, held := r.KeyedPod(issue, podUID); !held {
		return r.Runtime.ReplaceIssuePod(ctx, issue, podUID, due)
	}
	if err := due(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replaced = append(r.replaced, podUID)
	return nil
}

func (r *keyedPodsRuntime) seen() (reads, replaced []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads), slices.Clone(r.replaced)
}

func TestAKeyedRoundWithNoMemberProcessIsReadAndReplacedAsItsOwnPod(t *testing.T) {
	t.Parallel()
	keyedRound := supervise.PodRound(podUpdateKeyedPod)
	member := podUpdateRole{role: claim.RoleReviewer, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased, session: true,
		round: keyedRound, reasons: runtime.BreakingDrift + podUpdateDrift, signalled: true, contract: api.DaemonAPIVersion()}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	keyed := &keyedPodsRuntime{Runtime: rig.rt, name: keyedSandboxOf(t), current: podUpdateKeyedPod}
	rig.s.runtime = keyed

	rig.tick()
	reads, replaced := keyed.seen()
	want := []string{podUpdateKeyedPod}
	if !slices.Equal(reads, want) || !slices.Equal(replaced, want) {
		t.Fatalf("the keyed round read %v and replaced %v by issue, want %s read and replaced once", reads, replaced, podUpdateKeyedPod)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" || podOf(c.Locator) != podUpdatePod {
		t.Errorf("the shared implementer records round %q and pod %s, want no round and pod %s", c.UpdateRound, podOf(c.Locator), podUpdatePod)
	}
}

func TestAKeyedRoundOverADisplacedPodEndsWithoutAWorkspaceRead(t *testing.T) {
	t.Parallel()
	round := supervise.PodRound(podUpdateKeyedPod)
	member := podUpdateRole{role: claim.RoleReviewer, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased, session: true,
		round: round, reasons: runtime.BreakingDrift + podUpdateDrift, signalled: true, contract: api.DaemonAPIVersion()}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	keyed := &keyedPodsRuntime{Runtime: rig.rt, name: keyedSandboxOf(t), current: podUpdateReplacementPod}
	rig.s.runtime = keyed

	rig.tick()
	rig.awaitClaim(claim.RoleReviewer, "the displaced pod's round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if reads, replaced := keyed.seen(); len(reads) != 0 || len(replaced) != 0 {
		t.Errorf("the displaced task pod was read for workspace %v and replaced %v; want neither", reads, replaced)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" || podOf(c.Locator) != podUpdatePod {
		t.Errorf("shared implementer has round %q and pod %q; want no round and the original shared pod", c.UpdateRound, podOf(c.Locator))
	}
}
