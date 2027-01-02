package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	clearRenewPath    = "/v1/sessions/renew"
	clearHolder       = "ses_clear_holder"
	clearChallenger   = "ses_clear_challenger"
	clearProcess      = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	clearOtherProcess = "0b7a4c1e9d3f5a2b0b7a4c1e9d3f5a2b"
	clearRole         = "reviewer"
)

type clearRenewRig struct {
	t *testing.T
	*accessCase
	owner keyHolder
	relay *recordingRelay
}

func newClearRenewRig(t *testing.T, listener storelessListener) *clearRenewRig {
	t.Helper()
	c := listener.start(t)
	relay := &recordingRelay{}
	c.rig.deps.consumers.relay = relay
	return &clearRenewRig{t: t, accessCase: c, owner: ownerOf(c), relay: relay}
}

func clearRenewBody(t *testing.T, id, process, role string, epoch uint64) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id": id, "client_instance_id": process, "holder_epochs": map[string]uint64{role: epoch},
		"dir": "/work", "title": "active session", "capabilities": []string{"aside"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (r *clearRenewRig) call(id, method, path string, fields map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	var body []byte
	if fields != nil {
		var err error
		body, err = json.Marshal(fields)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	return r.callBody(id, method, path, string(body))
}

func (r *clearRenewRig) callBody(id, method, path, body string) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.owner.call(r.t, r.accessCase, r.owner.token(r.accessCase, id, "INFRA"), method, path, body)
}

func (r *clearRenewRig) register(id, process string) {
	r.t.Helper()
	answer := r.call(id, http.MethodPost, subscribeRoute, map[string]any{
		"session_id": id, "client_instance_id": process, "topics": []string{}, "self_subscribed": true,
		"dir": "/work", "title": "active session", "capabilities": []string{"aside"},
		"delivery": map[string]any{"consumer": true, "epoch": "confirmed"},
	})
	requireStatus(r.t, answer, http.StatusOK, "register "+id)
}

func (r *clearRenewRig) take(id, process, previous string) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.call(id, http.MethodPost, "/v1/roles/set", map[string]any{
		"session_id": id, "client_instance_id": process, "role": clearRole, "soft": true, "previous_session_id": previous,
	})
}

func (r *clearRenewRig) seed() store.RoleClaim {
	r.t.Helper()
	r.register(clearHolder, clearProcess)
	requireStatus(r.t, r.take(clearHolder, clearProcess, ""), http.StatusOK, "take the original role")
	held := r.held()
	if held.HolderSessionID != clearHolder || held.ClientInstanceID != clearProcess || held.HolderEpoch() == 0 {
		r.t.Fatalf("the control claim is %+v, want the original process and an epoch", held)
	}
	return held
}

func (r *clearRenewRig) held() store.RoleClaim {
	r.t.Helper()
	return epochLeaderClaim(r.t, r.rig.deps.registry, clearRole)
}

func (r *clearRenewRig) stop() {
	r.t.Helper()
	kv, err := r.rig.harness.client.JS().KeyValue(native.PresenceBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	presence := &presenceRecords{kv: kv}
	clk := r.rig.harness.sessionClock
	clk.Advance(max(0, presence.storedAt(r.t, clearHolder, clearProcess).Sub(clk.Now())) + time.Millisecond)
	answer := r.call(clearHolder, http.MethodDelete, "/v1/sessions/"+clearHolder+"?client_instance_id="+clearProcess, nil)
	requireStatus(r.t, answer, http.StatusOK, "remove the old delivery registration")
	if !strings.Contains(answer.Body.String(), `"deleted":true`) {
		r.t.Fatalf("the DELETE did not land: %s", answer.Body.String())
	}
	if _, err := r.rig.deps.sessions.RefreshFromLeader(r.t.Context(), clearHolder); !errors.Is(err, natsgo.ErrKeyNotFound) {
		r.t.Fatalf("read old delivery registration after DELETE: %v, want it gone", err)
	}
	if r.presence(clearProcess) != 0 {
		r.t.Fatal("the old process's presence survived the DELETE")
	}
	testwait.Eventually(r.t, "the old consumer to be deleted", func() bool {
		_, err := r.rig.consumers.Info(r.t.Context(), clearHolder)
		return errors.Is(err, bus.ErrSessionConsumerNotFound)
	})
}

func (r *clearRenewRig) renew(process string, epoch uint64) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.callBody(clearHolder, http.MethodPost, clearRenewPath, clearRenewBody(r.t, clearHolder, process, clearRole, epoch))
}

