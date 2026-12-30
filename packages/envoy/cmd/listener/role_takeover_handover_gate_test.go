package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	gateReplaced    = "ses_gate_replaced"
	gateClaimant    = "ses_gate_claimant"
	gateRole        = "gate-role"
	gateHeldRole    = "gate-held-role"
	gatePerson      = "ada@example.com"
	gateOther       = "grace@example.com"
	gateService     = "example-fleet"
	gateProject     = "ACME"
	gateNoneToken   = ""
	gateSignIn      = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11"
	gateOtherSignIn = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d12"
)

type gateRig struct {
	*copiesRig
	tokens *brokerTokens
	front  http.Handler
	broker *ciphertokentest.StubBroker
	caller *ciphertokentest.Caller
}

func newGateRig(t *testing.T) *gateRig {
	t.Helper()
	return newGateRigOn(t, newCopiesRig(t))
}

func newGateRigOn(t *testing.T, rig *copiesRig) *gateRig {
	t.Helper()
	rig.deps.dispatchPrincipal = testDispatchPrincipal
	tokens, broker := stubBrokerTokens(t, rig.harness.client)
	gate := &gateRig{copiesRig: rig, tokens: tokens, broker: broker, caller: ciphertokentest.NewCaller(t)}
	gate.front = gate.frontOf(rig.mux)
	return gate
}

func (rig *gateRig) frontOf(routes http.Handler) http.Handler {
	return apiAuth(listenerAPIAuth{brokers: rig.tokens, logger: rig.harness.config.logger}, routes)
}

func (rig *gateRig) personToken(sessionID, person string) string {
	token := "access-token-of-" + sessionID + "-for-" + person
	rig.broker.Says(token, sessionAnswer(sessionID, person, rig.caller.JKT()))
	return token
}

func (rig *gateRig) serviceToken(sessionID, service string) string {
	token := "access-token-of-" + sessionID + "-for-" + service
	rig.broker.Says(token, serviceAnswer(sessionID, service, rig.caller.JKT()))
	return token
}

func (rig *gateRig) namedToken(sessionID, project, person string) string {
	token := "access-token-of-" + sessionID + "-for-" + person + "-on-" + project
	answer := sessionAnswer(sessionID, person, rig.caller.JKT())
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{project}
	rig.broker.Says(token, answer)
	return token
}

func (rig *gateRig) consentedToken(sessionID, person, signIn string) string {
	token := "access-token-of-" + sessionID + "-for-" + person + "-signed-in-as-" + signIn
	answer := sessionAnswer(sessionID, person, rig.caller.JKT())
	answer.ProjectScope, answer.Scope, answer.SignIn = ciphertoken.ProjectScopeConsented, "person", signIn
	rig.broker.Says(token, answer)
	return token
}

func (rig *gateRig) boxToken(sessionID, person string) string {
	token := "access-token-of-" + sessionID + "-for-" + person + "-on-their-box"
	answer := sessionAnswer(sessionID, person, rig.caller.JKT())
	answer.CredentialCreatedAt = 1797699775
	rig.broker.Says(token, answer)
	return token
}

func (rig *gateRig) personPodToken(sessionID, person, project string) string {
	token := "access-token-of-" + sessionID + "-for-" + person + "-in-a-pod-on-" + project
	answer := sessionAnswer(sessionID, person, rig.caller.JKT())
	answer.Projects = []string{project}
	rig.broker.Says(token, answer)
	return token
}

func (rig *gateRig) entryNoProjectToken(sessionID, person string) string {
	token := "access-token-of-" + sessionID + "-for-" + person + "-on-no-project"
	answer := sessionAnswer(sessionID, person, rig.caller.JKT())
	answer.ProjectScope = ciphertoken.ProjectScopeNamed
	rig.broker.Says(token, answer)
	return token
}

func (rig *gateRig) postOn(t *testing.T, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	if token == gateNoneToken {
		rig.mux.ServeHTTP(recorder, postJSON(path, body))
		return recorder
	}
	rig.front.ServeHTTP(recorder, brokerTokenRequest(t, rig.caller, http.MethodPost, path, token, body))
	return recorder
}

func (rig *gateRig) registerOn(t *testing.T, token, sessionID string) {
	t.Helper()
	body := map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"title":           "a checked session",
		"topics":          []string{},
		"delivery":        map[string]any{"consumer": true, "epoch": "epoch-" + sessionID},
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if recorder := rig.postOn(t, token, "/v1/interests/subscribe", string(encoded)); recorder.Code != http.StatusOK {
		t.Fatalf("register %s: status %d %s; want 200", sessionID, recorder.Code, recorder.Body.String())
	}
}

func (rig *gateRig) claimOn(t *testing.T, token string) []string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": gateClaimant, "role": gateRole, "previous_session_id": gateReplaced})
	if err != nil {
		t.Fatal(err)
	}
	recorder := rig.postOn(t, token, "/v1/roles/set", string(body))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s naming %s: status %d %s; want 200", gateClaimant, gateRole, gateReplaced, recorder.Code, recorder.Body.String())
	}
	var answer roleSetResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", recorder.Body.String(), err)
	}
	return answer.Warnings
}

func (rig *gateRig) replacedUnread(t *testing.T, token string) (string, string, string, map[string]uint64) {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
	rig.registerOn(t, token, gateReplaced)
	grantRoleClaim(t, rig.mux, gateReplaced, gateHeldRole, "", false)
	read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
	unread := rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced)
	role := rig.publish(t, gateHeldRole, "", "an unread role message of "+gateHeldRole, gateReplaced)
	seqs := copiesSeqs(t, receiveFrames(t, standIn, 3), read, unread, role)
	awaitAckState(t, rig.consumers, gateReplaced, 2, seqs[read])
	rig.crash(t, gateReplaced, standIn)
	rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
	if _, state := rig.harness.sessions.Lookup(gateReplaced); state != session.Unresponsive {
		t.Fatalf("%s reads %s past its live window; want %s", gateReplaced, state, session.Unresponsive)
	}
	return read, unread, role, seqs
}

func (rig *gateRig) claimantReceives(t *testing.T, token string, claimsAs func() string, want ...string) ([]string, copiesReceived) {
	t.Helper()
	taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
	rig.registerOn(t, token, gateClaimant)
	if claimsAs != nil {
		token = claimsAs()
	}
	warnings := rig.claimOn(t, token)
	received := rig.watch(t, taker, gateClaimant, gateRole, want...)
	rig.sweepPass()
	for eventID, n := range rig.watch(t, taker, gateClaimant, gateRole) {
		received[eventID] += n
	}
	return warnings, received
}

func gateWarning(warnings []string) (string, bool) {
	for _, warning := range warnings {
		if strings.Contains(warning, gateReplaced) && strings.Contains(warning, "no message of") {
			return warning, true
		}
	}
	return "", false
}

func gateClaimDrainHeld(role string) bool { return role == gateRole }

