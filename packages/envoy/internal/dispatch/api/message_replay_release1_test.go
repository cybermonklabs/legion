package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// release1Tables are the tables a keyed write on a message route writes into, in either build.
var release1Tables = []string{"messages", "message_deliveries", "comments", "delivery_intents", "events"}

// A later build stores a post written through a message route as a comment with no message side,
// and keeps the key's recovery point naming that comment. This build cannot read such a point, so
// a repeat under the same key, on /api/v1 and /api/v2 alike, answers 503 RECOVERY_UNREADABLE with
// no Idempotency-Replayed header, keeps no answer of it and writes nothing: the caller asks again
// under that key until a process of the later build answers it, where a refusal it took as final
// would have it send the post again under a new key. The later build links a broadcast's copy to
// its broadcast through a column of comments this build's schema lacks; before that column exists,
// a broadcast with no message copy answers as before. A recovery point that names a message this
// build holds, one that names neither a message nor a comment, and a broadcast that left every
// session out, so that neither side holds a copy, answer as before.
func TestAMessageReplayWithNoMessageAsksAgain(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Posts of a later build", "before").Key
	created := http.StatusCreated
	agentBody := map[string]any{"body": "Status?", "delivery": "btw"}
	issueBody := map[string]any{"body": "A post on the issue."}
	broadcastBody := map[string]any{"body": "Status?", "delivery": "btw", "session_ids": []string{"s1", "s2"}}

	holdRequestKey(t, database, heldKey{
		login: "alice", key: "broadcast-before-the-column", pattern: "/api/v1/broadcasts",
		request: jsonRequest(t, http.MethodPost, "/api/v1/broadcasts", broadcastBody, nil),
		status:  &created, recovery: broadcastRecovery{BroadcastID: seedRelease1Broadcast(t, database), Excluded: []broadcastExclusion{}},
	})
	if repeat := keyedRequest(t, handler, http.MethodPost, "/api/v1/broadcasts", broadcastBody, "alice", "broadcast-before-the-column"); repeat.Code != http.StatusCreated || !replayed(repeat) {
		t.Errorf("a broadcast with no message copy, before the later build's column: status=%d body=%s, want it replayed", repeat.Code, repeat.Body.String())
	}

	seedExec(t, database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, database, "the later build's broadcast link", `alter table comments add column broadcast_id uuid`)
	seedExec(t, database, "the later build's index of it", `create index comments_broadcast_position on comments (broadcast_id) where broadcast_id is not null`)

	// The answers a row wants: the later build's write refused for a repeat under its key, the
	// write replayed, or any answer but that refusal.
	const (
		unread = iota
		replays
		asBefore
	)
	type row struct {
		name     string
		key      string
		pattern  string
		target   string
		path     map[string]string
		body     map[string]any
		recovery func() any
		want     int
	}
	agent := func(version, name, key string, want int, recovery func() any) row {
		return row{name: version + " " + name, key: version + "-" + key, pattern: "/api/" + version + "/agents/{session_id}/messages",
			target: "/api/" + version + "/agents/s1/messages", path: map[string]string{"session_id": "s1"}, body: agentBody,
			recovery: recovery, want: want}
	}
	onIssue := func(version, name, key string, want int, recovery func() any) row {
		return row{name: version + " " + name, key: version + "-" + key, pattern: "/api/" + version + "/issues/{key}/messages",
			target: "/api/" + version + "/issues/" + issue + "/messages", path: map[string]string{"key": issue}, body: issueBody,
			recovery: recovery, want: want}
	}
	broadcast := func(version, name, key string, want int, recovery func() any) row {
		return row{name: version + " " + name, key: version + "-" + key, pattern: "/api/" + version + "/broadcasts",
			target: "/api/" + version + "/broadcasts", body: broadcastBody, recovery: recovery, want: want}
	}
	var rows []row
	for _, version := range []string{"v1", "v2"} {
		rows = append(rows,
			agent(version, "an agent message whose point names a comment and no message", "agent-comment", unread, func() any {
				return map[string]any{"comment_id": seedRelease1Comment(t, database, nil, nil), "delivery": "btw", "live_view": true}
			}),
			agent(version, "an agent message whose point names a message this build does not hold", "agent-moved", unread, func() any {
				id := seedRelease1Comment(t, database, nil, nil)
				return map[string]any{"message_id": id, "comment_id": id, "delivery": "btw"}
			}),
			onIssue(version, "an issue message whose point names a comment and no message", "issue-comment", unread, func() any {
				return map[string]any{"comment_id": seedRelease1Comment(t, database, &issue, nil), "delivery": "btw"}
			}),
			onIssue(version, "an issue message whose point names a message this build does not hold", "issue-moved", unread, func() any {
				id := seedRelease1Comment(t, database, &issue, nil)
				return map[string]any{"message_id": id, "comment_id": id, "delivery": "btw"}
			}),
			broadcast(version, "a broadcast whose copy is a comment", "broadcast-comments", unread, func() any {
				id := seedRelease1Broadcast(t, database)
				seedRelease1Comment(t, database, nil, &id)
				return broadcastRecovery{BroadcastID: id, Excluded: []broadcastExclusion{}}
			}),
		)
	}
	rows = append(rows,
		agent("v1", "control: an agent message whose point names a message this build holds", "agent-held", replays, func() any {
			var id string
			if err := database.Pool.QueryRow(context.Background(), `
				insert into messages (issue_key, author, body, target) values (null, '{"kind":"user","id":"alice"}', 'Status?', 'session:s1')
				returning id::text
			`).Scan(&id); err != nil {
				t.Fatalf("commit the message: %v", err)
			}
			return messageRecovery{MessageID: id, Delivery: "btw"}
		}),
		agent("v1", "control: an agent message whose point names neither a message nor a comment", "agent-neither", asBefore, func() any {
			return map[string]any{"delivery": "btw"}
		}),
		broadcast("v1", "control: a broadcast that left every session out", "broadcast-none", replays, func() any {
			return broadcastRecovery{BroadcastID: seedRelease1Broadcast(t, database), Excluded: []broadcastExclusion{
				{SessionID: "s1", Reason: "does not advertise btw"}, {SessionID: "s2", Reason: "does not advertise btw"},
			}}
		}),
	)
	for _, row := range rows {
		holdRequestKey(t, database, heldKey{
			login: "alice", key: row.key, pattern: row.pattern,
			request: jsonRequest(t, http.MethodPost, row.target, row.body, row.path),
			status:  &created, recovery: row.recovery(),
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
			if repeat.Code != http.StatusCreated || !replayed(repeat) {
				t.Errorf("%s: status=%d body=%s, want the write replayed", row.name, repeat.Code, repeat.Body.String())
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
		insert into broadcasts (author, body, delivery) values ('{"kind":"user","id":"alice"}', 'Status?', 'btw')
		returning id::text
	`).Scan(&id); err != nil {
		t.Fatalf("write the broadcast: %v", err)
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
