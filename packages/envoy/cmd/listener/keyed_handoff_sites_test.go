package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const roleHandoffAgent, roleHandoffCaller = "ses_sites_role_agent", "ses_sites_role_caller"

type roleHandoffRig struct {
	*privateRig
	agents *legionagents.Store
	entry  legionagents.Entry
	token  string
}

func newRoleHandoffRig(t *testing.T) roleHandoffRig {
	t.Helper()
	rig := newPrivateRig(t)
	entry := agentEntry(roleHandoffAgent, "infra", "41", "implementer")
	agents := withLegionAgent(t, rig.deps, entry)
	registerScoped(t, rig.deps.known, "named:INFRA:outside@example.com", []string{"INFRA"}, roleHandoffAgent)
	rig.makePrivate(t, "PRIV")
	return roleHandoffRig{privateRig: rig, agents: agents, entry: entry, token: rig.namedToken(roleHandoffCaller, "INFRA")}
}

func (r roleHandoffRig) publish(t *testing.T, key string) (*httptest.ResponseRecorder, listenerwire.PublishResponse) {
	t.Helper()
	reply := r.call(t, http.MethodPost, r.token, "/v1/messages/publish", fmt.Sprintf(
		`{"topic":%q,"source":"agent","source_session":%q,"message":"for the role","idempotency_key":%q}`,
		contracts.RoleTopicPrefix+r.entry.RoleToken, roleHandoffCaller, key))
	var answer listenerwire.PublishResponse
	if reply.Code == http.StatusOK {
		if err := json.Unmarshal(reply.Body.Bytes(), &answer); err != nil {
			t.Fatalf("UNKNOWN: decode the publish's 200 answer %s: %v", reply.Body.String(), err)
		}
	}
	return reply, answer
}

// A role publish whose hand-off to S fails names S in its refusal where the caller sees S: the
// hand-off's own fields judge S's agent, and no read of the Legion agent registry decides the answer.
// So every direct read of S's entry failing, while the hand-off's publish fails too, changes nothing.
//
// Control: every read of S's entry answers.
func TestARoleHandoffsFailureIsJudgedWithNoRegistryReread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		faulted bool
	}{
		{"every read of the agent's entry fails", true},
		{"control: every read of the agent's entry answers", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const refused = "the test refuses the hand-off"
			rig := newRoleHandoffRig(t)
			relay := agentEntryReads(t, rig.url, rig.agents, roleHandoffAgent)
			if row.faulted {
				relay.Misdirect(0, math.MaxInt32, "test.sites.agent.read.unanswered")
			}
			rig.deps.handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
				return bus.StoredAck{}, errors.New(refused)
			}
			reply, _ := rig.publish(t, "sites-role-failure")
			if reply.Code == http.StatusOK {
				t.Fatalf("UNKNOWN: the role publish whose hand-off fails answers %d %s; want a refusal", reply.Code, reply.Body.String())
			}
			t.Logf("the role publish took %d direct gets of %s's registry entry", relay.Sent(), roleHandoffAgent)
			if !strings.Contains(reply.Body.String(), roleHandoffAgent) || strings.Contains(reply.Body.String(), "(hidden)") {
				t.Errorf("the role publish's refusal %d %s does not name %s, whose session and agent the caller sees: a registry read, not the hand-off's fields, decided it",
					reply.Code, reply.Body.String(), roleHandoffAgent)
			}
		})
	}
}

// A role publish repeated under its key meets the hand-off the first one retained, and its answer
// judges that stored hand-off, not the one it would make. Stored with no project and no role token,
// that hand-off shows its agent to no caller whom the private-project rule can hide an agent from.
//
// Control: the hand-off stored as handed names S.
func TestARoleHandoffsDuplicateIsJudgedByTheStoredHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		bare    bool
		control bool
	}{
		{"a stored hand-off that carries no project or role token", true, false},
		{"control: the stored hand-off as handed", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const key = "sites-role-duplicate"
			rig := newRoleHandoffRig(t)
			if row.bare {
				rig.deps.handoff.retain = bareHandoffs(rig.deps.client)
			}
			first, handed := rig.publish(t, key)
			if first.Code != http.StatusOK || handed.Recipient != roleHandoffAgent || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first role publish answers %d %s; want 200, a new hand-off to %s", first.Code, first.Body.String(), roleHandoffAgent)
			}
			requireStoredHandoff(t, rig.harness.client, "infra", roleHandoffAgent, row.bare)
			retry, answer := rig.publish(t, key)
			switch {
			case retry.Code != http.StatusOK || !answer.Duplicate:
				t.Errorf("the repeated role publish answers %d %s; want 200, the stored hand-off as a duplicate", retry.Code, retry.Body.String())
			case row.control && answer.Recipient != roleHandoffAgent:
				t.Errorf("control: the repeated role publish answers %s; want recipient %s", retry.Body.String(), roleHandoffAgent)
			case !row.control && answer.Recipient != "":
				t.Errorf("the repeated role publish answers %s: it names %s by the hand-off it would make, although the stored hand-off carries no project or role token",
					retry.Body.String(), roleHandoffAgent)
			}
			if count, _ := projectHandoffs(t, rig.harness.client, "infra", roleHandoffAgent); count != 1 {
				t.Errorf("after the repeated role publish the stream holds %d hand-offs for %s; want the first one", count, roleHandoffAgent)
			}
		})
	}
}