func TestTheHandoverGateHandsOverOnlyBetweenSessionsOfOnePrincipal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		replaced, claimant func(rig *gateRig, sessionID string) string
		claimsAs           func(rig *gateRig, sessionID string) string
		handedOver         bool
		principal          string
	}{
		{
			name:       "a allowed: both sessions act for one person",
			replaced:   func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			claimant:   func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			handedOver: true,
			principal:  "person:" + gatePerson,
		},
		{
			name:       "a allowed: both sessions act for one service",
			replaced:   func(rig *gateRig, s string) string { return rig.serviceToken(s, gateService) },
			claimant:   func(rig *gateRig, s string) string { return rig.serviceToken(s, gateService) },
			handedOver: true,
			principal:  "service:" + gateService,
		},
		{
			name:       "a allowed: both sessions are one project entry's, acting for one person",
			replaced:   func(rig *gateRig, s string) string { return rig.namedToken(s, gateProject, gatePerson) },
			claimant:   func(rig *gateRig, s string) string { return rig.namedToken(s, gateProject, gatePerson) },
			handedOver: true,
			principal:  "named:" + gateProject + ":" + gatePerson,
		},
		{
			name:       "a allowed: both sessions are one Dispatch sign-in's",
			replaced:   func(rig *gateRig, s string) string { return rig.consentedToken(s, gatePerson, gateSignIn) },
			claimant:   func(rig *gateRig, s string) string { return rig.consentedToken(s, gatePerson, gateSignIn) },
			handedOver: true,
			principal:  "consented:" + gatePerson + ":" + gateSignIn,
		},
		{
			name:       "a allowed: a session moved from the person's box into the person's pod",
			replaced:   func(rig *gateRig, s string) string { return rig.boxToken(s, gatePerson) },
			claimant:   func(rig *gateRig, s string) string { return rig.personPodToken(s, gatePerson, gateProject) },
			handedOver: true,
			principal:  "person:" + gatePerson,
		},
		{
			name:     "b refused: an entry's token naming the person and no project names the person's box session",
			replaced: func(rig *gateRig, s string) string { return rig.boxToken(s, gatePerson) },
			claimant: func(rig *gateRig, s string) string { return rig.entryNoProjectToken(s, gatePerson) },
		},
		{
			name:     "b refused: a service's session names a person's session",
			replaced: func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			claimant: func(rig *gateRig, s string) string { return rig.serviceToken(s, gateService) },
		},
		{
			name:     "b refused: one person's session names another person's session",
			replaced: func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			claimant: func(rig *gateRig, s string) string { return rig.personToken(s, gateOther) },
		},
		{
			name:     "b refused: a project entry's session acting for a person names that person's own session",
			replaced: func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			claimant: func(rig *gateRig, s string) string { return rig.namedToken(s, gateProject, gatePerson) },
		},
		{
			name:     "b refused: one Dispatch sign-in's session names another sign-in's of the same person",
			replaced: func(rig *gateRig, s string) string { return rig.consentedToken(s, gatePerson, gateSignIn) },
			claimant: func(rig *gateRig, s string) string { return rig.consentedToken(s, gatePerson, gateOtherSignIn) },
		},
		{
			name:     "b refused: a Dispatch sign-in's session names its person's own session",
			replaced: func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			claimant: func(rig *gateRig, s string) string { return rig.consentedToken(s, gatePerson, gateSignIn) },
		},
		{
			name:     "c refused: the replaced session registered on a credential that proves no principal",
			replaced: func(*gateRig, string) string { return gateNoneToken },
			claimant: func(rig *gateRig, s string) string { return rig.serviceToken(s, gateService) },
		},
		{
			name:     "d refused: the claimant registered as one person and claims as the replaced session's",
			replaced: func(rig *gateRig, s string) string { return rig.personToken(s, gateOther) },
			claimant: func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			claimsAs: func(rig *gateRig, s string) string { return rig.personToken(s, gateOther) },
		},
		{
			name:     "e refused: a claim on a credential that proves no principal names a person's session",
			replaced: func(rig *gateRig, s string) string { return rig.personToken(s, gatePerson) },
			claimant: func(*gateRig, string) string { return gateNoneToken },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			read, unread, role, seqs := rig.replacedUnread(t, row.replaced(rig, gateReplaced))
			before := rig.harness.logs.String()
			var claimsAs func() string
			if row.claimsAs != nil {
				claimsAs = func() string { return row.claimsAs(rig, gateClaimant) }
			}
			warnings, received := rig.claimantReceives(t, row.claimant(rig, gateClaimant), claimsAs, wantIf(row.handedOver, unread)...)
			logged := strings.TrimPrefix(rig.harness.logs.String(), before)
			warning, warned := gateWarning(warnings)

			if row.handedOver {
				t.Run("case: the claimant receives the replaced session's unread direct message", func(t *testing.T) {
					copiesRequireEach(t, received, gateClaimant, unread)
				})
				t.Run("case: the unread message of the role the replaced session held waits on that role's kept lane", func(t *testing.T) {
					if n := rig.keptCopiesOf(t, gateHeldRole, role); n != 1 {
						t.Errorf("role %s's kept lane holds %d copies of %s; want exactly one", gateHeldRole, n, role)
					}
				})
				t.Run("control: the claimant receives none of what the replaced session read, and the claim warns of nothing", func(t *testing.T) {
					copiesRequireNone(t, received, gateClaimant, read)
					if warned {
						t.Errorf("the claim warned %q; want no warning about %s's messages", warning, gateReplaced)
					}
				})
				t.Run("control: the role holds the handover record", func(t *testing.T) {
					if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
						t.Errorf("role %s holds %d handover records from %s to %s; want exactly one", gateRole, n, gateReplaced, gateClaimant)
					}
				})
				t.Run("control: the successor read names the claimant, for the principal both registered as", func(t *testing.T) {
					successors, recorder := readSuccessors(t, rig.mux, gateReplaced)
					requireStatus(t, recorder, http.StatusOK, "the successors of "+gateReplaced)
					if !slices.Equal(successors.Successors, []string{gateClaimant}) || successors.Principal != row.principal {
						t.Errorf("the successors of %s = %v for %q; want [%s] for %q", gateReplaced, successors.Successors, successors.Principal, gateClaimant, row.principal)
					}
				})
				return
			}
			t.Run("case: the successor read names no session, so Dispatch refuses the claimant's reply to the replaced session's deliveries", func(t *testing.T) {
				successors, recorder := readSuccessors(t, rig.mux, gateReplaced)
				requireStatus(t, recorder, http.StatusOK, "the successors of "+gateReplaced)
				if len(successors.Successors) != 0 {
					t.Errorf("the successors of %s = %v for %q; want none", gateReplaced, successors.Successors, successors.Principal)
				}
			})
			t.Run("case: the claim stands and warns that no message of the replaced session is handed over", func(t *testing.T) {
				if !warned {
					t.Errorf("the claim's warnings are %q; want one naming %s and saying no message of it is handed over", warnings, gateReplaced)
				}
			})
			t.Run("case: the role holds no handover record", func(t *testing.T) {
				if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 0 {
					t.Errorf("role %s holds %d handover records from %s to %s; want none", gateRole, n, gateReplaced, gateClaimant)
				}
			})
			t.Run("case: the claimant receives none of the replaced session's direct messages", func(t *testing.T) {
				copiesRequireNone(t, received, gateClaimant, read, unread)
				if n := rig.handedOverCopies(t, gateClaimant, unread); n != 0 {
					t.Errorf("%s's own subject holds %d copies of %s; want none", gateClaimant, n, unread)
				}
			})
			t.Run("case: the unread message of the role the replaced session held is copied nowhere", func(t *testing.T) {
				if n := rig.keptCopiesOf(t, gateHeldRole, role); n != 0 {
					t.Errorf("role %s's kept lane holds %d copies of %s; want none", gateHeldRole, n, role)
				}
			})
			t.Run("case: the replaced session's consumer still holds its unread messages unacknowledged", func(t *testing.T) {
				rig.requireUnacknowledged(t, gateReplaced, seqs, unread, role)
			})
			t.Run("case: the listener logs the refusal once at INFO, naming the role and both sessions", func(t *testing.T) {
				lines := 0
				for _, line := range strings.Split(logged, "\n") {
					if !strings.Contains(line, "hands over no message of the session it replaces") {
						continue
					}
					lines++
					for _, want := range []string{`"level":"INFO"`, `"role":"` + gateRole + `"`, `"previous_session_id":"` + gateReplaced + `"`, `"session_id":"` + gateClaimant + `"`} {
						if !strings.Contains(line, want) {
							t.Errorf("the refusal line %s lacks %s", line, want)
						}
					}
				}
				if lines != 1 {
					t.Errorf("the listener logged %d refusal lines; want one: %s", lines, logged)
				}
			})
		})
	}
}

func wantIf(want bool, eventIDs ...string) []string {
	if !want {
		return nil
	}
	return eventIDs
}

