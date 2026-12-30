//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryUndecidedRecipientAnswerGivesItsFrameBack(t *testing.T) {
	t.Parallel()
	const role = "judged-role"
	type rigState struct {
		rig    *privateRig
		answer *privacyAnswer
		entry  session.SessionEntry
	}
	stored := func(change func(*session.SessionEntry), found bool, err error) func(rigState) {
		return func(state rigState) {
			entry := state.entry
			if change != nil {
				change(&entry)
			}
			state.rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, entry, found, err)
		}
	}
	answered := func(value string) func(rigState) {
		return func(state rigState) {
			started, wall := state.answer.times()
			state.answer.view.Store(&privacySnapshot{value: value, started: started, wall: wall})
		}
	}
	unread := errors.New("the session store cannot answer")
	replaced := func(entry *session.SessionEntry) { entry.AdmissionToken = id.New() }
	allows := bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{}`, PayloadSummary: "projected"}
	partHidden := bus.DispatchSessionAccessAnswer{PartHidden: true}
	for _, row := range []struct {
		name                    string
		answer                  bus.DispatchSessionAccessAnswer
		err                     error
		before, during, reading func(rigState)
		away, own, unasked      bool
		form                    bool
		holder                  string
		outcome                 recipientOutcome
		action                  frameAction
	}{
		{name: "a refused event of a followed topic (control)", outcome: recipientRefused, action: frameDrop},
		{name: "a refused item on the session's own subject", own: true, outcome: recipientRefused, action: frameGiveBack},
		{name: "a refused item on the session's own Dispatch form", form: true, outcome: recipientRefused, action: frameGiveBack},
		{name: "a refused copy of a role that the session holds", own: true, holder: privOwner, outcome: recipientRefused, action: frameGiveBack},
		{name: "an allowed item (control)", answer: allows, outcome: recipientAllowed, action: framePass},
		{name: "Dispatch fails", answer: allows, err: errors.New("the database is unavailable"), action: frameGiveBack},
		{name: "nothing answers", away: true, action: frameGiveBack},
		{name: "this process has no way to ask", unasked: true, action: frameGiveBack},
		{name: "the privacy answer is unknown", answer: allows, before: func(state rigState) { state.answer.view.Store(nil) }, action: frameGiveBack},
		{name: "the registration cannot be read", answer: allows, before: stored(nil, false, unread), action: frameGiveBack},
		{name: "no registration is stored", answer: allows, before: stored(nil, false, nil), action: frameGiveBack},
		{name: "an allowed item without a recorded credential", answer: allows, before: stored(func(entry *session.SessionEntry) { entry.Receiving = nil }, true, nil), action: frameGiveBack},
		{name: "a refusal whose registration cannot be read again", during: stored(nil, false, unread), action: frameGiveBack},
		{name: "a refusal whose registration ended", during: stored(nil, false, nil), action: frameGiveBack},
		{name: "a refusal of an earlier registration", during: stored(replaced, true, nil), action: frameGiveBack},
		{name: "an allowed item of an earlier registration", answer: allows, during: stored(replaced, true, nil), action: frameGiveBack},
		{name: "a refusal once the privacy answer opened", during: answered(bus.PrivacyAnswerOpen), action: frameGiveBack},
		{name: "an allowed item once the privacy answer is unknown", answer: allows, during: func(state rigState) { state.answer.view.Store(nil) }, action: frameGiveBack},
		{name: "a refusal of a role that another session holds", holder: privIntruder, action: frameGiveBack},
		{name: "an allowed item of a role that another session holds", answer: allows, holder: privIntruder, action: frameGiveBack},
		{name: "a refusal of a role's item whose holder registers again while the claim is read", holder: privOwner, reading: stored(replaced, true, nil), action: frameGiveBack},
		{name: "an allowed item of a role whose holder registers again while the claim is read", answer: allows, holder: privOwner, reading: stored(replaced, true, nil), action: frameGiveBack},
		{name: "an allowed item of a role whose holder stays registered while the claim is read (control)", answer: allows, holder: privOwner, reading: stored(nil, true, nil), outcome: recipientAllowed, action: framePass},
		{name: "a role's item that another session holds, with nothing restricted and no Dispatch", away: true, holder: privIntruder, before: answered(bus.PrivacyAnswerOpen), outcome: recipientAllowed, action: framePass},
		{name: "an item with a hidden part on the session's own subject", answer: partHidden, own: true, outcome: recipientPartHidden, action: frameDrop},
		{name: "an item with a hidden part for an earlier registration", answer: partHidden, during: stored(replaced, true, nil), action: frameGiveBack},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state := rigState{rig: newPrivateRig(t)}
			var during atomic.Pointer[func()]
			listenerAccessService(t, state.rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				if change := during.Load(); change != nil {
					(*change)()
				}
				return row.answer, row.err
			})
			state.answer = listenerPrivacyAnswer(t, state.rig.harness.client, bus.PrivacyAnswerRestricted)
			attachPrivacyAnswer(state.rig, state.answer)
			token := listenerCredentialToken(t, state.rig, privOwner, "alice", "INFRA", "PRIV")
			requireStatus(t, state.rig.subscribe(t, token, privOwner), http.StatusOK, "the receiving registration")
			awaitReceivingReports(t, state.rig)
			item := listenerTestEnvelope(infraEvent, "undecided")
			item.Source, item.Payload = "dispatch", `{"key":"INFRA-1"}`
			if row.holder != "" {
				claimer := token
				if row.holder != privOwner {
					claimer = listenerCredentialToken(t, state.rig, row.holder, "outside@example.com", "INFRA")
					requireStatus(t, state.rig.subscribe(t, claimer, row.holder), http.StatusOK, "the role holder's registration")
				}
				requireStatus(t, state.rig.claimAs(t, claimer, row.holder, role), http.StatusOK, "the role claim of "+row.holder)
				awaitReceivingReports(t, state.rig)
				item.Topic = contracts.RoleTopicPrefix + role
			}
			entry, found, err := state.rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
			if err != nil || !found {
				t.Fatalf("read the registration: found=%t err=%v", found, err)
			}
			state.entry = entry
			if row.during != nil {
				change := func() { row.during(state) }
				during.Store(&change)
			}
			cfg := *state.rig.deps.delivery
			if row.away {
				_, elsewhere := testnats.Start(t)
				cfg.sessionAccess = bus.NewDispatchSessionAccess(setupPublishTestClientOn(t, elsewhere))
			}
			if row.reading != nil {
				claims := testnats.StartPublishRewriteRelayOn(t, state.rig.url, "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket, func(request []byte) ([]byte, error) {
					row.reading(state)
					return request, nil
				})
				if cfg.registry, err = store.Open(t.Context(), setupPublishTestClientOn(t, claims.URL()).Conn, store.WithReplicas(1)); err != nil {
					t.Fatalf("open the registry that reads the role's claim: %v", err)
				}
			}
			relays := &sessionRelays{cfg: cfg, sessions: cfg.sessions, logger: cfg.logger}
			arrange := func() {
				state.rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, session.SessionEntry{}, false, nil)()
				answered(bus.PrivacyAnswerRestricted)(state)
				if row.before != nil {
					row.before(state)
				}
			}
			arrange()
			if row.unasked {
				cfg.sessionAccess, relays.cfg.sessionAccess = nil, nil
			}
			if recipient, err := cfg.judgeRecipient(testwait.Context(t), privOwner, item); recipient.outcome != row.outcome {
				t.Errorf("the recipient's outcome = %d (%v), want %d", recipient.outcome, err, row.outcome)
			}
			arrange()
			message := bus.SessionMessage{Subject: infraEvent, Data: marshalListenerEnvelope(t, item)}
			if row.own {
				message.Subject = contracts.LegacyAgentSubject(privOwner)
			}
			if row.form {
				message.Subject = "notifications.dispatch.agent.INFRA." + privOwner
			}
			verdict := relays.recipientWithholds(testwait.Context(t), privOwner, message)
			if verdict.action != row.action {
				t.Fatalf("the frame's verdict = %d (%q), want %d", verdict.action, verdict.reason, row.action)
			}
			if row.action == framePass {
				payload, summary := row.answer.Payload, row.answer.PayloadSummary
				if row.away {
					payload, summary = item.Payload, item.PayloadSummary
				}
				var passed contracts.Envelope
				if err := json.Unmarshal(verdict.data(message.Data), &passed); err != nil || passed.Payload != payload || passed.PayloadSummary != summary {
					t.Errorf("the frame holds the payload %q and the summary %q (%v), want %q and %q", passed.Payload, passed.PayloadSummary, err, payload, summary)
				}
			}
		})
	}
}

func TestARoleSendWhoseHolderRegistersAgainDuringTheQuestionIsUndecided(t *testing.T) {
	t.Parallel()
	const role = "judged-role"
	allows := bus.DispatchSessionAccessAnswer{Allowed: true}
	for _, row := range []struct {
		name                    string
		connectedOnly, replaced bool
		answer                  bus.DispatchSessionAccessAnswer
		status, forwarded, kept int
	}{
		{name: "allowed, connected_only", connectedOnly: true, replaced: true, answer: allows, status: http.StatusServiceUnavailable},
		{name: "refused, connected_only", connectedOnly: true, replaced: true, status: http.StatusServiceUnavailable},
		{name: "allowed, without connected_only", replaced: true, answer: allows, status: http.StatusAccepted, kept: 1},
		{name: "refused to the one registration, connected_only (control)", connectedOnly: true, status: http.StatusConflict},
		{name: "allowed to the one registration, connected_only (control)", connectedOnly: true, answer: allows, status: http.StatusOK, forwarded: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				if row.replaced {
					entry, found, err := rig.deps.sessions.StoredByWriter(ctx, privOwner)
					if err != nil || !found {
						t.Errorf("read the holder's registration: found=%t err=%v", found, err)
					}
					entry.AdmissionToken = id.New()
					rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, entry, true, nil)
				}
				return row.answer, nil
			})
			token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
			requireStatus(t, rig.subscribe(t, token, privOwner), http.StatusOK, "the holder's registration")
			requireStatus(t, rig.claimAs(t, token, privOwner, role), http.StatusOK, "the holder's claim")
			awaitReceivingReports(t, rig)
			publish := dispatchRolePublish(role)
			publish.Payload, publish.ConnectedOnly = new(`{}`), row.connectedOnly
			request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", bytes.NewReader(mustJSON(t, publish)))
			request.Header.Set("Content-Type", "application/json")
			answer := httptest.NewRecorder()
			rig.mux.ServeHTTP(answer, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
			requireStatus(t, answer, row.status, "the send to the role")
			forwarded := len(storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(privOwner)))
			kept := len(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)))
			if forwarded != row.forwarded || kept != row.kept {
				t.Errorf("the send left %d copies for the holder and %d for the next one, want %d and %d", forwarded, kept, row.forwarded, row.kept)
			}
		})
	}
}