func (r *clearRenewRig) advance(d time.Duration) { r.rig.harness.sessionClock.Advance(d) }

func (r *clearRenewRig) presence(process string) uint64 {
	r.t.Helper()
	kv, err := r.rig.harness.client.JS().KeyValue(native.PresenceBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	return clearPresenceRevision(r.t, kv, clearHolder, process)
}

func clearPresenceRevision(t *testing.T, kv natsgo.KeyValue, sessionID, process string) uint64 {
	t.Helper()
	key, err := native.PresenceKey(sessionID, process)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return entry.Revision()
}

func TestLivenessRenewalControl(t *testing.T) {
	for _, stop := range []bool{false, true} {
		name := "before the old registration expires"
		if stop {
			name = "immediately after the DELETE"
		}
		t.Run(name, func(t *testing.T) {
			r := newClearRenewRig(t, storelessListener{})
			held := r.seed()
			if stop {
				r.stop()
			} else {
				r.advance(session.LiveWindow - time.Minute)
			}
			renewed := r.renew(clearProcess, held.HolderEpoch())
			if !stop {
				r.advance(2 * time.Minute)
			}
			r.register(clearChallenger, clearOtherProcess)
			competing := r.take(clearChallenger, clearOtherProcess, "")
			t.Logf("renewal HTTP %d, competing claim HTTP %d, holder %q", renewed.Code, competing.Code, r.held().HolderSessionID)
			requireStatus(t, renewed, http.StatusNoContent, "renew the holder before taking the role")
			requireStatus(t, competing, http.StatusConflict, "reject a competing claim during renewal")
			if after := r.held(); after.HolderSessionID != clearHolder {
				t.Errorf("holder after the competing claim = %q, want %q", after.HolderSessionID, clearHolder)
			}
		})
	}
}

func TestLivenessRenewalDoesNotShadowADelete(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	stop := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		r.register(id, clearProcess)
		out := r.call(id, http.MethodDelete, "/v1/sessions/"+id+"?client_instance_id="+clearProcess, nil)
		if _, err := r.rig.deps.sessions.RefreshFromLeader(t.Context(), id); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Errorf("the delivery registration of %q after DELETE: %v, want none", id, err)
		}
		return out
	}
	control := stop("ses_delete_control")
	requireStatus(t, control, http.StatusOK, "DELETE an ordinary registration")
	if control.Body.String() != "{\"deleted\":true}\n" {
		t.Fatalf("ordinary DELETE returned %q, want the conditional deletion result", control.Body.String())
	}
	samePath := stop("renew")
	if samePath.Code != control.Code || samePath.Body.String() != control.Body.String() {
		t.Errorf("DELETE %s = %d %q, want %d %q", clearRenewPath, samePath.Code, samePath.Body.String(), control.Code, control.Body.String())
	}
}

func TestLivenessRenewalKeepsAnExistingRegistrationLive(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	before := r.seed()
	present := r.presence(clearProcess)
	requireLive := func(lapse string) {
		t.Helper()
		lookup := r.call(clearHolder, http.MethodGet, "/v1/roles/"+clearRole, nil)
		if lookup.Code != http.StatusOK || !strings.Contains(lookup.Body.String(), `"holder_state":"live"`) {
			t.Errorf("role lookup %s: status %d (%s), want a live holder", lapse, lookup.Code, lookup.Body.String())
		}
	}
	requireLive("just after registration")
	for range 4 {
		r.advance(contracts.SessionHeartbeat)
		if got := r.renew(clearProcess, before.HolderEpoch()); got.Code != http.StatusNoContent {
			t.Errorf("renew the old registered process: status %d (%s), want 204", got.Code, got.Body.String())
		}
	}
	requireLive("after six minutes")
	if after := r.presence(clearProcess); present == 0 || after <= present {
		t.Errorf("process presence after renewal = %d, want newer than %d", after, present)
	}
	if after := r.held(); after.Revision <= before.Revision || after.HolderEpoch() != before.HolderEpoch() {
		t.Errorf("renewal left claim revision %d and epoch %d, want a new revision and the same epoch %d", after.Revision, after.HolderEpoch(), before.HolderEpoch())
	}
	r.register(clearChallenger, clearOtherProcess)
	requireStatus(t, r.take(clearChallenger, clearOtherProcess, ""), http.StatusConflict, "refuse a competing session after six minutes")
}