func TestTheHandoverGateRefusesWhatNoRegistrationAttests(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	storeClock := clocktest.Held()
	known := openKnownSessionsOn(t, client.Conn, storeClock.Now)
	request := httptest.NewRequest(http.MethodPost, "/v1/roles/set", nil)
	if principal := requestPrincipal(request); principal != "" {
		t.Fatalf("a request presenting no credential acts for %q; want no principal", principal)
	}
	register := func(t *testing.T, sessionIDs ...string) {
		t.Helper()
		registerAs(t, known, "", sessionIDs...)
	}
	writtenByAnEarlierBuild := func(t *testing.T, sessionID string) {
		t.Helper()
		kv, err := client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatalf("open the known-session bucket: %v", err)
		}
		value, err := json.Marshal(map[string]any{"session_id": sessionID, "topics": []string{}, "last_seen": storeClock.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(sessionID, value); err != nil {
			t.Fatalf("write %s's record as an earlier build does: %v", sessionID, err)
		}
	}
	refused := func(t *testing.T, known *session.KnownSessions, replaced, claimant, reason string) {
		t.Helper()
		why, verdict, err := handoverRefusal(t.Context(), clocktest.Held(), request, known, replaced, claimant, false)
		if err != nil || verdict != passRefused || why == "" || !strings.Contains(why, reason) {
			t.Errorf("handoverRefusal(%s replaced by %s) = %q, verdict %d, %v; want a refusal (passRefused) saying %q", replaced, claimant, why, verdict, err, reason)
		}
	}
	unjudged := func(t *testing.T, known *session.KnownSessions, replaced, claimant string) {
		t.Helper()
		why, verdict, err := handoverRefusal(t.Context(), clocktest.Held(), request, known, replaced, claimant, false)
		if why != "" || verdict == passCopies || verdict == passPending || !errors.Is(err, errHandoverUnjudged) {
			t.Errorf("handoverRefusal(%s replaced by %s) = %q, verdict %d, %v; want no record written and %v, for the claim to be made again", replaced, claimant, why, verdict, err, errHandoverUnjudged)
		}
	}
	unrecorded := func(sessionID string) string {
		return "the record of " + sessionID + " names no principal that a registration through a listener of this build recorded"
	}

	t.Run("case: an open store holds no record of the replaced session, so the handover is pending", func(t *testing.T) {
		register(t, "ses_gate_unit_claimant_a")
		why, verdict, err := handoverRefusal(t.Context(), clocktest.Held(), request, known, "ses_gate_unit_never", "ses_gate_unit_claimant_a", false)
		if why != "" || verdict != passPending || err != nil {
			t.Errorf("handoverRefusal(ses_gate_unit_never replaced by ses_gate_unit_claimant_a) = %q, verdict %d, %v; want the handover pending (passPending)", why, verdict, err)
		}
	})
	t.Run("case: an open store holds no record of the replaced session, nor one of the claimant's principal", func(t *testing.T) {
		unjudged(t, known, "ses_gate_unit_never", "ses_gate_unit_unregistered")
	})
	t.Run("case: an open store holds no record of the replaced session, and the claim's credential acts for another principal than the claimant's", func(t *testing.T) {
		registerAs(t, known, "service:example-fleet", "ses_gate_unit_claimant_h")
		refused(t, known, "ses_gate_unit_never", "ses_gate_unit_claimant_h", "ses_gate_unit_claimant_h")
	})
	t.Run("case: a listener of an earlier build wrote the replaced session's record last", func(t *testing.T) {
		register(t, "ses_gate_unit_claimant_b")
		writtenByAnEarlierBuild(t, "ses_gate_unit_earlier")
		refused(t, known, "ses_gate_unit_earlier", "ses_gate_unit_claimant_b", unrecorded("ses_gate_unit_earlier"))
	})
	t.Run("case: a hidden session's record names no principal, and the claimant's own side is judged before it", func(t *testing.T) {
		registerAs(t, known, "service:example-fleet", "ses_gate_unit_claimant_i")
		writtenByAnEarlierBuild(t, "ses_gate_unit_hidden")
		why, verdict, err := handoverRefusal(t.Context(), clocktest.Held(), request, known, "ses_gate_unit_hidden", "ses_gate_unit_claimant_i", true)
		if err != nil || verdict != passRefused || !strings.Contains(why, "ses_gate_unit_claimant_i") {
			t.Errorf("handoverRefusal = %q, verdict %d, %v; want a refusal (passRefused) for what the claimant registered as", why, verdict, err)
		}
		if why, verdict, err := handoverRefusal(t.Context(), clocktest.Held(), request, known, "ses_gate_unit_hidden", "ses_gate_unit_unregistered", true); why != "" || verdict != passRefused || !errors.Is(err, errHandoverUnjudged) {
			t.Errorf("handoverRefusal = %q, verdict %d, %v; want %v for a claimant with no registration", why, verdict, err, errHandoverUnjudged)
		}
	})
	t.Run("case: a registration as another principal cleared the replaced session's record", func(t *testing.T) {
		register(t, "ses_gate_unit_claimant_g")
		registerAs(t, known, "service:example-fleet", "ses_gate_unit_cleared")
		if _, err := known.AdmitRegistration(testwait.Context(t), "ses_gate_unit_cleared", "service:another-fleet", nil, nil); err != nil {
			t.Fatalf("admit ses_gate_unit_cleared's registration as another principal: %v", err)
		}
		refused(t, known, "ses_gate_unit_cleared", "ses_gate_unit_claimant_g", unrecorded("ses_gate_unit_cleared"))
	})
	t.Run("case: the listener keeps no known-session store", func(t *testing.T) {
		refused(t, nil, "ses_gate_unit_any", "ses_gate_unit_claimant_c", knownBucketNotOpenRefusal)
	})
	t.Run("case: the claimant's own registration is not recorded with its principal yet", func(t *testing.T) {
		register(t, "ses_gate_unit_replaced_d")
		unjudged(t, known, "ses_gate_unit_replaced_d", "ses_gate_unit_unregistered")
		writtenByAnEarlierBuild(t, "ses_gate_unit_claimant_earlier")
		unjudged(t, known, "ses_gate_unit_replaced_d", "ses_gate_unit_claimant_earlier")
	})
	t.Run("case: a store whose bucket is not open", func(t *testing.T) {
		refused(t, &session.KnownSessions{}, "ses_gate_unit_replaced_d", "ses_gate_unit_claimant_e", "known-session bucket (envoy_known_sessions) is not open")
	})
	t.Run("control: both sessions registered on no credential, and the claim presents none", func(t *testing.T) {
		register(t, "ses_gate_unit_replaced_f", "ses_gate_unit_claimant_f")
		if why, verdict, err := handoverRefusal(t.Context(), clocktest.Held(), request, known, "ses_gate_unit_replaced_f", "ses_gate_unit_claimant_f", false); why != "" || verdict != passCopies || err != nil {
			t.Errorf("handoverRefusal = %q, verdict %d, %v; want the handover to stand (passCopies)", why, verdict, err)
		}
	})
}

func TestAHandoverPassReadsAStoreThatCannotAnswerAsAnError(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	const previous, successor, stranger = "ses_gate_stands_previous", "ses_gate_stands_successor", "ses_gate_stands_stranger"
	registerAs(t, known, "service:example-fleet", previous, successor)
	registerAs(t, known, "service:another-fleet", stranger)

	for _, row := range []struct {
		name  string
		known *session.KnownSessions
	}{
		{name: "case: a store whose bucket is not open", known: &session.KnownSessions{}},
		{name: "case: the listener keeps no known-session store", known: nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			principal, verdict, err := handoverStands(t.Context(), clocktest.Held(), row.known, previous, successor)
			if !errors.Is(err, session.ErrKnownSessionsUnavailable) || verdict == passCopies || principal != "" {
				t.Errorf("handoverStands = %q, verdict %d, %v; want no principal, no copy, and %v", principal, verdict, err, session.ErrKnownSessionsUnavailable)
			}
		})
	}
	t.Run("control: both sessions registered as one principal through an open store", func(t *testing.T) {
		principal, verdict, err := handoverStands(t.Context(), clocktest.Held(), known, previous, successor)
		if err != nil || verdict != passCopies || principal != "service:example-fleet" {
			t.Errorf("handoverStands = %q, verdict %d, %v; want service:example-fleet, passCopies, no error", principal, verdict, err)
		}
	})
	t.Run("control: the successor registered as another principal through an open store", func(t *testing.T) {
		if _, verdict, err := handoverStands(t.Context(), clocktest.Held(), known, previous, stranger); err != nil || verdict != passRefused {
			t.Errorf("handoverStands = verdict %d, %v; want passRefused, no error", verdict, err)
		}
	})
	t.Run("control: an open store holds no record of the replaced session", func(t *testing.T) {
		if _, verdict, err := handoverStands(t.Context(), clocktest.Held(), known, "ses_gate_stands_never", successor); err != nil || verdict != passPending {
			t.Errorf("handoverStands = verdict %d, %v; want passPending, no error", verdict, err)
		}
	})
}

func TestAHandoverEndsWhenTheReplacedSessionRegistersAsAnotherPrincipal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		registered string
		handedOver bool
	}{
		{name: "case: it registers again as another person", registered: gateOther},
		{name: "control: it registers again as the same person", registered: gatePerson, handedOver: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
			read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
			unread := rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced)
			seqs := copiesSeqs(t, receiveFrames(t, standIn, 2), read, unread)
			awaitAckState(t, rig.consumers, gateReplaced, 1, seqs[read])

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			if warning, warned := gateWarning(rig.claimOn(t, token)); warned {
				t.Fatalf("the claim of one person's session naming that person's other session warned %q", warning)
			}
			if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
				t.Fatalf("role %s holds %d handover records from %s to %s; want exactly one", gateRole, n, gateReplaced, gateClaimant)
			}

			rig.registerOn(t, rig.personToken(gateReplaced, row.registered), gateReplaced)
			rig.crash(t, gateReplaced, standIn)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			rig.sweepPass()
			received := rig.watch(t, taker, gateClaimant, gateRole, wantIf(row.handedOver, unread)...)
			successors, recorder := readSuccessors(t, rig.mux, gateReplaced)
			requireStatus(t, recorder, http.StatusOK, "the successors of "+gateReplaced)

			if row.handedOver {
				copiesRequireEach(t, received, gateClaimant, unread)
				if !slices.Equal(successors.Successors, []string{gateClaimant}) {
					t.Errorf("the successors of %s = %v; want [%s]", gateReplaced, successors.Successors, gateClaimant)
				}
				return
			}
			copiesRequireNone(t, received, gateClaimant, unread)
			if n := rig.handedOverCopies(t, gateClaimant, unread); n != 0 {
				t.Errorf("%s's own subject holds %d copies of %s; want none", gateClaimant, n, unread)
			}
			rig.requireUnacknowledged(t, gateReplaced, seqs, unread)
			if len(successors.Successors) != 0 {
				t.Errorf("the successors of %s = %v; want none: it last registered as another person than %s", gateReplaced, successors.Successors, gateClaimant)
			}
		})
	}
}

