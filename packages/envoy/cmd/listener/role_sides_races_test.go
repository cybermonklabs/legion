//go:build testhooks

package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAHardConditionalClaimLeavesTheRoleToWhoeverTookItMeanwhile(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	name, err := contracts.RoleClaimOf(sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	service := rig.deps.sides.service
	direct := *service
	inner, calls, taken := service.conn, atomic.Int32{}, uint64(0)
	service.conn = func() *natsgo.Conn {
		if calls.Add(1) == 2 {
			answer, err := direct.claim(testwait.Context(t), roleCaller{
				Kind: native.RoleCallerSession, Identity: sidesOther, Session: sidesOther, Process: "epoch-1",
				Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "person:outside@example.com"},
			}, native.RoleClaimRequest{Role: name.Role, Project: name.Project, ClientInstanceID: "epoch-1", Mode: native.RoleClaimModeHard})
			if err != nil || answer.Result != native.RoleClaimResultHeld {
				t.Errorf("the claim in between answered %+v: %v", answer, err)
			}
			taken = answer.HolderEpoch
		}
		return inner()
	}
	answer := rig.claimRole(t, token, "/v1/roles/set-if-holder", map[string]any{"session_id": sidesHolder, "role": sidesRole})
	service.conn = inner
	requireStatus(t, answer, http.StatusConflict, "a conditional claim that another session overtook")
	if taken == 0 {
		t.Fatal("UNKNOWN: nobody claimed between the question and the claim")
	}
	if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.Session != sidesOther || lease.HolderEpoch != taken {
		t.Errorf("the lease is %+v (holder %+v), want %s with epoch %d", lease, lease.Holder, sidesOther, taken)
	}
}

func TestAClaimAgainstALiveHolderThatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		soft       bool
		want       int
	}{
		{"with a condition", "/v1/roles/set-if-holder", false, http.StatusConflict},
		{"soft", "/v1/roles/set", true, http.StatusConflict},
		{"hard", "/v1/roles/set", false, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			owner := rig.register(t, sidesHolder, "epoch-1", "PRIV")
			caller := rig.register(t, sidesOther, "epoch-1", "INFRA")
			epoch := rig.takes(t, owner, sidesHolder, sidesRole)
			rig.makePrivate(t, "PRIV")
			answer := rig.claimRole(t, caller, row.path, map[string]any{"session_id": sidesOther, "role": sidesRole, "soft": row.soft})
			requireStatus(t, answer, row.want, "a claim of a role whose holder the caller may not see")
			if strings.Contains(answer.Body.String(), sidesHolder) {
				t.Errorf("the answer names the hidden holder: %s", answer.Body)
			}
			lease := rig.lease(t, sidesRole)
			if row.want == http.StatusOK {
				if lease.Holder == nil || lease.Holder.Session != sidesOther || lease.HolderEpoch <= epoch {
					t.Errorf("the lease is %+v (holder %+v), want %s with an epoch after %d", lease, lease.Holder, sidesOther, epoch)
				}
				if named := rig.heartbeat(t, owner, sidesHolder, "epoch-1"); len(named) != 0 {
					t.Errorf("the heartbeat of the hidden former holder names %v, want no role", named)
				}
			} else if lease.Holder == nil || lease.Holder.Session != sidesHolder || lease.HolderEpoch != epoch {
				t.Errorf("the lease is %+v (holder %+v), want %s with epoch %d", lease, lease.Holder, sidesHolder, epoch)
			}
		})
	}
}
