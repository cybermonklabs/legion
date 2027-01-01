package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// agentEntryRead is the subject of a direct get of sessionID's entry in the Legion agent registry.
// A direct get names the key in its subject; a read the stream's leader answers names it in its body.
func agentEntryRead(sessionID string) string {
	return "$JS.API.DIRECT.GET.KV_" + bus.LegionAgentBucket + "." + testnats.KVSubject(bus.LegionAgentBucket, "session."+sessionID)
}

// agentEntryReads reopens agents over a relay that acts on the direct gets of sessionID's entry
// alone. Every other read and write passes, and the direct gets pass too until a row arms the relay
// (agentReadFault). It requires that a read of the entry goes through the relay, so that a
// registry that read from the stream's leader would not make every fault a no-op.
func agentEntryReads(t *testing.T, url string, agents *legionagents.Store, sessionID string) *testnats.UnansweredRelay {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, url, agentEntryRead(sessionID))
	conn := testnats.Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	if err := agents.Reopen(testwait.Context(t), conn); err != nil {
		t.Fatalf("UNKNOWN: reopen the Legion agent registry through the relay: %v", err)
	}
	if _, err := agents.Entry(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("UNKNOWN: through the relay the registry reads %s's entry as %v; want the entry", sessionID, err)
	}
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("UNKNOWN: the relay took %d direct gets for one read of %s's entry; want 1, so that the registry's reads of the entry go through it", sent, sessionID)
	}
	return relay
}

// agentReadFault arms a relay of one session's entry reads (agentEntryReads). A nil fault lets
// every read through.
type agentReadFault func(relay *testnats.UnansweredRelay)

// absentAgent is a session the Legion agent registry holds no entry for.
const absentAgent = "ses_tester_no_such_agent"

var (
	// laterReadsHang lets the first read through and drops each later one, which then times out.
	laterReadsHang agentReadFault = func(relay *testnats.UnansweredRelay) { relay.PassThenDrop(1, math.MaxInt32) }
	// laterReadsFail lets the first read through and sends each later one to a subject nothing
	// answers, which fails it at once: no responders.
	laterReadsFail agentReadFault = func(relay *testnats.UnansweredRelay) {
		relay.Misdirect(1, math.MaxInt32, "tester.agent.read.unanswered")
	}
	// readsMiss sends each read to a key the bucket lacks, so the server answers "no such key", as a
	// copy of the bucket one write behind answers on a shared listener whose ENVOY_NATS_REPLICAS is
	// above 1 (internal/bus/kv.go, KeyValue.Get), while the stream's leader holds the key.
	readsMiss agentReadFault = func(relay *testnats.UnansweredRelay) { relay.Misdirect(0, math.MaxInt32, agentEntryRead(absentAgent)) }
)

func (f agentReadFault) arm(relay *testnats.UnansweredRelay) {
	if f == nil {
		relay.PassThenDrop(0, 0)
		return
	}
	f(relay)
}

const agentReadAgent = "ses_tester_reread_agent"

// agentReadRetry is one schedule on a shared listener while PRIV is private, with S's registry entry
// read through a relay (agentEntryReads). A caller whose token names PRIV sends with a key to S, a
// stopped Legion agent of agentProject with no session entry and no record, and the send is handed
// to S's daemon; with bare, the listener stores that hand-off without its agent's project and role
// token (bareHandoffs). With registersAgain, S then registers again in INFRA; without it, S still has
// no session entry and no record. The fault is then armed, and a second caller sends to S with the
// key: with a named token of INFRA alone, or, with sees, a person's token that names INFRA and PRIV.
// The schedule requires that the retry publish no wake and store nothing again, and logs how many
// direct gets of S's entry the relay took during it: whether the listener reads S's entry is no
// precondition.
type agentReadRetry struct {
	agentProject               string
	registersAgain, sees, bare bool
	fault                      agentReadFault
}

func (s agentReadRetry) run(t *testing.T) (*httptest.ResponseRecorder, listenerwire.SendResponse) {
	t.Helper()
	const agent, sender, reader = agentReadAgent, "ses_tester_reread_sender", "ses_tester_reread_caller"
	const key = "tester-reread-handoff"
	rig := newPrivateRig(t)
	entry := agentEntry(agent, s.agentProject, "41", "implementer")
	agents := withLegionAgent(t, rig.deps, entry)
	stateAnswering(t, agents, entry.LegionProject, true)
	if s.bare {
		rig.deps.handoff.retain = bareHandoffs(rig.deps.client)
	}
	relay := agentEntryReads(t, rig.url, agents, agent)
	rig.makePrivate(t, "PRIV")
	watch := privateWakes(rig)
	send := func(token, from string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":%q}`, agent, from, key))
	}

	first := send(rig.personToken(sender, "PRIV"), sender)
	if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
		t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
	}
	requireStoredHandoff(t, rig.harness.client, entry.LegionProject, agent, s.bare)
	if s.registersAgain {
		rig.placeElsewhere(t, agent, "INFRA")
		if _, state := rig.deps.sessions.Lookup(agent); state != session.Live {
			t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", agent, state)
		}
	}

	token := rig.namedToken(reader, "INFRA")
	if s.sees {
		token = rig.personToken(reader, "INFRA", "PRIV")
	}
	watch.agentWakes(t)
	s.fault.arm(relay)
	retry := send(token, reader)
	t.Logf("during the retry the relay took %d direct gets of %s's registry entry", relay.Sent(), agent)
	watch.requireNone(t, "the second caller's keyed send to "+agent)
	requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
	return retry, decodedSendAnswer(t, retry)
}

