package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// decodedSendAnswer decodes a send route's 200 answer; any other answer decodes to no fields.
func decodedSendAnswer(t *testing.T, response *httptest.ResponseRecorder) listenerwire.SendResponse {
	t.Helper()
	var answer listenerwire.SendResponse
	if response.Code != http.StatusOK {
		return answer
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("UNKNOWN: decode the send's 200 answer %s: %v", response.Body.String(), err)
	}
	return answer
}

// agentEntry is the Legion agent entry of sessionID for issue <PROJECT>-number of project.
func agentEntry(sessionID, project, number, role string) legionagents.Entry {
	issue := strings.ToUpper(project) + "-" + number
	entry := legionAgentEntry(sessionID, issue, role)
	entry.LegionProject, entry.RoleToken = project, legionclaim.RoleToken(project, issue, role)
	return entry
}

// handingOffDeps builds deps that hand off, as a shared listener's do, over the stores of an
// edge rig, whose own deps hand nothing off, as main builds an edge. Entry's agent is recorded, and
// its project answers.
func handingOffDeps(t *testing.T, rig *edgeRig, entry legionagents.Entry) *listenerDeps {
	t.Helper()
	if rig.deps.handoff != nil {
		t.Fatal("UNKNOWN: the edge's deps hand off; main builds an edge whose deps hand nothing off")
	}
	shared := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: rig.deps.client, registry: rig.deps.registry, sessions: rig.deps.sessions,
		known: openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)}))
	holdDeliveryBounds(shared.delivery)
	useDispatchPrincipal(shared, rigDispatchPrincipal)
	stateAnswering(t, withLegionAgent(t, shared, entry), entry.LegionProject, true)
	return shared
}

// edgeSend sends from reader through the edge's routes to target with key.
func edgeSend(t *testing.T, rig *edgeRig, token, reader, target, key string) (*httptest.ResponseRecorder, listenerwire.SendResponse) {
	t.Helper()
	retry := rig.call(t, http.MethodPost, token, sendRoute, fmt.Sprintf(
		`{"target_session":%q,"source_session":%q,"source":"agent","message":"repeat the addressed key","idempotency_key":%q}`, target, reader, key))
	return retry, decodedSendAnswer(t, retry)
}

// requireHandoffAnswer requires the stored hand-off to recipient as the answer, as a duplicate.
func requireHandoffAnswer(t *testing.T, what string, retry *httptest.ResponseRecorder, answer listenerwire.SendResponse, recipient string) {
	t.Helper()
	if retry.Code != http.StatusOK || answer.Recipient != recipient || answer.RecipientState != session.Gone || !answer.Duplicate {
		t.Errorf("control: %s answers %d %s; want 200, the stored hand-off to %s, recipient_state gone, as a duplicate",
			what, retry.Code, retry.Body.String(), recipient)
	}
}

// requireNothingStoredAgain requires the first send's one hand-off to recipient on the stream,
// in project, and no session copy for target.
func requireNothingStoredAgain(t *testing.T, client *bus.Client, project, recipient, target string) {
	t.Helper()
	if count, _ := projectHandoffs(t, client, project, recipient); count != 1 {
		t.Errorf("after the retry the stream holds %d hand-offs for %s; want the first send's one", count, recipient)
	}
	if count := keyedBoundaryStoredOn(t, client, contracts.LegacyAgentSubject(target)); count != 0 {
		t.Errorf("after the retry the stream holds %d session copies for %s; want none", count, target)
	}
}

