package main

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// deleteAgentEntry deletes entry's three keys from the legion_agents bucket, as an operator's
// `nats kv del` does, or any NATS user that holds the bucket's write grant
// (natsgrant.KVWrite). No Envoy route or store call deletes an entry. The edge's registry then
// reads no entry for the session.
func deleteAgentEntry(t *testing.T, rig *edgeRig, entry legionagents.Entry) {
	t.Helper()
	if rig.deps.legionAgents == nil || rig.deps.legionAgents.store() != rig.agents {
		t.Fatal("UNKNOWN: the edge's routes read another Legion agent registry than the rig's")
	}
	raw, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("UNKNOWN: open %s: %v", bus.LegionAgentBucket, err)
	}
	for _, key := range []string{
		"session." + entry.SessionID,
		"role." + entry.RoleToken + "." + entry.SessionID,
		"issue." + entry.Issue + "." + entry.SessionID,
	} {
		if err := raw.Delete(key); err != nil {
			t.Fatalf("UNKNOWN: delete %s from %s: %v", key, bus.LegionAgentBucket, err)
		}
	}
	if _, err := rig.agents.Entry(testwait.Context(t), entry.SessionID); !errors.Is(err, legionagents.ErrNotFound) {
		t.Fatalf("UNKNOWN: after the delete the edge's registry reads %s's entry as %v; want legionagents.ErrNotFound", entry.SessionID, err)
	}
}

// The target itself at the edge, with its agent's registry entry deleted after the hand-off.
// Deps that hand off, as a shared listener's do, hand a keyed send to S, a stopped Legion agent
// with no session entry and no record, to S's daemon. S then registers again in PRIV. S's
// entry is then deleted. A reader at the edge, which serves PRIV, then sends to S with the key.
// The keyed lookup finds the stored hand-off to S itself, and that record still names S's
// agent's project and role token. When that agent worked for INFRA, the edge does not show
// the agent, with or without its entry. So the reader must not be answered recipient_state gone
// for the live S, which tells it that S had such an agent: it gets the ordinary answer to the live
// S, the stored copy as a duplicate, and the retry publishes no wake. A session that never had an
// agent is never handed off, and the edge answers it the state the probe reads.
//
// Guard: S's agent works for PRIV and its entry is deleted. The stored hand-off names PRIV, which
// the edge serves, so the reader is answered the hand-off: a deleted entry hides nothing the hand-off
// shows, and the judgment is no second registry read.
//
// Control: S's agent works for PRIV, its entry stands, and the reader is answered the hand-off.
func TestAnEdgeKeyedRetryToItsTargetWhoseAgentEntryIsDeletedTellsNoHiddenHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		agentProject string
		deleted      bool
		handoff      bool
	}{
		{"an agent of a project the edge does not serve, its entry deleted", "infra", true, false},
		{"guard: an agent of the edge's project, its entry deleted", "priv", true, true},
		{"control: an agent of the edge's project, its entry standing", "priv", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent, reader = "ses_tester_noentry_target", "ses_tester_noentry_target_reader"
			const key = "tester-noentry-target:steer"
			rig := newEdgeRigServing(t, []string{"PRIV"})
			watch := watchEdgeWakes(t, rig)
			entry := agentEntry(agent, row.agentProject, "31", "implementer")
			shared := handingOffDeps(t, rig, entry)
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "UNKNOWN: the edge reader's registration")

			first := callerKeyPost(t, shared, "send", map[string]any{
				"target_session": agent, "source": "agent", "source_session": "ses_tester_noentry_target_first_sender",
				"message": "for the agent", "idempotency_key": key,
			}, callerKeyCredential{})
			if handed := decodedSendAnswer(t, first); first.Code != http.StatusOK || handed.Recipient != agent || handed.RecipientState != session.Gone || handed.Duplicate {
				t.Fatalf("UNKNOWN: the first keyed send to the stopped agent %s answers %d %s; want 200, a new hand-off to its daemon", agent, first.Code, first.Body.String())
			}
			requireStoredHandoff(t, rig.harness.client, entry.LegionProject, agent, false)
			rig.placeElsewhere(t, agent, "PRIV")
			if _, state := rig.deps.sessions.Lookup(agent); state != session.Live {
				t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", agent, state)
			}
			if row.deleted {
				deleteAgentEntry(t, rig, entry)
			}

			watch.agentWakes(t)
			retry, answer := edgeSend(t, rig, token, reader, agent, key)
			what := "the edge reader's keyed retry to the live session " + agent
			if row.handoff {
				requireHandoffAnswer(t, what, retry, answer, agent)
			} else {
				requireOrdinaryAnswer(t, what, retry, answer, agent,
					fmt.Sprintf("recipient_state gone tells it that %s had a Legion agent of %s, which the edge does not show; the stored hand-off still names project %q and role token %q after the agent's registry entry was deleted",
						agent, entry.Issue, entry.LegionProject, entry.RoleToken))
			}
			watch.requireNone(t, what)
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, agent, agent)
		})
	}
}