func TestAHandoverPassEndsWhenASessionRegistersAsAnotherPrincipalWhileItRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		registered string
		both       bool
	}{
		{name: "case: the claimant registers again as another person just before the pass's first copy", registered: gateOther},
		{name: "control: the claimant registers again as the same person just before the pass's first copy", registered: gatePerson, both: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
			read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
			first := rig.sendDirect(t, gateReplaced, "dispatch", "the first unread message to "+gateReplaced)
			seqs := copiesSeqs(t, receiveFrames(t, standIn, 2), read, first)
			awaitAckState(t, rig.consumers, gateReplaced, 1, seqs[read])

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			if warning, warned := gateWarning(rig.claimOn(t, token)); warned {
				t.Fatalf("the claim of one person's session naming that person's other session warned %q", warning)
			}
			second := rig.sendDirect(t, gateReplaced, "dispatch", "the second unread message to "+gateReplaced)
			for eventID, seq := range copiesSeqs(t, receiveFrames(t, standIn, 1), second) {
				seqs[eventID] = seq
			}
			registered := false
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld, beforeCopy: func(_, previous string, _ uint64) error {
				if previous == gateReplaced && !registered {
					registered = true
					rig.registerOn(t, rig.personToken(gateClaimant, row.registered), gateClaimant)
				}
				return nil
			}})
			rig.crash(t, gateReplaced, standIn)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			rig.sweepPass()
			if !registered {
				t.Fatalf("the sweep's pass reached no copy of %s's messages", gateReplaced)
			}
			want := wantIf(row.both, first, second)
			received := rig.watch(t, taker, gateClaimant, gateRole, want...)

			if row.both {
				copiesRequireEach(t, received, gateClaimant, first, second)
				return
			}
			copiesRequireNone(t, received, gateClaimant, first, second)
			for _, eventID := range []string{first, second} {
				if n := rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
					t.Errorf("%s's own subject holds %d copies of %s after it registered as another person; want none", gateClaimant, n, eventID)
				}
			}
			rig.requireUnacknowledged(t, gateReplaced, seqs, first, second)
		})
	}
}

func TestAHandoverPassEndsWhenTheReplacedSessionRegistersAgainWhileItRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		returns bool
	}{
		{name: "case: the replaced session registers again just before the pass's first copy", returns: true},
		{name: "control: nothing registers while the pass runs"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			replacedToken := rig.personToken(gateReplaced, gatePerson)
			standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, replacedToken, gateReplaced)
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
			read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
			first := rig.sendDirect(t, gateReplaced, "dispatch", "the first unread message to "+gateReplaced)
			second := rig.sendDirect(t, gateReplaced, "dispatch", "the second unread message to "+gateReplaced)
			seqs := copiesSeqs(t, receiveFrames(t, standIn, 3), read, first, second)
			awaitAckState(t, rig.consumers, gateReplaced, 2, seqs[read])

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			if warning, warned := gateWarning(rig.claimOn(t, token)); warned {
				t.Fatalf("the claim of one person's session naming that person's other session warned %q", warning)
			}
			reached := false
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld, beforeCopy: func(_, previous string, _ uint64) error {
				if previous == gateReplaced && !reached {
					reached = true
					if row.returns {
						rig.registerOn(t, replacedToken, gateReplaced)
					}
				}
				return nil
			}})
			rig.crash(t, gateReplaced, standIn)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			rig.sweepPass()
			if !reached {
				t.Fatalf("the sweep's pass reached no copy of %s's messages", gateReplaced)
			}
			received := rig.watch(t, taker, gateClaimant, gateRole, wantIf(!row.returns, first, second)...)

			if !row.returns {
				copiesRequireEach(t, received, gateClaimant, first, second)
				return
			}
			if _, state := rig.harness.sessions.Lookup(gateReplaced); state != session.Live {
				t.Fatalf("%s reads %s after it registered again; the case needs it live", gateReplaced, state)
			}
			copiesRequireNone(t, received, gateClaimant, first, second)
			for _, eventID := range []string{first, second} {
				if n := rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
					t.Errorf("%s's own subject holds %d copies of %s after %s registered again; want none", gateClaimant, n, eventID, gateReplaced)
				}
			}
			rig.requireUnacknowledged(t, gateReplaced, seqs, first, second)
		})
	}
}

func TestARegistrationThatLeavesAnotherPrincipalRecordedIsAnswered503(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_gate_registration_unrecorded"
	for _, row := range []struct {
		name      string
		refused   bool
		registers func(rig *gateRig) string
		status    int
		stored    string
	}{
		{
			name:      "case: the session registers again as a person and the bucket takes no write",
			refused:   true,
			registers: func(rig *gateRig) string { return rig.personToken(sessionID, gatePerson) },
			status:    http.StatusServiceUnavailable,
			stored:    "service:" + gateService,
		},
		{
			name:      "control: the session registers again as the same service and the bucket takes no write",
			refused:   true,
			registers: func(rig *gateRig) string { return rig.serviceToken(sessionID, gateService) },
			status:    http.StatusOK,
			stored:    "service:" + gateService,
		},
		{
			name:      "control: the session registers again as a person and the bucket takes the write",
			registers: func(rig *gateRig) string { return rig.personToken(sessionID, gatePerson) },
			status:    http.StatusOK,
			stored:    "person:" + gatePerson,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			rig.registerOn(t, rig.serviceToken(sessionID, gateService), sessionID)
			if row.refused {
				js := rig.harness.client.JS()
				info, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
				if err != nil {
					t.Fatalf("read the known-session stream: %v", err)
				}
				info.Config.MaxMsgSize = 1
				if _, err := js.UpdateStream(&info.Config); err != nil {
					t.Fatalf("make the known-session stream take no write: %v", err)
				}
			}
			recorder := rig.registerTitled(t, row.registers(rig), sessionID, "a session registered again")
			if recorder.Code != row.status {
				t.Errorf("the registration answered %d %s; want %d", recorder.Code, recorder.Body.String(), row.status)
			}
			if row.status == http.StatusServiceUnavailable && recorder.Header().Get("Retry-After") != "1" {
				t.Errorf("the 503 carries Retry-After %q; want 1", recorder.Header().Get("Retry-After"))
			}
			wantTitle := "a session registered again"
			if row.status == http.StatusServiceUnavailable {
				wantTitle = "a checked session"
			}
			if entry, err := rig.harness.sessions.Get(sessionID); err != nil || entry.Title != wantTitle {
				t.Errorf("the session's entry after the registration = %+v, %v; want the title %q", entry, err, wantTitle)
			}
			record, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
			if err != nil || !found {
				t.Fatalf("read %s's record from the bucket's leader: found %t, %v", sessionID, found, err)
			}
			if record.Principal != row.stored {
				t.Errorf("the bucket's record names %q; want %q", record.Principal, row.stored)
			}
		})
	}
}

