package api

import (
	"context"
	"net/http"
	"testing"
)

// messageProbes are the probes of the routes of itemCheckedFirst in this file's group (itemProbe).
// The routes a session answers a delivery on take only a bearer credential, so their probes are
// sent on a personal agent token of unlistedPerson (asUnlistedAgent), and each names attempt 1.
var messageProbes = map[string]itemProbe{
	"PATCH /api/v1/messages/{id}":           {body: `{"body":"An edit of the note."}`},
	"POST /api/v1/messages/{id}/deliveries": {body: `{"delivery":"btw"}`, prepare: sentToASession},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {
		wildcards: map[string]string{"attempt": "1"}, body: `{"actor":{"kind":"session","id":"s1"}}`, prepare: asUnlistedAgent,
	},
	"POST /api/v1/messages/{id}/reply": {
		body: `{"actor":{"kind":"session","id":"s1"},"attempt":1,"body":"A reply to the note."}`, prepare: asUnlistedAgent,
	},
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state": {
		wildcards: map[string]string{"attempt": "1"}, body: `{"state":"accepted","actor":{"kind":"session","id":"s1"}}`, prepare: asUnlistedAgent,
	},
	"POST /api/v2/messages/{id}/replies": {
		body: `{"actor":{"kind":"session","id":"s1"},"attempt":1,"body":"A reply to the note."}`, prepare: asUnlistedAgent,
	},
	"POST /api/v1/issues/{key}/messages": {body: `{"body":"Another note."}`},
}

// asUnlistedAgent sends request on a personal agent token of unlistedPerson in place of their
// browser. A personal token lists no project, so it reads no private project's item.
func asUnlistedAgent(t *testing.T, rig *privateItemRig, request *http.Request) {
	t.Helper()
	request.Header.Del("X-Dispatch-User")
	request.Header.Set("Authorization", "Bearer "+mintPersonalToken(t, rig.handler, unlistedPerson, "message probe", nil).Token)
}

// sentToASession makes the private project's message one sent to a session until the subtest
// ends: a retry takes only a message sent to one, and the rig's message is sent to nobody, so
// without a target the retry would answer the private message as a missing one whether or not it
// read it.
func sentToASession(t *testing.T, rig *privateItemRig, _ *http.Request) {
	t.Helper()
	target := func(session *string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(context.Background(),
			`update messages set target = $2 where id = $1`, rig.private.message, session); err != nil {
			t.Fatalf("set the target of the private project's message: %v", err)
		}
	}
	session := "s1"
	target(&session)
	t.Cleanup(func() { target(nil) })
}
