package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type callerKeyAnswer struct {
	contracts.Envelope
	Duplicate bool   `json:"duplicate"`
	Kept      bool   `json:"kept"`
	Holder    string `json:"holder"`
	Recipient string `json:"recipient"`
	State     string `json:"state"`
}

type callerKeyCredential struct {
	principal string
	broker    *ciphertoken.Caller
	shared    bool
}

func callerKeyDaemon() callerKeyCredential {
	return callerKeyCredential{broker: &ciphertoken.Caller{
		Session: ciphertoken.LegionDaemonSessionPrefix + "INFRA", LegionStatus: true,
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"INFRA"},
	}}
}

func callerKeyRig(t *testing.T) *senderLimitRig {
	t.Helper()
	rig := newWakeKeyRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	return rig
}

func callerKeyName() string { return "ck-" + strings.ToLower(id.New()) }

func callerKeyPost(t *testing.T, d *listenerDeps, route string, body any, credential callerKeyCredential) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/messages/" + route
	request := postJSON(path, string(data))
	request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	if credential.principal != "" {
		request = request.WithContext(withVerifiedPrincipal(request.Context(), credential.principal))
	}
	if credential.broker != nil {
		request = request.WithContext(withBrokerCaller(request.Context(), *credential.broker))
	}
	var handler http.Handler
	if route == "publish" {
		handler = publishHandler(d, logging.New("caller-key"))
	} else {
		handler = sendHandler(d, logging.New("caller-key"))
	}
	if credential.shared {
		handler = apiAuth(listenerAPIAuth{token: rigSharedToken, logger: logging.New("caller-key-auth")}, handler)
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Authorization", "Bearer "+rigSharedToken)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func callerKeyAccepted(t *testing.T, response *httptest.ResponseRecorder, status int, duplicate bool) callerKeyAnswer {
	t.Helper()
	var answer callerKeyAnswer
	if response.Code != status || json.Unmarshal(response.Body.Bytes(), &answer) != nil {
		t.Fatalf("route answered %d %s, want %d with an envelope", response.Code, response.Body.String(), status)
	}
	if answer.Duplicate != duplicate {
		t.Fatalf("route answered Duplicate == %t, want %t: %s", answer.Duplicate, duplicate, response.Body.String())
	}
	return answer
}

func callerKeyCount(t *testing.T, client *bus.Client, subject string, want uint64) {
	t.Helper()
	if got := storedForwards(t, client, subject); got != want {
		t.Fatalf("stream holds %d messages on %s, want %d", got, subject, want)
	}
}

func callerKeyDrain(t *testing.T, d *listenerDeps, role, holder string) {
	t.Helper()
	claimRoleFor(t, d.registry, d.sessions, holder, role, []string{"aside", "btw", "steer"})
	if err := drainKeptRole(testwait.Context(t), *d.delivery, role, d.delivery.now); err != nil {
		t.Fatalf("drain %s to %s: %v", role, holder, err)
	}
}

func callerKeyPublishBody(role, sender, key string) map[string]any {
	return map[string]any{"topic": contracts.RoleTopicPrefix + role, "source_session": sender, "message": "caller message", "dedupe_key": key}
}

func callerKeySendBody(target, key, source string) map[string]any {
	return map[string]any{"target_session": target, "message": "delivery message", "source": source, "idempotency_key": key}
}

func callerKeyDispatchPublish(t *testing.T, d *listenerDeps, role, key string) callerKeyAnswer {
	t.Helper()
	request := dispatchRolePublish(role)
	request.IdempotencyKey = key
	return callerKeyAccepted(t, callerKeyPost(t, d, "publish", request, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusAccepted, false)
}

func callerKeyQueued(target, key string) contracts.Envelope {
	return contracts.AgentSendEnvelope(target, key, contracts.Message{Source: "dispatch", Text: "delivery message"})
}

func callerKeyRequireEnvelope(t *testing.T, got contracts.Envelope, source, key string) {
	t.Helper()
	if got.Source != source || got.DedupeKey != key {
		t.Fatalf("stored envelope has source %q and key %q, want %q and unchanged key %q", got.Source, got.DedupeKey, source, key)
	}
}

func TestCallerKeyUnderADispatchEventKeyLeavesDispatchsForwardAndKeepStored(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"no_credential", "no_credential_drain", "broker_token", "shared_bearer", "slack"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			d, client := rig.deps, rig.harness.client
			heldRole, keptRole := callerKeyName(), callerKeyName()
			holder, sender := callerKeyName(), callerKeyName()
			key := "dispatch-" + strconv.FormatInt(time.Now().UnixNano(), 10)
			credential := callerKeyCredential{}
			if name == "broker_token" {
				credential.broker = &ciphertoken.Caller{Session: sender}
			}
			credential.shared = name == "shared_bearer"
			claimRoleFor(t, d.registry, d.sessions, holder, heldRole, nil)
			liveBody := callerKeyPublishBody(heldRole, sender, key)
			keptBody := callerKeyPublishBody(keptRole, sender, key)
			if name == "slack" {
				liveBody["source"], keptBody["source"] = "slack", "slack"
			}
			if name != "no_credential_drain" {
				callerKeyAccepted(t, callerKeyPost(t, d, "publish", liveBody, credential), http.StatusOK, false)
			}
			callerKeyAccepted(t, callerKeyPost(t, d, "publish", keptBody, credential), http.StatusAccepted, false)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+heldRole, key)
			item.Source, item.SourceEventID = "dispatch", strings.TrimPrefix(key, "dispatch-")
			if name != "no_credential_drain" {
				forward := item
				forward.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
				subject := contracts.LegacyAgentSubject(holder)
				ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), subject, forward, bus.ForwardMsgID(forward.DedupeKey, subject), bus.Keep{})
				if err != nil || ack.Duplicate {
					t.Fatalf("Dispatch forward acknowledgement: %+v, error %v; want Duplicate == false", ack, err)
				}
				callerKeyCount(t, client, subject, 2)
			}
			item.Topic, item.EventID = contracts.RoleTopicPrefix+keptRole, id.New()
			ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(keptRole), item, bus.KeptAttemptMsgID(key, keptRole, 1), bus.Keep{})
			if err != nil || ack.Duplicate {
				t.Fatalf("Dispatch keep acknowledgement: %+v, error %v; want Duplicate == false", ack, err)
			}
			callerKeyCount(t, client, bus.KeptRoleSubject(keptRole), 2)
			next := callerKeyName()
			callerKeyDrain(t, d, keptRole, next)
			callerKeyCount(t, client, contracts.LegacyAgentSubject(next), 2)
		})
	}
}