// A different recipient at the edge, with its agent's registry entry deleted after the hand-off.
// This is the schedule of TestAnEdgeKeyedRetryNamesNoHiddenAgentOfAStoredHandoff: deps that hand
// off, as a shared listener's do, hand a role-marked keyed send to the target, original, to B, the
// role's agent. B's record lists PRIV, a project the edge serves, so the record alone shows B.
// B's agent works for INFRA, and B's entry is deleted before an edge reader of PRIV sends to
// original with the key. The answer names no B: the stored hand-off still names INFRA, a project
// the edge does not serve. It is 200, the stored hand-off as a duplicate, with recipient "", and the
// retry publishes no wake.
//
// The path is latent in production, as that test says: the first send must be role-marked under
// Dispatch's principal with a caller-key source (source agent).
//
// Guard: B's agent works for PRIV, B registers again in PRIV, and B's entry is deleted. The stored
// hand-off names PRIV, which the edge serves, so the answer names B: a deleted entry hides nothing
// the hand-off shows, and the judgment is no second registry read.
//
// Control: B's agent works for PRIV, B registers again in PRIV, and B's entry stands. The answer
// names B.
func TestAnEdgeKeyedRetryNamesNoAgentWhoseEntryIsDeletedOfAStoredHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		agentProject   string
		registersAgain bool
		deleted        bool
		named          bool
	}{
		{"a gone agent of a project the edge does not serve, its entry deleted", "infra", false, true, false},
		{"a live agent of a project the edge does not serve, its entry deleted", "infra", true, true, false},
		{"guard: a live agent of the edge's project, its entry deleted", "priv", true, true, true},
		{"control: a live agent of the edge's project, its entry standing", "priv", true, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const original, actual, reader = "ses_tester_noentry_original", "ses_tester_noentry_actual", "ses_tester_noentry_reader"
			const key = "tester-noentry-handoff:steer"
			rig := newEdgeRigServing(t, []string{"PRIV"})
			watch := watchEdgeWakes(t, rig)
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
				"source": "agent", "source_session": "ses_tester_noentry_first_sender",
				"message": "for the role's recipient", "idempotency_key": key,
			}, callerKeyCredential{principal: rigDispatchPrincipal})
			if stored := decodedSendAnswer(t, first); first.Code != http.StatusOK || stored.Recipient != actual || stored.Duplicate {
				t.Fatalf("UNKNOWN: the role-marked first send to %s answers %d %s; want 200, a new hand-off to %s", original, first.Code, first.Body.String(), actual)
			}
			requireStoredHandoff(t, rig.harness.client, entry.LegionProject, actual, false)
			if row.registersAgain {
				rig.placeElsewhere(t, actual, "PRIV")
				if _, state := rig.deps.sessions.Lookup(actual); state != session.Live {
					t.Fatalf("UNKNOWN: %s is %s after it registered again; want live", actual, state)
				}
			}
			if row.deleted {
				deleteAgentEntry(t, rig, entry)
			}

			watch.agentWakes(t)
			retry, answer := edgeSend(t, rig, token, reader, original, key)
			what := "the edge reader's keyed retry to " + original
			if row.named {
				requireHandoffAnswer(t, what, retry, answer, actual)
			} else {
				requireHiddenRecipientAnswer(t, what, retry, answer, actual,
					fmt.Sprintf("naming %s tells the reader of %s, %s (issue %s), which the edge does not show; the stored hand-off still names project %q and role token %q",
						actual, actual, row.name, entry.Issue, entry.LegionProject, entry.RoleToken))
			}
			watch.requireNone(t, what)
			requireNothingStoredAgain(t, rig.harness.client, entry.LegionProject, actual, original)
		})
	}
}