// An edge listener answers a keyed retry that meets a Legion hand-off, which a shared listener
// stored under the target's keyed id for another recipient, B, by B's Legion agent as well as by
// B's session record. B's record lists PRIV, a project the edge serves, since the edge rig's
// repository stand-in serves PRIV, and its gone state is dropped, so the record alone would show B.
// The answer names no B where the edge does not show B's agent: a gone agent of INFRA, a project
// the edge does not serve; the same agent after B registers again in PRIV; and a gone agent of PRIV.
//
// The path is latent in production. The first send must be role-marked under Dispatch's principal
// with a caller-key source (source agent), and Dispatch's client always sends source dispatch. The
// test drives that first send as TestAKeyedRepeatShowsOnlyAnAuthorizedStoredHandoffRecipient does,
// through callerKeyPost, on deps that hand off as a shared listener's do. The retry goes through the
// edge's routes, whose deps hand nothing off, as main builds an edge.
//
// Control: B's agent works for PRIV and B registers again in PRIV before the retry. The edge shows
// that agent, so the answer names B as the recipient of the stored hand-off.
func TestAnEdgeKeyedRetryNamesNoHiddenAgentOfAStoredHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		agentProject   string
		registersAgain bool
		control        bool
	}{
		{"a gone agent of a project the edge does not serve", "infra", false, false},
		{"a live agent of a project the edge does not serve", "infra", true, false},
		{"a gone agent of the edge's project", "priv", false, false},
		{"control: a live agent of the edge's project", "priv", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const original, actual, reader = "ses_tester_edge_original", "ses_tester_edge_actual", "ses_tester_edge_reader"
			const key = "tester-edge-handoff:steer"
			rig := newEdgeRigServing(t, []string{"PRIV"})
			entry := agentEntry(actual, row.agentProject, "206", "reviewer")
			shared := handingOffDeps(t, rig, entry)
			rig.placeElsewhere(t, original, "PRIV")
			putFields(t, rig.harness.client.JS(), bus.SessionBucket, actual, map[string]any{"session_id": actual, "machine_id": "shared-listener",
				"projects": []string{"PRIV"}, "updated_at": rig.harness.sessionClock.Now().Add(-3 * time.Hour).UnixMilli(), "self_subscribed": true})
			testwait.Eventually(t, "the edge's copy of the gone record of "+actual, func() bool {
				found, state := rig.deps.sessions.Lookup(actual)
				return found.SessionID == actual && state == session.Gone
			})
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "UNKNOWN: the edge reader's registration")

			first := callerKeyPost(t, shared, "send", map[string]any{
				"target_session": original, "role": entry.RoleToken,
				"source": "agent", "source_session": "ses_tester_edge_first_sender",
				"message": "for the role's recipient", "idempotency_key": key,
			}, callerKeyCredential{principal: rigDispatchPrincipal})
			if stored := decodedSendAnswer(t, first); first.Code != http.StatusOK || stored.Recipient != actual || stored.Duplicate {
				t.Fatalf("UNKNOWN: the role-marked first send to %s answers %d %s; want 200, a new hand-off to %s", original, first.Code, first.Body.String(), actual)
			}
			if count, _ := projectHandoffs(t, rig.harness.client, entry.LegionProject, actual); count != 1 {
				t.Fatalf("UNKNOWN: the stream holds %d hand-offs for %s after the first send; want 1", count, actual)
			}
			if row.registersAgain {
				rig.placeElsewhere(t, actual, "PRIV")
				if _, state := rig.deps.sessions.Lookup(actual); state != session.Live {
					t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", actual, state)
				}
			}

			retry, answer := edgeSend(t, rig, token, reader, original, key)
			if row.control {
				requireHandoffAnswer(t, "the edge reader's keyed retry to "+original, retry, answer, actual)
			} else if answer.Recipient == actual || strings.Contains(retry.Body.String(), actual) {
				t.Errorf("the edge reader's keyed retry to %s answers %d %s: it names %s, %s (issue %s), which the edge does not show",
					original, retry.Code, retry.Body.String(), actual, row.name, entry.Issue)
			}
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, actual, original)
		})
	}
}