func TestCallerKeyOnARoleLeavesDispatchsRoleDeliveriesStored(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unheld", "stopped_agent", "stopped_agent_role_send", "live_holder", "live_holder_minted_key"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			d, client := rig.deps, rig.harness.client
			role, holder, sender := callerKeyName(), callerKeyName(), callerKeyName()
			key := dispatchRolePublish(role).IdempotencyKey
			if name == "live_holder_minted_key" {
				key = strings.ReplaceAll(uuid.NewString(), "-", "")
			}
			if strings.HasPrefix(name, "stopped_agent") {
				entry := legionAgentEntry(holder, "INFRA-"+strconv.FormatInt(time.Now().UnixNano(), 10), "implementer")
				role = entry.RoleToken
				withLegionAgent(t, d, entry)
				rig.recorded(t, holder, []string{"btw", "steer", "aside"})
			}
			if strings.HasPrefix(name, "live_holder") {
				claimRoleFor(t, d.registry, d.sessions, holder, role, []string{"btw", "steer", "aside"})
			}
			body := callerKeyPublishBody(role, sender, "")
			delete(body, "dedupe_key")
			body["idempotency_key"] = key
			if name == "stopped_agent_role_send" {
				target := callerKeyName()
				delete(body, "idempotency_key")
				body["dedupe_key"] = contracts.AgentSendDedupeKey(target, key)
				callerKeyAccepted(t, callerKeyPost(t, d, "publish", body, callerKeyCredential{}), http.StatusOK, false)
				send := callerKeySendBody(target, key, "dispatch")
				send["role"] = role
				callerKeyAccepted(t, callerKeyPost(t, d, "send", send, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
				callerKeyCount(t, client, listenerwire.LegionHandoffSubject("infra", holder), 2)
				return
			}
			status := http.StatusOK
			if name == "unheld" {
				status = http.StatusAccepted
			}
			first := callerKeyAccepted(t, callerKeyPost(t, d, "publish", body, callerKeyCredential{}), status, false)
			request := dispatchRolePublish(role)
			request.IdempotencyKey = key
			second := callerKeyAccepted(t, callerKeyPost(t, d, "publish", request, callerKeyCredential{principal: rigDispatchPrincipal}), status, false)
			if first.EventID == second.EventID {
				t.Fatalf("Dispatch was answered the caller's event %s", first.EventID)
			}
			subject := contracts.LegacyAgentSubject(holder)
			if name == "unheld" {
				subject = bus.KeptRoleSubject(role)
			} else if name == "stopped_agent" {
				subject = listenerwire.LegionHandoffSubject("infra", holder)
			}
			callerKeyCount(t, client, subject, 2)
		})
	}
}

func callerKeyWakes(t *testing.T, rig *senderLimitRig, target string, count int, project bool) {
	t.Helper()
	awaitNoWakeInFlight(t, rig.deps.wakes)
	copies := storedWakeCopies(t, rig.harness.client, wakeKindAgent, target)
	subjects := []string{bus.LegionWakeTopic}
	if project {
		subjects = append(subjects, contracts.LegionWakeSubject("infra"))
	}
	for _, subject := range subjects {
		held := copies[subject]
		if len(held) != count {
			t.Fatalf("%s holds %d wakes for %s, want %d: %v", subject, len(held), target, count, held)
		}
		if count == 2 && held[0].item.DedupeKey == held[1].item.DedupeKey {
			t.Fatalf("caller and Dispatch wakes share key %q", held[0].item.DedupeKey)
		}
	}
}

func TestCallerKeySendUnderADispatchDeliveryKeyLeavesDispatchsCopiesHandoffAndWakeStored(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"live_session", "queued_copy", "unknown_session_wake", "stopped_agent_handoff", "stopped_agent_wake"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target, key := callerKeyName(), uuid.NewString()+":btw"
			if name == "live_session" || name == "queued_copy" {
				rig := newCrashRig(t)
				useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
				receiver := rig.relayed(target, answerDone)
				first := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", callerKeySendBody(target, key, "agent"), callerKeyCredential{}), http.StatusOK, false)
				var dispatchID string
				if name == "queued_copy" {
					queued := callerKeyQueued(target, key)
					ack, err := rig.harness.client.PublishAckWithin(testwait.Context(t), queued)
					if err != nil || ack.Duplicate {
						t.Fatalf("Dispatch queued-copy acknowledgement: %+v, error %v; want Duplicate == false", ack, err)
					}
					dispatchID = queued.EventID
				} else {
					second := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", callerKeySendBody(target, key, "dispatch"), callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
					dispatchID = second.EventID
				}
				callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(target), 2)
				crashAwaitEvents(t, receiver, []string{first.EventID, dispatchID}, nil, "both independently stored sends")
				return
			}
			rig := callerKeyRig(t)
			status := http.StatusNotFound
			if strings.HasPrefix(name, "stopped_agent") {
				withLegionAgent(t, rig.deps, legionAgentEntry(target, "INFRA-"+strconv.FormatInt(time.Now().UnixNano(), 10), "implementer"))
				rig.recorded(t, target, nil)
				status = http.StatusOK
			}
			for _, source := range []string{"agent", "dispatch"} {
				body := callerKeySendBody(target, key, source)
				credential := callerKeyCredential{}
				if source == "dispatch" {
					credential.principal = rigDispatchPrincipal
				}
				if name == "stopped_agent_wake" {
					body["handoff"] = false
				}
				response := callerKeyPost(t, rig.deps, "send", body, credential)
				if status == http.StatusNotFound {
					if response.Code != status {
						t.Fatalf("send to unknown session answered %d %s, want 404", response.Code, response.Body.String())
					}
				} else {
					callerKeyAccepted(t, response, status, false)
				}
			}
			if name == "stopped_agent_handoff" {
				callerKeyCount(t, rig.harness.client, listenerwire.LegionHandoffSubject("infra", target), 2)
			} else {
				callerKeyWakes(t, rig, target, 2, name == "stopped_agent_wake")
			}
		})
	}
	t.Run("unknown_session_queued_copy", func(t *testing.T) {
		t.Parallel()
		rig := newWakeCopiesRig(t)
		target, key := callerKeyName(), uuid.NewString()+":btw"
		response := callerKeyPost(t, rig.deps, "send", callerKeySendBody(target, key, "agent"), callerKeyCredential{})
		if response.Code != http.StatusNotFound {
			t.Fatalf("caller's send to an unknown session answered %d %s, want 404", response.Code, response.Body.String())
		}
		awaitNoWakeInFlight(t, rig.deps.wakes)
		queued := callerKeyQueued(target, key)
		ack, err := rig.harness.client.PublishAckWithin(testwait.Context(t), queued)
		if err != nil || ack.Duplicate {
			t.Fatalf("Dispatch queued-copy acknowledgement: %+v, error %v; want Duplicate == false", ack, err)
		}
		handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), ack.Sequence)
		awaitNoWakeInFlight(t, rig.deps.wakes)
		callerWake := agentWakeKeyOf(target, bus.MsgIDKey(contracts.AgentSendEnvelope(target, key, contracts.Message{Source: "agent", Text: "delivery message"})))
		dispatchWake := agentWakeKeyOf(target, bus.MsgIDKey(queued))
		wakes := storedWakeCopies(t, rig.harness.client, wakeKindAgent, target)[bus.LegionWakeTopic]
		if len(wakes) != 2 || !slices.ContainsFunc(wakes, func(w wakeCopy) bool { return w.msgID == callerWake }) ||
			!slices.ContainsFunc(wakes, func(w wakeCopy) bool { return w.msgID == dispatchWake }) {
			t.Fatalf("the stream holds the wakes %v for %s, want one under the caller's id %s and one under Dispatch's id %s", wakes, target, callerWake, dispatchWake)
		}
	})
}