func TestLivenessRenewalKeepsRoleThroughClear(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	before := r.seed()
	r.stop()
	r.advance(session.LiveWindow - time.Minute)
	if answer := r.renew(clearProcess, before.HolderEpoch()); answer.Code != http.StatusNoContent {
		t.Errorf("renew after the DELETE landed: status %d (%s), want 204", answer.Code, answer.Body.String())
	}
	if _, err := r.rig.deps.sessions.RefreshFromLeader(t.Context(), clearHolder); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("delivery registration after renewal: %v, want none", err)
	}
	if _, err := r.rig.consumers.Info(t.Context(), clearHolder); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Errorf("consumer after renewal: %v, want none", err)
	}
	if r.presence(clearProcess) != 0 {
		t.Error("renewal wrote presence for a deleted registration with a legacy claim")
	}
	r.advance(2 * time.Minute)
	registry, sessions := r.rig.deps.registry, r.rig.deps.sessions
	alive := func(id string) bool {
		return roleHolderMayBeLive(r.rig.harness.config.logger, r.rig.deps.clk(), sessions, id)
	}
	if sweep, err := registry.ReapRoleClaims(t.Context(), alive, session.LiveWindow, session.LiveWindow); err != nil || sweep.Reaped != 0 {
		t.Errorf("reap while the renewal is live = %+v, %v, want the old holder kept", sweep, err)
	}
	if after := r.held(); after.HolderSessionID != clearHolder || after.Revision <= before.Revision || after.HolderEpoch() != before.HolderEpoch() {
		t.Errorf("the holder after the reaper ran is %+v, want %q at a newer revision with epoch %d", after, clearHolder, before.HolderEpoch())
	}
	r.register(clearChallenger, clearOtherProcess)
	if answer := r.take(clearChallenger, clearOtherProcess, ""); answer.Code != http.StatusConflict {
		t.Errorf("competing claim six minutes after the last delivery registration: status %d (%s), want 409", answer.Code, answer.Body.String())
	}
	if after := r.held(); after.HolderSessionID != clearHolder || after.Revision <= before.Revision || after.HolderEpoch() != before.HolderEpoch() {
		t.Errorf("the holder after renewal and challenge is %+v, want %q at a newer revision with epoch %d", after, clearHolder, before.HolderEpoch())
	}
	r.advance(session.LiveWindow)
	r.register(clearChallenger, clearOtherProcess)
	requireStatus(t, r.take(clearChallenger, clearOtherProcess, ""), http.StatusOK, "take the role once the renewal lapses")
}

func TestLivenessRenewalSurvivesDeliveryDelete(t *testing.T) {
	for _, named := range []bool{false, true} {
		name := "unnamed contender"
		if named {
			name = "named successor"
		}
		t.Run(name, func(t *testing.T) {
			r := newClearRenewRig(t, storelessListener{})
			before := r.seed()
			r.register(clearChallenger, clearOtherProcess)
			clk := r.rig.harness.sessionClock
			requireStatus(t, r.renew(clearProcess, before.HolderEpoch()), http.StatusNoContent, "renew before the old delivery registration is deleted")
			expires := clk.Now().Truncate(time.Millisecond).Add(session.LiveWindow)
			r.stop()
			if named {
				requireStatus(t, r.take(clearChallenger, clearOtherProcess, clearHolder), http.StatusOK, "take from the named predecessor immediately after DELETE")
				return
			}
			requireStatus(t, r.take(clearChallenger, clearOtherProcess, ""), http.StatusConflict, "refuse an unnamed contender immediately after DELETE")
			token := r.owner.token(r.accessCase, clearChallenger, "INFRA")
			take := func() *httptest.ResponseRecorder {
				return r.rig.call(t, http.MethodPost, token, "/v1/roles/set",
					`{"session_id":"`+clearChallenger+`","client_instance_id":"`+clearOtherProcess+`","role":"`+clearRole+`","soft":true}`)
			}
			lookup := func(until int64) {
				t.Helper()
				answer := r.rig.call(t, http.MethodGet, token, "/v1/roles/"+clearRole, "")
				requireStatus(t, answer, http.StatusNotFound, "look up the old holder")
				var result struct {
					Error         string `json:"error"`
					Reason        string `json:"reason"`
					Holder        string `json:"holder"`
					HolderEpoch   uint64 `json:"holder_epoch"`
					ClaimedAt     int64  `json:"claimed_at"`
					ClaimReleased *bool  `json:"claim_released"`
					ReservedUntil int64  `json:"reserved_until"`
				}
				err := json.Unmarshal(answer.Body.Bytes(), &result)
				if err != nil || result.Reason != "holder_lapsed" || result.Holder != clearHolder ||
					result.HolderEpoch != before.HolderEpoch() || result.ClaimedAt != before.ClaimedAt ||
					result.ClaimReleased == nil || *result.ClaimReleased || result.ReservedUntil != until {
					t.Errorf("role lookup = %s (%v), want holder_lapsed for %s at epoch %d, claimed at %d and retained, with reserved_until %d",
						answer.Body.String(), err, clearHolder, before.HolderEpoch(), before.ClaimedAt, until)
				}
				if names := strings.Contains(result.Error, "naming that session as its predecessor"); names != (until != 0) {
					t.Errorf("role lookup error %q names the predecessor route: %t, want %t", result.Error, names, until != 0)
				}
			}
			lookup(expires.UnixMilli())
			clk.Set(expires.Add(-time.Millisecond))
			requireStatus(t, take(), http.StatusConflict, "refuse an unnamed contender one millisecond before renewal expires")
			lookup(expires.UnixMilli())
			clk.Set(expires)
			lookup(0)
			requireStatus(t, take(), http.StatusOK, "let an unnamed contender take the role when renewal expires")
		})
	}
}