// A role publish repeated under its key meets a retained hand-off whose envelope holds the publish's
// dedupe key only under "Dedupe_Key", and another one under "dedupe_key". Read by its exact keys, that
// hand-off is not the publish's, so the repeat is refused: no answer from it, no second hand-off and
// no wake.
//
// Control: the hand-off stored as handed is answered as a duplicate that names S.
func TestARoleHandoffsDuplicateReadsTheStoredHandoffByItsExactKeys(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		doubled bool
	}{
		{"a stored hand-off whose envelope doubles its dedupe key", true},
		{"control: the stored hand-off as handed", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const key = "sites-role-doubled"
			rig := newRoleHandoffRig(t)
			if row.doubled {
				rig.deps.handoff.retain = doubledDedupeKeyHandoffs(rig.deps.client)
			}
			first, handed := rig.publish(t, key)
			if first.Code != http.StatusOK || handed.Recipient != roleHandoffAgent || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first role publish answers %d %s; want 200, a new hand-off to %s", first.Code, first.Body.String(), roleHandoffAgent)
			}
			requireStoredHandoff(t, rig.harness.client, "infra", roleHandoffAgent, false)
			watch := privateWakes(rig.privateRig)
			watch.agentWakes(t)
			retry, answer := rig.publish(t, key)
			const what = "the repeated role publish"
			switch {
			case row.doubled && retry.Code == http.StatusOK:
				t.Errorf("%s answers %d %s; want a refusal, since the stored hand-off's envelope holds another dedupe key under its exact key",
					what, retry.Code, retry.Body.String())
			case !row.doubled && (retry.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != roleHandoffAgent):
				t.Errorf("control: %s answers %d %s; want 200, the stored hand-off to %s as a duplicate", what, retry.Code, retry.Body.String(), roleHandoffAgent)
			}
			watch.requireNone(t, what)
			if count, _ := projectHandoffs(t, rig.harness.client, "infra", roleHandoffAgent); count != 1 {
				t.Errorf("after the repeated role publish the stream holds %d hand-offs for %s; want the first one", count, roleHandoffAgent)
			}
		})
	}
}

func doubledDedupeKeyHandoffs(client *bus.Client) func(context.Context, string, []byte, string) (bus.StoredAck, error) {
	return func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
		var fields, envelope map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return bus.StoredAck{}, fmt.Errorf("decode the hand-off to double its envelope's dedupe key: %w", err)
		}
		if err := json.Unmarshal(fields["envelope"], &envelope); err != nil || envelope["dedupe_key"] == nil {
			return bus.StoredAck{}, fmt.Errorf("read the dedupe key of the hand-off's envelope %s: %v", fields["envelope"], err)
		}
		key := envelope["dedupe_key"]
		envelope["dedupe_key"] = json.RawMessage(`"another"`)
		single, err := json.Marshal(envelope)
		if err != nil {
			return bus.StoredAck{}, fmt.Errorf("encode the hand-off's envelope with another dedupe key: %w", err)
		}
		fields["envelope"] = json.RawMessage(string(single[:len(single)-1]) + `,"Dedupe_Key":` + string(key) + "}")
		doubled, err := json.Marshal(fields)
		if err != nil {
			return bus.StoredAck{}, fmt.Errorf("encode the hand-off with its envelope's dedupe key doubled: %w", err)
		}
		return client.PublishRetained(ctx, subject, doubled, msgID)
	}
}