func spelledTakeoverKey(prefix, frameKey string, seq uint64) string {
	sum := sha256.Sum256([]byte(frameKey + ":frame:" + strconv.FormatUint(seq, 10)))
	return prefix + hex.EncodeToString(sum[:16])
}

func TestCallerKeyTakeoverReadersTakeBothForms(t *testing.T) {
	t.Parallel()
	t.Run("both_forms_read", func(t *testing.T) {
		t.Parallel()
		role, key := callerKeyName(), "publish."+uuid.NewString()
		const seq = uint64(41)
		msgID := key + ":" + bus.KeptRoleSubject(role) + ":frame:41"
		for _, prefix := range []string{"publish.", "publish.takeover."} {
			t.Run(prefix, func(t *testing.T) {
				copy := listenerTestEnvelope(contracts.RoleTopicPrefix+role, spelledTakeoverKey(prefix, key, seq))
				copy.Source = "dispatch"
				if original := takenFrameOriginal(copy, msgID, role); original.DedupeKey != key || original.EventID != copy.EventID {
					t.Errorf("reader of %q returned %+v, want original key %q and event %q", copy.DedupeKey, original, key, copy.EventID)
				}
				if !isWithdrawnFrame("withdrawn."+copy.DedupeKey, msgID, role) {
					t.Errorf("reader did not recognize withdrawal of %q", copy.DedupeKey)
				}
				other := copy
				other.DedupeKey = spelledTakeoverKey(prefix, key, seq+1)
				if got := takenFrameOriginal(other, msgID, role); got.DedupeKey != other.DedupeKey {
					t.Errorf("reader treated another sequence's copy %q as %q", other.DedupeKey, got.DedupeKey)
				}
				if isWithdrawnFrame("withdrawn."+other.DedupeKey, msgID, role) {
					t.Error("reader treated another sequence's mark as withdrawn")
				}
			})
		}
	})
	t.Run("mark_keeps_main_form", func(t *testing.T) {
		t.Parallel()
		key, role := "publish."+uuid.NewString(), callerKeyName()
		frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "envoy.role.forward."+key)
		frame.Source = "dispatch"
		mark := withdrawnFrame(frame, key, 73)
		want := "withdrawn." + spelledTakeoverKey("publish.", key, 73)
		if mark.DedupeKey != want || !isWithdrawnFrame(mark.DedupeKey, key+":"+bus.KeptRoleSubject(role)+":frame:73", role) {
			t.Fatalf("withdrawal key %q, want older listeners' form %q", mark.DedupeKey, want)
		}
	})
}

func callerKeyFamily() []string {
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	return []string{"legion-outbox:7:" + suffix, "legion-update-ask:token:7:" + suffix, "legion-answer:" + suffix}
}

func callerKeyStateTopic(t *testing.T) string {
	t.Helper()
	token, err := listenerwire.LegionProjectToken("infra")
	if err != nil {
		t.Fatal(err)
	}
	return contracts.LegionStateSubject(token)
}

func TestCallerKeyAndTheDaemonsKeyFamily(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"daemon_token_stored", "shared_bearer_taken"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, key := range callerKeyFamily() {
				t.Run(strings.SplitN(key, ":", 2)[0], func(t *testing.T) {
					t.Parallel()
					rig := callerKeyRig(t)
					d, client := rig.deps, rig.harness.client
					d.keepRoleWithoutSourceSession = true
					liveRole, keptRole, holder := callerKeyName(), callerKeyName(), callerKeyName()
					claimRoleFor(t, d.registry, d.sessions, holder, liveRole, nil)
					credential := callerKeyDaemon()
					if name == "shared_bearer_taken" {
						credential = callerKeyCredential{shared: true}
					}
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

func callerKeyTakeover(t *testing.T, d *listenerDeps, role string, frame contracts.Envelope, seq uint64) bus.StoredAck {
	t.Helper()
	ack, err := keepTakenRoleFrame(testwait.Context(t), *d.delivery, role, frame, seq, bus.Keep{})
	if err != nil || ack.Duplicate {
		t.Fatalf("take over frame %s at %d: %+v, %v; want a newly stored copy", frame.EventID, seq, ack, err)
	}
	return ack
}

func TestCallerKeyRefusesTheTakeoverForm(t *testing.T) {
	t.Parallel()
	t.Run("publish_route_refused", func(t *testing.T) {
		t.Parallel()
		for _, credentialName := range []string{"no_credential", "daemon_token"} {
			t.Run(credentialName, func(t *testing.T) {
				t.Parallel()
				rig := callerKeyRig(t)
				role, holder := callerKeyName(), callerKeyName()
				claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
				credential := callerKeyCredential{}
				if credentialName == "daemon_token" {
					credential = callerKeyDaemon()
				}
				for _, frameKey := range []string{"dispatch-" + id.New(), callerKeyFamily()[0]} {
					key := spelledTakeoverKey("agent.takeover.", frameKey, 37)
					response := callerKeyPost(t, rig.deps, "publish", callerKeyPublishBody(role, "", key), credential)
					requireRefusalNaming(t, "caller choosing a takeover key", response.Code, response.Body.String(), http.StatusBadRequest, "dedupe_key")
				}
				callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 0)
				assertNothingKept(t, rig.harness.client, role)
			})
		}
	})
	t.Run("copies_drained", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, holder := callerKeyName(), callerKeyName()
		for i, source := range []string{"dispatch", "agent"} {
			key := "dispatch-" + id.New()
			if source == "agent" {
				key = callerKeyFamily()[0]
			}
			frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "envoy.role.forward."+key)
			frame.Source = source
			callerKeyTakeover(t, rig.deps, role, frame, uint64(i+1))
		}
		callerKeyDrain(t, rig.deps, role, holder)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
	})
	t.Run("send_route_refused", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		sender := callerKeyName()
		for _, target := range []string{"takeover", "  takeover  "} {
			body := callerKeySendBody(target, uuid.NewString(), "agent")
			body["source_session"], body["role"] = sender, "example-reviewer"
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			logs := &logtest.Buffer{}
			response := httptest.NewRecorder()
			sendHandler(rig.deps, logging.NewWithWriter("caller-key", logs)).ServeHTTP(response, postJSON("/v1/messages/send", string(data)))
			requireRefusalNaming(t, "send into takeover key space", response.Code, response.Body.String(), http.StatusBadRequest, "target_session")
			assertRecordFields(t, soleRecord(t, logs.String()), map[string]any{
				"msg": "listener send", "route": "/v1/messages/send", "status": float64(http.StatusBadRequest), "outcome": "invalid_request",
				"target_session": "takeover", "role": "example-reviewer", "source": "agent", "source_session": sender,
			})
		}
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject("takeover"), 0)
	})
}

func callerKeyBrokerHandler(t *testing.T, d *listenerDeps, broker *ciphertokentest.StubBroker) http.Handler {
	t.Helper()
	logger := logging.New("caller-key")
	routes := http.NewServeMux()
	registerV1Routes(routes, d, "test-machine", logger)
	return policyMux(routes, listenerAPIAuth{brokers: listenerBrokerTokens(t, broker)}, logger)
}

