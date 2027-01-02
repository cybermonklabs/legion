package main

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRoleForwardFinishedBodyIncludesTheStoredFields(t *testing.T) {
	t.Parallel()
	for _, limit := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[limit], func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			const sender, holder, role = "ses_body_sender", "ses_body_holder", "finished-body-live"
			state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Now()), sender)))
			holdDeliveryBounds(state.delivery)
			state.finishedBodyLimit = limit
			claimRoleFor(t, state.registry, state.sessions, holder, role, nil)
			if _, _, err := state.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: holder, MachineID: "test-machine", Role: role, ClientInstanceID: "body-instance"}); err != nil {
				t.Fatal(err)
			}
			claim, err := state.registry.RoleClaim(testwait.Context(t), role)
			if err != nil {
				t.Fatal(err)
			}
			stamp := senderStamp(fullStampContext(state), state.clk(), state.registry, state.sessions, sender)
			build := func(text string) contracts.Envelope {
				item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset), contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+id.New())
				item.Sender = stamp
				return item
			}
			forward := func(text string) contracts.Envelope {
				send := roleSend{item: build(text)}
				attempt := send.forwardedTo(holder)
				attempt.HolderEpoch = envelopeHolderEpoch(claim.HolderEpoch())
				return attempt
			}
			for _, size := range []int{copyrules.MaxFinishedBody, copyrules.MaxFinishedBody + 1} {
				text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, forward(text))) }, size)
				if bare := readersFormSize(t, marshalListenerEnvelope(t, build(text))); bare >= copyrules.MaxFinishedBody {
					t.Fatalf("fixture already takes %d bytes before the forward fields", bare)
				}
				before := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(holder))
				answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return publishHandler(state, logger) }, postJSON(publishRoute, sendBody(map[string]any{
					"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender, "keep": false, "message": text,
				})).WithContext(testwait.Context(t)))
				if limit && size > copyrules.MaxFinishedBody {
					if answer.Code != http.StatusRequestEntityTooLarge {
						t.Fatalf("stored role forward past finished-body limit: status %d, want 413; %.300s", answer.Code, answer.Body.String())
					}
					assertRecordFields(t, record, map[string]any{"outcome": "too_large"})
					if after := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(holder)); after != before {
						t.Fatalf("refused role forward stored %d copies", after-before)
					}
					continue
				}
				if answer.Code != http.StatusOK {
					t.Fatalf("role forward of %d bytes: status %d; %.300s", size, answer.Code, answer.Body.String())
				}
				stored := inventoryLastStored(t, client, contracts.LegacyAgentSubject(holder))
				var got contracts.Envelope
				if err := json.Unmarshal(stored.Data, &got); err != nil {
					t.Fatal(err)
				}
				if readersFormSize(t, stored.Data) != size || got.HolderEpoch == nil || got.Payload != text || !strings.HasPrefix(got.DedupeKey, roleForwardDedupePrefix) {
					t.Fatalf("stored role forward size %d, epoch %v, payload bytes %d; want size %d and whole forward", readersFormSize(t, stored.Data), got.HolderEpoch, len(got.Payload), size)
				}
			}
		})
	}
}