func TestAFirstRegistrationWhoseRecordTheBucketRefusesIsAnsweredTheStoresRefusal(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_gate_first_registration_refused"
	rig := newGateRig(t)
	js := rig.harness.client.JS()
	info, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("read the known-session stream: %v", err)
	}
	info.Config.MaxMsgSize = 1
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatalf("make the known-session stream take no write: %v", err)
	}
	recorder := rig.registerTitled(t, rig.serviceToken(sessionID, gateService), sessionID, "a first registration")
	if recorder.Code != http.StatusRequestEntityTooLarge || recorder.Header().Get("Retry-After") != "" {
		t.Errorf("the first registration through a bucket that takes no write answered %d (Retry-After %q) %s; want the store's own refusal, 413 with no Retry-After",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if _, found, err := rig.deps.known.Read(testwait.Context(t), sessionID); err != nil || found {
		t.Errorf("read %s's record from the bucket's leader: found %t, %v; want no record and no error", sessionID, found, err)
	}
}

func (rig *gateRig) registerTitled(t *testing.T, token, sessionID, title string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"title":           title,
		"topics":          []string{},
		"delivery":        map[string]any{"consumer": true, "epoch": "epoch-" + sessionID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rig.postOn(t, token, "/v1/interests/subscribe", string(body))
}

//nolint:paralleltest // it resets and backdates knownBucketNotOpenWarnings, the one package-level memory of when the listener last warned that the known-session bucket is not open, which every registration through such a listener reads and writes (warnKnownBucketNotOpen).
func TestARegistrationThroughAListenerWhoseKnownSessionBucketIsNotOpenIsAdmittedWithAWarning(t *testing.T) {
	const line = "listener registered a session with no principal recorded"
	rig := newGateRig(t)
	routeClock := clocktest.Held()
	rig.deps.clock = routeClock
	token := rig.personToken(gateClaimant, gatePerson)
	rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
	rig.registerOn(t, token, gateClaimant)
	open := rig.deps.known
	rig.deps.known = &session.KnownSessions{}
	t.Cleanup(func() { rig.deps.known = open })
	knownBucketNotOpenWarnings.mu.Lock()
	knownBucketNotOpenWarnings.last, knownBucketNotOpenWarnings.held = time.Time{}, 0
	knownBucketNotOpenWarnings.mu.Unlock()
	before, found, err := open.Read(testwait.Context(t), gateClaimant)
	if err != nil || !found || before.Principal != "person:"+gatePerson {
		t.Fatalf("%s's record before the registrations = %+v, found %t, %v; the case needs it naming person:%s", gateClaimant, before, found, err, gatePerson)
	}
	logged := func() []string {
		var lines []string
		for _, entry := range strings.Split(rig.harness.logs.String(), "\n") {
			if strings.Contains(entry, line) {
				lines = append(lines, entry)
			}
		}
		return lines
	}
	registerWarned := func(t *testing.T, title string) {
		t.Helper()
		recorder := rig.registerTitled(t, token, gateClaimant, title)
		if recorder.Code != http.StatusOK {
			t.Fatalf("the registration answered %d %s; want 200", recorder.Code, recorder.Body.String())
		}
		var answer listenerwire.SubscribeResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the registration's answer %s: %v", recorder.Body.String(), err)
		}
		if !slices.Contains(answer.Warnings, knownBucketNotOpenWarning) {
			t.Errorf("the registration's warnings are %q; want %q", answer.Warnings, knownBucketNotOpenWarning)
		}
		if entry, err := rig.harness.sessions.Get(gateClaimant); err != nil || entry.Title != title {
			t.Errorf("the session's entry after the registration = %+v, %v; want the title %q", entry, err, title)
		}
	}

	t.Run("case: each registration is admitted with the warning, and writes no record", func(t *testing.T) {
		registerWarned(t, "registered with the bucket shut")
		registerWarned(t, "a heartbeat with the bucket shut")
		after, found, err := open.Read(testwait.Context(t), gateClaimant)
		if err != nil || !found || after.Principal != before.Principal || after.LastSeen != before.LastSeen || after.Title != before.Title {
			t.Errorf("%s's record after the registrations = %+v, found %t, %v; want it as it was, %+v", gateClaimant, after, found, err, before)
		}
	})
	t.Run("case: the listener logs the registrations once a minute, counting what it held back", func(t *testing.T) {
		if lines := logged(); len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[0], `"held_back":0`) {
			t.Fatalf("the listener logged %q for two registrations within a minute; want one WARN line holding back none", lines)
		}
		routeClock.Advance(2 * time.Minute)
		registerWarned(t, "registered a minute later")
		if lines := logged(); len(lines) != 2 || !strings.Contains(lines[1], `"held_back":1`) {
			t.Errorf("the listener logged %q once a minute had passed; want a second line holding back one", lines)
		}
	})
	t.Run("case: a claim naming the session it replaces stands, warns why, and hands nothing over", func(t *testing.T) {
		warning, warned := gateWarning(rig.claimOn(t, token))
		if !warned || !strings.Contains(warning, knownBucketNotOpenRefusal) {
			t.Errorf("the claim's warning is %q; want one naming %s and saying %q", warning, gateReplaced, knownBucketNotOpenRefusal)
		}
		if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 0 {
			t.Errorf("role %s holds %d handover records from %s to %s; want none", gateRole, n, gateReplaced, gateClaimant)
		}
	})
	t.Run("control: a registration through the store whose bucket is open records its principal, with no such warning", func(t *testing.T) {
		rig.deps.known = open
		recorder := rig.registerTitled(t, token, gateClaimant, "registered with the bucket open")
		if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), "is not recorded, since this listener's known-session bucket") {
			t.Fatalf("the registration answered %d %s; want 200 with no warning of a shut bucket", recorder.Code, recorder.Body.String())
		}
		after, found, err := open.Read(testwait.Context(t), gateClaimant)
		if err != nil || !found || after.Title != "registered with the bucket open" || after.Principal != "person:"+gatePerson || !after.PrincipalRecorded {
			t.Errorf("%s's record after the registration = %+v, found %t, %v; want it written, naming person:%s", gateClaimant, after, found, err, gatePerson)
		}
	})
	t.Run("case: a session that registered with the bucket shut has no record after an interest change, so a claim naming it is pending", func(t *testing.T) {
		const shut, role, topic = "ses_gate_registered_shut", "gate-shut-role", "notifications.team.gate-shut"
		shutToken := rig.personToken(shut, gatePerson)
		rig.deps.known = &session.KnownSessions{}
		registration, err := json.Marshal(map[string]any{
			"session_id":      shut,
			"self_subscribed": true,
			"title":           "registered with the bucket shut",
			"topics":          []string{topic},
			"delivery":        map[string]any{"consumer": true, "epoch": "epoch-" + shut},
		})
		if err != nil {
			t.Fatal(err)
		}
		recorder := rig.postOn(t, shutToken, "/v1/interests/subscribe", string(registration))
		var registered listenerwire.SubscribeResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &registered) != nil || !slices.Contains(registered.Warnings, knownBucketNotOpenWarning) {
			t.Fatalf("%s's registration with the bucket shut answered %d %s; want 200 with the warning %q", shut, recorder.Code, recorder.Body.String(), knownBucketNotOpenWarning)
		}
		if record, found, err := open.Read(testwait.Context(t), shut); err != nil || found {
			t.Fatalf("%s's record after its registration with the bucket shut = %+v, found %t, %v; the case needs none", shut, record, found, err)
		}

		rig.deps.known = open
		change, err := json.Marshal(map[string]any{"session_id": shut, "topics": []string{topic}})
		if err != nil {
			t.Fatal(err)
		}
		if recorder := rig.postOn(t, shutToken, "/v1/interests/unsubscribe", string(change)); recorder.Code != http.StatusOK {
			t.Fatalf("%s's interest change answered %d %s; want 200", shut, recorder.Code, recorder.Body.String())
		}
		if record, found, err := open.Read(testwait.Context(t), shut); err != nil || found {
			t.Fatalf("%s's record after its interest change = %+v, found %t, %v; want none: a write that is no registration creates no record", shut, record, found, err)
		}

		claim, err := json.Marshal(map[string]any{"session_id": gateClaimant, "role": role, "previous_session_id": shut})
		if err != nil {
			t.Fatal(err)
		}
		recorder = rig.postOn(t, token, "/v1/roles/set", string(claim))
		var answer roleSetResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil {
			t.Fatalf("%s claims %s naming %s: status %d %s; want 200", gateClaimant, role, shut, recorder.Code, recorder.Body.String())
		}
		if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.Contains(warning, shut) }) ||
			slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.Contains(warning, "no message of "+shut) }) {
			t.Errorf("the claim's warnings are %q; want one naming %s that does not refuse its handover", answer.Warnings, shut)
		}
		if n := rig.handoverRecords(t, role, shut, gateClaimant); n != 1 {
			t.Errorf("role %s holds %d handover records from %s to %s; want exactly one, pending", role, n, shut, gateClaimant)
		}
	})
}