func callerKeyBrokerPost(t *testing.T, handler http.Handler, caller *ciphertokentest.Caller, route, token string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/"+route, token, string(data))
	request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestCallerKeyCannotWriteAPublishersSource(t *testing.T) {
	t.Parallel()
	const session = "ses_caller_key_source"
	for _, row := range []struct {
		name, route string
		answer      func(jkt string) ciphertoken.Introspection
		body        func(target, role string) map[string]any
		status      int
	}{
		{
			name: "send_route", route: "send", status: http.StatusForbidden,
			answer: func(jkt string) ciphertoken.Introspection { return sessionAnswer(session, "ada@example.com", jkt) },
			body: func(target, _ string) map[string]any {
				return map[string]any{"target_session": target, "source_session": session, "source": "dispatch", "message": "not Dispatch", "idempotency_key": uuid.NewString()}
			},
		},
		{
			name: "publish_route", route: "publish", status: http.StatusBadRequest,
			answer: func(jkt string) ciphertoken.Introspection { return daemonAnswer("INFRA", "ada@example.com", jkt) },
			body: func(_, role string) map[string]any {
				return map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "dispatch", "message": "not Dispatch", "keep_for": "1h", "idempotency_key": uuid.NewString()}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
			broker.Says("caller-key-source-token", row.answer(caller.JKT()))
			target, role := callerKeyName(), policyRole()
			rig.live(t, target, nil)
			response := callerKeyBrokerPost(t, callerKeyBrokerHandler(t, rig.deps, broker), caller, row.route, "caller-key-source-token", row.body(target, role))
			requireRefusalNaming(t, "a broker token writing source dispatch", response.Code, response.Body.String(), row.status, "source")
			callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(target), 0)
			assertNothingKept(t, rig.harness.client, role)
		})
	}
}

func TestCallerKeyRepeatStoresOnce(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"publish_held", "publish_unheld", "send_live", "send_stopped_agent", "send_unknown_session"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			d, client := rig.deps, rig.harness.client
			target, sender, key := callerKeyName(), callerKeyName(), uuid.NewString()
			route, status := "send", http.StatusOK
			body := callerKeySendBody(target, key, "agent")
			body["source_session"] = sender
			subject := contracts.LegacyAgentSubject(target)
			switch name {
			case "publish_held", "publish_unheld":
				route = "publish"
				body = callerKeyPublishBody(target, sender, key)
				if name == "publish_held" {
					holder := callerKeyName()
					claimRoleFor(t, d.registry, d.sessions, holder, target, nil)
					subject = contracts.LegacyAgentSubject(holder)
				} else {
					status, subject = http.StatusAccepted, bus.KeptRoleSubject(target)
				}
			case "send_live":
				rig.live(t, target, nil)
			case "send_stopped_agent":
				withLegionAgent(t, d, legionAgentEntry(target, "INFRA-"+strconv.FormatInt(time.Now().UnixNano(), 10), "implementer"))
				rig.recorded(t, target, nil)
				subject = listenerwire.LegionHandoffSubject("infra", target)
			case "send_unknown_session":
				for range 2 {
					response := callerKeyPost(t, d, route, body, callerKeyCredential{})
					if response.Code != http.StatusNotFound {
						t.Fatalf("send to unknown session answered %d %s, want 404", response.Code, response.Body.String())
					}
				}
				callerKeyWakes(t, rig, target, 1, false)
				return
			}
			first := callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{}), status, false)
			second := callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{}), status, true)
			if first.EventID != second.EventID {
				t.Fatalf("repeat answered event %s, want stored event %s", second.EventID, first.EventID)
			}
			callerKeyCount(t, client, subject, 1)
		})
	}
	t.Run("daemon_two_listeners", func(t *testing.T) {
		t.Parallel()
		rig := newHourRig(t)
		broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
		liveRole, keptRole, holder := policyRole(), policyRole(), callerKeyName()
		claimRoleFor(t, rig.listeners[0].route.registry, rig.listeners[0].route.sessions, holder, liveRole, nil)
		key := callerKeyFamily()[0]
		for i, listener := range rig.listeners {
			token := fmt.Sprintf("daemon-token-of-listener-%d", i)
			broker.Says(token, daemonAnswer("INFRA", "ada@example.com", caller.JKT()))
			listener.route.keepRoleWithoutSourceSession = true
			handler := callerKeyBrokerHandler(t, listener.route, broker)
			for _, row := range []struct {
				role   string
				status int
			}{{liveRole, http.StatusOK}, {keptRole, http.StatusAccepted}} {
				body := map[string]any{"topic": contracts.RoleTopicPrefix + row.role, "message": "daemon notice", "dedupe_key": key}
				callerKeyAccepted(t, callerKeyBrokerPost(t, handler, caller, "publish", token, body), row.status, i == 1)
			}
		}
		callerKeyCount(t, rig.client(), contracts.LegacyAgentSubject(holder), 1)
		callerKeyCount(t, rig.client(), bus.KeptRoleSubject(keptRole), 1)
	})
	t.Run("dispatch_send_stopped_agent_wake", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		target := callerKeyName()
		withLegionAgent(t, rig.deps, legionAgentEntry(target, "INFRA-"+strconv.FormatInt(time.Now().UnixNano(), 10), "implementer"))
		rig.recorded(t, target, nil)
		body := callerKeySendBody(target, uuid.NewString(), "dispatch")
		body["handoff"] = false
		dispatch := callerKeyCredential{principal: rigDispatchPrincipal}
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", body, dispatch), http.StatusOK, false)
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", body, dispatch), http.StatusOK, true)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(target), 1)
		callerKeyWakes(t, rig, target, 1, true)
	})
}

func TestCallerKeyLeavesDispatchsOwnCopiesOneMessage(t *testing.T) {
	t.Parallel()
	t.Run("send_then_queued_copy", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		target, key := callerKeyName(), uuid.NewString()+":btw"
		rig.live(t, target, nil)
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", callerKeySendBody(target, key, "dispatch"), callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
		stored, item := storedCopyOn(t, rig.harness.client, target)
		want := "agent." + target + "." + key + ":" + contracts.LegacyAgentSubject(target)
		if stored.MsgID != want {
			t.Fatalf("Dispatch HTTP send stored under %q, want unchanged id %q", stored.MsgID, want)
		}
		callerKeyRequireEnvelope(t, item, "dispatch", "agent."+target+"."+key)
		ack, err := rig.harness.client.PublishAckWithin(testwait.Context(t), callerKeyQueued(target, key))
		if err != nil || !ack.Duplicate {
			t.Fatalf("Dispatch queued-copy acknowledgement: %+v, %v; want Duplicate == true", ack, err)
		}
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(target), 1)
	})
	t.Run("keep_then_outbox_keep", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, key := callerKeyName(), "dispatch-"+strconv.FormatInt(time.Now().UnixNano(), 10)
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
		item.Source = "dispatch"
		if _, err := keepRoleMessage(*rig.deps.delivery, role, item, bus.Keep{}); err != nil {
			t.Fatalf("listener keeping Dispatch's event: %v", err)
		}
		ack, err := rig.harness.client.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptAttemptMsgID(key, role, 1), bus.Keep{})
		if err != nil || !ack.Duplicate {
			t.Fatalf("Dispatch outbox keep acknowledgement: %+v, %v; want Duplicate == true", ack, err)
		}
		callerKeyCount(t, rig.harness.client, bus.KeptRoleSubject(role), 1)
	})
}

