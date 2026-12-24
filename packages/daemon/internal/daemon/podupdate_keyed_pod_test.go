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

const splitPodsLine = "supervise: the claims of this issue run in two pods; their update round waits for the replacement in flight"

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
		t.Errorf("the keyed reviewer records round %q, want none: the round is over the shared pod, which it does not run in", c.UpdateRound)
	}
	if strings.Contains(rig.logs.String(), splitPodsLine) {
		t.Errorf("the sweep held the shared pod's round for the two pods:\n%s", rig.logs.String())
	}
}

func TestTheControllersRoundOverTheSharedPodIsNotHeldByAKeyedSession(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)

	route.answered(podUpdateIssue, requestedRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if c := rig.claimOf(claim.RoleReviewer); c.UpdateRound != "" {
		t.Errorf("the keyed reviewer records round %q, want none: the controller asked for the shared pod's round", c.UpdateRound)
	}
}

func TestAKeyedPodGetsItsOwnRoundAndIsReplacedThroughItsOwnClaim(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	keyedRound := supervise.PodRound(podUpdateKeyedPod)
	rig.rt.ScriptPodDrift(rig.tokens[claim.RoleReviewer], breaking(podUpdateDrift)...)

	rig.tick()
	rig.awaitAsked(claim.RoleReviewer, keyedRound)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("the implementer in the shared pod records round %q, want none: the round is over the keyed pod", c.UpdateRound)
	}
	if replaced := rig.replacements(); len(replaced) != 0 {
		t.Fatalf("the keyed pod was replaced %+v before its reviewer answered the round", replaced)
	}

	rig.signal(claim.RoleReviewer, "a1b2c3d")
	rig.settleAll()
	rig.tick()
	replaced := rig.awaitReplacement(1, "of the keyed pod once its reviewer answered")
	loc := replaced[0].Pod.Locator
	if len(replaced) != 1 || loc == nil || loc.Sandbox == nil || loc.Sandbox.Name != keyedSandboxOf(t) || loc.Sandbox.PodUID != podUpdateKeyedPod {
		t.Fatalf("the round replaced %+v, want the keyed pod %s of %s once, through the reviewer's own locator", replaced, podUpdateKeyedPod, keyedSandboxOf(t))
	}
	if byIssue := rig.rt.CallsOf("ReplaceIssuePod"); len(byIssue) != 0 {
		t.Errorf("the round replaced a pod by issue %+v, want none", byIssue)
	}
}

func TestAKeyedPodsWaitingRelaunchGetsItsPodsOwnRoundAndThenStarts(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
	token := rig.tokens[claim.RoleReviewer]
	keyedAt := func(pod string) runtime.Locator {
		loc := podUpdateLocator(token, podUpdateIssue, pod)
		loc.Sandbox.Name = keyedSandboxOf(t)
		return *loc
	}
	rig.rt.ScriptPodDrift(token, breaking(podUpdateExchangeDrift)...)
	refuse := func(method string) func(context.Context) error {
		return func(context.Context) error {
			launches := rig.rt.CallsOf(method)
			spec := launches[len(launches)-1].Spec
			if len(rig.replacements()) > 0 || spec.Claim != token {
				return nil
			}
			awaited := awaitedLocator(token, podUpdateKeyedPod, spec.Generation)
			awaited.Sandbox.Name = keyedSandboxOf(t)
			return fmt.Errorf("launch %s: %w", token, &runtime.AwaitingPodRound{Pod: awaited,
				Reason: "pod " + keyedSandboxOf(t) + " carries no exchange identity; its update round replaces it"})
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
	if c := rig.claimOf(claim.RoleReviewer); c.Locator != nil || podOf(c.AwaitsPod) != podUpdateKeyedPod || c.AwaitsPod.Sandbox.Name != keyedSandboxOf(t) {
		t.Fatalf("the refused keyed reviewer is at %+v waiting on %+v, want no process and a wait on its keyed pod %s", c.Locator, c.AwaitsPod, podUpdateKeyedPod)
	}

	rig.tick()
	rig.awaitRound(claim.RoleReviewer, supervise.PodRound(podUpdateKeyedPod))
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("the implementer in the shared pod records round %q, want none: the round is over the keyed pod", c.UpdateRound)
	}
	replaced := rig.awaitReplacement(1, "of the keyed pod the reviewer's relaunch waits on")
	if loc := replaced[0].Pod.Locator; loc == nil || loc.Sandbox == nil || loc.Sandbox.Name != keyedSandboxOf(t) || loc.Sandbox.PodUID != podUpdateKeyedPod {
		t.Fatalf("the round replaced %+v, want the keyed pod %s of %s", replaced[0].Pod, podUpdateKeyedPod, keyedSandboxOf(t))
	}
	rig.awaitClaim(claim.RoleReviewer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })

	rig.rt.ScriptResume(fake.SpawnResult{Locator: keyedAt(podUpdateReplacementPod)})
	rig.workers[claim.RoleReviewer] = fake.NewConn()
	rig.conns.Register(token, rig.workers[claim.RoleReviewer])
	rig.retryLaunch()
	if c := rig.claimOf(claim.RoleReviewer); podOf(c.Locator) != podUpdateReplacementPod || c.AwaitsPod != nil {
		t.Fatalf("the keyed reviewer's launch after its round is at %+v waiting on %+v, want it in the pod %s and waiting on none",
			c.Locator, c.AwaitsPod, podUpdateReplacementPod)
	}
}

type keyedPodsRuntime struct {
	*fake.Runtime
	pod, name string
	mu        sync.Mutex
	reads     []string
	replaced  []string
}

func (r *keyedPodsRuntime) KeyedPod(_, podUID string) (string, bool) {
	return r.name, podUID == r.pod
}

func (r *keyedPodsRuntime) PodWorkspaceWorkOf(_ context.Context, _, podUID string, _ bool, _ []string) (runtime.WorkspaceWork, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, podUID)
	return runtime.WorkspaceWork{PodUID: podUID}, nil
}

func (r *keyedPodsRuntime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	if podUID != r.pod {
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
	keyed := &keyedPodsRuntime{Runtime: rig.rt, pod: podUpdateKeyedPod, name: keyedSandboxOf(t)}
	rig.s.runtime = keyed

	rig.tick()
	reads, replaced := keyed.seen()
	if !slices.Equal(replaced, []string{podUpdateKeyedPod}) || !slices.Equal(reads, []string{podUpdateKeyedPod}) {
		t.Fatalf("the round over the keyed pod read %v and replaced %v by issue, want the keyed pod %s read and replaced once", reads, replaced, podUpdateKeyedPod)
	}
	for _, line := range []string{podWentOverLine, podNotThereOverLine} {
		if strings.Contains(rig.logs.String(), line) {
			t.Errorf("the sweep ended the keyed round as if its pod went: %q", line)
		}
	}
}
