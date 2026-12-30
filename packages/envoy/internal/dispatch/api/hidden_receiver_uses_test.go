package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// recordVaultUses makes the hidden session one whose uses are all known, one of them held to its private project.
func (rig *messageRecipientRig) recordVaultUses(t *testing.T) {
	t.Helper()
	seedExec(t, rig.database, "forget the session without a record", `delete from agent_sessions where id = $1`, recipientInVault)
	useSession(t, rig.database, recipientInVault, recipientInsider, "VAULT", "OPEN")
	seedExec(t, rig.database, "the project of the session with a record", `update agent_sessions set project_key = 'VAULT' where id = $1`, recipientInVault)
}

// TestAMessageToAHiddenSessionWithRecordedUsesReadsAsOneToAMissingSession: what the session used gives nothing to a
// message whose writer does not see the session. Else the writer could not store it, and would learn that the id is taken.
func TestAMessageToAHiddenSessionWithRecordedUsesReadsAsOneToAMissingSession(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true, wholeAnswers: true})
	rig.recordVaultUses(t)
	client := rig.dialBuild(t, "dev", asUser(recipientOutside))
	subscribeEvents(t, client, "events", nil)
	hiddenID, hidden := rig.keptDirect(t, client, recipientInVault)
	missingID, missing := rig.keptDirect(t, client, recipientMissing)
	requireSameReadings(t, hidden, missing)
	for session, id := range map[string]string{recipientInVault: hiddenID, recipientMissing: missingID} {
		if listed := rig.listedFor(t, recipientOutside, session); !slices.Equal(listed, []string{id}) {
			t.Errorf("the writer's list of %s holds %v, want its message %s", session, listed, id)
		}
	}
	for _, writer := range rig.everyWriter() {
		t.Run(writer.name+" on an issue", func(t *testing.T) {
			requireSameReadings(t, rig.keptOnIssue(t, writer, recipientInVault), rig.keptOnIssue(t, writer, recipientMissing))
		})
	}
	stored := func(id string) string {
		t.Helper()
		var keys string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select concat_ws(' ', coalesce(m.project_key, '-'), m.owner, m.parties, m.target_project_keys, e.target_project_keys, d.target_project_keys,
				(select count(*) from session_use_waiting))
			from messages m join events e on e.type = 'message.created' and e.payload ->> 'id' = m.id::text
			join message_deliveries d on d.message_id = m.id and d.attempt = 1 where m.id = $1::text::uuid`, id).Scan(&keys); err != nil {
			t.Fatalf("read what the message %s stored: %v", id, err)
		}
		return keys
	}
	if toHidden, toMissing := stored(hiddenID), stored(missingID); toHidden != toMissing {
		t.Errorf("the message to the hidden session stored %q, the one to the missing session %q", toHidden, toMissing)
	}
	rig.requireNothingReached(t)
}

func TestAWithheldMessageToASessionWithRecordedUsesWaitsForItsWritersRetry(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	rig.recordVaultUses(t)
	requireWithheldUntilTheRetry(t, rig)
}

// TestABroadcastToAHiddenSessionWithRecordedUsesAnswersAsToAMissingOne holds it for the sessions that a broadcast names.
func TestABroadcastToAHiddenSessionWithRecordedUsesAnswersAsToAMissingOne(t *testing.T) {
	t.Parallel()
	const visible, hidden, missing = "broadcast-uses-visible", "broadcast-uses-hidden", "broadcast-uses-missing"
	listener, _ := newBroadcastListener(t, `[
		{"session_id":"broadcast-uses-visible","title":"Visible broadcast session","capabilities":["steer"]},
		{"session_id":"broadcast-uses-hidden","title":"Hidden broadcast session","capabilities":["steer"]}
	]`)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	for session, project := range map[string]string{visible: brokerTestProject, hidden: privateTestProject} {
		useSession(t, rig.database, session, "alice", project)
		seedExec(t, rig.database, "place "+session, `update agent_sessions set project_key = $2, placed_by_broker = true where id = $1`, session, project)
	}
	rig.makePrivate(t)
	for _, kind := range []string{"restricted", "full"} {
		seedMember(t, rig.database, rig.deps, "bob", kind, brokerTestProject)
		for _, version := range []string{"v1", "v2"} {
			t.Run(kind+"/"+version, func(t *testing.T) {
				requireBroadcastExcluding(t, "a broadcast to all three", dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/broadcasts",
					map[string]any{"body": "Report status.", "delivery": "steer", "session_ids": []string{visible, hidden, missing}}, "bob"), visible,
					[]broadcastExclusion{{SessionID: hidden, Reason: contracts.NoLiveSession}, {SessionID: missing, Reason: contracts.NoLiveSession}})
				answers := map[string]string{}
				for _, session := range []string{hidden, missing} {
					response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/broadcasts",
						map[string]any{"body": "Report status.", "delivery": "steer", "session_ids": []string{session}}, "bob")
					answers[session] = readingWithout(readingOf(response), "", session)
				}
				if answers[hidden] != answers[missing] {
					t.Errorf("a broadcast tells a hidden session from a missing one:\nhidden:  %s\nmissing: %s", answers[hidden], answers[missing])
				}
			})
		}
	}
}