// A keyed send to S, a stopped Legion agent of INFRA with no session entry and no record, while the
// deployed stream does not capture the keyed lookup's lane: the keyed lookup is skipped, and the
// hand-off takes the earlier build's subject-specific id. Its retry meets that stored hand-off through
// the hand-off attempt's own publish, a stored acknowledgement to the target itself, and judges it as
// a keyed retry judges what its lookup finds. Stored with no project and no role token, the hand-off
// shows its agent to no caller whom the private-project rule can hide an agent from: the retry is
// answered as a stored copy for a stopped session with no entry, with a state, and publishes nothing
// again, no wake included.
//
// Control: the hand-off stored as handed is answered as such.
func TestAKeyedRetryJudgesAHandoffItsOwnHandoffAttemptMeets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		bare    bool
		control bool
	}{
		{"a stored hand-off that carries no project or role token", true, false},
		{"control: the stored hand-off as handed", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent, sender, reader = "ses_sites_attempt_agent", "ses_sites_attempt_sender", "ses_sites_attempt_reader"
			const key = "sites-attempt-handoff"
			rig := newPrivateRigWith(t, privateRigOptions{relay: newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, bus.WithStreamSubjectsRefresh(100*time.Millisecond))})
			withLegionAgent(t, rig.deps, agentEntry(agent, "infra", "51", "implementer"))
			rig.makePrivate(t, "PRIV")
			narrowAwayLookupLane(t, rig.deps.client, contracts.LegacyAgentSubject(agent))
			if row.bare {
				rig.deps.handoff.retain = bareHandoffs(rig.deps.client)
			}
			send := func(from string) *httptest.ResponseRecorder {
				t.Helper()
				return rig.call(t, http.MethodPost, rig.namedToken(from, "INFRA"), sendRoute,
					fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":%q}`, agent, from, key))
			}
			first := send(sender)
			if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
			}
			requireStoredHandoff(t, rig.harness.client, "infra", agent, row.bare)
			watch := privateWakes(rig)
			watch.agentWakes(t)
			retry := send(reader)
			answer := decodedSendAnswer(t, retry)
			what := "the second caller's keyed send to " + agent
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, agent)
			} else if retry.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != agent || answer.RecipientState != session.Gone || answer.State == "" {
				t.Errorf("%s answers %d %s; want 200, the stored copy as a duplicate for %s, recipient_state gone and a state, as for a stopped session with no entry: a stored hand-off that carries no project or role token was answered as a hand-off",
					what, retry.Code, retry.Body.String(), agent)
			}
			watch.requireNone(t, what)
			requireNothingStoredAgain(t, rig.harness.client, "infra", agent, agent)
		})
	}
}

func forgedHandoffs(client *bus.Client, project, roleToken string) func(context.Context, string, []byte, string) (bus.StoredAck, error) {
	return func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			return bus.StoredAck{}, fmt.Errorf("decode the hand-off to store it with other fields: %w", err)
		}
		fields["project"], fields["role_token"] = project, roleToken
		forged, err := json.Marshal(fields)
		if err != nil {
			return bus.StoredAck{}, fmt.Errorf("encode the hand-off with other fields: %w", err)
		}
		return client.PublishRetained(ctx, subject, forged, msgID)
	}
}

// A keyed retry to S after it registered again in INFRA, whose stored hand-off lies on S's hand-off
// subject of PRIV while its body names a project and a role token of INFRA. Only a hand-off on its own
// subject, notifications.legion.<project>.agents.<target_session>, is judged by its fields, so a
// caller of INFRA alone is answered the ordinary stored copy for the live S, and no hand-off. Nor is a
// hand-off whose role token names another project than its own judged by that role token: stored on
// S's subject of PRIV with its project PRIV and a role token of INFRA, it names no agent, and the
// caller of INFRA alone gets the ordinary answer too.
//
// Control: S's agent works for INFRA, its hand-off is stored as handed, and the caller is answered it.
func TestAKeyedRetryTrustsAHandoffsFieldsOnItsOwnSubjectAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		project  string
		forgedAs string
		why      string
		control  bool
	}{
		{"an agent of PRIV whose stored hand-off names INFRA", "priv", "infra", "the stored hand-off lies on the hand-off subject of PRIV, so its body's INFRA fields count for nothing", false},
		{"an agent of PRIV whose stored hand-off's role token names INFRA", "priv", "priv", "the stored hand-off's role token names INFRA, not its project PRIV, so it names no agent", false},
		{"control: an agent of INFRA whose hand-off is stored as handed", "infra", "", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent, sender, reader = "ses_sites_forged_agent", "ses_sites_forged_sender", "ses_sites_forged_reader"
			const key = "sites-forged-handoff"
			rig := newPrivateRig(t)
			entry := agentEntry(agent, row.project, "61", "implementer")
			stateAnswering(t, withLegionAgent(t, rig.deps, entry), entry.LegionProject, true)
			rig.makePrivate(t, "PRIV")
			if row.forgedAs != "" {
				rig.deps.handoff.retain = forgedHandoffs(rig.deps.client, row.forgedAs, legionclaim.RoleToken("infra", "INFRA-61", "implementer"))
			}
			send := func(token, from string) *httptest.ResponseRecorder {
				t.Helper()
				return rig.call(t, http.MethodPost, token, sendRoute,
					fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":%q}`, agent, from, key))
			}
			first := send(rig.personToken(sender, "PRIV"), sender)
			if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
			}
			rig.placeElsewhere(t, agent, "INFRA")
			if _, state := rig.deps.sessions.Lookup(agent); state != session.Live {
				t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", agent, state)
			}
			retry := send(rig.namedToken(reader, "INFRA"), reader)
			answer := decodedSendAnswer(t, retry)
			what := "the INFRA caller's keyed send to " + agent
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, agent)
			} else {
				requireOrdinaryAnswer(t, what, retry, answer, agent, row.why)
			}
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
		})
	}
}