func TestFinishedBodyLimitKeepsTheKeyedWireLimitBeforeTheSenderCharge(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const sender, target = "ses_key_sender", "ses_key_target"
	state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Now()), sender, target)))
	state.finishedBodyLimit = true
	state.senderLimit = newSenderLimit(1, 1, func() time.Time { return senderLimitStart })
	met := metrics.New()
	state.finishedBodyRefused = newFinishedBodyRefusedCounter(met)
	key := strings.Repeat("k", 600_000)
	item := contracts.AgentSendEnvelope(target, key, listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: "fits"}, contracts.ExpectsReplyUnset))
	if _, large, err := copyrules.FinishedBody(item); err != nil || large {
		t.Fatalf("keyed fixture finished body: large %t, %v", large, err)
	}
	if err := client.TooLargeToPublishAs(item, bus.KeyedMsgID(item, item.Topic)); err == nil {
		t.Fatal("keyed fixture fits the wire limit")
	}
	call := func(fields map[string]any) (int, map[string]any) {
		answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return sendHandler(state, logger) }, postJSON(sendRoute, sendBody(fields)).WithContext(testwait.Context(t)))
		return answer.Code, record
	}
	status, _ := call(map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": "small"})
	if status != http.StatusOK {
		t.Fatalf("sender-limit control: first small send status %d, want 200", status)
	}
	watch := watchSubjects(t, client.Conn.ConnectedUrl(),
		"$JS.API.DIRECT.GET.KV_"+bus.SessionBucket+".>",
		"$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket,
		contracts.LegacyAgentSubject(target), bus.LegionWakeTopic)
	watch.through(t, client.Conn)
	before := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(target))
	status, record := call(map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": "fits", "idempotency_key": key})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("keyed wire-limit refusal status %d, want 413", status)
	}
	assertRecordFields(t, record, map[string]any{"outcome": "too_large"})
	if requests := watch.through(t, client.Conn); len(requests) != 0 {
		t.Fatalf("keyed wire-limit refusal made bus requests %v", requests)
	}
	if count := counterValue(t, string(met.Text(finishedBodyRefusedMetric)), finishedBodyRefusedMetric); count != 0 {
		t.Fatalf("server-only 413 counted %d finished-body refusals, want zero", count)
	}
	if after := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(target)); after != before {
		t.Fatalf("wire-limit refusal stored %d copies", after-before)
	}
	status, _ = call(map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": "small"})
	if status != http.StatusTooManyRequests {
		t.Fatalf("sender-limit control: second small send status %d, want 429", status)
	}
}

func TestKeptForwardAdmissionReservesItsWidestFields(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const sender, role = "ses_kept_body_sender", "finished-body-kept"
	state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Now()), sender)))
	holdDeliveryBounds(state.delivery)
	state.finishedBodyLimit = true
	stamp := senderStamp(fullStampContext(state), state.clk(), state.registry, state.sessions, sender)
	if stamp == nil || stamp.Cwd == "" {
		t.Fatalf("the sender's stamp is %+v, want one with its directory", stamp)
	}
	build := func(text string) contracts.Envelope {
		item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset), contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+id.New())
		item.Sender = stamp
		return item
	}
	widest := func(text string) contracts.Envelope {
		item := build(text)
		item.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
		epoch, keptAt := int64(math.MinInt64), int64(math.MinInt64)
		item.HolderEpoch, item.KeptAt = &epoch, &keptAt
		return item
	}
	text := bandText(t, func(text string) int {
		return readersFormSize(t, marshalListenerEnvelope(t, widest(text)))
	}, copyrules.MaxFinishedBody)
	for _, row := range []struct {
		text   string
		status int
	}{{text, http.StatusAccepted}, {text + "m", http.StatusRequestEntityTooLarge}} {
		before := inventoryStoredCount(t, client, bus.KeptRoleSubject(role))
		answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc {
			return publishHandler(state, logger)
		}, postJSON(publishRoute, sendBody(map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender,
			"handoff": false, "message": row.text,
		})).WithContext(testwait.Context(t)))
		if answer.Code != row.status {
			t.Fatalf("kept-forward admission: status %d, want %d; %.300s", answer.Code, row.status, answer.Body.String())
		}
		after := inventoryStoredCount(t, client, bus.KeptRoleSubject(role))
		if row.status == http.StatusAccepted {
			if after != before+1 {
				t.Fatalf("exact-bound kept forward stored %d copies, want one", after-before)
			}
		} else {
			requireFinishedBodyRefusal(t, answer, record)
			if after != before {
				t.Fatalf("oversized kept forward stored %d copies", after-before)
			}
		}
	}
	if err := state.keptForwardTooLarge(build(text)); err != nil {
		t.Fatalf("widest kept forward at the limit: %v", err)
	}
	if err := state.keptForwardTooLarge(build(text + "m")); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("widest kept forward above the limit: %v; want ErrTooLarge", err)
	}
}

