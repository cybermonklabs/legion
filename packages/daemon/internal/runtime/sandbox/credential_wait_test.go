package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A launcher's hello says whether it waits for a start's credential and whether its role-init
// readies a child by the start's role, and the runtime answers both for the slot by the slot's
// claim token (SlotWaitsForCredential, launchers.credentialWaits): a launcher that lacks either
// member, one runtime.DriftCredentialWait names, answers its pod's uid and false, which a re-role
// into its slot waits out; a launcher that said both answers true; and a
// slot with no launcher connected, as every slot is right after a daemon restart, or one whose
// connection closed, is unread (runtime.ErrSlotLauncherUnread), since what its launcher says cannot
// be read until one connects. Each member is read on its own: a launcher that said one of them and
// not the other answers false. The tester's slot is asked, whose token the launchers are registered
// under (workerToken).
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
	unread := func(when string) {
		t.Helper()
		if pod, waits, err := r.SlotWaitsForCredential(testTree, slot); !errors.Is(err, runtime.ErrSlotLauncherUnread) || pod != "" || waits {
			t.Fatalf("the slot %s %s = %q, %t, %v; want it unread, runtime.ErrSlotLauncherUnread", slot, when, pod, waits, err)
		}
	}
	unread("with no launcher connected")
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
	unread("after the launcher's connection closed")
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
			if !strings.Contains(err.Error(), loc.Sandbox.PodUID) || !strings.Contains(err.Error(), "slot implementer") {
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

// A plan agent's slot is named for the agent, `implementer-2`, a name no role has, and the build
// gives it the App of the agent's first step (builtSlotApp), here the implementer's. So a launch of
// the agent's claim as the implementer into the kept pod the tree's architect's launch built, whose
// launcher does not wait for a start's credential, starts the slot as the App its gh files hold:
// launched first, the slot's Secret recording no launch, and launched again, the Secret recording
// that first launch's role. Read by the slot's name, each launch would be refused as one of another
// App. The control is the same slot launched again as the tester, a role of the review App: it is
// refused, runtime.ErrAwaitsPodUpdate, as a runtime.PodRefusal naming the pod.
func TestALaunchIntoAPlanAgentsSlotOfItsFirstStepsAppStartsThoughItsLauncherDoesNotWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		again   bool
		role    claim.Role
		refused bool
	}{
		{name: "launched first as the implementer", role: claim.RoleImplementer},
		{name: "launched again as the implementer", again: true, role: claim.RoleImplementer},
		{name: "control: launched again as the tester, a role of another App", again: true, role: claim.RoleTester, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withoutCredentialWait(), withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
			loc := g.spawn(rootSpec(t))
			launch := testSpec(t, secondImplementer, tc.role, testTree)
			if tc.again {
				first := testSpec(t, secondImplementer, claim.RoleImplementer, testTree)
				g.spawn(first)
				launch.Generation = first.Generation + 1
			}
			g.clearActions()
			g.launcher(secondImplementer)
			sent := len(g.sent(secondImplementer))

			_, err := g.r.Spawn(g.ctx, launch)
			starts := slices.ContainsFunc(g.sent(secondImplementer)[sent:], func(frame shimwire.Frame) bool {
				start, ok := frame.(shimwire.LauncherStart)
				return ok && start.Generation == launch.Generation
			})
			if !tc.refused {
				if err != nil || !starts {
					t.Fatalf("the launch of the slot implementer-2 as the %s = %v, sending a start: %t; want it started", tc.role, err, starts)
				}
				return
			}
			var refusal runtime.PodRefusal
			if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !errors.As(err, &refusal) || refusal.Pod != loc.Sandbox.PodUID {
				t.Fatalf("the launch of the slot implementer-2 as the %s = %v, want a runtime.PodRefusal of the pod %s", tc.role, err, loc.Sandbox.PodUID)
			}
			if starts {
				t.Errorf("the refused launch sent its launcher a start")
			}
		})
	}
}

// The App the build gave a plan agent's slot is read from the issue's plan (builtSlotApp over
// l.agentRoles), which a launch reads at each try (issueSlots). So a launch of the agent's claim
// as the implementer into the kept pod, whose launcher does not wait for a start's credential,
// while the plan cannot be read, answers an error that is no runtime.PodRefusal and no wait for
// the pod's update round (errSlotPlanUnread), and is runtime.ErrLaunchReadFailed, which the
// supervisor tries again at the probe interval charging nothing; nothing is written or sent in the
// pod, and its retry, once the plan reads again, starts the slot. Read by the slot's name,
// `implementer-2`, a role the deployment does not define, the launch would be refused, and the
// claim held until the pod's update round replaced the pod.
func TestALaunchIntoAPlanAgentsSlotWhosePlanCannotBeReadIsRetriedRatherThanRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withoutCredentialWait(), withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
	g.spawn(rootSpec(t))
	launch := testSpec(t, secondImplementer, claim.RoleImplementer, testTree)
	g.clearActions()
	g.launcher(secondImplementer)
	sent := len(g.sent(secondImplementer))

	g.store.failPlan(errPlanUnread)
	_, err := g.r.Spawn(g.ctx, launch)
	var refusal runtime.PodRefusal
	if err == nil || errors.As(err, &refusal) || errors.Is(err, runtime.ErrAwaitsPodUpdate) || !errors.Is(err, errSlotPlanUnread) || !errors.Is(err, runtime.ErrLaunchReadFailed) {
		t.Fatalf("the launch of the slot implementer-2 with the plan unread = %v, want errSlotPlanUnread, which is runtime.ErrLaunchReadFailed and no runtime.PodRefusal and no wait for the pod's update round", err)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the launch with the plan unread wrote %v, want nothing written", writes)
	}
	if frames := g.sent(secondImplementer)[sent:]; len(frames) > 0 {
		t.Errorf("the launch with the plan unread sent its launcher %#v, want nothing", frames)
	}

	g.store.failPlan(nil)
	_, err = g.r.Spawn(g.ctx, launch)
	starts := slices.ContainsFunc(g.sent(secondImplementer)[sent:], func(frame shimwire.Frame) bool {
		start, ok := frame.(shimwire.LauncherStart)
		return ok && start.Generation == launch.Generation
	})
	if err != nil || !starts {
		t.Fatalf("the retried launch of the slot implementer-2 once the plan reads = %v, sending a start: %t; want it started", err, starts)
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

// A slot whose name no claim token carries is refused, never answered as a slot whose launcher
// waits for the credential nor as one whose launcher is unread (runtime.ErrSlotLauncherUnread):
// either answer lets a re-role into the slot start with no credential wait (the daemon's
// reroleWaitsForCredential). The control: the slot of an agent's name with no launcher connected
// is unread.
func TestASlotNoTokenCarriesIsRefusedRatherThanLetThrough(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if pod, waits, err := r.SlotWaitsForCredential(testTree, "implementer"); !errors.Is(err, runtime.ErrSlotLauncherUnread) || pod != "" || waits {
		t.Fatalf("the slot implementer with no launcher connected = %q, %t, %v; want it unread, runtime.ErrSlotLauncherUnread", pod, waits, err)
	}
	if pod, waits, err := r.SlotWaitsForCredential(testTree, "Implementer"); err == nil || errors.Is(err, runtime.ErrSlotLauncherUnread) {
		t.Fatalf("the slot Implementer, a name no claim token carries = %q, %t, %v: a re-role into it would start with no credential wait; want a refusal", pod, waits, err)
	}
}