// The second read. A keyed retry to S, a stopped Legion agent of INFRA with no session entry and no
// record, by a caller of INFRA alone, while PRIV is private. The retry reads S's registry entry to
// place S, and that read shows S's agent to the caller. The keyed lookup then finds the stored
// hand-off to S. At b6ccb6b6 the listener judges that hand-off by reading S's entry a second time,
// and where that read alone times out or fails, it answers the stored copy as a stopped session's
// and publishes a wake that the first send, a hand-off, never raised. A retry publishes nothing
// again (docs/architecture.md: "Neither answer publishes anything again"), so the answer is the
// stored hand-off, which the request's own read showed: 200, recipient S, recipient_state gone and no
// state, as a duplicate, with no wake, no second hand-off and no session copy.
//
// The relay lets the retry's first direct get of S's entry through and makes each later one time out
// or fail. Whether the listener makes a later one is no precondition.
//
// Control: every read answers.
func TestAKeyedRetryWhoseSecondAgentReadFailsRaisesNoWake(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fault agentReadFault
	}{
		{"the reads after the first time out", laterReadsHang},
		{"the reads after the first fail", laterReadsFail},
		{"control: every read answers", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			retry, answer := agentReadRetry{agentProject: "infra", fault: row.fault}.run(t)
			if retry.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != agentReadAgent || answer.RecipientState != session.Gone || answer.State != "" {
				t.Errorf("the second caller's keyed send to %s answers %d %s; want 200, the stored hand-off to %s, recipient_state gone and no state, as a duplicate, since the request's own read showed its agent",
					agentReadAgent, retry.Code, retry.Body.String(), agentReadAgent)
			}
		})
	}
}

// A read that misses. The schedule of TestAKeyedRetryToAnAgentThatRegisteredAgainTellsNoHiddenHandoff:
// S, a stopped Legion agent of PRIV, is handed a keyed send, then registers again in INFRA, and a
// caller of INFRA alone sends to S with the key. The keyed lookup finds the stored hand-off to S. Here
// a direct get of S's registry entry answers "no such key", as a copy of the bucket one write behind
// answers on a shared listener (readsMiss): the hand-off proves that S's entry was written, and the
// stream's leader holds it. At b6ccb6b6 the listener reads the miss as no agent, so it shows the
// agent and answers recipient_state gone for the live S, which tells the caller that S has a Legion
// agent of PRIV. The answer is the ordinary one to the live S, with no wake, no second hand-off and no
// session copy. No Dispatch principal is needed.
//
// The relay misdirects every direct get of S's entry; reads the stream's leader answers pass. Whether
// the listener reads S's entry is no precondition.
//
// Guard: S's agent works for INFRA and the read misses. The hand-off carries INFRA, which the caller
// names, so the caller gets the stored hand-off: a miss hides nothing the hand-off shows, and the
// judgment is no second registry read.
//
// Controls: every read answers, and the caller of INFRA alone gets the ordinary answer; a caller
// whose token names PRIV gets the stored hand-off.
func TestAKeyedRetryWhoseAgentReadMissesTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		schedule agentReadRetry
		handoff  bool
	}{
		{"a caller of INFRA alone and the agent's entry read missing", agentReadRetry{agentProject: "priv", registersAgain: true, fault: readsMiss}, false},
		{"guard: a caller of INFRA alone, an agent of INFRA and the agent's entry read missing", agentReadRetry{agentProject: "infra", registersAgain: true, fault: readsMiss}, true},
		{"control: a caller of INFRA alone and every read answering", agentReadRetry{agentProject: "priv", registersAgain: true}, false},
		{"control: a caller that sees PRIV", agentReadRetry{agentProject: "priv", registersAgain: true, sees: true}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			retry, answer := row.schedule.run(t)
			what := "the second caller's keyed send to the live session " + agentReadAgent
			if row.handoff {
				requireHandoffAnswer(t, what, retry, answer, agentReadAgent)
				return
			}
			requireOrdinaryAnswer(t, what, retry, answer, agentReadAgent,
				"recipient_state gone tells a caller of INFRA alone that the session has a Legion agent of PRIV, which it does not see; a missing registry entry is no proof that the hand-off's agent shows")
		})
	}
}

