//go:build testhooks

package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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

func TestAClaimAgainstAHolderThatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name  string
		makes func(t *testing.T, rig *sidesRig)
		want  int
	}{
		{"it runs", func(*testing.T, *sidesRig) {}, http.StatusConflict},
		{"nobody knows whether it runs", func(t *testing.T, rig *sidesRig) { rig.dropsPresence(t, sidesHolder, "epoch-1") }, http.StatusServiceUnavailable},
		{"nobody can say which projects are private", func(t *testing.T, rig *sidesRig) {
			rolestoretest.Drop(t, rig.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
		}, http.StatusServiceUnavailable},
	} {
		for _, claim := range []struct {
			name, path string
			soft       bool
			want       int
		}{
			{"with a condition", "/v1/roles/set-if-holder", false, state.want},
			{"soft", "/v1/roles/set", true, state.want},
			{"hard", "/v1/roles/set", false, http.StatusOK},
		} {
			t.Run(state.name+"/"+claim.name, func(t *testing.T) {
				t.Parallel()
				rig := onlyService(t)
				owner := rig.register(t, sidesHolder, "epoch-1", "PRIV")
				caller := rig.register(t, sidesOther, "epoch-1", "INFRA")
				epoch := rig.takes(t, owner, sidesHolder, sidesRole)
				rig.makePrivate(t, "PRIV")
				state.makes(t, rig)
				answer := rig.claimRole(t, caller, claim.path, map[string]any{"session_id": sidesOther, "role": sidesRole, "soft": claim.soft})
				requireStatus(t, answer, claim.want, "a claim of a role whose holder the caller may not see")
				if strings.Contains(answer.Body.String(), sidesHolder) {
					t.Errorf("the answer names the hidden holder: %s", answer.Body)
				}
				held := rig.storedHolder(t, sidesRole)
				if claim.want != http.StatusOK {
					if held.session != sidesHolder || held.epoch != epoch {
						t.Errorf("the lease is %+v, want %s with epoch %d", held, sidesHolder, epoch)
					}
					return
				}
				if held.session != sidesOther || held.epoch <= epoch {
					t.Errorf("the lease is %+v, want %s with an epoch after %d", held, sidesOther, epoch)
				}
				if named := rig.heartbeat(t, owner, sidesHolder, "epoch-1"); len(named) != 0 {
					t.Errorf("the heartbeat of the hidden former holder names %v, want no role", named)
				}
			})
		}
	}
}