func TestKeptForwardAdmissionMeasuresTheLongestDedupeKeyAHolderCouldGet(t *testing.T) {
	t.Parallel()
	state := &listenerDeps{finishedBodyLimit: true}
	const holder, other = "ses_kept_mention_holder", "ses_kept_mention_other"
	mentionKey := "dispatch.mention." + strings.Repeat("k", 400)
	build := func(text string) contracts.Envelope {
		item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "dispatch", Message: text}, contracts.ExpectsReplyUnset), contracts.RoleTopicPrefix+"finished-body-mention", "dispatch-41")
		item.MentionDedupeKeys = map[string]string{holder: mentionKey, other: "dispatch.mention.short"}
		return item
	}
	if forward := (roleForward{item: build("m"), sessionID: holder}).forwarded(); forward.DedupeKey != mentionKey {
		t.Fatalf("UNKNOWN: the drain forwards to %s under %q, not its mention key, so the row tests nothing", holder, forward.DedupeKey)
	}
	drained := func(text string) contracts.Envelope {
		item := build(text)
		item.DedupeKey = mentionKey
		epoch, keptAt := int64(math.MinInt64), int64(math.MinInt64)
		item.HolderEpoch, item.KeptAt = &epoch, &keptAt
		return item
	}
	text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, drained(text))) }, copyrules.MaxFinishedBody)
	if err := state.keptForwardTooLarge(build(text)); err != nil {
		t.Fatalf("a kept forward whose widest drain to %s, under its mention key, is exactly %d bytes: %v; want it admitted", holder, copyrules.MaxFinishedBody, err)
	}
	if err := state.keptForwardTooLarge(build(text + "m")); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a kept forward whose widest drain to %s, under its mention key, is one byte past %d: %v; want it refused too large", holder, copyrules.MaxFinishedBody, err)
	}
}

func TestAKeptRoleMarkedSendIsHeldToItsWidestFinishedBody(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const sender, target, role = "ses_kept_marked_sender", "ses_kept_marked_target", "finished-body-marked"
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Now()), sender)))
	holdDeliveryBounds(state.delivery)
	state.finishedBodyLimit = true
	useDispatchPrincipal(state, principal)
	met := metrics.New()
	state.finishedBodyRefused = newFinishedBodyRefusedCounter(met)
	widest := func(text string) contracts.Envelope {
		item := contracts.AgentSendEnvelope(target, "", listenerMessage(listenerwire.MessageBody{Source: "dispatch", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset))
		item.Role, item.ControllerDelivery = role, contracts.ControllerDeliveryDeliberate
		item.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
		epoch, keptAt := int64(math.MinInt64), int64(math.MinInt64)
		item.HolderEpoch, item.KeptAt = &epoch, &keptAt
		return item
	}
	text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, widest(text).ForBroker())) }, copyrules.MaxFinishedBody)
	for _, row := range []struct {
		text   string
		status int
	}{{text, http.StatusAccepted}, {text + "m", http.StatusRequestEntityTooLarge}} {
		before := inventoryStoredCount(t, client, bus.KeptRoleSubject(role))
		request := postJSON(sendRoute, sendBody(map[string]any{
			"target_session": target, "role": role, "source": "dispatch", "source_session": sender, "message": row.text,
			"controller_delivery": contracts.ControllerDeliveryDeliberate,
		}))
		answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return sendHandler(state, logger) },
			request.WithContext(withVerifiedPrincipal(testwait.Context(t), principal)))
		if answer.Code != row.status {
			t.Fatalf("a send marked with %s to %s, kept for its next holder: status %d, want %d; %.300s", role, target, answer.Code, row.status, answer.Body.String())
		}
		after := inventoryStoredCount(t, client, bus.KeptRoleSubject(role))
		if row.status == http.StatusAccepted {
			if after != before+1 {
				t.Fatalf("the exact-bound kept send stored %d copies, want one", after-before)
			}
			continue
		}
		requireFinishedBodyRefusal(t, answer, record)
		if count := counterValue(t, string(met.Text(finishedBodyRefusedMetric)), finishedBodyRefusedMetric); after != before || count != 1 {
			t.Fatalf("the kept send one byte past the bound stored %d copies and counted %d refusals, want none and one", after-before, count)
		}
	}
}