//nolint:paralleltest // warnKnownBucketNotOpen updates the package's knownBucketNotOpenWarnings, which another test resets and checks.
func TestAListenerWhoseKnownSessionBucketWasDeletedUnderItServesAndHandsNothingOver(t *testing.T) {
	rig := newGateRig(t)
	replacedToken := rig.personToken(gateReplaced, gatePerson)
	token := rig.personToken(gateClaimant, gatePerson)
	rig.registerOn(t, replacedToken, gateReplaced)
	rig.registerOn(t, token, gateClaimant)
	conn := testnats.Connect(t, rig.url)
	known, err := session.OpenKnownSessions(t.Context(), conn, session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store as a deployed listener does: %v", err)
	}
	t.Cleanup(known.StopWatch)
	ready, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := known.WaitForCacheReady(ready); err != nil {
		t.Fatalf("the known-session cache did not become ready: %v", err)
	}
	if record, found, err := known.Read(t.Context(), gateClaimant); err != nil || !found || record.Principal != "person:"+gatePerson {
		t.Fatalf("control: %s's record before the delete = %+v, found %t, %v; the case needs it naming person:%s", gateClaimant, record, found, err, gatePerson)
	}
	rig.deps.known.StopWatch()
	rig.deps.known = known
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); err == nil {
		t.Fatal("control: the known-session bucket's stream is still there after its delete, so this test says nothing about a deleted bucket")
	}

	t.Run("case: a registration is admitted with the warning", func(t *testing.T) {
		recorder := rig.registerTitled(t, token, gateClaimant, "registered over the deleted bucket")
		var answer listenerwire.SubscribeResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || !slices.Contains(answer.Warnings, knownBucketNotOpenWarning) {
			t.Fatalf("the registration over the deleted bucket answered %d %s; want 200 with the warning %q", recorder.Code, recorder.Body.String(), knownBucketNotOpenWarning)
		}
	})
	t.Run("case: a claim naming the session it replaces stands, warns why, and hands nothing over", func(t *testing.T) {
		warnings := rig.claimOn(t, token)
		if warning, warned := gateWarning(warnings); !warned || !strings.Contains(warning, knownBucketNotOpenRefusal) {
			t.Errorf("the claim's warnings are %q; want one naming %s and saying %q", warnings, gateReplaced, knownBucketNotOpenRefusal)
		}
		if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 0 {
			t.Errorf("role %s holds %d handover records from %s to %s; want none", gateRole, n, gateReplaced, gateClaimant)
		}
		if holder, err := rig.deps.registry.RoleHolder(gateRole); err != nil || holder != gateClaimant {
			t.Errorf("role %s is held by %q (%v) after the claim; want %s", gateRole, holder, err, gateClaimant)
		}
	})
	t.Run("case: a second session's soft claim of the role is refused, naming the holder", func(t *testing.T) {
		recorder := rig.postOn(t, replacedToken, "/v1/roles/set", `{"session_id":"`+gateReplaced+`","role":"`+gateRole+`","soft":true}`)
		if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), `"holder":"`+gateClaimant+`"`) {
			t.Errorf("%s's soft claim of %s over the deleted bucket: status %d %s; want 409 naming %s", gateReplaced, gateRole, recorder.Code, recorder.Body.String(), gateClaimant)
		}
		if holder, err := rig.deps.registry.RoleHolder(gateRole); err != nil || holder != gateClaimant {
			t.Errorf("role %s is held by %q (%v) after the refused claim; want %s still", gateRole, holder, err, gateClaimant)
		}
	})
	t.Run("case: a second session's outright claim moves the role, so one session holds it", func(t *testing.T) {
		recorder := rig.postOn(t, replacedToken, "/v1/roles/set", `{"session_id":"`+gateReplaced+`","role":"`+gateRole+`"}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s's outright claim of %s over the deleted bucket: status %d %s; want 200", gateReplaced, gateRole, recorder.Code, recorder.Body.String())
		}
		if holder, err := rig.deps.registry.RoleHolder(gateRole); err != nil || holder != gateReplaced {
			t.Errorf("role %s is held by %q (%v) after the outright claim; want %s alone", gateRole, holder, err, gateReplaced)
		}
	})
}

func TestARoleClaimThatWouldDropAPrivateProjectIsRefusedWhileTheKnownSessionBucketIsUnavailable(t *testing.T) {
	t.Parallel()
	const (
		private = "PRIV"
		body    = `{"session_id":"` + gateClaimant + `","role":"` + gateRole + `","previous_session_id":"` + gateReplaced + `"}`
	)
	for _, store := range []struct {
		name string
		lose func(t *testing.T, rig *gateRig)
	}{
		{"bucket not open", func(_ *testing.T, rig *gateRig) { rig.deps.known = &session.KnownSessions{} }},
		{"bucket deleted", func(t *testing.T, rig *gateRig) {
			if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
				t.Fatalf("delete the known-session bucket: %v", err)
			}
		}},
	} {
		for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
			t.Run(store.name+path, func(t *testing.T) {
				t.Parallel()
				rig := newGateRig(t)
				rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
				rig.registerOn(t, rig.personPodToken(gateClaimant, gatePerson, private), gateClaimant)
				store.lose(t, rig)
				claim := func(t *testing.T, project string) *httptest.ResponseRecorder {
					t.Helper()
					return rig.postOn(t, rig.personPodToken(gateClaimant, gatePerson, project), path, body)
				}
				requireProjects := func(t *testing.T, project string) {
					t.Helper()
					entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), gateClaimant)
					if err != nil || !found || !slices.Equal(entry.Projects, []string{project}) {
						t.Errorf("%s's stored projects are %v, found %t, %v; want %s alone", gateClaimant, entry.Projects, found, err, project)
					}
				}
				requireHolder := func(t *testing.T, want string) {
					t.Helper()
					if held, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), gateRole); err != nil || held.HolderSessionID != want {
						t.Errorf("role %s is held by %q (%v); want %q", gateRole, held.HolderSessionID, err, want)
					}
				}
				stored := func(t *testing.T) (rows [2]string) {
					t.Helper()
					for i, bucket := range []string{bus.SessionBucket, bus.InterestBucket} {
						kv, err := rig.harness.client.JS().KeyValue(bucket)
						if err != nil {
							t.Fatalf("open %s: %v", bucket, err)
						}
						row, err := kv.Get(gateClaimant)
						if err != nil {
							t.Fatalf("read %s's row of %s: %v", gateClaimant, bucket, err)
						}
						rows[i] = fmt.Sprintf("revision %d: %s", row.Revision(), row.Value())
					}
					return rows
				}
				requireProjects(t, private)
				listed := func() *privateProjects { return listedCopy(private) }

				for _, row := range []struct {
					name string
					list func() *privateProjects
				}{
					{"case: the claim's token leaves out a private project the session holds", listed},
					{"case: the list of private projects is not known", func() *privateProjects {
						unread := listed()
						unread.view.Store(nil)
						return unread
					}},
				} {
					t.Run(row.name, func(t *testing.T) {
						rig.deps.privateProjects = row.list()
						before := stored(t)
						answer := claim(t, gateProject)
						if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
							t.Errorf("the claim answered %d (Retry-After %q) %s; want 503 with Retry-After 1", answer.Code, answer.Header().Get("Retry-After"), answer.Body.String())
						}
						if after := stored(t); after != before {
							t.Errorf("the refused claim changed %s's rows from %q to %q", gateClaimant, before, after)
						}
						requireHolder(t, "")
					})
				}
				for _, row := range []struct {
					name    string
					list    func() *privateProjects
					project string
				}{
					{"control: the claim's token names the private project", listed, private},
					{"control: no project is private", func() *privateProjects { return listedCopy() }, gateProject},
					{"control: the claim's token leaves out a project that is not private", listed, private},
					{"control: the listener has no private rule", func() *privateProjects { return nil }, gateProject},
				} {
					t.Run(row.name, func(t *testing.T) {
						rig.deps.privateProjects = row.list()
						recorder := claim(t, row.project)
						var answer roleSetResponse
						if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil {
							t.Fatalf("the claim answered %d %s; want 200", recorder.Code, recorder.Body.String())
						}
						if warning, warned := gateWarning(answer.Warnings); !warned || !strings.Contains(warning, knownBucketNotOpenRefusal) {
							t.Errorf("the claim's warnings are %q; want one naming %s and saying %q", answer.Warnings, gateReplaced, knownBucketNotOpenRefusal)
						}
						if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 0 {
							t.Errorf("role %s holds %d handover records from %s to %s; want none", gateRole, n, gateReplaced, gateClaimant)
						}
						requireHolder(t, gateClaimant)
						requireProjects(t, row.project)
					})
				}
			})
		}
	}
}

func TestARoleClaimIsRefusedWhileTheKnownSessionBucketDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			conn := testnats.Connect(t, rig.url)
			rig.deps.known = openKnownSessionsOn(t, conn, time.Now)
			conn.Close()
			answer := rig.postOn(t, token, path, `{"session_id":"`+gateClaimant+`","role":"`+gateRole+`"}`)
			if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
				t.Errorf("the claim answered %d (Retry-After %q) %s; want 503 with Retry-After 1", answer.Code, answer.Header().Get("Retry-After"), answer.Body.String())
			}
			if held, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), gateRole); err != nil || held.HolderSessionID != "" {
				t.Errorf("role %s is held by %q (%v) after the refused claim; want no holder", gateRole, held.HolderSessionID, err)
			}
		})
	}
}

func TestARoleClaimKeepsAPrivateProjectRegisteredBetweenItsCheckAndItsRefresh(t *testing.T) {
	t.Parallel()
	const (
		private      = "PRIV"
		claimMachine = "claim-machine"
		body         = `{"session_id":"` + gateClaimant + `","role":"` + gateRole + `"}`
	)
	for _, row := range []struct {
		name        string
		between     string
		openAtCheck bool
		status      int
		holder      string
		project     string
	}{
		{"case: the known-session bucket is not open", private, false, http.StatusServiceUnavailable, "", private},
		{"case: the known-session bucket is deleted after the check", private, true, http.StatusServiceUnavailable, "", private},
		{"control: the project registered between is not private", "OPEN", false, http.StatusOK, gateClaimant, gateProject},
	} {
		for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
			t.Run(row.name+path, func(t *testing.T) {
				t.Parallel()
				rig := newGateRig(t)
				token := rig.personPodToken(gateClaimant, gatePerson, gateProject)
				between := rig.personPodToken(gateClaimant, gatePerson, row.between)
				rig.registerOn(t, token, gateClaimant)
				if !row.openAtCheck {
					rig.deps.known = &session.KnownSessions{}
				}
				rig.deps.privateProjects = listedCopy(private)

				proxy := testnats.StartProxy(t, rig.url)
				sessions, err := session.OpenSessionRegistry(t.Context(), setupPublishTestClientOn(t, proxy.URL()).Conn,
					session.WithSessionReplicas(1),
					session.WithSessionRequestWait(untilGiveUp(t)),
					session.WithSessionClock(rig.sessionClock.Now),
					session.WithSessionTTL(2*session.GoneHorizon))
				if err != nil {
					t.Fatalf("open the claiming listener's session registry: %v", err)
				}
				t.Cleanup(sessions.StopWatch)
				testwait.Eventually(t, "the claiming listener to hold the claimant live", func() bool {
					_, state := sessions.Lookup(gateClaimant)
					return state == session.Live
				})
				claiming := *rig.deps
				claiming.sessions = sessions
				routes := http.NewServeMux()
				registerV1Routes(routes, &claiming, claimMachine, rig.harness.config.logger)

				requireEntry := func(t *testing.T, when, project, machine string) {
					t.Helper()
					entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), gateClaimant)
					if err != nil || !found || !slices.Equal(entry.Projects, []string{project}) || entry.MachineID != machine {
						t.Errorf("%s %s's entry names projects %v on machine %q, found %t, %v; want %s alone on %s", when, gateClaimant, entry.Projects, entry.MachineID, found, err, project, machine)
					}
				}
				interests := func(t *testing.T) string {
					t.Helper()
					kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
					if err != nil {
						t.Fatalf("open the interest bucket: %v", err)
					}
					stored, err := kv.Get(gateClaimant)
					if err != nil {
						t.Fatalf("read %s's interest row: %v", gateClaimant, err)
					}
					return fmt.Sprintf("revision %d: %s", stored.Revision(), stored.Value())
				}
				holdEntryRead := func() *testnats.Withheld {
					read := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, `"last_by_subj":"`+testnats.KVSubject(bus.SessionBucket, gateClaimant)+`"`)
					t.Cleanup(read.Release)
					return read
				}

				read := holdEntryRead()
				answered := serveOnItsOwn(rig.frontOf(routes), brokerTokenRequest(t, rig.caller, http.MethodPost, path, token, body))
				awaitHeld := func(what string) {
					t.Helper()
					testwait.UntilBeforeAnswer(t, what+" to read the claimant's entry", "the claim", answered, func() (int, bool) {
						return read.Requests(), read.Requests() > 0
					})
				}
				if !row.openAtCheck {
					awaitHeld("the claim's check")
					check := read
					read = holdEntryRead()
					check.Release()
				}
				awaitHeld("the claim's refresh")
				if row.openAtCheck {
					if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
						t.Fatalf("delete the known-session bucket: %v", err)
					}
				}
				rig.registerOn(t, between, gateClaimant)
				requireEntry(t, "before the refresh,", row.between, "test-machine")
				before := interests(t)
				read.Release()

				answer := testwait.Receive(t, "the claim to answer", answered)
				if answer.Code != row.status {
					t.Errorf("the claim answered %d %s; want %d", answer.Code, answer.Body.String(), row.status)
				}
				requireEntry(t, "after the claim,", row.project, claimMachine)
				if held, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), gateRole); err != nil || held.HolderSessionID != row.holder {
					t.Errorf("role %s is held by %q (%v) after the claim; want %q", gateRole, held.HolderSessionID, err, row.holder)
				}
				if row.status == http.StatusOK {
					return
				}
				if retry := answer.Header().Get("Retry-After"); retry != "1" {
					t.Errorf("the refused claim's Retry-After is %q; want 1", retry)
				}
				if after := interests(t); after != before {
					t.Errorf("the refused claim changed %s's interest row from %q to %q", gateClaimant, before, after)
				}
			})
		}
	}
}

func TestAHandoverWaitsForAReplacedSessionThatStaysLivePastTheRecordsLife(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		pastTheLife bool
	}{
		{name: "case: the replaced session stays live past the record's life, then stops", pastTheLife: true},
		{name: "control: the replaced session stops inside the record's life"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
			standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
			read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
			unread := rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced)
			seqs := copiesSeqs(t, receiveFrames(t, standIn, 2), read, unread)
			awaitAckState(t, rig.consumers, gateReplaced, 1, seqs[read])

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			if warning, warned := gateWarning(rig.claimOn(t, token)); warned {
				t.Fatalf("the claim of one person's session naming that person's other session warned %q", warning)
			}
			claimed := rig.listenerClock.Now()
			t.Cleanup(rig.listenerClock.unpin)
			if row.pastTheLife {
				rig.listenerClock.pin(claimed.Add(handoverRecordLife + time.Minute))
				rig.sweepPass()
				if _, state := rig.harness.sessions.Lookup(gateReplaced); state != session.Live {
					t.Fatalf("%s reads %s at the pass past the record's life; the case needs it live", gateReplaced, state)
				}
			}
			rig.crash(t, gateReplaced, standIn)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			if row.pastTheLife {
				rig.listenerClock.pin(claimed.Add(handoverRecordLife + 2*time.Minute))
			}
			rig.sweepPass()
			received := rig.watch(t, taker, gateClaimant, gateRole, unread)
			copiesRequireEach(t, received, gateClaimant, unread)
			copiesRequireNone(t, received, gateClaimant, read)
		})
	}
}

func TestADirectMessageSentAfterTheClaimsHourIsHandedOver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		after  time.Duration
		handed bool
	}{
		{name: "case: the message is sent after a pass past the claim's hour", after: takeoverRecordLife + 10*time.Minute, handed: true},
		{name: "control: the message is sent after a pass past the record's life", after: handoverRecordLife + 10*time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
			standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
			read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
			seqs := copiesSeqs(t, receiveFrames(t, standIn, 1), read)
			awaitAckState(t, rig.consumers, gateReplaced, 0, seqs[read])
			rig.crash(t, gateReplaced, standIn)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			if warning, warned := gateWarning(rig.claimOn(t, token)); warned {
				t.Fatalf("the claim of one person's session naming that person's other session warned %q", warning)
			}
			claimed := rig.listenerClock.Now()
			t.Cleanup(rig.listenerClock.unpin)
			rig.listenerClock.pin(claimed.Add(row.after))
			rig.sweepPass()
			records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), gateRole)
			if err != nil {
				t.Fatalf("read role %s's takeover records: %v", gateRole, err)
			}
			subject := bus.HandoverSubject(gateRole, gateReplaced, gateClaimant)
			i := slices.IndexFunc(records, func(stored bus.StoredTakeoverRecord) bool { return stored.Subject == subject })
			if i < 0 || records[i].Record.Finished == row.handed {
				t.Fatalf("the handover record %s after the pass %s past the claim = %+v; want it finished %t", subject, row.after, records, !row.handed)
			}

			unread := rig.sendDirect(t, gateReplaced, "dispatch", "a message to "+gateReplaced+" sent after the pass")
			rig.listenerClock.pin(claimed.Add(row.after + 5*time.Minute))
			rig.sweepPass()
			received := rig.watch(t, taker, gateClaimant, gateRole, wantIf(row.handed, unread)...)
			copiesRequireNone(t, received, gateClaimant, read)
			if row.handed {
				copiesRequireEach(t, received, gateClaimant, unread)
				return
			}
			copiesRequireNone(t, received, gateClaimant, unread)
			if n := rig.handedOverCopies(t, gateClaimant, unread); n != 0 {
				t.Errorf("%s's own subject holds %d copies of %s; want none, as the record finished before it was sent", gateClaimant, n, unread)
			}
		})
	}
}

func TestAHandoverWhoseFloorIsUnknownStartsAtTheFirstMessageTheStreamHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		later time.Duration
	}{
		{name: "case: the claim comes four hours after the unread message", later: 4 * time.Hour},
		{name: "control: the claim comes at once"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
			standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
			unread := rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced)
			copiesSeqs(t, receiveFrames(t, standIn, 1), unread)
			rig.crash(t, gateReplaced, standIn)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			name, _ := bus.SessionConsumerName(gateReplaced)
			if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
				t.Fatalf("delete %s's consumer %s: %v", gateReplaced, name, err)
			}
			rig.awaitNoConsumer(t, gateReplaced)
			if record, recorded := rig.resumeRecord(t, gateReplaced); recorded {
				t.Fatalf("%s has a resume record %+v; the row needs none", gateReplaced, record)
			}

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			t.Cleanup(rig.listenerClock.unpin)
			if row.later > 0 {
				rig.listenerClock.pin(rig.listenerClock.Now().Add(row.later))
			}
			if warning, warned := gateWarning(rig.claimOn(t, token)); warned {
				t.Fatalf("the claim of one person's session naming that person's other session warned %q", warning)
			}
			rig.sweepPass()
			rig.sweepPass()
			received := rig.watch(t, taker, gateClaimant, gateRole, unread)
			copiesRequireEach(t, received, gateClaimant, unread)
		})
	}
}

func registerWakeSession(t *testing.T, rig *gateRig) *sessionStandIn {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
	registration, err := json.Marshal(map[string]any{
		"session_id": gateReplaced, "self_subscribed": true, "client_instance_id": replacedProcess,
		"topics": []string{}, "capabilities": []string{"aside", "btw", "steer"},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-" + gateReplaced},
	})
	if err != nil {
		t.Fatal(err)
	}
	res := rig.postOn(t, rig.personToken(gateReplaced, gatePerson), "/v1/interests/subscribe", string(registration))
	if res.Code != http.StatusOK {
		t.Fatalf("register wake recipient: %d %s", res.Code, res.Body.String())
	}
	return standIn
}

func daemonWakeRequest(t *testing.T, rig *gateRig, key string) *httptest.ResponseRecorder {
	t.Helper()
	const token = "the-daemons-own-token"
	rig.broker.Says(token, daemonAnswer("INFRA", gatePerson, rig.caller.JKT()))
	body, err := json.Marshal(map[string]any{
		"target_session": gateReplaced, "source": "agent", "source_session": "legion-daemon:INFRA",
		"message": "A decision for the original session.", "idempotency_key": key,
		"handoff": false, "connected_only": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rig.postOn(t, token, "/v1/messages/send", string(body))
}

func TestUnreadDaemonWakeStaysWithItsOriginalSession(t *testing.T) {
	rig := newGateRig(t)
	entry := legionAgentEntry(gateReplaced, "INFRA-204", "architect")
	withLegionAgent(t, rig.deps, entry)
	standIn := registerWakeSession(t, rig)
	grantRoleClaim(t, rig.mux, gateReplaced, entry.RoleToken, replacedProcess, false)
	read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"read before the interruption")
	send := func(key string) string {
		response := daemonWakeRequest(t, rig, key)
		var result listenerwire.SendResponse
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Recipient != gateReplaced || result.EventID == "" || result.State != "connected" || result.RecipientState != session.Live {
			t.Fatalf("send to original live session: %d %s", response.Code, response.Body.String())
		}
		return result.EventID
	}
	const wakeKey = "legion-outbox:71:1731000000000000"
	wake := send(wakeKey)
	retry := daemonWakeRequest(t, rig, wakeKey)
	var duplicate listenerwire.SendResponse
	if retry.Code != http.StatusOK || json.Unmarshal(retry.Body.Bytes(), &duplicate) != nil || !duplicate.Duplicate || duplicate.Recipient != gateReplaced {
		t.Fatalf("same recipient and outbox key stored twice: %d %s", retry.Code, retry.Body.String())
	}
	t.Logf("listener suppressed a duplicate direct send to %s with key %s", duplicate.Recipient, wakeKey)
	forward := send("legion-answer:7f0ee140fc179ae65769f6a82c284209")
	ordinary := send("ordinary-correspondence")
	seqs := copiesSeqs(t, receiveFrames(t, standIn, 4), read, wake, forward, ordinary)
	awaitAckState(t, rig.consumers, gateReplaced, 3, seqs[read])
	rig.crash(t, gateReplaced, standIn)
	rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
	taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
	token := rig.personToken(gateClaimant, gatePerson)
	rig.registerOn(t, token, gateClaimant)
	warnings := rig.claimNaming(t, token, gateClaimant, entry.RoleToken, gateReplaced)
	received := rig.watch(t, taker, gateClaimant, entry.RoleToken, ordinary)
	rig.sweepPass()
	for event, n := range rig.watch(t, taker, gateClaimant, entry.RoleToken) {
		received[event] += n
	}
	if warning, denied := gateWarning(warnings); denied {
		t.Fatal(warning)
	}
	copiesRequireEach(t, received, gateClaimant, ordinary)
	copiesRequireNone(t, received, gateClaimant, read)
	if n := rig.handedOverCopies(t, gateClaimant, forward); n != 0 || received[forward] != 0 {
		t.Fatalf("interrupted question copied to successor: stored=%d received=%d", n, received[forward])
	}
	if n := rig.handedOverCopies(t, gateClaimant, wake); n != 0 || received[wake] != 0 {
		t.Fatalf("unread session wake followed ordinary mail to the successor: stored=%d received=%d ordinary=%d", n, received[wake], received[ordinary])
	}
	t.Logf("explicit predecessor %s: successor %s received ordinary=%d wake=%d forward=%d", gateReplaced, gateClaimant, received[ordinary], received[wake], received[forward])
}

func TestDaemonWakeRequiresTheCurrentHolder(t *testing.T) {
	rig := newGateRig(t)
	entry := legionAgentEntry(gateReplaced, "INFRA-204", "architect")
	withLegionAgent(t, rig.deps, entry)
	standIn := registerWakeSession(t, rig)
	grantRoleClaim(t, rig.mux, gateReplaced, entry.RoleToken, replacedProcess, false)
	releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, entry.RoleToken, replacedProcess)
	if res := daemonWakeRequest(t, rig, "legion-answer:7f0ee140fc179ae65769f6a82c284209"); res.Code != http.StatusConflict {
		t.Errorf("the former holder accepted an interrupted question: %d %s", res.Code, res.Body.String())
	}
	const key = "legion-outbox:72:1731000000000000"
	if res := daemonWakeRequest(t, rig, key); res.Code != http.StatusConflict {
		t.Errorf("a connected session that lost its role accepted a wake: %d %s", res.Code, res.Body.String())
	}
	for _, tc := range []struct{ name, fence, key string }{
		{"ordinary task wait with the fence off", "", "legion-outbox:75:1731000000000000"},
		{"ordinary task wait with the fence on", "configured", "legion-outbox:76:1731000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig.deps.sessionWakeFencedStream = tc.fence
			t.Cleanup(func() { rig.deps.sessionWakeFencedStream = "" })
			const daemon = "task-wait-daemon"
			rig.broker.Says(daemon, daemonAnswer("INFRA", gatePerson, rig.caller.JKT()))
			body, err := json.Marshal(map[string]any{
				"target_session": gateReplaced, "source": "agent", "source_session": "legion-daemon:INFRA",
				"message": "The time of your wait came.", "idempotency_key": tc.key, "handoff": false,
			})
			if err != nil {
				t.Fatal(err)
			}
			response := rig.postOn(t, daemon, "/v1/messages/send", string(body))
			var sent listenerwire.SendResponse
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &sent) != nil ||
				sent.Recipient != gateReplaced || sent.EventID == "" || sent.State != "connected" {
				t.Fatalf("send task wait to a connected session without a role: %d %s", response.Code, response.Body.String())
			}
			copiesSeqs(t, receiveFrames(t, standIn, 1), sent.EventID)
		})
	}
	grantRoleClaim(t, rig.mux, gateReplaced, entry.RoleToken, replacedProcess, false)
	if res := daemonWakeRequest(t, rig, key); res.Code != http.StatusOK {
		t.Fatalf("the original holder could not take the retry: %d %s", res.Code, res.Body.String())
	}
	rig.crash(t, gateReplaced, standIn)
	rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
	if res := daemonWakeRequest(t, rig, "legion-outbox:73:1731000000000000"); res.Code != http.StatusConflict {
		t.Fatalf("a stopped original session accepted a wake: %d %s", res.Code, res.Body.String())
	}
}

func TestOnlyTheIssuingProjectsDaemonCanSendItsWakeAsItself(t *testing.T) {
	fixture := issuedListenerDelegation(t)
	rig, _ := delegationListener(t, fixture.Broker, fixture.Daemon.Key)
	target := fixture.Subject.Session
	const source = "legion-daemon:ACME"
	entry := legionAgentEntry(target, "ACME-204", "architect")
	entry.LegionProject, entry.RoleToken = "acme", "legion-acme-acme-204-architect"
	putLegionAgent(t, rig.deps.legionAgents.store(), entry)
	receiver := delegationListenerReceiver(t, rig, target)
	grantRoleClaim(t, rig.routes, target, entry.RoleToken, "", false)
	request := map[string]any{
		"target_session": target, "source_session": source, "source": "agent",
		"message": "Resume the saved decision.", "idempotency_key": "legion-outbox:74:1731000000000000",
		"handoff": false, "connected_only": true,
	}
	const send = "/v1/messages/send"
	if res := rig.send(t, fixture.Response.AccessToken, send, marshalled(t, request)); res.Code != http.StatusForbidden {
		t.Fatalf("delegated session sent as the daemon: %d %s", res.Code, res.Body.String())
	}
	request["role"] = entry.RoleToken
	if res := rig.send(t, fixture.Daemon.AccessToken, send, marshalled(t, request)); res.Code != http.StatusForbidden {
		t.Fatalf("daemon marked its direct send with a role: %d %s", res.Code, res.Body.String())
	}
	delete(request, "role")
	if res := rig.send(t, fixture.Daemon.AccessToken, send, marshalled(t, request)); res.Code != http.StatusConflict {
		t.Fatalf("the listener accepted a wake without a receiver: %d %s", res.Code, res.Body.String())
	}
	registration := marshalled(t, map[string]any{
		"session_id": target, "self_subscribed": true, "topics": []string{}, "capabilities": []string{"aside"},
		"delivery": map[string]any{"consumer": true, "epoch": "delegation-receiver"},
	})
	if res := rig.call(t, rig.open, http.MethodPost, "", "/v1/interests/subscribe", registration); res.Code != http.StatusOK {
		t.Fatalf("enable the original receiver: %d %s", res.Code, res.Body.String())
	}
	delegationListenerSentOnce(t, rig, receiver, fixture.Daemon.AccessToken, target, source, marshalled(t, request))
}