func TestLivenessRenewalSurvivesARegistrationInFlightBeforeDelete(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	before := r.seed()
	requireStatus(t, r.renew(clearProcess, before.HolderEpoch()), http.StatusNoContent, "renew before DELETE")
	renewed := r.held()
	if renewed.LivenessRenewedAt == 0 || renewed.Revision <= before.Revision {
		t.Fatalf("preflight left the claim at %+v, want an explicit renewal at a newer revision", renewed)
	}

	r.advance(time.Second)
	r.register(clearHolder, clearProcess)
	registered := r.held()
	if registered.Revision <= renewed.Revision || registered.HolderEpoch() != renewed.HolderEpoch() {
		t.Fatalf("normal registration left the claim at %+v, want a higher revision at epoch %d", registered, renewed.HolderEpoch())
	}
	r.stop()
	r.register(clearChallenger, clearOtherProcess)
	requireStatus(t, r.take(clearChallenger, clearOtherProcess, ""), http.StatusConflict, "refuse an unnamed contender after the acknowledged renewal")
}

func TestLivenessRenewalDoesNotAcknowledgeACompetingClaimWrite(t *testing.T) {
	for _, row := range []struct {
		name      string
		nextGrant bool
		status    int
	}{
		{"a heartbeat of the same grant", false, http.StatusServiceUnavailable},
		{"a newer grant of the same process", true, http.StatusConflict},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newClearRenewRig(t, storelessListener{})
			before := r.seed()
			written := before
			written.RenewedAt = r.rig.harness.sessionClock.Now().Add(time.Second).UnixMilli()
			if row.nextGrant {
				written.GrantID = "0123456789abcdef0123456789abcdef"
				written.BoundGrantID = written.GrantID
				written.BoundEpoch = before.HolderEpoch() + 1
			}
			value, err := json.Marshal(written)
			if err != nil {
				t.Fatal(err)
			}
			probe := &bucketWriteProbe{}
			probe.beforeUpdate = func(key string) {
				if key != clearRole {
					return
				}
				probe.set(func() { probe.beforeUpdate = nil })
				if _, err := probe.KeyValue.Update(key, value, before.Revision); err != nil {
					t.Errorf("plant the competing write before the explicit update: %v", err)
				}
			}
			swapRegistryRoleHandle(t, r.rig.deps.registry, probe.wrap)
			answer := r.renew(clearProcess, before.HolderEpoch())
			if after := r.held(); probe.conflicts.Load() != 1 || after.Revision <= before.Revision ||
				after.HolderEpoch() != written.HolderEpoch() || after.LivenessRenewedAt != 0 ||
				after.RenewedAt != written.RenewedAt {
				t.Fatalf("the competing write did not win the write race: %+v after %d conflicts, compared to %+v",
					after, probe.conflicts.Load(), before)
			}
			requireStatus(t, answer, row.status, "report that the exact claim was not renewed")
			var refusal listenerwire.APIError
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Error == "" {
				t.Errorf("renewal response = %s, want a readable API error", answer.Body.String())
			}
			if row.nextGrant && !strings.Contains(answer.Body.String(), `"reason":"superseded"`) {
				t.Errorf("renewal response = %s, want a superseded role refusal", answer.Body.String())
			}
		})
	}
}

