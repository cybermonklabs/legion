package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// commentProbes are the probes of the routes of itemCheckedFirst in this file's group (itemProbe).
// An edit is its author's alone, so its probe makes the unlisted person the comment's author
// (writtenByTheUnlistedPerson); a delivery's retry and its answer take a mention of the comment
// (mentioningASession), and the answer is sent as session s1 on a personal agent token of the
// unlisted person (answeringTheMention).
var commentProbes = map[string]itemProbe{
	"PATCH /api/v1/comments/{id}":           {body: `{"body":"An edit of the remark."}`, prepare: writtenByTheUnlistedPerson},
	"POST /api/v1/comments/{id}/deliveries": {body: `{"delivery":"btw"}`, prepare: mentioningASession},
	"POST /api/v1/comments/{id}/reply":      {body: probeCommentReply, prepare: answeringTheMention},
	"POST /api/v2/comments/{id}/replies":    {body: probeCommentReply, prepare: answeringTheMention},
	"PUT /api/v2/comments/{id}/state":       {body: `{"state":"open"}`},
	"POST /api/v1/issues/{key}/comments":    {body: `{"body":"Another remark."}`},
	"GET /api/v1/issues/{key}/comments":     {query: "?order=activity"},
	"GET /api/v1/issues/{key}/events":       {query: "?order=desc&limit=10"},
}

// probeCommentReply is session s1's reply to attempt 1 of its mention.
const probeCommentReply = `{"actor":{"kind":"session","id":"s1"},"attempt":1,"body":"A reply to the remark."}`

// answeringTheMention gives the comment the mention of session s1 (mentioningASession) and sends
// request on a personal agent token of unlistedPerson (asUnlistedAgent), whose body names s1.
func answeringTheMention(t *testing.T, rig *privateItemRig, request *http.Request) {
	t.Helper()
	mentioningASession(t, rig, request)
	asUnlistedAgent(t, rig, request)
}

// heldComment is the comment request's path names, where it is one of the rig's two: the comment
// a probe's prepare changes, where a missing comment has nothing to change.
func heldComment(rig *privateItemRig, request *http.Request) (string, bool) {
	_, after, _ := strings.Cut(request.URL.Path, "/comments/")
	comment, _, _ := strings.Cut(after, "/")
	return comment, comment == rig.public.comment || comment == rig.private.comment
}

// writtenByTheUnlistedPerson makes unlistedPerson the author of the comment the path names, where
// it is one of the rig's two, until the subtest ends: an edit is its author's alone, and the rig's
// comments are the private project's owner's, so without it the private project's comment would
// be refused the unlisted person for that.
func writtenByTheUnlistedPerson(t *testing.T, rig *privateItemRig, request *http.Request) {
	t.Helper()
	comment, held := heldComment(rig, request)
	if !held {
		return
	}
	ctx := context.Background()
	var author string
	if err := rig.database.Pool.QueryRow(ctx, `select author::text from comments where id = $1`, comment).Scan(&author); err != nil {
		t.Fatalf("read the author of comment %s: %v", comment, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `update comments set author = $2::jsonb where id = $1`,
		comment, `{"kind":"user","id":"`+unlistedPerson+`"}`); err != nil {
		t.Fatalf("make %s the author of comment %s: %v", unlistedPerson, comment, err)
	}
	t.Cleanup(func() {
		if _, err := rig.database.Pool.Exec(ctx, `update comments set author = $2::jsonb where id = $1`, comment, author); err != nil {
			t.Errorf("give comment %s its author back: %v", comment, err)
		}
	})
}

// mentioningASession gives the comment the path names, where it is one of the rig's two, a
// mention of session s1 and that mention's attempt 1, sent to s1, until the subtest ends: a
// delivery's retry and its answer take only a mention the comment holds, and the rig's comments
// mention nobody, so without one the private project's comment would be refused for that.
func mentioningASession(t *testing.T, rig *privateItemRig, request *http.Request) {
	t.Helper()
	comment, held := heldComment(rig, request)
	if !held {
		return
	}
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `
		with mention as (
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, 'session:s1', 'steer', 's1')
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:s1', 1, 'steer', 's1', 'pending')
	`, comment); err != nil {
		t.Fatalf("mention session s1 in comment %s: %v", comment, err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{
			`delete from comment_deliveries where comment_id = $1`,
			`delete from comment_mentions where comment_id = $1`,
		} {
			if _, err := rig.database.Pool.Exec(ctx, statement, comment); err != nil {
				t.Errorf("take the mention of session s1 out of comment %s: %v", comment, err)
			}
		}
	})
}