// A keyed retry that meets a hand-off stored between its keyed lookup and its own hand-off, on a
// shared listener while PRIV is private. T is a stopped Legion agent of INFRA with no session entry
// and no record. B is a workflow role's Legion agent of agentProject with no session entry, whose
// known-session record lists INFRA, so B's session shows to a caller of INFRA. A caller of INFRA
// alone sends to T with a key. Its keyed lookup finds nothing, and the send is handed to T's daemon.
// Between that lookup and the hand-off's publish, a role-marked send to T with the same key, under
// Dispatch's principal with a caller-key source (source agent), is handed to B: the test drives it
// from the hand-off's publish (legionHandoff.retain), where a concurrent request lands. The retry's
// publish then meets B's hand-off under the keyed id, handOffForRequest returns that stored hand-off
// (answerHandedOff), and the send route names its recipient through shownHandoffRecipient
// (answerStoredHandoff). Where B's agent works for PRIV and a direct get of B's entry misses
// (readsMiss), b6ccb6b6 reads the miss as no agent and names B. The answer is 200, the stored
// hand-off as a duplicate, with recipient "", no wake, no hand-off to T and no session copy.
//
// The first send is latent in production, as TestAnEdgeKeyedRetryNamesNoHiddenAgentOfAStoredHandoff
// says: Dispatch's client sends source dispatch, whose key is no caller's key. Whether the listener
// reads B's entry is no precondition; the relay's count is logged.
//
// Rows: B's agent of PRIV with every read answering, which hides B. Guard: B's agent of INFRA with
// its entry read missing, which names B, since the hand-off carries INFRA, which the caller names: the
// judgment is no second registry read. Control: B's agent of INFRA with every read answering, which
// names B.
func TestARacedKeyedRetryNamesNoHiddenRecipientOfTheHandoffItMeets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		agentProject string
		fault        agentReadFault
		named        bool
	}{
		{"an agent of PRIV whose entry read misses", "priv", readsMiss, false},
		{"an agent of PRIV whose entry read answers", "priv", nil, false},
		{"guard: an agent of INFRA whose entry read misses", "infra", readsMiss, true},
		{"control: an agent of INFRA whose entry read answers", "infra", nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const target, actual, reader = "ses_tester_raced_target", "ses_tester_raced_actual", "ses_tester_raced_reader"
			const key = "tester-raced-handoff:steer"
			rig := newPrivateRig(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			targetEntry := agentEntry(target, "infra", "52", "implementer")
			entry := agentEntry(actual, row.agentProject, "206", "reviewer")
			agents := withLegionAgent(t, rig.deps, targetEntry)
			putLegionAgent(t, agents, entry)
			stateAnswering(t, agents, entry.LegionProject, true)
			relay := agentEntryReads(t, rig.url, agents, actual)
			registerScoped(t, rig.deps.known, "named:INFRA:outside@example.com", []string{"INFRA"}, actual)
			rig.makePrivate(t, "PRIV")
			watch := privateWakes(rig)

			targetHandoff := listenerwire.LegionHandoffSubject(targetEntry.LegionProject, target)
			raced := false
			rig.deps.handoff.retain = func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
				if subject == targetHandoff && !raced {
					raced = true
					first := callerKeyPost(t, rig.deps, "send", map[string]any{
						"target_session": target, "role": entry.RoleToken,
						"source": "agent", "source_session": "ses_tester_raced_first_sender",
						"message": "for the role's recipient", "idempotency_key": key,
					}, callerKeyCredential{principal: rigDispatchPrincipal})
					if stored := decodedSendAnswer(t, first); first.Code != http.StatusOK || stored.Recipient != actual || stored.Duplicate {
						t.Fatalf("UNKNOWN: the role-marked send to %s that lands between the retry's lookup and its hand-off answers %d %s; want 200, a new hand-off to %s",
							target, first.Code, first.Body.String(), actual)
					}
					requireStoredHandoff(t, rig.harness.client, entry.LegionProject, actual, false)
					row.fault.arm(relay)
				}
				return rig.deps.client.PublishRetained(ctx, subject, data, msgID)
			}

			watch.agentWakes(t)
			retry := rig.call(t, http.MethodPost, rig.namedToken(reader, "INFRA"), sendRoute,
				fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":%q}`, target, reader, key))
			if !raced {
				t.Fatalf("UNKNOWN: the keyed send to %s answers %d %s and handed nothing to its daemon, so no send landed between its keyed lookup and its hand-off",
					target, retry.Code, retry.Body.String())
			}
			t.Logf("after the raced send the relay took %d direct gets of %s's registry entry", relay.Sent(), actual)
			answer := decodedSendAnswer(t, retry)
			what := "the caller's keyed send to " + target + ", which met the stored hand-off to " + actual
			if row.named {
				requireHandoffAnswer(t, what, retry, answer, actual)
			} else {
				requireHiddenRecipientAnswer(t, what, retry, answer, actual,
					fmt.Sprintf("naming %s tells a caller of INFRA alone the session of a Legion agent of PRIV (issue %s); a missing registry entry is no proof that the agent shows", actual, entry.Issue))
			}
			watch.requireNone(t, what)
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, actual, target)
			if count, _ := projectHandoffs(t, rig.harness.client, targetEntry.LegionProject, target); count != 0 {
				t.Errorf("after the raced retry the stream holds %d hand-offs for %s; want none, since its publish met the stored hand-off to %s", count, target, actual)
			}
		})
	}
}
