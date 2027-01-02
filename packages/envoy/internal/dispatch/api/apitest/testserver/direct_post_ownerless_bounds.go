//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func (rig *DirectPostRig) PrivateProject(t *testing.T, key string) string {
	t.Helper()
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", key, created.Code, created.Body.String())
	}
	apitest.SeedExec(t, rig.Database, "the project that the sessions' tokens list",
		`insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict (key) do nothing`, apitest.BrokerTestProject)
	issue := apitest.CreatedIssue(t, "an issue of "+key, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": key, "title": "A private issue", "force": true}, "alice")).Key
	comment := PostID(t, rig.AnsweredComment(t, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": apitest.DirectText("A private issue's comment")}))
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(rig.Served).Events, key, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", key, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(rig.Served).Events, key, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
	return comment
}

func (rig *DirectPostRig) PrivateConversations(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	private := rig.PrivateProject(t, "PRSG")
	for _, statement := range []string{
		`insert into session_projects_filled default values`,
		`insert into session_projects (session_id, project_key) values ('` + apitest.DirectSession + `', 'PRSG')`,
	} {
		if _, err := rig.Database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the private project's session rows (%s): %v", statement, err)
		}
	}
	if _, err := access.TieSession(ctx, rig.Database.Pool, apitest.DirectSession, apitest.BrokerTestPerson, access.ProofHeld); err != nil {
		t.Fatalf("tie S to alice: %v", err)
	}
	return private
}

func (rig *DirectPostRig) BaseShapedPost(t *testing.T) (post, text, reply, replyText string) {
	t.Helper()
	ctx := context.Background()
	text, replyText = apitest.DirectText("A base direct message to S"), apitest.DirectText("S's answer the base wrote")
	facts.LetRowsDiffer(t, rig.Database.Pool)
	if err := rig.Database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
		text, "session:"+apitest.DirectSession).Scan(&post); err != nil {
		t.Fatalf("write the base's direct message to S: %v", err)
	}
	if err := rig.Database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target, in_reply_to) values ($1::jsonb, $2, $3, $4) returning id::text`,
		`{"kind":"session","id":"`+apitest.DirectSession+`"}`, replyText, "session:"+apitest.DirectSession, post).Scan(&reply); err != nil {
		t.Fatalf("write S's answer the base wrote: %v", err)
	}
	for _, id := range []string{post, reply} {
		var owner *string
		if err := rig.Database.Pool.QueryRow(ctx, `select direct_session_id from comments where id = $1`, id).Scan(&owner); err != nil {
			t.Fatalf("read the comment the bridge made of message %s: %v", id, err)
		}
		if owner == nil || *owner != apitest.DirectSession {
			t.Fatalf("the bridge made message %s as a post owned by %v, want %s", id, owner, apitest.DirectSession)
		}
	}
	node, tuples := graphstore.CommentFacts(nil, post, model.Actor{Kind: "user", ID: "alice"}, time.Now(), graphstore.NoEvent, "", "", "", nil)
	if err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, tuples); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update comments set node_kind = 'comment', node_address = $1::text where id = $1::uuid`, post)
		return err
	}); err != nil {
		t.Fatalf("write the base's node of the post %s: %v", post, err)
	}
	RequireBaseShapedNode(t, rig, post)
	return post, text, reply, replyText
}

func RequireBaseShapedNode(t *testing.T, rig *DirectPostRig, post string) {
	t.Helper()
	var shaped bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select coalesce(project_key, '') = '' and parties is null from graph_nodes where kind = 'comment' and id = $1`, post).Scan(&shaped); err != nil {
		t.Fatalf("read the node of the post %s: %v", post, err)
	}
	if !shaped {
		t.Fatalf("the node of the post %s names a project or parties, want the base's shape", post)
	}
}