func callerKeyDurableConfig(t *testing.T, harness listenerDeliveryHarness, target string) listenerDeliveryHandlerConfig {
	t.Helper()
	d := harness.publishDeps(t)
	withLegionAgent(t, d, legionAgentEntry(target, "INFRA-"+strconv.FormatInt(time.Now().UnixNano(), 10), "implementer"))
	cfg := *d.delivery
	cfg.unplaceableRetryWindow = aloneWindow
	cfg.handoff.clock = heldToTheGiveUp(t)
	cfg.handoffGiveUpClock = heldToTheGiveUp(t)
	return cfg
}

func callerKeyBindDurable(t *testing.T, harness listenerDeliveryHarness, target string, handler natsgo.MsgHandler) string {
	t.Helper()
	inbox := natsgo.NewInbox()
	subscription, err := harness.client.Conn.Subscribe(inbox, handler)
	if err != nil {
		t.Fatalf("subscribe durable delivery handler: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := harness.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	name := "caller-key-" + strings.ReplaceAll(target, "_", "-")
	config := natsgo.ConsumerConfig{Durable: name, DeliverSubject: inbox}
	applyListenerConsumerPolicy(&config, []string{contracts.LegacyAgentSubject(target)})
	config.AckWait = time.Hour
	if _, err := harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create durable %s: %v", name, err)
	}
	t.Cleanup(func() { _ = harness.client.JS().DeleteConsumer(bus.Stream, name) })
	return name
}

func callerKeyAwaitHandoffs(t *testing.T, client *bus.Client, target string, want uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d hand-offs for %s", want, target), func() (uint64, bool) {
		count, _ := handoffs(t, client, target)
		return count, count == want
	})
}

func callerKeyStored(t *testing.T, client *bus.Client, subject string) []bus.StoredMessage {
	t.Helper()
	messages, err := readStored(testwait.Context(t), client, subject)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	return messages
}

func callerKeyCopy(t *testing.T, client *bus.Client, subject, eventID string) storedEnvelope {
	t.Helper()
	for _, frame := range storedEnvelopes(t, client, subject) {
		if frame.item.EventID == eventID {
			return frame
		}
	}
	t.Fatalf("%s holds no copy of event %s", subject, eventID)
	return storedEnvelope{}
}

func callerKeyMinted(t *testing.T, key string, dispatch bool) {
	t.Helper()
	key = strings.TrimPrefix(key, "envoy.role.forward.")
	minted := regexp.MustCompile(contracts.MintedDedupeKeyPattern).MatchString(key)
	if dispatch {
		if !strings.HasPrefix(key, "publish.takeover.") || minted {
			t.Errorf("Dispatch takeover key %q must start publish.takeover. outside the minted form", key)
		}
	} else if !strings.HasPrefix(key, "publish.") || !minted {
		t.Errorf("session takeover key %q must keep the publish.<32 hex> minted form", key)
	}
}

