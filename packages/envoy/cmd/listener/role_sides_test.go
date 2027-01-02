//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEachActOnARoleReachesTheSideThatServesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		group   roles.Group
		service bool
	}{
		{"listener", onListener(), false},
		{"service", onService(), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener("INFRA.small"), row.group)
			holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			only := func(what string, epoch uint64, session string) {
				t.Helper()
				claim, lease := rig.claimAtListener(t, sidesRole), rig.lease(t, sidesRole)
				if row.service {
					if claim.Revision != 0 {
						t.Errorf("%s left the claim %+v at the listener, want none", what, claim)
					}
					if session == "" && lease.Holder != nil || session != "" && (lease.Holder == nil || lease.Holder.Session != session || lease.HolderEpoch != epoch) {
						t.Errorf("%s left the lease %+v (holder %+v), want %q with epoch %d", what, lease, lease.Holder, session, epoch)
					}
					return
				}
				if lease.Holder != nil {
					t.Errorf("%s left the lease %+v at the service, want none", what, lease.Holder)
				}
				if claim.HolderSessionID != session || session != "" && claim.HolderEpoch() != epoch {
					t.Errorf("%s left the claim %+v, want %q with epoch %d", what, claim, session, epoch)
				}
			}
			claimed := func(what, token, path string, fields map[string]any) uint64 {
				t.Helper()
				answer := rig.claimRole(t, token, path, fields)
				requireStatus(t, answer, http.StatusOK, what)
				var taken roleSetResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &taken); err != nil {
					t.Fatal(err)
				}
				if taken.HolderEpoch == 0 {
					t.Errorf("%s answered %s with no epoch", what, answer.Body)
				}
				only(what, taken.HolderEpoch, fields["session_id"].(string))
				return taken.HolderEpoch
			}

			soft := claimed("a soft claim", holder, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "soft": true})

			refused := rig.claimRole(t, other, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole, "soft": true})
			requireStatus(t, refused, http.StatusConflict, "a soft claim of a held role")
			if !strings.Contains(refused.Body.String(), sidesHolder) || !strings.Contains(refused.Body.String(), fmt.Sprintf(`"holder_epoch":%d`, soft)) {
				t.Errorf("the refusal %s names not the holder with its epoch %d", refused.Body, soft)
			}
			only("the refused claim", soft, sidesHolder)

			condition := rig.claimRole(t, other, "/v1/roles/set-if-holder", map[string]any{"session_id": sidesOther, "role": sidesRole})
			requireStatus(t, condition, http.StatusConflict, "a conditional claim of a role that another session holds")
			if !strings.Contains(condition.Body.String(), listenerwire.CodeHolderConditionFailed) {
				t.Errorf("the condition failed with %s, want the code %s", condition.Body, listenerwire.CodeHolderConditionFailed)
			}
			only("the failed condition", soft, sidesHolder)

			sent := rig.publish(t, other, sidesOther, sidesRole, "row-1-send")
			requireStatus(t, sent, http.StatusOK, "a send to a live holder")
			var taken listenerwire.PublishResponse
			if err := json.Unmarshal(sent.Body.Bytes(), &taken); err != nil {
				t.Fatal(err)
			}
			if taken.Holder != sidesHolder || taken.EventID == "" || taken.Kept {
				t.Errorf("the send answered %s, want it delivered to %s", sent.Body, sidesHolder)
			}

			looked := rig.call(t, http.MethodGet, other, "/v1/roles/"+sidesRole, "")
			requireStatus(t, looked, http.StatusOK, "a lookup of a held role")
			var found listenerwire.RoleHolder
			if err := json.Unmarshal(looked.Body.Bytes(), &found); err != nil {
				t.Fatal(err)
			}
			if found.Holder != sidesHolder || found.HolderEpoch != soft {
				t.Errorf("the lookup answered %s, want %s with epoch %d", looked.Body, sidesHolder, soft)
			}

			hard := claimed("a hard claim", other, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole})
			if hard <= soft {
				t.Errorf("the hard claim got epoch %d after %d, want a later one", hard, soft)
			}
			back := claimed("a conditional claim that names the holder as its predecessor", holder, "/v1/roles/set-if-holder",
				map[string]any{"session_id": sidesHolder, "role": sidesRole, "previous_session_id": sidesOther})

			release := func(token, session string) map[string]any {
				t.Helper()
				answer := rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
					"session_id": session, "topics": []string{"notifications.role." + sidesRole}, "client_instance_id": "epoch-1",
				})
				requireStatus(t, answer, http.StatusOK, "a release by "+session)
				var removed map[string]any
				if err := json.Unmarshal(answer.Body.Bytes(), &removed); err != nil {
					t.Fatal(err)
				}
				return removed
			}
			release(other, sidesOther)
			only("a release by a session that does not hold the role", back, sidesHolder)
			if removed := release(holder, sidesHolder); !strings.Contains(fmt.Sprint(removed), "notifications.role."+sidesRole) {
				t.Errorf("the holder's release answered %v, want the role's topic removed", removed)
			}
			only("the holder's release", 0, "")

			gone := rig.call(t, http.MethodGet, other, "/v1/roles/"+sidesRole, "")
			requireStatus(t, gone, http.StatusNotFound, "a lookup of a role that nobody holds")
			claimed("a conditional claim of a role that its named predecessor has given back", other, "/v1/roles/set-if-holder",
				map[string]any{"session_id": sidesOther, "role": sidesRole, "previous_session_id": sidesHolder})
			if t.Failed() {
				t.Logf("the role service: %s", rig.serviceLogs)
			}
		})
	}
}