func TestAdoptingALegacyClaimDoesNotInheritALivenessRenewal(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	r.register(clearHolder, clearProcess)
	registry := r.rig.deps.registry
	before := mustGrantEpochRole(t, registry, clearHolder, "", clearRole)
	if before.ClientInstanceID != "" || before.RenewedWithoutProcess {
		t.Fatalf("the claim is %+v, want an adoptable claim without a process", before)
	}
	before.LivenessRenewedAt = r.rig.harness.sessionClock.Now().UnixMilli()
	copied, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registryRoleKV(t, registry).Update(clearRole, copied, before.Revision); err != nil {
		t.Fatal(err)
	}

	r.advance(time.Second)
	r.register(clearHolder, clearProcess)
	after := r.held()
	if after.ClientInstanceID != clearProcess || after.HolderEpoch() <= before.HolderEpoch() {
		t.Fatalf("normal registration left the claim at %+v, want process %s at a later epoch", after, clearProcess)
	}
	if after.LivenessRenewedAt != 0 {
		t.Errorf("the adopted claim kept the earlier grant's liveness renewal at %d", after.LivenessRenewedAt)
	}
}

func TestLivenessRenewalAllowsPredecessorTakeover(t *testing.T) {
	for _, process := range []string{clearProcess, clearOtherProcess} {
		name := "same process"
		if process != clearProcess {
			name = "new process"
		}
		t.Run(name, func(t *testing.T) {
			r := newClearRenewRig(t, storelessListener{})
			before := r.seed()
			r.stop()
			r.advance(time.Second)
			requireStatus(t, r.renew(clearProcess, before.HolderEpoch()), http.StatusNoContent, "renew the deleted holder")
			r.register(clearChallenger, process)
			requireStatus(t, r.take(clearChallenger, process, clearHolder), http.StatusOK, "take from the named predecessor")
			if holder := r.held().HolderSessionID; holder != clearChallenger {
				t.Errorf("holder after predecessor takeover = %q, want %q", holder, clearChallenger)
			}
		})
	}
}

func TestLivenessRenewalLeavesHandedBackClaimAlone(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	r.seed()
	body := map[string]any{"session_id": clearHolder, "topics": []string{contracts.RoleTopicPrefix + clearRole}}
	requireStatus(t, r.call(clearHolder, http.MethodPost, "/v1/interests/unsubscribe", body), http.StatusOK, "hand the role back")
	back := r.held()
	if !back.HandedBack || back.HolderSessionID != clearHolder {
		t.Fatalf("the hand-back left %+v, want a marked claim", back)
	}
	r.advance(time.Second)
	requireStatus(t, r.renew(clearProcess, back.HolderEpoch()), http.StatusNoContent, "renew the process after hand-back")
	if after := r.held(); after.Revision != back.Revision {
		t.Errorf("handed-back claim renewed from revision %d to %d", back.Revision, after.Revision)
	}
}

func TestLivenessRenewalRequiresTheRegisteredProcess(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	held := r.seed()
	before, found, err := r.rig.deps.sessions.StoredByWriter(t.Context(), clearHolder)
	if err != nil || !found {
		t.Fatalf("read the original session: found %t, %v", found, err)
	}
	present := r.presence(clearProcess)
	r.advance(time.Second)
	requireStatus(t, r.renew(clearOtherProcess, held.HolderEpoch()), http.StatusNotFound, "refuse a different instance")
	after, found, err := r.rig.deps.sessions.StoredByWriter(t.Context(), clearHolder)
	if err != nil || !found || after.UpdatedAt != before.UpdatedAt || r.presence(clearProcess) != present || r.held().Revision != held.Revision {
		t.Error("refused instance changed the entry, presence, or role claim")
	}
	r.stop()
	requireStatus(t, r.renew(clearOtherProcess, held.HolderEpoch()), http.StatusNotFound, "refuse a different instance after DELETE")
	if after := r.held(); after.Revision != held.Revision {
		t.Errorf("a different instance renewed the claim after DELETE to revision %d", after.Revision)
	}
}

