package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var release1Tables = []string{"messages", "message_deliveries", "comments", "delivery_intents", "events", "request_keys"}

const (
	heldMessageBody       = "A message this build holds."
	release1BroadcastBody = "A broadcast of a later build."
)

// A later build stores a post written through a message route as a comment with no message side,
// and keeps the key's recovery point naming that comment, alone or as its message too. This build
// cannot read such a point, or one whose message no row holds, so a repeat under the same key - of
// POST agents/{session_id}/messages, issues/{key}/messages and broadcasts, on /api/v1 and /api/v2
// alike - answers 503 RECOVERY_UNREADABLE with no Idempotency-Replayed header on a connection that
// closes, each time it is repeated, keeps no answer of it in request_keys and writes nothing: the caller asks again under
// that key until a process of the later build answers it, where a refusal it took as final would
// have it send the post again under a new key; the same key with another body answers 422
// KEY_REUSED and writes nothing. A point that names a message this build holds answers that
// message, and one that names a broadcast answers it with the sessions the first request left out
// and the copies it holds in messages, if any, each replayed under 201 whether or not the later
// build's column of comments that links a broadcast's copy to its broadcast exists; a point that
// names neither a message nor a comment answers 500 INTERNAL, replayed. Each of these answers, its
// status, headers and body, is the one the same repeat gets before any post or column of the later
// build exists.
func TestAMessageReplayWithNoMessageAsksAgain(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Posts of a later build", "before").Key
	created := http.StatusCreated
	versions := []string{"v1", "v2"}
	agentBody := map[string]any{"body": "Status?", "delivery": "btw"}
	issueBody := map[string]any{"body": "A post on the issue."}
	broadcastBody := map[string]any{"body": "Status?", "delivery": "btw", "session_ids": []string{"s1", "s2"}}

	const (
		unread = iota
		replays
		asBefore
		reusedKey
	)
	type resource struct {
		id, body string
		excluded []broadcastExclusion
		copies   []string
	}
	type row struct {
		name     string
		version  string
		key      string
		pattern  string
		target   string
		path     map[string]string
		body     map[string]any
		recovery any
		want     int
		answer   resource
	}
	agent := func(version, name, key string, recovery any) row {
		return row{name: version + " " + name, version: version, key: version + "-" + key, pattern: "/api/" + version + "/agents/{session_id}/messages",
			target: "/api/" + version + "/agents/s1/messages", path: map[string]string{"session_id": "s1"}, body: agentBody,
			recovery: recovery}
	}
	onIssue := func(version, name, key string, recovery any) row {
		return row{name: version + " " + name, version: version, key: version + "-" + key, pattern: "/api/" + version + "/issues/{key}/messages",
			target: "/api/" + version + "/issues/" + issue + "/messages", path: map[string]string{"key": issue}, body: issueBody,
			recovery: recovery}
	}
	broadcast := func(version, name, key string, recovery any) row {
		return row{name: version + " " + name, version: version, key: version + "-" + key, pattern: "/api/" + version + "/broadcasts",
			target: "/api/" + version + "/broadcasts", body: broadcastBody, recovery: recovery}
	}
	replaying := func(r row, answer resource) row {
		r.want, r.answer = replays, answer
		return r
	}
	held := map[string]bool{}
	first := map[string]*httptest.ResponseRecorder{}
	send := func(phase string, rows []row) {
		for _, row := range rows {
			if held[row.key] {
				continue
			}
			held[row.key] = true
			holdRequestKey(t, database, heldKey{
				login: "alice", key: row.key, pattern: row.pattern,
				request: jsonRequest(t, http.MethodPost, row.target, row.body, row.path),
				status:  &created, recovery: row.recovery,
			})
		}
		for _, row := range rows {
			name := row.name + ", " + phase
			before := release1Fingerprint(t, database)
			repeat := keyedRequest(t, handler, http.MethodPost, row.target, row.body, "alice", row.key)
			_, unreadable := codeAnsweredOn("/api/"+row.version, apicode.RecoveryUnreadable)
			refused := repeat.Code == http.StatusServiceUnavailable && refusalCode(repeat.Body.Bytes()) == unreadable
			if connection := repeat.Header().Get("Connection"); (connection == "close") != (row.want == unread) {
				t.Errorf("%s: answered Connection %q, want only 503 %s to close its connection", name, connection, unreadable)
			}
			switch row.want {
			case unread:
				if !refused {
					t.Errorf("%s: status=%d body=%s, want 503 %s", name, repeat.Code, repeat.Body.String(), unreadable)
				}
				if header := repeat.Header().Get(contracts.IdempotencyReplayedHeader); header != "" {
					t.Errorf("%s: answered %s %q, though it replays nothing", name, contracts.IdempotencyReplayedHeader, header)
				}
				again := keyedRequest(t, handler, http.MethodPost, row.target, row.body, "alice", row.key)
				if again.Code != repeat.Code || refusalCode(again.Body.Bytes()) != unreadable {
					t.Errorf("%s: a second repeat answered status=%d body=%s, want 503 %s again", name, again.Code, again.Body.String(), unreadable)
				}
				if header := again.Header().Get(contracts.IdempotencyReplayedHeader); header != "" {
					t.Errorf("%s: a second repeat answered %s %q, though it replays nothing", name, contracts.IdempotencyReplayedHeader, header)
				}
				if connection := again.Header().Get("Connection"); connection != "close" {
					t.Errorf("%s: a second repeat answered Connection %q, want close", name, connection)
				}
			case replays:
				var answered struct {
					ID         string               `json:"id"`
					Body       string               `json:"body"`
					Excluded   []broadcastExclusion `json:"excluded"`
					Recipients []struct {
						Message struct {
							ID string `json:"id"`
						} `json:"message"`
					} `json:"recipients"`
				}
				decoded := json.Unmarshal(repeat.Body.Bytes(), &answered) == nil
				var copies []string
				for _, recipient := range answered.Recipients {
					copies = append(copies, recipient.Message.ID)
				}
				if repeat.Code != http.StatusCreated || !replayed(repeat) || !decoded || answered.ID != row.answer.id ||
					answered.Body != row.answer.body || !reflect.DeepEqual(answered.Excluded, row.answer.excluded) ||
					!slices.Equal(copies, row.answer.copies) {
					t.Errorf("%s: status=%d replayed=%v body=%s, want 201 replayed with %s %q, excluded %+v and copies %v",
						name, repeat.Code, replayed(repeat), repeat.Body.String(), row.answer.id, row.answer.body, row.answer.excluded, row.answer.copies)
				}
			case asBefore:
				_, internal := codeAnsweredOn("/api/"+row.version, apicode.InternalError)
				if repeat.Code != http.StatusInternalServerError || refusalCode(repeat.Body.Bytes()) != internal || !replayed(repeat) {
					t.Errorf("%s: status=%d replayed=%v body=%s, want 500 %s replayed", name, repeat.Code, replayed(repeat), repeat.Body.String(), internal)
				}
			case reusedKey:
				_, keyReused := codeAnsweredOn("/api/"+row.version, apicode.KeyReused)
				if repeat.Code != http.StatusUnprocessableEntity || refusalCode(repeat.Body.Bytes()) != keyReused || replayed(repeat) {
					t.Errorf("%s: status=%d replayed=%v body=%s, want 422 %s, not replayed", name, repeat.Code, replayed(repeat), repeat.Body.String(), keyReused)
				}
			}
			if row.want == replays || row.want == asBefore {
				if earlier, repeated := first[row.key]; !repeated {
					first[row.key] = repeat
				} else if repeat.Code != earlier.Code || !reflect.DeepEqual(repeat.Header(), earlier.Header()) ||
					repeat.Body.String() != earlier.Body.String() {
					t.Errorf("%s: status=%d header=%v body=%s, want the whole answer the same repeat got before the later build's rows: status=%d header=%v body=%s",
						name, repeat.Code, repeat.Header(), repeat.Body.String(), earlier.Code, earlier.Header(), earlier.Body.String())
				}
			}
			after := release1Fingerprint(t, database)
			for _, table := range release1Tables {
				if before[table] != after[table] {
					t.Errorf("%s: the repeat changed the table %s", name, table)
				}
			}
		}
	}

	var controls []row
	for _, version := range versions {
		heldAgent, heldIssue := seedHeldMessage(t, database, nil), seedHeldMessage(t, database, &issue)
		bare, leftOut, messaged := seedRelease1Broadcast(t, database), seedRelease1Broadcast(t, database), seedRelease1Broadcast(t, database)
		copied := seedBroadcastCopy(t, database, messaged)
		controls = append(controls,
			replaying(agent(version, "control: an agent message whose point names a message this build holds", "agent-held",
				messageRecovery{MessageID: heldAgent, Delivery: "btw"}), resource{id: heldAgent, body: heldMessageBody}),
			replaying(onIssue(version, "control: an issue message whose point names a message this build holds", "issue-held",
				messageRecovery{MessageID: heldIssue, Delivery: "btw"}), resource{id: heldIssue, body: heldMessageBody}),
			replaying(broadcast(version, "control: a broadcast with no copy that left no session out", "broadcast-bare",
				broadcastRecovery{BroadcastID: bare, Excluded: []broadcastExclusion{}}),
				resource{id: bare, body: release1BroadcastBody, excluded: []broadcastExclusion{}}),
			replaying(broadcast(version, "control: a broadcast that left every session out", "broadcast-none",
				broadcastRecovery{BroadcastID: leftOut, Excluded: []broadcastExclusion{
					{SessionID: "s1", Reason: "does not advertise btw"}, {SessionID: "s2", Reason: "does not advertise btw"},
				}}),
				resource{id: leftOut, body: release1BroadcastBody, excluded: []broadcastExclusion{
					{SessionID: "s1", Title: "", Reason: "does not advertise btw"}, {SessionID: "s2", Title: "", Reason: "does not advertise btw"},
				}}),
			replaying(broadcast(version, "control: a broadcast whose copy is a message", "broadcast-messaged",
				broadcastRecovery{BroadcastID: messaged, Excluded: []broadcastExclusion{{SessionID: "s2", Reason: "does not advertise btw"}}}),
				resource{id: messaged, body: release1BroadcastBody, copies: []string{copied},
					excluded: []broadcastExclusion{{SessionID: "s2", Title: "", Reason: "does not advertise btw"}}}),
		)
	}
	neither := agent("v1", "control: an agent message whose point names neither a message nor a comment", "agent-neither",
		map[string]any{"delivery": "btw"})
	neither.want = asBefore
	controls = append(controls, neither)
	send("before the later build's rows", controls)

	laterBuildComments(t, database)

	var rows []row
	for _, version := range versions {
		movedAgent, movedIssue := seedRelease1Comment(t, database, nil, nil), seedRelease1Comment(t, database, &issue, nil)
		copied := seedRelease1Broadcast(t, database)
		seedRelease1Comment(t, database, nil, &copied)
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
		)
	}
	reused := agent("v1", "the key of an agent message whose point names a comment, under another body", "agent-comment", nil)
	reused.body, reused.want = map[string]any{"body": "Another status?", "delivery": "btw"}, reusedKey
	send("after the later build's rows", append(append(rows, reused), controls...))
}