func TestCallerKeyLaterCopiesKeepTheirScope(t *testing.T) {
	t.Parallel()
	t.Run("durable_handoff", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		target, key := callerKeyName(), uuid.NewString()+":btw"
		rig.live(t, target, nil)
		first := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", callerKeySendBody(target, key, "agent"), callerKeyCredential{}), http.StatusOK, false)
		stored, item := storedCopyOn(t, rig.harness.client, target)
		if item.EventID != first.EventID {
			t.Fatal("route did not store the envelope it answered")
		}
		if err := rig.deps.sessions.Delete(testwait.Context(t), target); err != nil {
			t.Fatalf("stop the live target: %v", err)
		}
		cfg := callerKeyDurableConfig(t, rig.harness, target)
		rig.deps.handoff, rig.deps.legionAgents = cfg.handoff, cfg.handoff.agents
		acks := watchHarnessAcks(t)
		consumer := callerKeyBindDurable(t, rig.harness, target, jetStreamDeliveryHandler(cfg))
		callerKeyAwaitHandoffs(t, rig.harness.client, target, 1)
		if answer := acks.answer(t, consumer, stored.Sequence, 2); !answer.acknowledged() {
			t.Fatalf("caller's stored delivery answered %s, want its completed acknowledgement", answer)
		}
		awaitDurableState(t, rig.harness.client, consumer, 0, stored.Sequence)
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", callerKeySendBody(target, key, "dispatch"), callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
		callerKeyCount(t, rig.harness.client, listenerwire.LegionHandoffSubject("infra", target), 2)
	})
	t.Run("dispatch_takeover_key", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, holder := callerKeyName(), callerKeyName()
		frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, takeoverHostFrameKey)
		frame.Source = "dispatch"
		const seq = takeoverHostSeq
		hexKey := strings.TrimPrefix(spelledTakeoverKey("publish.", frame.DedupeKey, seq), "publish.")
		body := callerKeyPublishBody(role, callerKeyName(), "")
		delete(body, "dedupe_key")
		body["idempotency_key"] = hexKey
		caller := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyCredential{}), http.StatusAccepted, false)
		callerKeyTakeover(t, rig.deps, role, frame, seq)
		copied := callerKeyCopy(t, rig.harness.client, bus.KeptRoleSubject(role), frame.EventID)
		callerKeyMinted(t, copied.item.DedupeKey, true)
		if copied.item.DedupeKey == caller.DedupeKey {
			t.Errorf("takeover copy and caller's frame share key %q", caller.DedupeKey)
		}
		callerKeyDrain(t, rig.deps, role, holder)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
		mainForm, _ := takeoverHostCallers(t)
		requireForwardedAsHostCaller(t, rig.harness.client, holder, caller.EventID, mainForm)
	})
	t.Run("uuid_both_kept", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, nextRole, holder, key := callerKeyName(), callerKeyName(), callerKeyName(), uuid.NewString()
		body := callerKeyPublishBody(role, callerKeyName(), "")
		delete(body, "dedupe_key")
		body["idempotency_key"] = key
		first := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyCredential{}), http.StatusAccepted, false)
		second := callerKeyDispatchPublish(t, rig.deps, role, key)
		if first.EventID == second.EventID {
			t.Fatal("Dispatch's kept publish was answered the caller's event")
		}
		callerKeyCount(t, rig.harness.client, bus.KeptRoleSubject(role), 2)
		for _, original := range storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)) {
			frame := original.item
			frame.Topic = contracts.RoleTopicPrefix + nextRole
			callerKeyTakeover(t, rig.deps, nextRole, frame, original.seq)
			copy := callerKeyCopy(t, rig.harness.client, bus.KeptRoleSubject(nextRole), frame.EventID)
			callerKeyMinted(t, copy.item.DedupeKey, frame.Source == "dispatch")
		}
		callerKeyDrain(t, rig.deps, nextRole, holder)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
	})
	t.Run("three_takeovers", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		a, b, role := callerKeyName(), callerKeyName(), callerKeyName()
		first := rig.relayed(a, crashAnswerReceived)
		rig.claim(rig.mux, a, role)
		body := callerKeyPublishBody(role, callerKeyName(), "")
		delete(body, "dedupe_key")
		body["idempotency_key"] = uuid.NewString()
		sent := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyCredential{}), http.StatusOK, false)
		crashAwaitEvents(t, first, []string{sent.EventID}, nil, "A's unread initial forward")
		first.close()
		awaitNoRelaySubscriber(t, rig.url, a)
		second := rig.relayed(b, crashAnswerReceived)
		rig.claim(rig.mux, b, role)
		callerKeyCountAfterDrain(t, rig, role, b, sent.EventID, 1)
		for _, frame := range crashAwaitEvents(t, second, []string{sent.EventID}, nil, "B's unread first takeover") {
			if frame.item.EventID == sent.EventID {
				callerKeyMinted(t, frame.item.DedupeKey, false)
			}
		}
		second.close()
		awaitNoRelaySubscriber(t, rig.url, b)
		backA := startSessionStandIn(t, rig.url, a, crashAnswerReceived)
		rig.register(rig.mux, a, "epoch-2")
		awaitAcked(t, rig.consumers, a, rig.seqOn(contracts.LegacyAgentSubject(a), sent.EventID))
		rig.claim(rig.mux, a, role)
		callerKeyCountAfterDrain(t, rig, role, a, sent.EventID, 2)
		for _, frame := range crashAwaitEvents(t, backA, []string{sent.EventID}, nil, "A's unread second takeover") {
			if frame.item.EventID == sent.EventID {
				callerKeyMinted(t, frame.item.DedupeKey, false)
			}
		}
		backA.close()
		awaitNoRelaySubscriber(t, rig.url, a)
		backB := startSessionStandIn(t, rig.url, b, crashAnswerReceived)
		rig.register(rig.mux, b, "epoch-2")
		awaitAcked(t, rig.consumers, b, rig.seqOn(contracts.LegacyAgentSubject(b), sent.EventID))
		rig.claim(rig.mux, b, role)
		callerKeyCountAfterDrain(t, rig, role, b, sent.EventID, 2)
		for _, frame := range crashAwaitEvents(t, backB, []string{sent.EventID}, nil, "B's unread third takeover") {
			if frame.item.EventID == sent.EventID {
				callerKeyMinted(t, frame.item.DedupeKey, false)
			}
		}
		head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, keptLane{role: role})
		if err != nil || head.left {
			t.Fatalf("kept lane has not drained to its end: %+v, %v", head, err)
		}
	})
	t.Run("live_publish_before_drain", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, holder := callerKeyName(), callerKeyName()
		frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, takeoverHostFrameKey)
		frame.Source = "dispatch"
		const seq = takeoverHostSeq
		hexKey := strings.TrimPrefix(spelledTakeoverKey("publish.", frame.DedupeKey, seq), "publish.")
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		body := callerKeyPublishBody(role, callerKeyName(), "")
		delete(body, "dedupe_key")
		body["idempotency_key"] = "takeover." + hexKey
		caller := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyCredential{}), http.StatusOK, false)
		callerKeyTakeover(t, rig.deps, role, frame, seq)
		if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, role, rig.deps.delivery.now); err != nil {
			t.Fatal(err)
		}
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
		_, newForm := takeoverHostCallers(t)
		requireForwardedAsHostCaller(t, rig.harness.client, holder, caller.EventID, newForm)
	})
	t.Run("non_role_topic_stored", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		topic := "notifications.team.caller-key-" + callerKeyName()
		body := map[string]any{"topic": topic, "source_session": callerKeyName(), "message": "caller message", "idempotency_key": uuid.NewString()}
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyCredential{}), http.StatusOK, false)
		stored := callerKeyStored(t, rig.harness.client, topic)
		if len(stored) != 1 {
			t.Fatalf("%s holds %d stored copies, want one", topic, len(stored))
		}
		callerKeyAssertBase(t, stored[0], "agent")
	})
	t.Run("dispatch_under_copy_hex", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, previous, holder := callerKeyName(), callerKeyName(), callerKeyName()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, previous, role, nil)
		body := callerKeyPublishBody(role, callerKeyName(), "")
		delete(body, "dedupe_key")
		body["idempotency_key"] = uuid.NewString()
		first := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", body, callerKeyCredential{}), http.StatusOK, false)
		frame := callerKeyCopy(t, rig.harness.client, contracts.LegacyAgentSubject(previous), first.EventID)
		callerKeyTakeover(t, rig.deps, role, frame.item, frame.seq)
		callerKeyDrain(t, rig.deps, role, holder)
		copy := callerKeyCopy(t, rig.harness.client, bus.KeptRoleSubject(role), first.EventID)
		hexKey := strings.TrimPrefix(copy.item.DedupeKey, "publish.")
		request := dispatchRolePublish(role)
		request.IdempotencyKey = hexKey
		callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", request, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
	})
	t.Run("later_paths_base", callerKeyLaterPathsBase)
	t.Run("durable_then_queued_copy", func(t *testing.T) {
		t.Parallel()
		harness := unplaceableHarness(t)
		target, key := callerKeyName(), uuid.NewString()+":steer"
		cfg := callerKeyDurableConfig(t, harness, target)
		acks := watchHarnessAcks(t)
		item := contracts.AgentSendEnvelope(target, key, contracts.Message{Source: "agent", Text: "caller stored send"})
		header := natsgo.Header{}
		header.Set(natsgo.MsgIdHdr, bus.KeyedMsgID(item, item.Topic))
		var inFlight atomic.Int64
		handler := jetStreamDeliveryHandler(cfg)
		run := startStoredDeliveryThrough(t, harness, func(message *natsgo.Msg) {
			inFlight.Add(1)
			defer inFlight.Add(-1)
			handler(message)
		}, target, item.Topic, item, header)
		callerKeyAwaitHandoffs(t, harness.client, target, 1)
		if answer := acks.answer(t, run.consumer, run.seq, 2); !answer.acknowledged() {
			t.Fatalf("caller delivery answered %s, want acknowledgement", answer)
		}
		awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
		testwait.Until(t, "the first delivery handler to return", func() (int64, bool) {
			count := inFlight.Load()
			return count, count == 0
		})
		queued := callerKeyQueued(target, key)
		ack, err := harness.client.PublishAckWithin(testwait.Context(t), queued)
		if err != nil || ack.Duplicate {
			t.Fatalf("Dispatch queued-copy acknowledgement: %+v, error %v; want Duplicate == false", ack, err)
		}
		callerKeyAwaitHandoffs(t, harness.client, target, 2)
		if answer := acks.answer(t, run.consumer, ack.Sequence, 2); !answer.acknowledged() {
			t.Fatalf("Dispatch delivery answered %s, want acknowledgement", answer)
		}
		awaitDurableState(t, harness.client, run.consumer, 0, ack.Sequence)
		for _, eventID := range []string{item.EventID, queued.EventID} {
			count := 0
			for _, record := range recordsFor(deliveryRecords(t, harness.logs.String(), "listener agent handed off to its legion daemon"), target) {
				if record.EventID == eventID {
					count++
				}
			}
			if count != 1 {
				t.Errorf("durable logged %d hand-offs for %s, want one:\n%s", count, eventID, harness.logs.String())
			}
		}
	})
}

