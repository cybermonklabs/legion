//go:build testhooks

package api

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestExpertPressAnswerBytesMatchBaseline(t *testing.T) {
	t.Parallel()
	var baseline expertPressWireBaseline
	if err := json.Unmarshal(expertPressBaselineJSON, &baseline); err != nil {
		t.Fatalf("read expert press baseline: %v", err)
	}

	database := storetest.Open(t)
	rig := newExpertPressRig(t, database, agentSessions)
	issueKey, askID := seedSmallExpertPress(t, rig, expertPressBaselineComment)
	reads, writes := smallExpertPressCases(issueKey, askID)
	if want := len(reads) + len(writes) + 2 + len(expertPressPreparedWrites); len(baseline.Cases) != want || len(baseline.Heads) != want {
		t.Fatalf("baseline has %d cases and %d heads, want %d of each", len(baseline.Cases), len(baseline.Heads), want)
	}

	var askCreated, followedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select a.created_at, f.since
		from asks a join ask_followers f on f.ask_id = a.id
		where a.id = $1 and a.issue_key = $2 and f.session_id = $3
	`, askID, issueKey, expertPressSession).Scan(&askCreated, &followedAt); err != nil {
		t.Fatalf("read the fixture ask and follower: %v", err)
	}
	if !followedAt.Equal(askCreated) {
		t.Fatalf("stored follower since = %s, want the ask's creation time %s", followedAt, askCreated)
	}

	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			got := rig.request(t, tc).Body.Bytes()
			if tc.name == expertPressColdComments {
				baseline.require(t, tc.name, got, expertPressCommentFields(t, database, issueKey, expertPressBaselineComment, "0.")...)
				return
			}
			if *expertPressDropClaimant && tc.name == "cookie-get-ask" {
				field := []byte(`,"claimant":null`)
				if bytes.Count(got, field) != 1 {
					t.Fatal("negative control requires exactly one claimant:null field")
				}
				got = bytes.Replace(got, field, nil, 1)
			}
			baseline.require(t, tc.name, got,
				expertPressUUID(t, "ask.id", askID),
				expertPressTime(t, "ask.created_at", askCreated),
				expertPressTime(t, "followers.0.since", followedAt),
			)
		})
	}
	for _, tc := range writes {
		t.Run(tc.name, func(t *testing.T) {
			got := rig.request(t, tc).Body.Bytes()
			if tc.name == "cookie-post-comment" {
				baseline.require(t, tc.name, got, expertPressCommentFields(t, database, issueKey, expertPressNewComment, "")...)
				return
			}
			baseline.require(t, tc.name, got,
				expertPressUUID(t, "id", askID),
				expertPressTime(t, "created_at", askCreated),
				expertPressTime(t, "answer.at", expertPressAnsweredAt(t, database, issueKey, askID)),
			)
		})
	}
	t.Run(expertPressSendName, func(t *testing.T) {
		got := rig.send(t, expertPressSession).Body.Bytes()
		var messageID, attemptMessageID string
		var messageCreated, attemptCreated time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select m.id::text, m.created_at, d.message_id::text, d.created_at
			from messages m join message_deliveries d on d.message_id = m.id and d.attempt = 1
			where m.target = $1 and m.body = $2 and m.author->>'id' = $3
		`, "session:"+expertPressSession, expertPressSendBody, signedInLogin).
			Scan(&messageID, &messageCreated, &attemptMessageID, &attemptCreated); err != nil {
			t.Fatalf("read the committed Send message and its first attempt: %v", err)
		}
		if !attemptCreated.Equal(messageCreated) {
			t.Fatalf("stored attempt created_at = %s, want the message's creation time %s", attemptCreated, messageCreated)
		}
		baseline.require(t, expertPressSendName, got,
			expertPressUUID(t, "id", messageID),
			expertPressTime(t, "created_at", messageCreated),
			expertPressUUID(t, "deliveries.0.message_id", attemptMessageID),
			expertPressTime(t, "deliveries.0.created_at", attemptCreated),
		)
	})
	rig.runPreparedWrites(t, issueKey, func(t *testing.T, name string, got []byte, target expertPressTarget) {
		if name == expertPressAskReply {
			reply := expertPressCommentFields(t, database, target.issueKey, expertPressReplyBody, "")
			baseline.require(t, name, got, reply[0], expertPressUUID(t, "ask_id", target.askID), reply[1])
			return
		}
		var created time.Time
		if err := database.Pool.QueryRow(t.Context(), `select created_at from asks where id = $1`, target.askID).Scan(&created); err != nil {
			t.Fatalf("read the ask block's ask: %v", err)
		}
		baseline.require(t, name, got,
			expertPressUUID(t, "id", target.askID),
			expertPressUUID(t, "block_artifact.id", target.artifactID),
			expertPressTime(t, "created_at", created),
			expertPressTime(t, "answer.at", expertPressAnsweredAt(t, database, target.issueKey, target.askID)),
		)
	})
	// Read once the writes above changed it, the comment list builds from the list its cold read
	// kept, and answers the baseline's bytes, which the whole build answers.
	t.Run(expertPressKeptComments, func(t *testing.T) {
		got := rig.readKeptComments(t, issueKey).Body.Bytes()
		baseline.require(t, expertPressKeptComments, got, expertPressListFields(t, database, issueKey)...)
	})
}

func expertPressCommentFields(t *testing.T, database *store.Store, issueKey, body, prefix string) []expertPressGenerated {
	t.Helper()
	var id string
	var created time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select id::text, created_at from comments where issue_key = $1 and body = $2 and author->>'id' = $3
	`, issueKey, body, signedInLogin).Scan(&id, &created); err != nil {
		t.Fatalf("read the stored comment %q: %v", body, err)
	}
	return []expertPressGenerated{
		expertPressUUID(t, prefix+"id", id),
		expertPressTime(t, prefix+"created_at", created),
	}
}
