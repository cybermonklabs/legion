package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// release1Tables are the tables a keyed write on a message route writes into, in either build.
var release1Tables = []string{"messages", "message_deliveries", "comments", "delivery_intents", "events"}

// The texts of the message and the broadcast the test seeds, which no request of it sends, so a
// replay that answers them is told from an answer that echoes the request.
const (
	heldMessageBody       = "A message this build holds."
	release1BroadcastBody = "A broadcast of a later build."
)

// A later build stores a post written through a message route as a comment with no message side,
// and keeps the key's recovery point naming that comment, alone or as its message too. This build
// cannot read such a point, or one whose message no row holds, so a repeat under the same key - of
// POST agents/{session_id}/messages, issues/{key}/messages and broadcasts, on /api/v1 and /api/v2
// alike - answers 503 RECOVERY_UNREADABLE with no Idempotency-Replayed header, keeps no answer of
// it and writes nothing: the caller asks again under that key until a process of the later build
// answers it, where a refusal it took as final would have it send the post again under a new key.
// The later build links a broadcast's copy to its broadcast through a column of comments this
// build's schema lacks; before that column exists, a broadcast with no message copy answers as
// before. A point that names a message this build holds answers that message, and a broadcast that
// left every session out, so that neither side holds a copy, answers that broadcast, each replayed
// under 201; a point that names neither a message nor a comment answers as before.
func TestAMessageReplayWithNoMessageAsksAgain(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Posts of a later build", "before").Key
	created := http.StatusCreated
	versions := []string{"v1", "v2"}
	agentBody := map[string]any{"body": "Status?", "delivery": "btw"}
	issueBody := map[string]any{"body": "A post on the issue."}
	broadcastBody := map[string]any{"body": "Status?", "delivery": "btw", "session_ids": []string{"s1", "s2"}}

	// The answers a row wants: the later build's write refused for a repeat under its key, the
	// write replayed, or any answer but that refusal.
	const (
		unread = iota
		replays
		asBefore
	)
	type resource struct{ id, body string }
	type row struct {
		name     string
		key      string
		pattern  string
		target   string
		path     map[string]string
		body     map[string]any
		recovery any
		want     int
		// answer is the message or broadcast a row that replays answers.
		answer resource
	}
	agent := func(version, name, key string, recovery any) row {
		return row{name: version + " " + name, key: version + "-" + key, pattern: "/api/" + version + "/agents/{session_id}/messages",
			target: "/api/" + version + "/agents/s1/messages", path: map[string]string{"session_id": "s1"}, body: agentBody,
			recovery: recovery}
	}
	onIssue := func(version, name, key string, recovery any) row {
		return row{name: version + " " + name, key: version + "-" + key, pattern: "/api/" + version + "/issues/{key}/messages",
			target: "/api/" + version + "/issues/" + issue + "/messages", path: map[string]string{"key": issue}, body: issueBody,
			recovery: recovery}
	}
	broadcast := func(version, name, key string, recovery any) row {
		return row{name: version + " " + name, key: version + "-" + key, pattern: "/api/" + version + "/broadcasts",
			target: "/api/" + version + "/broadcasts", body: broadcastBody, recovery: recovery}
	}
	replaying := func(r row, id, body string) row {
		r.want, r.answer = replays, resource{id: id, body: body}
		return r
	}
	// send holds each row's key as the first write left it, then repeats each row's request under
	// its key.
	send := func(rows []row) {
		for _, row := range rows {
			holdRequestKey(t, database, heldKey{
				login: "alice", key: row.key, pattern: row.pattern,
				request: jsonRequest(t, http.MethodPost, row.target, row.body, row.path),
				status:  &created, recovery: row.recovery,
			})
		}
		for _, row := range rows {
			before := release1Fingerprint(t, database)
			repeat := keyedRequest(t, handler, http.MethodPost, row.target, row.body, "alice", row.key)
			refused := repeat.Code == http.StatusServiceUnavailable && strings.Contains(repeat.Body.String(), `"code":"RECOVERY_UNREADABLE"`)
			switch row.want {
			case unread:
				if !refused {
					t.Errorf("%s: status=%d body=%s, want 503 RECOVERY_UNREADABLE", row.name, repeat.Code, repeat.Body.String())
				}
				if header := repeat.Header().Get(contracts.IdempotencyReplayedHeader); header != "" {
					t.Errorf("%s: answered %s %q, though it replays nothing", row.name, contracts.IdempotencyReplayedHeader, header)
				}
				// The key keeps no answer of the refusal: the caller's next repeat under it, which every
				// client sends for a 5xx (retriesUnderKey), is judged afresh.
				if again := keyedRequest(t, handler, http.MethodPost, row.target, row.body, "alice", row.key); again.Code != repeat.Code ||
					!strings.Contains(again.Body.String(), `"code":"RECOVERY_UNREADABLE"`) {
					t.Errorf("%s: a second repeat answered status=%d body=%s, want 503 RECOVERY_UNREADABLE again", row.name, again.Code, again.Body.String())
				}
			case replays:
				var answered struct {
					ID   string `json:"id"`
					Body string `json:"body"`
				}
				if repeat.Code != http.StatusCreated || !replayed(repeat) || json.Unmarshal(repeat.Body.Bytes(), &answered) != nil ||
					answered.ID != row.answer.id || answered.Body != row.answer.body {
					t.Errorf("%s: status=%d replayed=%v body=%s, want 201 replayed with %s %q",
						row.name, repeat.Code, replayed(repeat), repeat.Body.String(), row.answer.id, row.answer.body)
				}
			case asBefore:
				if refused {
					t.Errorf("%s: answered 503 RECOVERY_UNREADABLE, a refusal kept for a point that names a later build's post", row.name)
				}
			}
			after := release1Fingerprint(t, database)
			for _, table := range release1Tables {
				if before[table] != after[table] {
					t.Errorf("%s: the repeat changed the table %s", row.name, table)
				}
			}
		}
	}

	var beforeColumn []row
	for _, version := range versions {
		id := seedRelease1Broadcast(t, database)
		beforeColumn = append(beforeColumn, replaying(broadcast(version, "control: a broadcast with no message copy, before the later build's column",
			"broadcast-before-the-column", broadcastRecovery{BroadcastID: id, Excluded: []broadcastExclusion{}}), id, release1BroadcastBody))
	}
	send(beforeColumn)

	seedExec(t, database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, database, "the later build's broadcast link", `alter table comments add column broadcast_id uuid`)
	seedExec(t, database, "the later build's index of it", `create index comments_broadcast_position on comments (broadcast_id) where broadcast_id is not null`)

	var rows []row
	for _, version := range versions {
		movedAgent, movedIssue := seedRelease1Comment(t, database, nil, nil), seedRelease1Comment(t, database, &issue, nil)
		copied := seedRelease1Broadcast(t, database)
		seedRelease1Comment(t, database, nil, &copied)
		heldAgent, heldIssue, leftOut := seedHeldMessage(t, database, nil), seedHeldMessage(t, database, &issue), seedRelease1Broadcast(t, database)
		rows = append(rows,
			agent(version, "an agent message whose point names a comment and no message", "agent-comment",
				map[string]any{"comment_id": seedRelease1Comment(t, database, nil, nil), "delivery": "btw", "live_view": true}),
			agent(version, "an agent message whose point names a message this build does not hold", "agent-moved",
				map[string]any{"message_id": movedAgent, "comment_id": movedAgent, "delivery": "btw"}),
			agent(version, "an agent message whose point names only a message no row holds", "agent-gone",
				messageRecovery{MessageID: uuid.NewString(), Delivery: "btw"}),
			onIssue(version, "an issue message whose point names a comment and no message", "issue-comment",
				map[string]any{"comment_id": seedRelease1Comment(t, database, &issue, nil), "delivery": "btw"}),
			onIssue(version, "an issue message whose point names a message this build does not hold", "issue-moved",
				map[string]any{"message_id": movedIssue, "comment_id": movedIssue, "delivery": "btw"}),
			onIssue(version, "an issue message whose point names only a message no row holds", "issue-gone",
				messageRecovery{MessageID: uuid.NewString(), Delivery: "btw"}),
			broadcast(version, "a broadcast whose copy is a comment", "broadcast-comments",
				broadcastRecovery{BroadcastID: copied, Excluded: []broadcastExclusion{}}),
			replaying(agent(version, "control: an agent message whose point names a message this build holds", "agent-held",
				messageRecovery{MessageID: heldAgent, Delivery: "btw"}), heldAgent, heldMessageBody),
			replaying(onIssue(version, "control: an issue message whose point names a message this build holds", "issue-held",
				messageRecovery{MessageID: heldIssue, Delivery: "btw"}), heldIssue, heldMessageBody),
			replaying(broadcast(version, "control: a broadcast that left every session out", "broadcast-none",
				broadcastRecovery{BroadcastID: leftOut, Excluded: []broadcastExclusion{
					{SessionID: "s1", Reason: "does not advertise btw"}, {SessionID: "s2", Reason: "does not advertise btw"},
				}}), leftOut, release1BroadcastBody),
		)
	}
	neither := agent("v1", "control: an agent message whose point names neither a message nor a comment", "agent-neither",
		map[string]any{"delivery": "btw"})
	neither.want = asBefore
	send(append(rows, neither))
}

