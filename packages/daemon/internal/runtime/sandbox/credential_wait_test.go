package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A launcher's hello says whether it waits for a start's credential and whether its role-init
// readies a child by the start's role, and the runtime answers both for the slot by the slot's
// claim token (SlotWaitsForCredential, launchers.credentialWaits): a launcher that lacks either
// member, of an image before the credential wait or before that role-init, answers its pod's uid
// and false, which a re-role into its slot waits out; a launcher that said both answers true; and a
// slot with no launcher connected, or one whose connection closed, answers true, since the launch
// then builds or waits for a pod of this release. Each member is read on its own: a launcher that
// said one of them and not the other answers false. The tester's slot is asked, whose token the
// launchers are registered under (workerToken).
func TestASlotsLauncherSaysWhetherItWaitsForTheCredential(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	slot := claim.Agent(claim.RoleTester)
	ask := func(when, wantPod string, wantWaits bool) {
		t.Helper()
		if pod, waits, err := r.SlotWaitsForCredential(testTree, slot); err != nil || pod != wantPod || waits != wantWaits {
			t.Fatalf("the slot %s %s = %q, %t, %v; want %q, %t", slot, when, pod, waits, err, wantPod, wantWaits)
		}
	}
	ask("with no launcher connected", "", true)
	old := r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-1", LauncherID: "old"})
	ask("with a launcher that said neither", "pod-1", false)
	r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-2", LauncherID: "role-init", StartRoleInit: true})
	ask("with a launcher that said no credential wait", "pod-2", false)
	r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-3", LauncherID: "credential", CredentialWait: true})
	ask("with a launcher that waits for the credential and said no role-init by the start's role", "pod-3", false)
	r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-4", LauncherID: "new", CredentialWait: true, StartRoleInit: true})
	ask("with a launcher that said both", "", true)
	if !old.closed {
		t.Fatal("the earlier launcher's connection is still open: the case's premise")
	}
	r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-5", LauncherID: "newest"}).close()
	ask("after the launcher's connection closed", "", true)
}

// A launch into a kept pod judges the launcher it reached, whatever the outbox judged before it:
// right after a daemon restart no launcher is connected, so the outbox lets a re-role through, and
// the launch may then reach a launcher of the release before, whose hello said no credential wait
// and which starts a child at once, as whatever App the slot's gh files held. Key a's claim
// `…-implementer` runs as the implementer in the kept pod, then is launched as the tester, a role
// of the review App: with such a launcher the launch is refused, runtime.ErrAwaitsPodUpdate,
// naming the pod and the slot, before anything is written, stopped or sent in the pod. The
// controls are the same launch with a launcher that waits, and a launch as the merger, a role of
// the implement App the slot already holds, with a launcher that does not wait: both start. Every
// launcher here readies a child by the start's role (startRoleInit), so only the App is judged.
func TestALaunchOfAnotherAppIntoASlotWhoseLauncherDoesNotWaitIsRefused(t *testing.T) {
	t.Parallel()
	keyed := claim.Token("legion-legion-legion-208-implementer")
	for _, tc := range []struct {
		name    string
		waits   bool
		role    claim.Role
		refused bool
	}{
		{name: "a launcher that does not wait, the claim on a role of another App", role: claim.RoleTester, refused: true},
		{name: "control: a launcher that waits, the claim on a role of another App", waits: true, role: claim.RoleTester},
		{name: "control: a launcher that does not wait, the claim on a role of the same App", role: claim.RoleMerger},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var options []rigOption
			if !tc.waits {
				options = append(options, withoutCredentialWait())
			}
			g := newRig(t, nil, options...)
			g.spawn(rootSpec(t))
			loc := g.spawn(testSpec(t, keyed, claim.RoleImplementer, testTree))
			g.clearActions()
			sent := len(g.sent(keyed))

			again := testSpec(t, keyed, tc.role, testTree)
			again.Generation++
			_, err := g.r.Spawn(g.ctx, again)
			starts := slices.ContainsFunc(g.sent(keyed)[sent:], func(frame shimwire.Frame) bool {
				start, ok := frame.(shimwire.LauncherStart)
				return ok && start.Generation == again.Generation
			})
			if !tc.refused {
				if err != nil || !starts {
					t.Fatalf("the launch as the %s = %v, sending a start: %t; want it started", tc.role, err, starts)
				}
				return
			}
			if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("the launch as the %s into a launcher that does not wait = %v, want an error that is runtime.ErrAwaitsPodUpdate", tc.role, err)
			}
			var refusal runtime.PodRefusal
			if !errors.As(err, &refusal) || refusal.Pod != loc.Sandbox.PodUID {
				t.Errorf("the refusal %v names the pod %q, want a runtime.PodRefusal of the pod %s", err, refusal.Pod, loc.Sandbox.PodUID)
			}
			// The supervisor keeps the refusal's locator as the pod the claim's launch waits on,
			// which the daemon's update round opens over and replaces through (Claim.AwaitsPod).
			if at := refusal.Locator; at.Claim != keyed || at.Sandbox == nil || at.Sandbox.PodUID != loc.Sandbox.PodUID ||
				at.Sandbox.Name != loc.Sandbox.Name || at.Sandbox.Generation != again.Generation {
				t.Errorf("the refusal's locator is %+v, want the claim's own locator in the pod %s at the launch's generation %d", at, loc.Sandbox.PodUID, again.Generation)
			}
			if !strings.Contains(err.Error(), loc.Sandbox.PodUID) || !strings.Contains(err.Error(), "implementer") {
				t.Errorf("the refusal %q, want it to name the pod %s and the slot implementer", err, loc.Sandbox.PodUID)
			}
			if writes := g.writes(); len(writes) > 0 {
				t.Errorf("the refused launch wrote %v, want nothing written", writes)
			}
			if frames := g.sent(keyed)[sent:]; len(frames) > 0 {
				t.Errorf("the refused launch sent its launcher %#v, want nothing", frames)
			}
		})
	}
}