func callerKeyCountAfterDrain(t *testing.T, rig *crashRig, role, holder, eventID string, want int) {
	t.Helper()
	rig.idle(rig.cfg(), role)
	if got := copiesOf(rig.stored(contracts.LegacyAgentSubject(holder)), eventID); got != want {
		t.Fatalf("%s's subject holds %d forwards of %s after the takeover, want %d", holder, got, eventID, want)
	}
}

func callerKeyAssertBase(t *testing.T, message bus.StoredMessage, source string) {
	t.Helper()
	if scoped := strings.HasPrefix(message.MsgID, "envoy.caller."); scoped != (source != "dispatch") {
		t.Errorf("source %s stored id %q, want caller prefix at the start only for the caller", source, message.MsgID)
	}
}

func callerKeyPublishRequest(role, key, source string) any {
	if source == "dispatch" {
		request := dispatchRolePublish(role)
		request.IdempotencyKey = key
		return request
	}
	return map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "source_session": callerKeyName(),
		"message": "caller message", "idempotency_key": key,
	}
}

func callerKeyLaterPathsBase(t *testing.T) {
	t.Parallel()
	key := uuid.NewString()
	for _, source := range []string{"agent", "dispatch"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			credential := callerKeyCredential{}
			if source == "dispatch" {
				credential.principal = rigDispatchPrincipal
			}
			t.Run("forward_retry", func(t *testing.T) {
				t.Parallel()
				client := setupPublishTestClient(t)
				harness, _ := heldSessionHarness(t, client)
				role, holder := callerKeyName(), callerKeyName()
				claimRoleFor(t, harness.registry, harness.sessions, holder, role, []string{"btw", "steer", "aside"})
				frames := startStandIn(t, testnats.URL(t), holder)
				request := callerKeyPublishRequest(role, key, source)
				for i := range 2 {
					d := harness.publishDeps(t)
					useDispatchPrincipal(d, rigDispatchPrincipal)
					callerKeyAccepted(t, callerKeyPost(t, d, "publish", request, credential), http.StatusOK, i == 1)
				}
				expectFrames(t, frames, 2)
				stored := callerKeyStored(t, client, contracts.LegacyAgentSubject(holder))
				if len(stored) != 1 {
					t.Fatalf("two actual forwards stored %d copies, want one", len(stored))
				}
				callerKeyAssertBase(t, stored[0], source)
			})
			t.Run("after", func(t *testing.T) {
				t.Parallel()
				rig := newHourRig(t)
				listener := rig.listeners[0]
				useDispatchPrincipal(listener.route, rigDispatchPrincipal)
				role, holder := callerKeyName(), callerKeyName()
				request := callerKeyPublishRequest(role, key, source)
				first := callerKeyAccepted(t, callerKeyPost(t, listener.route, "publish", request, credential), http.StatusAccepted, false)
				rig.settle(role)
				before := callerKeyStored(t, rig.client(), bus.KeptRoleSubject(role))
				if len(before) != 1 {
					t.Fatalf("first keep stored %d copies, want one", len(before))
				}
				callerKeyAssertBase(t, before[0], source)
				rig.holdClock(before[0].Time.Add(30 * time.Minute))
				frames := startStandIn(t, rig.uri, holder)
				rig.claim(listener, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw", "steer", "aside"}})
				if received := expectFrames(t, frames, 1)[0]; received.EventID != first.EventID {
					t.Fatalf("drain forwarded %s, want %s", received.EventID, first.EventID)
				}
				rig.settle(role)
				rig.deregister(listener, holder)
				again := callerKeyAccepted(t, callerKeyPost(t, listener.route, "publish", request, credential), http.StatusAccepted, false)
				if again.EventID == first.EventID {
					t.Fatal("a new kept attempt reused the ended copy")
				}
				found := false
				for _, message := range callerKeyStored(t, rig.client(), bus.KeptRoleSubject(role)) {
					var item contracts.Envelope
					if err := json.Unmarshal(message.Data, &item); err != nil {
						t.Fatal(err)
					}
					if item.EventID == again.EventID {
						found = true
						if want := before[0].MsgID + ":after:" + strconv.FormatUint(before[0].Sequence, 10); message.MsgID != want {
							t.Errorf("later kept id %q, want %q", message.MsgID, want)
						}
						callerKeyAssertBase(t, message, source)
					}
				}
				if !found {
					t.Fatal("no stored copy of the later kept attempt")
				}
			})
			t.Run("takeover", func(t *testing.T) {
				t.Parallel()
				rig := callerKeyRig(t)
				role, previous, holder := callerKeyName(), callerKeyName(), callerKeyName()
				claimRoleFor(t, rig.deps.registry, rig.deps.sessions, previous, role, []string{"btw", "steer", "aside"})
				first := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", callerKeyPublishRequest(role, key, source), credential), http.StatusOK, false)
				frame := callerKeyCopy(t, rig.harness.client, contracts.LegacyAgentSubject(previous), first.EventID)
				ack := callerKeyTakeover(t, rig.deps, role, frame.item, frame.seq)
				stored, err := rig.harness.client.JS().GetMsg(bus.Stream, ack.Sequence)
				if err != nil {
					t.Fatal(err)
				}
				want := "publish." + key + ":" + bus.KeptRoleSubject(role) + ":frame:" + strconv.FormatUint(frame.seq, 10)
				if got := stored.Header.Get(natsgo.MsgIdHdr); got != want {
					t.Errorf("takeover copy's own id %q, want unchanged raw frame id %q", got, want)
				}
				callerKeyDrain(t, rig.deps, role, holder)
				forwards := callerKeyStored(t, rig.harness.client, contracts.LegacyAgentSubject(holder))
				if len(forwards) != 1 {
					t.Fatalf("takeover drain stored %d forwards, want one", len(forwards))
				}
				callerKeyAssertBase(t, forwards[0], source)
			})
			t.Run("past_withdrawn", func(t *testing.T) {
				t.Parallel()
				callerKeyPastWithdrawn(t, key, source, credential)
			})
		})
	}
}

