package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestPodKeyPlacesOnePod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	place := func(spec runtime.SpawnSpec, key string) *sandbox {
		t.Helper()
		l, err := g.r.prepareCheckout(spec, workspace.Checkout{}, key)
		if err != nil {
			t.Fatal(err)
		}
		s, err := g.r.ensureSandbox(g.ctx, l)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	plain := place(rootSpec(t), "")
	first := place(rootSpec(t), "review")
	second := place(workerSpec(t), "review")
	other := place(workerSpec(t), "test")
	if first.Name == plain.Name || first.Name == other.Name {
		t.Fatalf("pod placement collapsed separate keys: default %q, review %q, test %q", plain.Name, first.Name, other.Name)
	}
	if first.Name != second.Name || first.UID != second.UID {
		t.Fatalf("same pod key used different Sandboxes: %q (%s) and %q (%s)", first.Name, first.UID, second.Name, second.UID)
	}
	for _, pod := range []*sandbox{first, other} {
		if got := pod.Labels[labelIssue]; got != plain.Labels[labelIssue] {
			t.Fatalf("keyed Sandbox %s left the issue's ownership: %s", pod.Name, got)
		}
	}
}

func TestKeyedPodLaunchersKeepBothConnections(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	connect := func(uid string) *launcherSession {
		return g.r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: uid})
	}
	first, second := connect("isolated-a"), connect("isolated-b")
	defer first.close()
	defer second.close()
	if !g.r.launchers.current(first) || !g.r.launchers.current(second) {
		t.Fatal("connecting a role in another pod displaced the first pod's launcher")
	}
	replacement := connect("isolated-b")
	defer replacement.close()
	if !g.r.launchers.current(first) || g.r.launchers.current(second) || !g.r.launchers.current(replacement) {
		t.Fatal("reconnecting a launcher did not replace just that pod's connection")
	}
}

func TestKeyedPodCredentialRefreshUsesRecordedSlot(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Role = claim.RoleImplementer
	l, err := g.r.prepareCheckout(spec, workspace.Checkout{}, "write")
	if err != nil {
		t.Fatal(err)
	}
	loc := g.r.locatorForPod(l, "keyed-uid")
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{{
		Project: spec.Project, Issue: spec.Issue, Token: spec.Claim, Role: spec.Role, Generation: spec.Generation, Locator: &loc,
	}}
	g.store.mu.Unlock()
	holders, err := g.r.slotHolders(g.ctx, []string{spec.Issue})
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 {
		t.Fatalf("expected exactly one recorded holder in the issue, got %v", holders)
	}
	if got := g.r.slotAppRole(holders, SandboxName(spec.Claim), l.slot(), ""); got != claim.RoleTester {
		t.Fatalf("shared pod inherited key pod's credential role: %s", got)
	}
	if got := g.r.slotAppRole(holders, l.name, l.slot(), ""); got != claim.RoleImplementer {
		t.Fatalf("keyed pod lost its recorded credential role: %s", got)
	}
}

func TestPodKeyFallsBackForKeptIssueVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
	spec := workerSpec(t)
	l, err := g.r.prepareCheckout(spec, workspace.Checkout{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if l.name != SandboxName(spec.Claim) || l.podKey != "test" {
		t.Fatalf("kept issue volume did not fall back to the issue pod and retain the requested key: %q, %q", l.name, l.podKey)
	}
}

func TestAKeyedPodIsReadAndReplacedByItsIssueUnderItsOwnName(t *testing.T) {
	t.Parallel()
	tester := workerSpec(t)
	work, start := checkoutSessionWork(t, tester.Issue, tester.Repository, "review")
	g := newRig(t, nil, withOptions(func(o *Options) { o.SessionWork = work }))
	shared := g.spawn(tester)
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.Session = start
	g.placeIn(reviewer.Claim, keyedPodName(reviewer.Claim, "review"))
	keyed := g.spawn(reviewer)
	if keyed.Sandbox.Name == shared.Sandbox.Name || keyed.Sandbox.PodUID == shared.Sandbox.PodUID {
		t.Fatalf("the keyed reviewer runs in %s pod %s, the shared tester in %s pod %s, want two pods",
			keyed.Sandbox.Name, keyed.Sandbox.PodUID, shared.Sandbox.Name, shared.Sandbox.PodUID)
	}
	roles := []claim.Role{claim.RoleReviewer}
	if _, err := g.r.IssuePodDrift(g.ctx, tester.Issue, keyed.Sandbox.PodUID, roles); err != nil {
		t.Fatalf("the drift read by the issue of its keyed pod %s = %v, want the read of the Sandbox %s that holds it", keyed.Sandbox.PodUID, err, keyed.Sandbox.Name)
	}
	if _, err := g.r.IssuePodDrift(g.ctx, tester.Issue, "uid-pod-of-no-sandbox", roles); !errors.Is(err, runtime.ErrPodGone) {
		t.Errorf("the drift read by the issue of a pod no Sandbox holds = %v, want %v", err, runtime.ErrPodGone)
	}
	asked := 0
	if err := g.r.ReplaceIssuePod(g.ctx, tester.Issue, keyed.Sandbox.PodUID, func(context.Context) error {
		asked++
		return nil
	}); err != nil {
		t.Fatalf("the replacement by the issue of its keyed pod: %v", err)
	}
	if asked != 1 {
		t.Fatalf("the replacement by the issue of its keyed pod asked %d times whether it was due, want once", asked)
	}
	if mode := g.sandbox(keyed.Sandbox.Name).mode(); mode != modeSuspended {
		t.Errorf("the keyed Sandbox %s is %s after its replacement, want %s", keyed.Sandbox.Name, mode, modeSuspended)
	}
	if s, pod := g.sandbox(shared.Sandbox.Name), g.pod(shared.Sandbox.Name); s.mode() == modeSuspended || pod == nil || string(pod.UID) != shared.Sandbox.PodUID {
		t.Errorf("the shared Sandbox %s after the keyed pod's replacement is %s with pod %v, want it running pod %s",
			shared.Sandbox.Name, s.mode(), pod, shared.Sandbox.PodUID)
	}
}

func TestSandboxLaunchKeepsReservedSessionID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		configure func(*Options)
	}{
		{"without broker", func(*Options) {}},
		{"with broker", dispatchBroker(testTransitionToken)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			g := newRig(t, nil, withOptions(func(opts *Options) {
				row.configure(opts)
				opts.SessionWork = handle.NewSessionWork("", "", composer)
			}))
			spec := rootSpec(t)
			const reserved = "c8278004-bdd9-4fd8-880b-62611dcaf49a"
			spec.Session = runtime.SessionStart{Issue: spec.Issue, Role: string(spec.Role), Mode: "a2", Architect: true, SessionID: reserved}
			g.spawn(spec)
			argv := lastStart(t, g, spec.Claim).Argv
			at := slices.Index(argv, "--session-id")
			if at < 0 || at+1 >= len(argv) || argv[at+1] != reserved {
				t.Fatalf("Sandbox launch did not pass its reserved session ID %s: %q", reserved, argv)
			}
		})
	}
}