// A launcher of an image before role-init by the start's role readies every child's workspace by
// its slot's name: the reviewer's own clone in the reviewer's slot, the reviews directory covered
// in every other. So the reviewer's step of key b (tester:b reviewer:b), whose claim `…-tester`
// runs in the tester's slot, would get no clone of its own, and the tester's step of key c
// (reviewer:c tester:c), whose claim `…-reviewer` runs in the reviewer's slot, would see the
// reviews directory uncovered, though the launcher waits for the start's credential. The tester
// and the reviewer run as one App (the review App), so the App the slot holds does not change
// (slotAppChanges), and only the launcher's hello tells the two launchers apart. So each of those
// launches into a kept pod whose launcher did not say startRoleInit is refused,
// runtime.ErrAwaitsPodUpdate, as a runtime.PodRefusal naming the pod, the slot and that cause,
// before anything is written, stopped or sent in the pod. The controls start: the same launch
// through a launcher that said both members; the same launch through a launcher that readies by
// the start's role and does not wait for the credential, which the App alone judges; a launch of
// the claim in its slot's own role through the launcher that readies by its slot; and a launch of
// the tester's claim as the planner through that launcher, which readies the planner the
// workspace it needs, since neither the planner nor the tester's slot is the reviewer's.
func TestALaunchOfAnotherRoleIntoASlotWhoseLauncherReadiesByTheSlotIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		options []rigOption
		token   claim.Token
		first   claim.Role
		role    claim.Role
		lacks   string // the refusal's cause, "" for a launch that starts
	}{
		{name: "the reviewer in the tester's slot of a launcher that waits for the credential and readies by its slot",
			options: []rigOption{withoutStartRoleInit()}, token: workerToken, first: claim.RoleTester, role: claim.RoleReviewer,
			lacks: "slot tester with no reviewer's clone of its own"},
		{name: "the tester in the reviewer's slot of a launcher that waits for the credential and readies by its slot",
			options: []rigOption{withoutStartRoleInit()}, token: otherToken, first: claim.RoleReviewer, role: claim.RoleTester,
			lacks: "slot reviewer with the reviews directory uncovered"},
		{name: "control: a launcher that said both, the reviewer in the tester's slot",
			token: workerToken, first: claim.RoleTester, role: claim.RoleReviewer},
		{name: "control: a launcher that readies by the start's role and does not wait, the reviewer in the tester's slot",
			options: []rigOption{withoutCredentialWait()}, token: workerToken, first: claim.RoleTester, role: claim.RoleReviewer},
		{name: "control: a launcher that readies by its slot, the claim on the slot's own role",
			options: []rigOption{withoutStartRoleInit()}, token: workerToken, first: claim.RoleTester, role: claim.RoleTester},
		{name: "control: a launcher that readies by its slot, the planner in the tester's slot",
			options: []rigOption{withoutStartRoleInit()}, token: workerToken, first: claim.RoleTester, role: claim.RolePlanner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, tc.options...)
			g.spawn(rootSpec(t))
			loc := g.spawn(testSpec(t, tc.token, tc.first, testTree))
			g.clearActions()
			sent := len(g.sent(tc.token))

			again := testSpec(t, tc.token, tc.role, testTree)
			again.Generation++
			_, err := g.r.Spawn(g.ctx, again)
			starts := slices.ContainsFunc(g.sent(tc.token)[sent:], func(frame shimwire.Frame) bool {
				start, ok := frame.(shimwire.LauncherStart)
				return ok && start.Generation == again.Generation
			})
			if tc.lacks == "" {
				if err != nil || !starts {
					t.Fatalf("the launch as the %s = %v, sending a start: %t; want it started", tc.role, err, starts)
				}
				return
			}
			var refusal runtime.PodRefusal
			if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !errors.As(err, &refusal) || refusal.Pod != loc.Sandbox.PodUID {
				t.Fatalf("the launch as the %s into a launcher that readies by its slot = %v, want a runtime.PodRefusal of the pod %s", tc.role, err, loc.Sandbox.PodUID)
			}
			if at := refusal.Locator; at.Claim != tc.token || at.Sandbox == nil || at.Sandbox.PodUID != loc.Sandbox.PodUID ||
				at.Sandbox.Name != loc.Sandbox.Name || at.Sandbox.Generation != again.Generation {
				t.Errorf("the refusal's locator is %+v, want the claim's own locator in the pod %s at the launch's generation %d", at, loc.Sandbox.PodUID, again.Generation)
			}
			for _, want := range []string{loc.Sandbox.PodUID, tc.lacks, "readied a start's workspace by its role"} {
				if !strings.Contains(refusal.Reason, want) {
					t.Errorf("the refusal's reason %q does not name %q", refusal.Reason, want)
				}
			}
			if writes := g.writes(); len(writes) > 0 {
				t.Errorf("the refused launch wrote %v, want nothing written", writes)
			}
			if frames := g.sent(tc.token)[sent:]; len(frames) > 0 {
				t.Errorf("the refused launch sent its launcher %#v, want nothing", frames)
			}
		})
	}
}