func laterBuildComments(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, database, "the later build's broadcast link", `alter table comments add column broadcast_id uuid`)
	seedExec(t, database, "the later build's index of it", `create index comments_broadcast_position on comments (broadcast_id) where broadcast_id is not null`)
}

func seedRelease1Comment(t *testing.T, database *store.Store, issue, broadcast *string) string {
	t.Helper()
	id := uuid.NewString()
	seedExec(t, database, "a later build's post", `
		insert into comments (id, issue_key, author, body, broadcast_id)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'A post of a later build.', $3)
	`, id, issue, broadcast)
	return id
}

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

func seedBroadcastCopy(t *testing.T, database *store.Store, broadcast string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (author, body, target, broadcast_id, broadcast_position)
		values ('{"kind":"user","id":"alice"}', $1, 'session:s1', $2, 0)
		returning id::text
	`, release1BroadcastBody, broadcast).Scan(&id); err != nil {
		t.Fatalf("commit the broadcast's copy: %v", err)
	}
	return id
}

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

func release1Fingerprint(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	all := databaseFingerprint(t, database)
	tables := make(map[string]string, len(release1Tables))
	for _, table := range release1Tables {
		digest, listed := all[table]
		if !listed {
			t.Fatalf("the schema has no table %s to fingerprint", table)
		}
		tables[table] = digest
	}
	return tables
}