func TestLivenessRenewalRefusesRevokedRegistrationScope(t *testing.T) {
	const role = "PRIV.clear-reviewer"
	r := newClearRenewRig(t, storelessListener{})
	broad := r.owner.token(r.accessCase, clearHolder, "INFRA", "PRIV")
	narrow := r.owner.token(r.accessCase, clearHolder, "INFRA")
	send := func(token, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return r.owner.call(t, r.accessCase, token, http.MethodPost, path, body)
	}
	register := `{"session_id":"` + clearHolder + `","client_instance_id":"` + clearProcess +
		`","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"confirmed"}}`
	requireStatus(t, send(broad, subscribeRoute, register), http.StatusOK, "register with the public and private projects")
	claim := `{"session_id":"` + clearHolder + `","client_instance_id":"` + clearProcess + `","role":"` + role + `","soft":true}`
	requireStatus(t, send(broad, "/v1/roles/set", claim), http.StatusOK, "take the private role under the broader token")
	held := epochLeaderClaim(t, r.rig.deps.registry, role)
	sessions := r.rig.deps.sessions
	before, found, err := sessions.ReadEntry(t.Context(), clearHolder)
	if err != nil || !found || !reflect.DeepEqual(before.Projects, []string{"INFRA", "PRIV"}) ||
		held.HolderSessionID != clearHolder || held.HolderEpoch() == 0 {
		t.Fatalf("the original registration and private claim were not stored: %+v, %+v (found %t, %v)", before, held, found, err)
	}
	present := r.presence(clearProcess)
	r.advance(session.GoneHorizon - time.Minute)
	answer := send(narrow, clearRenewPath, clearRenewBody(t, clearHolder, clearProcess, role, held.HolderEpoch()))
	if answer.Code != http.StatusForbidden {
		t.Errorf("renewal with a revoked registered project: status %d (%s), want 403", answer.Code, answer.Body.String())
	}
	if !strings.Contains(answer.Body.String(), "register again with the current project scope") {
		t.Errorf("scope refusal did not direct the caller to register again: %s", answer.Body.String())
	}
	after, found, err := sessions.ReadEntry(t.Context(), clearHolder)
	if err != nil || !found || after.UpdatedAt != before.UpdatedAt || !reflect.DeepEqual(after.Projects, before.Projects) ||
		epochLeaderClaim(t, r.rig.deps.registry, role).Revision != held.Revision || r.presence(clearProcess) != present {
		t.Errorf("refused renewal changed the entry, private claim, or presence: entry %+v (found %t, %v), prior entry %+v", after, found, err, before)
	}
	r.advance(2 * time.Minute)
	if reaped := sessions.ReapSessions(t.Context(), session.SessionReaper{Known: r.rig.deps.known}); reaped != 1 {
		t.Errorf("the session reaper removed %d entries, want the expired registration", reaped)
	}
	if _, found, err := sessions.ReadEntry(t.Context(), clearHolder); err != nil || found {
		t.Errorf("read the expired registration after the reap: found %t, %v", found, err)
	}
}

func TestLivenessRenewalRefusesRevokedRegistrationScopeAfterDelete(t *testing.T) {
	const role = "INFRA.clear-reviewer"
	r := newClearRenewRig(t, storelessListener{})
	broad := r.owner.token(r.accessCase, clearHolder, "INFRA", "PRIV")
	narrow := r.owner.token(r.accessCase, clearHolder, "INFRA")
	call := func(token, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return r.owner.call(t, r.accessCase, token, method, path, body)
	}
	register := `{"session_id":"` + clearHolder + `","client_instance_id":"` + clearProcess +
		`","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"confirmed"}}`
	requireStatus(t, call(broad, http.MethodPost, subscribeRoute, register), http.StatusOK, "register with both projects")
	claim := `{"session_id":"` + clearHolder + `","client_instance_id":"` + clearProcess + `","role":"` + role + `","soft":true}`
	requireStatus(t, call(broad, http.MethodPost, "/v1/roles/set", claim), http.StatusOK, "claim a role in the project the narrow token still admits")
	held := epochLeaderClaim(t, r.rig.deps.registry, role)
	if held.HolderSessionID != clearHolder || held.HolderEpoch() == 0 {
		t.Fatalf("the initial claim is %+v, want an epoch for %s", held, clearHolder)
	}
	answer := call(broad, http.MethodDelete, "/v1/sessions/"+clearHolder+"?client_instance_id="+clearProcess, "")
	requireStatus(t, answer, http.StatusOK, "DELETE the delivery registration")
	if _, found, err := r.rig.deps.sessions.ReadEntry(t.Context(), clearHolder); err != nil || found {
		t.Fatalf("read the deleted registration: found %t, %v", found, err)
	}
	known, recorded, err := r.rig.deps.known.ReadMoveRegistration(t.Context(), clearHolder)
	if err != nil || !recorded || !reflect.DeepEqual(known.ScopeProjects(), []string{"INFRA", "PRIV"}) {
		t.Fatalf("the known registration records %v (found %t, %v), want [INFRA PRIV]", known.ScopeProjects(), recorded, err)
	}
	body := clearRenewBody(t, clearHolder, clearProcess, role, held.HolderEpoch())
	requireStatus(t, call(narrow, http.MethodPost, clearRenewPath, body), http.StatusForbidden, "refuse the narrowed token after DELETE")
	if after := epochLeaderClaim(t, r.rig.deps.registry, role); after.Revision != held.Revision {
		t.Errorf("the refused caller renewed the claim from revision %d to %d", held.Revision, after.Revision)
	}
	requireStatus(t, call(broad, http.MethodPost, clearRenewPath, body), http.StatusNoContent, "renew with the full registration scope after DELETE")
}