func TestNothingChangesForARoleThatIsMoving(t *testing.T) {
	t.Parallel()
	for _, from := range []roles.GroupSide{roles.GroupListener, roles.GroupService} {
		t.Run("from "+string(from), func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener("INFRA.small"), movingFrom(from))
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			before := rig.streams(t)
			const why = "is moving between the listener and the role service"
			requireTryAgain(t, rig.publish(t, token, sidesHolder, sidesRole, "row-1-moving"), "a send", listenerwire.CodeNotSent, notSentPrefix, why)
			for _, claim := range []struct {
				path   string
				fields map[string]any
			}{
				{"/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole}},
				{"/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "soft": true}},
				{"/v1/roles/set-if-holder", map[string]any{"session_id": sidesHolder, "role": sidesRole}},
			} {
				requireTryAgain(t, rig.claimRole(t, token, claim.path, claim.fields), fmt.Sprintf("the claim %v", claim), listenerwire.CodeRoleClaimNotWritten, "", why)
			}
			requireTryAgain(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, ""), "a lookup", listenerwire.CodeBusUnanswered, "", why)
			requireTryAgain(t, rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
				"session_id": sidesHolder, "topics": []string{"notifications.role." + sidesRole}, "client_instance_id": "epoch-1",
			}), "a release", listenerwire.CodeBusUnanswered, "", why)
			if after := rig.streams(t); after != before {
				t.Errorf("the calls moved the stores from %+v to %+v, want nothing written", before, after)
			}
			if lease := rig.lease(t, sidesRole); lease.Holder != nil {
				t.Errorf("the service holds the lease %+v", lease.Holder)
			}
		})
	}
}

type storesNow struct{ claims, presences, leases, outcomes, notifications uint64 }

func (r *sidesRig) streams(t *testing.T) storesNow {
	t.Helper()
	last := func(stream string) uint64 {
		info, err := r.harness.client.JS().StreamInfo(stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		return info.State.LastSeq
	}
	return storesNow{last("KV_envoy_roles"), last("KV_" + native.PresenceBucket), last("KV_envoy_role_leases"), last("KV_envoy_role_outcomes"), last("ENVOY_NOTIFICATIONS")}
}
