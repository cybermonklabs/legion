package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestCallerKeyAndTheDaemonsKeyFamily(t *testing.T) {
	t.Parallel()
	for _, caller := range []struct {
		name       string
		credential func() callerKeyCredential
	}{
		{"daemon_token_stored", callerKeyDaemon},
		{"shared_bearer_taken", func() callerKeyCredential { return callerKeyCredential{shared: true} }},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			for _, key := range callerKeyFamily() {
				t.Run(strings.SplitN(key, ":", 2)[0], func(t *testing.T) {
					t.Parallel()
					rig := callerKeyRig(t)
					d, client := rig.deps, rig.harness.client
					d.keepRoleWithoutSourceSession = true
					liveRole, keptRole, holder := callerKeyName(), callerKeyName(), callerKeyName()
					claimRoleFor(t, d.registry, d.sessions, holder, liveRole, nil)
					credential := caller.credential()
					for _, row := range []struct {
						topic  string
						status int
					}{
						{contracts.RoleTopicPrefix + liveRole, http.StatusOK},
						{callerKeyStateTopic(t), http.StatusOK},
						{contracts.RoleTopicPrefix + keptRole, http.StatusAccepted},
					} {
						callerKeyAccepted(t, callerKeyPost(t, d, "publish", map[string]any{
							"topic": row.topic, "dedupe_key": key, "message": "daemon notice",
						}, credential), row.status, false)
					}
					callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 1)
					state := callerKeyStateTopic(t)
					stored := 0
					for _, frame := range storedEnvelopes(t, client, state) {
						if frame.item.DedupeKey == key {
							stored++
						}
					}
					if stored != 1 {
						t.Fatalf("daemon's state key %q has %d stored copies, want one", key, stored)
					}
					callerKeyCount(t, client, bus.KeptRoleSubject(keptRole), 1)
					next := callerKeyName()
					callerKeyDrain(t, d, keptRole, next)
					callerKeyCount(t, client, contracts.LegacyAgentSubject(next), 1)
				})
			}
		})
	}
	t.Run("outbox_key_other_text", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, holder, key := callerKeyName(), callerKeyName(), callerKeyFamily()[0]
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		body := callerKeyPublishBody(role, "", key)
		body["message"] = "different text from the caller"
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyCredential{}), http.StatusOK, false)
		body["message"] = "daemon notice"
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyDaemon()), http.StatusOK, false)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
	})
	t.Run("older_listener_copy", func(t *testing.T) {
		t.Parallel()
		for _, key := range callerKeyFamily()[:2] {
			t.Run(strings.SplitN(key, ":", 2)[0], func(t *testing.T) {
				t.Parallel()
				rig := callerKeyRig(t)
				role, holder := callerKeyName(), callerKeyName()
				claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
				frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "envoy.role.forward."+key)
				frame.PayloadSummary = "daemon notice"
				base := frame.DedupeKey
				if strings.HasPrefix(key, "legion-outbox:") {
					sum := sha256.Sum256([]byte(strconv.Itoa(len(frame.PayloadSummary)) + ":" + frame.PayloadSummary + frame.Payload))
					base += "#" + hex.EncodeToString(sum[:])
				}
				subject := contracts.LegacyAgentSubject(holder)
				ack, err := rig.harness.client.PublishStoredAckKeptFor(testwait.Context(t), subject, frame, base+":"+subject, bus.Keep{})
				if err != nil || ack.Duplicate {
					t.Fatalf("store older listener's copy: %+v, %v", ack, err)
				}
				body := callerKeyPublishBody(role, "", key)
				body["message"] = frame.PayloadSummary
				callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyDaemon()), http.StatusOK, true)
				callerKeyCount(t, rig.harness.client, subject, 1)
			})
		}
	})
}