func TestAStampedHandOffOfASendPastTheBoundIsRefused(t *testing.T) {
	t.Parallel()
	const sender, key = "ses_handoff_bound_sender", "handoff-bound:steer"
	stampedPastTheBound := func(t *testing.T, sessions *session.SessionRegistry, d *listenerDeps, target, role string) string {
		t.Helper()
		if err := sessions.Put(sender, session.SessionEntry{MachineID: "test-machine", Dir: "/work/sender"}); err != nil {
			t.Fatal(err)
		}
		stamp := senderStamp(fullStampContext(d), d.clk(), d.registry, sessions, sender)
		if stamp == nil || stamp.Cwd == "" {
			t.Fatalf("the sender's stamp is %+v, want one with its directory", stamp)
		}
		build := func(text string, stamp *contracts.EnvelopeSender) contracts.Envelope {
			item := contracts.AgentSendEnvelope(target, key, listenerMessage(listenerwire.MessageBody{Source: "dispatch", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset))
			item.Role, item.Sender, item.ControllerDelivery = role, stamp, contracts.ControllerDeliveryDeliberate
			return item
		}
		text := bandText(t, func(text string) int {
			return readersFormSize(t, marshalListenerEnvelope(t, build(text, stamp).ForBroker()))
		}, copyrules.MaxFinishedBody+1)
		if bare := readersFormSize(t, marshalListenerEnvelope(t, build(text, nil).ForBroker())); bare > copyrules.MaxFinishedBody {
			t.Fatalf("UNKNOWN: the send takes %d bytes before its stamp, so the hand-off's check is not the one that refuses it", bare)
		}
		return text
	}
	send := func(t *testing.T, d *listenerDeps, fields map[string]any) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		maps.Copy(fields, map[string]any{"source": "dispatch", "source_session": sender, "idempotency_key": key,
			"controller_delivery": contracts.ControllerDeliveryDeliberate})
		request := postJSON(sendRoute, sendBody(fields))
		return serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return sendHandler(d, logger) },
			request.WithContext(withVerifiedPrincipal(testwait.Context(t), rigDispatchPrincipal)))
	}
	refused := func(t *testing.T, met *metrics.Registry, answer *httptest.ResponseRecorder, record map[string]any, handed uint64) {
		t.Helper()
		requireFinishedBodyRefusal(t, answer, record)
		if count := counterValue(t, string(met.Text(finishedBodyRefusedMetric)), finishedBodyRefusedMetric); count != 1 || handed != 0 {
			t.Fatalf("the refused hand-off counted %d refusals and stored %d hand-offs, want one and none", count, handed)
		}
	}
	t.Run("send_to_a_stopped_agent", func(t *testing.T) {
		t.Parallel()
		rig := newHandoffRig(t, 0)
		rig.deps.finishedBodyLimit = true
		met := metrics.New()
		rig.deps.finishedBodyRefused = newFinishedBodyRefusedCounter(met)
		useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
		rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
		rig.beat(t, true, time.Now())
		text := stampedPastTheBound(t, rig.sessions, rig.deps, handoffAgent, "")
		answer, record := send(t, rig.deps, map[string]any{"target_session": handoffAgent, "message": text})
		count, _ := handoffs(t, rig.client, handoffAgent)
		refused(t, met, answer, record, count)
	})
	t.Run("role_marked_send_to_a_finished_role", func(t *testing.T) {
		t.Parallel()
		d, client := answeredKeptRoleDeps(t)
		withFinishedHandoff(t, d)
		d.finishedBodyLimit = true
		met := metrics.New()
		d.finishedBodyRefused = newFinishedBodyRefusedCounter(met)
		useDispatchPrincipal(d, rigDispatchPrincipal)
		const target = "ses_finished_role_bound_target"
		text := stampedPastTheBound(t, d.sessions, d, target, finishedLegionRole)
		answer, record := send(t, d, map[string]any{"target_session": target, "role": finishedLegionRole, "message": text})
		count, _ := handoffs(t, client, finishedRoleSession)
		refused(t, met, answer, record, count)
	})
}
