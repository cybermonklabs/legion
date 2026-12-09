package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// privateSendRig is a test server on the queueing listener stand-in (stoppedAndLive: s2 running,
// and no session ghost), with an issue of the private project PRIV and one of the public PUB.
type privateSendRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	listener *queueingListener
	private  string
	public   string
}

// newPrivateSendRig files an issue in PRIV and one in PUB, both as alice, and then makes PRIV
// private with alice its owner, writing no bucket (access.NoBucket), as an owner's switch leaves it.
// It marks the session projects' fill done (session_projects_filled) and records s2 and ghost as
// sessions of PRIV (session_projects), as a deployment that holds a private project has them:
// a viewer who sees a private project sees only a session whose projects it sees, and a
// delivery's record of a session it cannot see is refused. It records PRIV as the list of a
// broker-issued token that proved each of s2 and ghost (access.RecordTokenProjects), as the API
// records it on the token's request: a session sees a private project only where its token list
// names it (access.SessionSeesProjectClause), the listener lists neither session's projects, and
// it knows no session ghost, so the broker's list is the one each has. The server runs on the real
// clock, so a send the listener takes over is tried again on time.
func newPrivateSendRig(t *testing.T) *privateSendRig {
	t.Helper()
	listener := stoppedAndLive(t)
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.url})
	rig := &privateSendRig{handler: handler, database: database, deps: deps, listener: listener}
	rig.private = createInteractionIssue(t, handler, "PRIV", "A private project's issue", "before").Key
	rig.public = createInteractionIssue(t, handler, "PUB", "A public project's issue", "before").Key
	if _, err := database.Pool.Exec(context.Background(), `
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('s2', 'PRIV'), ('ghost', 'PRIV');
	`); err != nil {
		t.Fatalf("record the sessions of PRIV: %v", err)
	}
	for _, session := range []string{"s2", "ghost"} {
		if err := access.RecordTokenProjects(context.Background(), database.Pool, session, []string{"PRIV"}, time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("record %s's token list: %v", session, err)
		}
	}
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: "alice"}
	if err := access.WriteWithBucket(ctx, database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if _, _, err := access.SetOwner(ctx, tx, bucket, deps.Events, "PRIV", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, bucket, deps.Events, "PRIV", model.ProjectPrivate, by)
		return err
	}); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}
	return rig
}

// lastSendTo is the body of the last send the listener took for target.
func (rig *privateSendRig) lastSendTo(t *testing.T, target string) map[string]any {
	t.Helper()
	sends := rig.listener.sentTo(target)
	if len(sends) == 0 {
		t.Fatalf("the listener took no send for %s", target)
	}
	return sends[len(sends)-1]
}

// namesProject fails t unless send names project, or, for project "", names none at all.
func namesProject(t *testing.T, what string, send map[string]any, project string) {
	t.Helper()
	got, named := send["project"]
	switch {
	case project == "" && named:
		t.Fatalf("the send of %s names project %v, want no project field", what, got)
	case project != "" && got != project:
		t.Fatalf("the send of %s names project %v (present %t), want %q", what, got, named, project)
	}
}

func TestADispatchSendForAPrivateProjectNamesItsProject(t *testing.T) {
	t.Parallel()

	t.Run("mention", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateSendRig(t)
		for _, issue := range []struct{ key, project string }{{rig.private, "PRIV"}, {rig.public, ""}} {
			comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, issue.key, map[string]any{
				"body": "@s2 take a look", "mentions": []map[string]string{{"target": "session:s2"}},
			}))
			attempts := settledCommentDeliveries(t, rig.database, comment.ID)
			if len(attempts) != 1 || attempts[0].State != "sent" {
				t.Fatalf("the mention on %s settled %#v, want one attempt sent", issue.key, attempts)
			}
			namesProject(t, "a mention on "+issue.key, rig.lastSendTo(t, "s2"), issue.project)
		}
	})

	t.Run("targeted_message", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateSendRig(t)
		for _, issue := range []struct{ key, project string }{{rig.private, "PRIV"}, {rig.public, ""}} {
			message := createIssueMessage(t, rig.handler, issue.key, map[string]any{
				"body": "Can this ship?", "target": "session:s2", "delivery": "steer",
			}, "alice")
			if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
				t.Fatalf("the message on %s has deliveries %#v, want one sent", issue.key, message.Deliveries)
			}
			namesProject(t, "a message on "+issue.key, rig.lastSendTo(t, "s2"), issue.project)
		}
	})

	t.Run("queued_for_unknown_session", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateSendRig(t)
		recorder, ok := rig.deps.AgentPublisher.(*AgentPublishRecorder)
		if !ok {
			t.Fatalf("the test server publishes through %T, not a recorder", rig.deps.AgentPublisher)
		}
		agent := contracts.LegacyAgentSubject("ghost")
		for index, issue := range []struct{ key, subject string }{
			{rig.private, contracts.PrivateSubject("PRIV", agent)},
			{rig.public, agent},
		} {
			message := createIssueMessage(t, rig.handler, issue.key, map[string]any{
				"body": "Anyone there?", "target": "session:ghost", "delivery": "steer",
			}, "alice")
			if len(message.Deliveries) != 1 || message.Deliveries[0].State != "queued" {
				t.Fatalf("the message on %s has deliveries %#v, want one queued by Dispatch", issue.key, message.Deliveries)
			}
			queued := recorder.recorded()
			if len(queued) != index+1 {
				t.Fatalf("Dispatch queued %d copies after the message on %s, want %d", len(queued), issue.key, index+1)
			}
			if got := queued[index]; got.subject != issue.subject || got.envelope.Topic != agent {
				t.Fatalf("the copy queued for the message on %s is on %q with topic %q, want it on %q with topic %q",
					issue.key, got.subject, got.envelope.Topic, issue.subject, agent)
			}
		}
		if sends := rig.listener.sentTo("ghost"); len(sends) != 0 {
			t.Fatalf("the listener took %d sends for a session it does not know, want none", len(sends))
		}
	})
}