func TestLivenessRenewalRequiresAuthorityAfterDelete(t *testing.T) {
	listener := storelessListener{}
	r := newClearRenewRig(t, listener)
	held := r.seed()
	r.stop()
	r.advance(time.Second)
	body := clearRenewBody(t, clearHolder, clearProcess, clearRole, held.HolderEpoch())
	wrong := strangerTo(t)
	unproved := wrong
	unproved.person = r.owner.person
	for name, tc := range map[string]struct {
		by      keyHolder
		boundTo string
	}{
		"a token bound to another session":             {r.owner, clearChallenger},
		"a stranger with a token bound to the session": {wrong, clearHolder},
		"the same principal under an unproved key":     {unproved, clearHolder},
	} {
		t.Run(name, func(t *testing.T) {
			token := tc.by.token(r.accessCase, tc.boundTo, "INFRA")
			answer := tc.by.call(t, r.accessCase, token, http.MethodPost, clearRenewPath, body)
			requireStatus(t, answer, http.StatusForbidden, name)
		})
	}
	unauthenticated := r.private.services(t)["open loopback"](http.MethodPost, clearRenewPath, body)
	requireStatus(t, unauthenticated, http.StatusForbidden, "refuse an unbound call for a broker registration")
	if after := r.held(); after.Revision != held.Revision || r.presence(clearProcess) != 0 {
		t.Error("a refused caller renewed the claim or wrote presence")
	}
	requireStatus(t, r.renew(clearProcess, held.HolderEpoch()), http.StatusNoContent, "renew under the owning token")
	authorized := r.held()
	if authorized.Revision <= held.Revision {
		t.Fatal("the owning token did not renew the claim")
	}
	listener.lose(t, r.accessCase)
	requireStatus(t, r.renew(clearProcess, held.HolderEpoch()), http.StatusServiceUnavailable, "refuse renewal without ownership evidence")
	if after := r.held(); after.Revision != authorized.Revision || r.presence(clearProcess) != 0 {
		t.Error("an unreadable known store allowed a claim or presence write")
	}
}

func TestLivenessRenewalRefusesStaleEpochAndAdoptsNoClaim(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	r.seed()
	registry := r.rig.deps.registry
	mustGrantEpochRole(t, registry, clearHolder, clearOtherProcess, clearRole)
	held := mustGrantEpochRole(t, registry, clearHolder, clearProcess, clearRole)
	unidentified := mustGrantEpochRole(t, r.rig.deps.registry, clearHolder, "", "other-role")
	r.stop()
	r.advance(time.Second)
	if held.HolderEpoch() < 2 || unidentified.ClientInstanceID != "" || unidentified.HolderEpoch() == 0 {
		t.Fatalf("missing controls for stale epoch and unidentified grant: %+v, %+v", held, unidentified)
	}
	answer := r.call(clearHolder, http.MethodPost, clearRenewPath, map[string]any{
		"session_id": clearHolder, "client_instance_id": clearProcess,
		"holder_epochs": map[string]uint64{clearRole: held.HolderEpoch() - 1, "other-role": unidentified.HolderEpoch()},
	})
	requireStatus(t, answer, http.StatusConflict, "refuse the stale holder epoch")
	var result struct {
		Error        string                           `json:"error"`
		RoleRefusals []listenerwire.RoleEffectRefusal `json:"role_refusals"`
	}
	want := []listenerwire.RoleEffectRefusal{{Role: clearRole, Reason: "superseded"}}
	if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil || !reflect.DeepEqual(result.RoleRefusals, want) {
		t.Errorf("role renewal refusals = %s, want %+v", answer.Body.String(), want)
	}
	if result.Error == "" {
		t.Errorf("role renewal response = %s, want a readable API error alongside the role refusals", answer.Body.String())
	}
	if after := r.held(); after.Revision != held.Revision {
		t.Errorf("the stale epoch rewrote the claim to revision %d", after.Revision)
	}
	if after := epochLeaderClaim(t, r.rig.deps.registry, "other-role"); after.Revision != unidentified.Revision || after.ClientInstanceID != "" {
		t.Errorf("a renewal adopted the unidentified claim: %+v", after)
	}
}