// A failed ask of the runtime's ActsAs is an error the launch retries, never a slot read as
// starting another App: that answer holds the launch for the pod's update round
// (runtime.ErrAwaitsPodUpdate), which an ask that failed for a moment must not cost. Key a's claim
// `…-implementer` runs as the implementer in a kept pod whose launcher does not wait, and is
// launched again as the merger, a role of the App its slot holds, while its ActsAs answers the
// first ask and fails every ask after it. The launch fails with that failure and starts nothing.
// Control: once the ActsAs answers again, the same launch starts.
func TestAFailedActsAsAskInALaunchIsRetriedNotHeldForThePodsRound(t *testing.T) {
	t.Parallel()
	keyed := claim.Token("legion-legion-legion-208-implementer")
	refused := errors.New("the owner's record could not be read")
	var failing atomic.Bool
	var asked atomic.Int32
	actsAs := func(context.Context, claim.Token) (claim.Role, bool, error) {
		if failing.Load() && asked.Add(1) > 1 {
			return "", false, refused
		}
		return "", false, nil
	}
	g := newRig(t, nil, withoutCredentialWait(), withOptions(func(o *Options) { o.ActsAs = actsAs }))
	g.spawn(rootSpec(t))
	g.spawn(testSpec(t, keyed, claim.RoleImplementer, testTree))
	g.clearActions()
	sent := len(g.sent(keyed))
	again := testSpec(t, keyed, claim.RoleMerger, testTree)
	again.Generation++
	starts := func(frames []shimwire.Frame) bool {
		return slices.ContainsFunc(frames, func(frame shimwire.Frame) bool {
			start, ok := frame.(shimwire.LauncherStart)
			return ok && start.Generation == again.Generation
		})
	}

	failing.Store(true)
	_, err := g.r.Spawn(g.ctx, again)
	if errors.Is(err, runtime.ErrAwaitsPodUpdate) || !errors.Is(err, refused) {
		t.Fatalf("the launch whose ActsAs fails after its first answer = %v, want the failure %q, which the launch retries, and never runtime.ErrAwaitsPodUpdate", err, refused)
	}
	if starts(g.sent(keyed)[sent:]) {
		t.Fatal("the launch whose ActsAs failed sent its start, want none")
	}

	failing.Store(false)
	if _, err := g.r.Spawn(g.ctx, again); err != nil || !starts(g.sent(keyed)[sent:]) {
		t.Fatalf("control: the launch again once its ActsAs answers = %v, sending its start: %t; want it started", err, starts(g.sent(keyed)[sent:]))
	}
}

// A slot whose name no claim token carries is refused, never answered as a slot whose launcher
// waits for the credential: that answer lets a re-role into the slot start with no credential wait
// (the daemon's reroleWaitsForCredential). The control: the slot of an agent's name with no
// launcher connected still answers that the launch waits.
func TestASlotNoTokenCarriesIsRefusedRatherThanLetThrough(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if pod, waits, err := r.SlotWaitsForCredential(testTree, "implementer"); err != nil || pod != "" || !waits {
		t.Fatalf("the slot implementer with no launcher connected = %q, %t, %v; want none, waits", pod, waits, err)
	}
	if pod, waits, err := r.SlotWaitsForCredential(testTree, "Implementer"); err == nil {
		t.Fatalf("the slot Implementer, a name no claim token carries = %q, %t: a re-role into it would start with no credential wait; want a refusal", pod, waits)
	}
}