// A keyed send to S, a stopped Legion agent of INFRA whose known-session record is of INFRA, hands
// the message off; the stream then stops capturing the keyed lookup's lane. A caller of INFRA alone
// repeats the send with no hand-off asked for: the keyed lookup is skipped, no hand-off is attempted,
// and the send's publish under the keyed id meets the stored hand-off as a duplicate. Stored with no
// project and no role token, that hand-off shows its agent to no caller whom the private-project rule
// can hide an agent from, so the retry is answered as a stored copy for the stopped S, and it
// publishes nothing again, no wake included: the first send's hand-off raised none.
//
// Control: the hand-off stored as handed is answered as such.
func TestAKeyedPublishThatMeetsAHiddenHandoffOwesNoWake(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		bare    bool
		control bool
	}{
		{"a stored hand-off that carries no project or role token", true, false},
		{"control: the stored hand-off as handed", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent, sender, reader = "ses_sites_publish_agent", "ses_sites_publish_sender", "ses_sites_publish_reader"
			const key = "sites-publish-handoff"
			rig := newPrivateRigWith(t, privateRigOptions{relay: newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, bus.WithStreamSubjectsRefresh(100*time.Millisecond))})
			withLegionAgent(t, rig.deps, agentEntry(agent, "infra", "71", "implementer"))
			registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, agent)
			rig.makePrivate(t, "PRIV")
			if row.bare {
				rig.deps.handoff.retain = bareHandoffs(rig.deps.client)
			}
			send := func(from, handoff string) *httptest.ResponseRecorder {
				t.Helper()
				return rig.call(t, http.MethodPost, rig.namedToken(from, "INFRA"), sendRoute,
					fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":%q%s}`, agent, from, key, handoff))
			}
			first := send(sender, "")
			if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
			}
			requireStoredHandoff(t, rig.harness.client, "infra", agent, row.bare)
			narrowAwayLookupLane(t, rig.deps.client, contracts.LegacyAgentSubject(agent))
			watch := privateWakes(rig)
			watch.agentWakes(t)
			retry := send(reader, `,"handoff":false`)
			answer := decodedSendAnswer(t, retry)
			what := "the second caller's keyed send to " + agent + " with no hand-off asked for"
			if row.control {
				requireHandoffAnswer(t, what, retry, answer, agent)
			} else if retry.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != agent || answer.State == "" {
				t.Errorf("%s answers %d %s; want 200, the stored copy as a duplicate for %s with the state its probe reads: a stored hand-off that carries no project or role token was answered as a hand-off",
					what, retry.Code, retry.Body.String(), agent)
			}
			watch.requireNone(t, what)
			requireNothingStoredAgain(t, rig.harness.client, "infra", agent, agent)
		})
	}
}

// A role-marked send with no idempotency_key, whose role has no live holder, hands the message to B,
// the role's Legion agent. The hand-off's acknowledgement is lost, its publish is sent again, and the
// stream answers it as a duplicate of the hand-off it stored (resentHandoffs). The send is answered
// that stored hand-off: 200, recipient B, recipient_state gone and no state, and no duplicate, since
// the hand-off is the send's own. It hands nothing off again and stores no copy for the target.
func TestARoleMarkedSendWhoseHandoffMeetsItsOwnStoredHandoffIsAnsweredIt(t *testing.T) {
	t.Parallel()
	const original, actual = "ses_sites_role_send_original", "ses_sites_role_send_actual"
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	entry := agentEntry(actual, "infra", "71", "reviewer")
	stateAnswering(t, withLegionAgent(t, rig.deps, entry), entry.LegionProject, true)
	rig.deps.handoff.retain = resentHandoffs(rig.deps.client.PublishRetained)
	rig.placeElsewhere(t, original, "INFRA")

	send := callerKeyPost(t, rig.deps, "send", map[string]any{
		"target_session": original, "role": entry.RoleToken, "source": "dispatch", "message": "for the role's recipient",
	}, callerKeyCredential{principal: rigDispatchPrincipal})
	answer := decodedSendAnswer(t, send)
	requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, actual, original)
	if send.Code != http.StatusOK || answer.Recipient != actual || answer.RecipientState != session.Gone || answer.State != "" || answer.Duplicate {
		t.Errorf("the role-marked send to %s whose hand-off met its own stored hand-off answers %d %s; want 200, the stored hand-off to %s, recipient_state gone and no state, as no duplicate",
			original, send.Code, send.Body.String(), actual)
	}
}