func TestLivenessRenewalKeepsPresenceOnItsOwnKeyAfterDelete(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{})
	kv, err := r.rig.harness.client.JS().KeyValue(native.PresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.PresenceKey(clearHolder, clearProcess)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sessionID, process string
	}{
		{"another session", clearChallenger, clearProcess},
		{"another process", clearHolder, clearOtherProcess},
	} {
		t.Run(row.name, func(t *testing.T) {
			copied, err := native.EncodePresence(native.Presence{
				SessionID: row.sessionID, ClientInstanceID: row.process, Title: "copied",
			})
			if err != nil {
				t.Fatal(err)
			}
			prior, err := kv.Put(key, copied)
			if err != nil {
				t.Fatal(err)
			}
			entry := session.SessionEntry{SessionID: clearHolder, ClientInstanceID: clearProcess, Title: "renewed"}
			if err := r.rig.deps.presence.renewed(t.Context(), entry); err != nil {
				t.Fatalf("renew the process's own presence: %v", err)
			}
			if wrong := clearPresenceRevision(t, kv, row.sessionID, row.process); wrong != 0 {
				t.Errorf("renewal wrote the copied destination %s's process %s at revision %d", row.sessionID, row.process, wrong)
			}
			stored, err := kv.Get(key)
			if err != nil {
				t.Fatal(err)
			}
			present, err := native.DecodePresence(stored.Value())
			if err != nil || stored.Revision() <= prior || present.SessionID != clearHolder ||
				present.ClientInstanceID != clearProcess || present.Title != "renewed" {
				t.Errorf("own presence after renewal = %+v at revision %d (%v), want the renewed presence past revision %d",
					present, stored.Revision(), err, prior)
			}
		})
	}
}

func TestLivenessRenewalMakesNoDeliveryChanges(t *testing.T) {
	r := newClearRenewRig(t, storelessListener{edge: true})
	name, valid := bus.SessionConsumerName(clearHolder)
	if !valid {
		t.Fatal("the session has no valid durable consumer name")
	}
	creates := watchConsumerConfigs(t, r.rig.harness.client.Conn, name)
	r.register(clearHolder, clearProcess)
	registry := r.rig.deps.registry
	_, beforeInterest, err := registry.FromLeader(t.Context(), clearHolder)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := r.rig.consumers.Info(t.Context(), clearHolder)
	if err != nil {
		t.Fatal(err)
	}
	if pushed, _ := creates.read(t); consumer.Name != name || pushed == 0 {
		t.Fatalf("the registration control sent %d consumer configurations for %q, registered consumer = %q", pushed, name, consumer.Name)
	}
	beforeRelay := r.relay.snapshot()
	accepted := func() int { return strings.Count(r.rig.harness.logs.String(), "listener registration accepted") }
	beforeCount := accepted()
	if len(beforeRelay) == 0 || beforeInterest == 0 || beforeCount == 0 {
		t.Fatal("registration control produced no relay call, interest revision, or accepted registration")
	}
	r.advance(time.Second)
	body := `{"session_id":"` + clearHolder + `","client_instance_id":"` + clearProcess + `"}`
	requireStatus(t, r.callBody(clearHolder, http.MethodPost, clearRenewPath, body), http.StatusNoContent, "renew without delivery")
	if _, revision, err := registry.FromLeader(t.Context(), clearHolder); revision != beforeInterest || err != nil {
		t.Errorf("the interest revision changed from %d to %d (%v)", beforeInterest, revision, err)
	}
	if after, err := r.rig.consumers.Info(t.Context(), clearHolder); err != nil || !after.Created.Equal(consumer.Created) || !reflect.DeepEqual(after.Config, consumer.Config) {
		t.Errorf("renewal changed the consumer: %+v (%v), want %+v", after, err, consumer)
	}
	if pushed, _ := creates.read(t); pushed != 0 {
		t.Errorf("renewal sent %d consumer configurations, want none", pushed)
	}
	if after := r.relay.snapshot(); !reflect.DeepEqual(after, beforeRelay) || accepted() != beforeCount {
		t.Errorf("renewal changed relay calls from %v to %v or registrations from %d to %d", beforeRelay, after, beforeCount, accepted())
	}
}