// seedRelease1Comment writes the comment a later build stores for a post written through a
// message route: on issue where it is set, else on no issue and no document, and a copy of
// broadcast where it is set. Its id is the one the key's recovery point names.
func seedRelease1Comment(t *testing.T, database *store.Store, issue, broadcast *string) string {
	t.Helper()
	id := uuid.NewString()
	seedExec(t, database, "a later build's post", `
		insert into comments (id, issue_key, author, body, broadcast_id)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'A post of a later build.', $3)
	`, id, issue, broadcast)
	return id
}

// seedRelease1Broadcast writes a broadcast with no message copy, as a later build leaves one.
func seedRelease1Broadcast(t *testing.T, database *store.Store) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into broadcasts (author, body, delivery) values ('{"kind":"user","id":"alice"}', $1, 'btw')
		returning id::text
	`, release1BroadcastBody).Scan(&id); err != nil {
		t.Fatalf("write the broadcast: %v", err)
	}
	return id
}

// seedHeldMessage writes a message this build holds, from alice to s1, on issue where it is set.
func seedHeldMessage(t *testing.T, database *store.Store, issue *string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target) values ($1, '{"kind":"user","id":"alice"}', $2, 'session:s1')
		returning id::text
	`, issue, heldMessageBody).Scan(&id); err != nil {
		t.Fatalf("commit the message: %v", err)
	}
	return id
}

// release1Fingerprint is databaseFingerprint's digest of each table of release1Tables.
func release1Fingerprint(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	all := databaseFingerprint(t, database)
	tables := make(map[string]string, len(release1Tables))
	for _, table := range release1Tables {
		tables[table] = all[table]
	}
	return tables
}