// The target itself at the edge. Deps that hand off, as a shared listener's do, hand a keyed send
// to S, a stopped Legion agent with no session entry and no record, to S's daemon. S then registers
// again in PRIV, and a reader at the edge, which serves PRIV, sends to S with the key. The retry
// finds S's entry standing, and the keyed lookup finds the stored hand-off to S itself. When S's
// agent works for INFRA, the edge does not show it, so the reader is not answered recipient_state
// gone for the live S, which would tell it that S has such an agent. No Dispatch principal is
// needed.
//
// Control: S's agent works for PRIV, which the edge shows, and the reader is answered the hand-off.
func TestAnEdgeKeyedRetryToItsTargetTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		agentProject string
		control      bool
	}{
		{"an agent of a project the edge does not serve", "infra", false},
		{"control: an agent of the edge's project", "priv", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent, reader = "ses_tester_edge_target", "ses_tester_edge_target_reader"
			const key = "tester-edge-target:steer"
			rig := newEdgeRigServing(t, []string{"PRIV"})
			entry := agentEntry(agent, row.agentProject, "31", "implementer")
			shared := handingOffDeps(t, rig, entry)
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "UNKNOWN: the edge reader's registration")

			first := callerKeyPost(t, shared, "send", map[string]any{
				"target_session": agent, "source": "agent", "source_session": "ses_tester_edge_target_first_sender",
				"message": "for the agent", "idempotency_key": key,
			}, callerKeyCredential{})
			if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
			}
			if count, _ := projectHandoffs(t, rig.harness.client, entry.LegionProject, agent); count != 1 {
				t.Fatalf("UNKNOWN: the stream holds %d hand-offs for %s after the first send; want 1", count, agent)
			}
			rig.placeElsewhere(t, agent, "PRIV")
			if _, state := rig.deps.sessions.Lookup(agent); state != session.Live {
				t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", agent, state)
			}

			retry, answer := edgeSend(t, rig, token, reader, agent, key)
			if row.control {
				requireHandoffAnswer(t, "the edge reader's keyed retry to "+agent, retry, answer, agent)
			} else if answer.RecipientState == session.Gone {
				t.Errorf("the edge reader's keyed retry to the live session %s answers %d %s: recipient_state gone (duplicate %t) tells it that %s has a Legion agent of %s, which the edge does not show",
					agent, retry.Code, retry.Body.String(), answer.Duplicate, agent, entry.Issue)
			}
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
		})
	}
}

const retryAgent = "ses_tester_handed_then_registered"

// retry is one schedule on a shared listener while PRIV is private. A caller whose token names
// PRIV sends with a key to S, a stopped Legion agent of agentProject with no session entry and no
// record, and the send is handed to S's daemon. S then registers again in INFRA, and a second caller
// who knows S and the key sends to S with the key. That caller's token is a named token of INFRA
// alone, unless sees is set: then it is a person's token that names INFRA and PRIV. With narrowed,
// the stream stops capturing the keyed lookup's lane before the second send, so the lookup is
// skipped and the send's publish meets the stored hand-off as a duplicate. With unreadable, the
// listener's Legion agent registry is unreadable before the second send.
type retry struct {
	agentProject               string
	narrowed, sees, unreadable bool
}

func (s retry) run(t *testing.T) (*httptest.ResponseRecorder, listenerwire.SendResponse) {
	t.Helper()
	const agent, sender, reader = retryAgent, "ses_tester_priv_sender", "ses_tester_second_caller"
	const key = "tester-handed-then-registered"
	rig := newPrivateRigWith(t, privateRigOptions{relay: newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, bus.WithStreamSubjectsRefresh(100*time.Millisecond))})
	entry := agentEntry(agent, s.agentProject, "31", "implementer")
	stateAnswering(t, withLegionAgent(t, rig.deps, entry), entry.LegionProject, true)
	rig.makePrivate(t, "PRIV")
	send := func(token, from string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":%q}`, agent, from, key))
	}

	first := send(rig.personToken(sender, "PRIV"), sender)
	if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
		t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
	}
	if count, _ := projectHandoffs(t, rig.harness.client, entry.LegionProject, agent); count != 1 {
		t.Fatalf("UNKNOWN: the stream holds %d hand-offs for %s after the first send; want 1", count, agent)
	}
	rig.placeElsewhere(t, agent, "INFRA")
	if _, state := rig.deps.sessions.Lookup(agent); state != session.Live {
		t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", agent, state)
	}
	if s.narrowed {
		lane := narrowAwayLookupLane(t, rig.deps.client, contracts.LegacyAgentSubject(agent))
		for subject, want := range map[string]bool{
			lane: false, contracts.LegacyAgentSubject(agent): true, listenerwire.LegionHandoffSubject(entry.LegionProject, agent): true,
		} {
			if rig.deps.client.DeployedStreamCaptures(subject) != want {
				t.Fatalf("UNKNOWN: after the narrowing the deployed stream captures %s: %t; want %t", subject, !want, want)
			}
		}
	}
	if s.unreadable {
		if rig.deps.handoff == nil || rig.deps.handoff.agents != rig.deps.legionAgents {
			t.Fatal("UNKNOWN: the listener's hand-off reads another Legion agent registry than its routes")
		}
		rig.deps.legionAgents.state.Store(&legionAgentState{unavailable: "the test made the Legion agent registry unreadable"})
		if rig.deps.legionAgents.store() != nil {
			t.Fatal("UNKNOWN: the Legion agent registry still serves a store")
		}
	}

	token := rig.namedToken(reader, "INFRA")
	if s.sees {
		token = rig.personToken(reader, "INFRA", "PRIV")
	}
	retry := send(token, reader)
	requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
	return retry, decodedSendAnswer(t, retry)
}

