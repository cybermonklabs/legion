package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// An issue pod provisions a separate launcher and Review App credential for each owner slot.
func TestSubOwnerInventoryBuildsSeparateReviewSlots(t *testing.T) {
	t.Parallel()
	planned := func(_ context.Context, _ string, role claim.Role) (appauth.Planned, error) {
		if role == "builder" {
			return appauth.Planned{Defines: true, Type: plan.TypeImplementation}, nil
		}
		return appauth.Planned{}, nil
	}
	g := newRig(t, nil,
		withPlanAgents(map[claim.Agent]claim.Role{
			"sub-owner": claim.RoleSubOwner, "sub-owner-2": claim.RoleSubOwner,
		}),
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planned))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil {
		t.Fatal("the ordinary worker built no issue pod")
	}
	for _, slot := range []claim.Role{"sub-owner", "sub-owner-2"} {
		if n := slices.Contains(builtRoles(pod.Spec), slot); !n {
			t.Errorf("issue pod lacks owner slot %s: %v", slot, builtRoles(pod.Spec))
		}
		if got := slotHostsToken(t, g, loc.Sandbox.Name, slot); !strings.HasPrefix(got, "ghs_review_") {
			t.Errorf("slot %s credential = %q, want a review App lease", slot, got)
		}
	}
	first := g.secret(roleSecretName(loc.Sandbox.Name, "sub-owner"))
	second := g.secret(roleSecretName(loc.Sandbox.Name, "sub-owner-2"))
	if first == nil || second == nil {
		t.Fatal("owner launcher Secrets are missing")
	}
	accept := g.r.LauncherResolver()
	hellos := []shimwire.LauncherHello{
		{Token: string(first.Data[LauncherTokenFile]), Sandbox: loc.Sandbox.Name, Role: "sub-owner", PodUID: loc.Sandbox.PodUID, LauncherID: "launcher-sub-owner"},
		{Token: string(second.Data[LauncherTokenFile]), Sandbox: loc.Sandbox.Name, Role: "sub-owner-2", PodUID: loc.Sandbox.PodUID, LauncherID: "launcher-sub-owner-2"},
	}
	for _, afterCacheLoss := range []bool{false, true} {
		if afterCacheLoss {
			g.r.forgetLauncherCredentials(g.sandbox(loc.Sandbox.Name))
		}
		for _, hello := range hellos {
			if handler, _, reason := accept(hello); handler == nil {
				t.Errorf("launcher %s refused its own credential (after cache loss %v): %s", hello.Role, afterCacheLoss, reason)
			}
		}
	}
	cross := shimwire.LauncherHello{Token: string(first.Data[LauncherTokenFile]), Sandbox: loc.Sandbox.Name, Role: "sub-owner-2", PodUID: loc.Sandbox.PodUID, LauncherID: "cross-slot"}
	if handler, _, _ := accept(cross); handler != nil {
		t.Error("the second owner slot accepted the first owner's launcher credential")
	}
	if got := slotHostsToken(t, g, loc.Sandbox.Name, claim.RoleImplementer); !strings.HasPrefix(got, "ghs_implement_") {
		t.Errorf("ordinary implementer credential = %q, want an implement App lease", got)
	}
	if drift, err := g.r.PodSlotsDrift(g.ctx, testTree, loc.Sandbox.PodUID); err != nil || len(drift) != 0 {
		t.Errorf("complete pod slot drift = %v, %v; want none", drift, err)
	}
}

// Reconciliation must find both missing slots on a pod built before the inventory arrived.
func TestSubOwnerInventoryDriftsAnOlderIssuePod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.store.plan(testTree, map[claim.Agent]claim.Role{
		"sub-owner": claim.RoleSubOwner, "sub-owner-2": claim.RoleSubOwner,
	})
	drift, err := g.r.PodSlotsDrift(g.ctx, testTree, loc.Sandbox.PodUID)
	if err != nil {
		t.Fatalf("read slot drift: %v", err)
	}
	if !slices.ContainsFunc(drift, func(reason runtime.DriftReason) bool {
		return reason.Kind == runtime.DriftRoles && strings.Contains(reason.Text, "sub-owner") && strings.Contains(reason.Text, "sub-owner-2")
	}) {
		t.Errorf("older pod slot drift = %v; want both missing owner slots", drift)
	}
}

// An owner has no canonical role slot requirement: its own numbered slot is sufficient.
func TestANumberedSubOwnerNeedsOnlyItsOwnSlot(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
		"sub-owner-2": claim.RoleSubOwner,
	}))
	g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	judged := runtime.JudgedRole(false, "sub-owner-2", claim.RoleSubOwner)
	if pod, lack := g.r.PodLacks(testTree, "sub-owner-2", judged); lack.Any() {
		t.Fatalf("the numbered owner waits on pod %s for %+v, although its own slot exists", pod, lack)
	}
}

func TestClaudeSubOwnerUsesDeclaredRolePlugins(t *testing.T) {
	for _, tc := range []struct {
		name, owner, want string
		role claim.Role
	}{
		{"owner uses architect skills", "architect", "/legion/roles/architect/legion", claim.RoleSubOwner},
		{"deployment owner uses deployment fallback", "builder", "/legion/roles/implementer/legion", claim.RoleSubOwner},
		{"ordinary tester ignores owner variable", "architect", "/legion/roles/tester/legion", claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := launch{spec: runtime.SpawnSpec{Role: tc.role, Env: map[string]string{"LEGION_OWNER_ROLE": tc.owner}}}
			command := strings.Join(l.claudeArgv(), " ")
			if !strings.Contains(command, tc.want) || strings.Contains(command, "/legion/roles/sub-owner/") {
				t.Errorf("Claude command = %q; want plugins under %s and none under sub-owner", command, tc.want)
			}
		})
	}
}