func callerKeyPastWithdrawn(t *testing.T, key, source string, credential callerKeyCredential) {
	t.Helper()
	rig, _ := newLateForwardRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	a, b, role := callerKeyName(), callerKeyName(), callerKeyName()
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	if response := rig.claimThrough(rig.away, a, role, lateForwardProcess); response.Code != http.StatusOK {
		t.Fatalf("claim before late forward: %d %s", response.Code, response.Body.String())
	}
	request := callerKeyPublishRequest(role, key, source)
	if dispatch, ok := request.(listenerwire.PublishRequest); ok {
		dispatch.Payload = nil
		request = dispatch
	}
	waiting, release := rig.holdForwardOf(func(item contracts.Envelope) bool {
		return item.DedupeKey == "envoy.role.forward.publish."+key
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- callerKeyPost(t, rig.deps, "publish", request, credential) }()
	testwait.Receive(t, "the late forward to pass its fence", waiting)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := callerKeyAccepted(t, testwait.Receive(t, "the late publish to answer", answered), http.StatusOK, false)
	crashAwaitEvents(t, toB, []string{first.EventID}, nil, "the forward after withdrawal to B")
	original := callerKeyCopy(t, rig.harness.client, contracts.LegacyAgentSubject(a), first.EventID)
	if marks := withdrawalMarks(t, rig, role, first.EventID); marks != 1 {
		t.Fatalf("kept lane holds %d withdrawal marks, want one", marks)
	}
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	awaitAcked(t, rig.consumers, a, original.seq)
	rig.claim(rig.mux, a, role)
	retry := rig.harness.publishDeps(t)
	retry.clock, retry.delivery = rig.deps.clock, rig.deps.delivery
	useDispatchPrincipal(retry, rigDispatchPrincipal)
	callerKeyAccepted(t, callerKeyPost(t, retry, "publish", request, credential), http.StatusOK, true)
	crashAwaitEvents(t, back, []string{first.EventID}, nil, "the retry past A's withdrawn frame")
	found := false
	for _, message := range callerKeyStored(t, rig.harness.client, contracts.LegacyAgentSubject(a)) {
		if strings.Contains(message.MsgID, ":past-withdrawn:") {
			found = true
			callerKeyAssertBase(t, message, source)
		}
	}
	if !found {
		t.Fatal("retry stored no forward past the withdrawn frame")
	}
	for _, message := range callerKeyStored(t, rig.harness.client, bus.KeptRoleSubject(role)) {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(item.DedupeKey, "withdrawn.") {
			wantID := "publish." + key + ":" + bus.KeptRoleSubject(role) + ":frame:" + strconv.FormatUint(original.seq, 10)
			if message.MsgID != wantID {
				t.Errorf("withdrawal's own id %q, want unchanged raw frame id %q", message.MsgID, wantID)
			}
			wantKey := "withdrawn." + spelledTakeoverKey("publish.", "publish."+key, original.seq)
			if item.DedupeKey != wantKey {
				t.Errorf("withdrawal key %q, want older listener form %q", item.DedupeKey, wantKey)
			}
		}
	}
}

var takeoverSpellings = []string{bus.PublishDedupePrefix, bus.PublishDedupePrefix + "takeover."}

func TestCallerKeyBoundaryAndRetainedRecords(t *testing.T) {
	t.Parallel()
	t.Run("prefix_already_present", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		d, client := rig.deps, rig.harness.client
		role, holder := callerKeyName(), callerKeyName()
		key := "dispatch-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		claimRoleFor(t, d.registry, d.sessions, holder, role, nil)
		callerKeyAccepted(t, callerKeyPost(t, d, "publish", callerKeyPublishBody(role, callerKeyName(), "envoy.caller."+key), callerKeyCredential{}), http.StatusOK, false)
		subject := contracts.LegacyAgentSubject(holder)
		stored := callerKeyStored(t, client, subject)
		if want := "envoy.caller.envoy.role.forward.envoy.caller." + key + ":" + subject; len(stored) != 1 || stored[0].MsgID != want {
			t.Fatalf("the caller's forward is stored as %+v, want one copy under %q", stored, want)
		}
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
		item.Source, item.SourceEventID = "dispatch", strings.TrimPrefix(key, "dispatch-")
		forward := item
		forward.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
		ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), subject, forward, bus.ForwardMsgID(forward.DedupeKey, subject), bus.Keep{})
		if err != nil || ack.Duplicate {
			t.Fatalf("Dispatch forward acknowledgement: %+v, error %v; want Duplicate == false", ack, err)
		}
		callerKeyCount(t, client, subject, 2)
	})
	for _, prefix := range takeoverSpellings {
		t.Run("frozen_takeover_drains/"+prefix, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			role, holder := callerKeyName(), callerKeyName()
			key := bus.PublishDedupePrefix + uuid.NewString()
			const seq = uint64(61)
			frozen := listenerTestEnvelope(contracts.RoleTopicPrefix+role, spelledTakeoverKey(prefix, key, seq))
			frozen.Source = "dispatch"
			if err := rig.harness.client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role), frozen, takenFrameMsgID(key, role, seq)); err != nil {
				t.Fatalf("store the frozen takeover copy: %v", err)
			}
			callerKeyDrain(t, rig.deps, role, holder)
			callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 1)
		})
		t.Run("frozen_takeover_expiry_and_receipt/"+prefix, func(t *testing.T) {
			t.Parallel()
			const role, holder, sendersKey, seq = "frozen-takeover", "ses_frozen_holder", "legion-outbox:17", uint64(5)
			item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: receiptDaemon, Text: "a kept message"},
				contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+sendersKey)
			frozen := item
			frozen.DedupeKey = spelledTakeoverKey(prefix, item.DedupeKey, seq)
			stored := bus.StoredMessage{Sequence: 9, Time: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), Keep: bus.Keep{Receipts: true},
				MsgID: takenFrameMsgID(item.DedupeKey, role, seq)}
			at := stored.Time.Add(time.Minute)
			letter, _ := keptRoleDeadLetter(role, stored, frozen, at, keptRoleDrop{reason: deadLetterExpired})
			if letter.SourceDedupeKey != sendersKey {
				t.Errorf("the expired copy's dead letter names key %q, want the sender's %q", letter.SourceDedupeKey, sendersKey)
			}
			owed := keptCopyReceipt(role, bus.KeyedMsgID(frozen, contracts.LegacyAgentSubject(holder)), stored, frozen)
			receipt, _, ok := keptRoleReceipt(owed, frozen, holder, stored.Time, at)
			if !ok || receipt.SourceDedupeKey != sendersKey {
				t.Errorf("the copy's receipt (%t) names key %q, want the sender's %q", ok, receipt.SourceDedupeKey, sendersKey)
			}
		})
		t.Run("withdrawal_mark/"+prefix, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			d, client := rig.deps, rig.harness.client
			role, holder := callerKeyName(), callerKeyName()
			key := bus.PublishDedupePrefix + uuid.NewString()
			const seq = uint64(67)
			forwarded := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+key)
			forwarded.Source = "dispatch"
			mark := forwarded
			mark.DedupeKey, mark.Payload = "withdrawn."+spelledTakeoverKey(prefix, key, seq), ""
			if err := client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role), mark, takenFrameMsgID(key, role, seq)); err != nil {
				t.Fatalf("store the withdrawal mark: %v", err)
			}
			callerKeyDrain(t, d, role, holder)
			callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 0)
			ack, err := keepTakenRoleFrame(testwait.Context(t), *d.delivery, role, forwarded, seq, bus.Keep{})
			if err != nil || !ack.Duplicate {
				t.Fatalf("a takeover copy after the drain passed the mark: %+v, %v; want the mark's duplicate", ack, err)
			}
			if withdrawn, err := keptMarkAt(testwait.Context(t), *d.delivery, role, ack.Sequence); err != nil || !withdrawn {
				t.Fatalf("the entry at %d reads as withdrawn %t, %v; want the mark", ack.Sequence, withdrawn, err)
			}
			if err := drainKeptRole(testwait.Context(t), *d.delivery, role, d.delivery.now); err != nil {
				t.Fatal(err)
			}
			callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 0)
		})
	}
}