type retryRow struct {
	name     string
	schedule retry
	control  bool
}

// runRetryRows runs each row's schedule. A control requires the stored hand-off as the second
// send's answer; any other row fails when the answer is recipient_state gone, which leak explains.
func runRetryRows(t *testing.T, leak string, rows []retryRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			retry, answer := row.schedule.run(t)
			what := "the second caller's keyed send to the live session " + retryAgent
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, retryAgent)
			} else if answer.RecipientState == session.Gone {
				t.Errorf("%s answers %d %s: recipient_state gone (duplicate %t) %s", what, retry.Code, retry.Body.String(), answer.Duplicate, leak)
			}
		})
	}
}

// A keyed retry to the same recipient after it registered again finds S's entry standing, and its
// keyed lookup finds the stored hand-off to S itself. A caller of INFRA alone is not answered
// recipient_state gone for the live S when S's agent works for PRIV, since that would tell it that S
// has a Legion agent of PRIV, which it cannot see. No Dispatch principal is needed.
//
// Controls: the same caller of INFRA alone, when S's agent works for INFRA, and a caller whose token
// names PRIV, when S's agent works for PRIV, are each answered the stored hand-off.
func TestAKeyedRetryToAnAgentThatRegisteredAgainTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	runRetryRows(t, "tells a caller of INFRA alone that the session has a Legion agent of PRIV, which it does not see", []retryRow{
		{"a caller of INFRA alone and an agent of PRIV", retry{agentProject: "priv"}, false},
		{"control: a caller of INFRA alone and an agent of INFRA", retry{agentProject: "infra"}, true},
		{"control: a caller that sees PRIV and an agent of PRIV", retry{agentProject: "priv", sees: true}, true},
	})
}

// The same schedules, with the stream narrowed as the quiesce narrows it, so it no longer captures
// the lookup's lane (narrowAwayLookupLane): the keyed lookup is skipped, and the send's publish
// under the same keyed id meets the stored hand-off as a duplicate.
//
// Controls: as for the lookup, through the same publish.
func TestAKeyedPublishThatMeetsAStoredHandoffTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	runRetryRows(t, "tells a caller of INFRA alone that the session has a Legion agent of PRIV, which it does not see", []retryRow{
		{"a caller of INFRA alone and an agent of PRIV", retry{agentProject: "priv", narrowed: true}, false},
		{"control: a caller of INFRA alone and an agent of INFRA", retry{agentProject: "infra", narrowed: true}, true},
		{"control: a caller that sees PRIV and an agent of PRIV", retry{agentProject: "priv", narrowed: true, sees: true}, true},
	})
}

// A failed judgment. The schedule of the lookup's witness, with S's agent working for INFRA, which a
// caller of INFRA alone may see, and the Legion agent registry unreadable before the second send.
// With S's entry standing, no step before the keyed lookup reads the registry, so the lookup finds
// the stored hand-off while the listener cannot judge whether the caller sees S's agent, and the
// answer is not that hand-off.
//
// Control: the registry readable, and the caller is answered the stored hand-off.
func TestAKeyedRetryWhoseAgentJudgmentFailsTellsNoHandoff(t *testing.T) {
	t.Parallel()
	runRetryRows(t, "answers the stored hand-off although the listener could not read the Legion agent registry to judge whether the caller sees its agent", []retryRow{
		{"the agent registry unreadable", retry{agentProject: "infra", unreadable: true}, false},
		{"control: the agent registry readable", retry{agentProject: "infra"}, true},
	})
}
