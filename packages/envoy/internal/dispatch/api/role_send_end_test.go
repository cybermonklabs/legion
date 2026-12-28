package api

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

var keyTaken = rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"}

func (rig *roleSendRig) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (rig *roleSendRig) onDocument(t *testing.T, post listenerwire.DispatchPost) model.Artifact {
	t.Helper()
	document := createProjectDocument(t, rig.handler, "TEST", "Notes "+post.ID, "For the role.\n")
	rig.exec(t, `update comments set issue_key = null, artifact_id = $2 where id = $1`, post.ID, document.ID)
	return document
}

func (rig *roleSendRig) undeliveredComments(t *testing.T) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select coalesce(issue_key, artifact_id::text) || ': ' || body
		from comments where author ->> 'kind' = 'system' order by created_at, id
	`)
	if err != nil {
		t.Fatalf("read the undelivered comments: %v", err)
	}
	comments, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the undelivered comments: %v", err)
	}
	return comments
}

func TestAPostThatIsGoneEndsWithoutAComment(t *testing.T) {
	t.Parallel()
	laterAttempt := func(state string) func(*testing.T, *roleSendRig, listenerwire.DispatchPost, string) {
		return func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, _ string) {
			rig.exec(t, `
				insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, $2, 2, 'steer', $3)
			`, post.ID, "role:"+servedRole, state)
		}
	}
	for _, row := range []struct {
		name, kind string
		onDocument bool
		change     func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, document string)
		comments   int
	}{
		{"nothing changed, a comment", "comment", false, nil, 1},
		{"nothing changed, a message", "message", false, nil, 1},
		{"nothing changed, a comment on a document", "comment", true, nil, 1},
		{"the comment is deleted", "comment", false, func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, _ string) {
			rig.exec(t, `update comments set deleted_at = now() where id = $1`, post.ID)
		}, 0},
		{"the message is deleted", "message", false, func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, _ string) {
			rig.exec(t, `update messages set deleted_at = now() where id = $1`, post.ID)
		}, 0},
		{"an edit took the mention out", "comment", false, func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, _ string) {
			rig.exec(t, `delete from comment_mentions where comment_id = $1`, post.ID)
		}, 0},
		{"the document is deleted", "comment", true, func(t *testing.T, rig *roleSendRig, _ listenerwire.DispatchPost, document string) {
			rig.exec(t, `
				insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
				values ($1, now(), '{"kind":"user","id":"alice"}', 1)
			`, document)
		}, 0},
		{"a later attempt is on its way", "comment", false, laterAttempt("pending"), 0},
		{"a later attempt arrived", "comment", false, laterAttempt("sent"), 0},
		{"a later attempt was kept", "comment", false, laterAttempt("queued"), 0},
	} {
		for _, when := range []string{"before the send", "during the send"} {
			t.Run(row.name+", "+when, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, row.kind)
				document := ""
				if row.onDocument {
					document = rig.onDocument(t, post).ID
				}
				switch {
				case row.change == nil:
				case when == "before the send":
					row.change(t, rig, post, document)
				default:
					rig.sender.during = func(rolesend.Request) { row.change(t, rig, post, document) }
				}
				rig.sender.tell(keyTaken)
				requireRelayed(t, rig.server, post.ID)
				if comments := rig.undeliveredComments(t); len(comments) != row.comments {
					t.Errorf("the end left the undelivered comments %q, want %d", comments, row.comments)
				}
				if intent := intentOfPost(t, rig.database, post.ID); intent.State == model.IntentPending {
					t.Errorf("the intent is still pending after its end: %+v", intent)
				}
			})
		}
	}
}

func TestAnUndeliveredPostsCommentSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	keptUntilItsEnd := func(forwardUnconfirmed bool) func(*testing.T, *roleSendRig, listenerwire.DispatchPost) {
		return func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Stored})
			rig.sender.during = func(request rolesend.Request) {
				tx, err := rig.database.Pool.Begin(t.Context())
				if err != nil {
					t.Errorf("begin the record of the copy's end: %v", err)
					return
				}
				defer tx.Rollback(t.Context())
				end := store.KeptDeliveryExpiry{EnvelopeID: request.Envelope.EventID, Role: servedRole, PostKind: post.Kind, PostID: post.ID}
				if err := store.RecordKeptDeliveryExpiry(t.Context(), tx, end, forwardUnconfirmed); err != nil {
					t.Errorf("record the end of the copy: %v", err)
					return
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Errorf("commit the end of the copy: %v", err)
				}
			}
		}
	}
	const (
		sendAgain = "To deliver it, find the session that should hold this role, and send it the work again."
		lookFirst = model.MayHaveArrivedAdvice
	)
	for _, row := range []struct {
		name    string
		arrange func(*testing.T, *roleSendRig, listenerwire.DispatchPost)
		want    string
	}{
		{"refused at its first try", func(_ *testing.T, rig *roleSendRig, _ listenerwire.DispatchPost) {
			rig.sender.tell(keyTaken)
		}, "Dispatch did not deliver POST to the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
			"Envoy already holds another message under its id (`key_taken`). " + sendAgain},
		{"kept, and nobody took it", keptUntilItsEnd(false),
			"Dispatch did not deliver POST to the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no session took it in time (`expired`). " + sendAgain},
		{"kept, and forwarded without an answer", keptUntilItsEnd(true),
			"Dispatch does not know whether POST reached the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"Envoy did not confirm it, so it may have arrived. " + lookFirst},
		{"stored, and no read was recorded", func(_ *testing.T, rig *roleSendRig, _ listenerwire.DispatchPost) {
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "expired"})
		}, "No read of POST by the role `ROLE` was recorded. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
			"no session confirmed it in time (`expired`). " + lookFirst},
		{"never tried", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
			rig.exec(t, `update delivery_intents set created_at = now() - interval '25 hours' where post_id = $1`, post.ID)
		}, "Dispatch did not deliver POST to the role `ROLE`. It was never tried, and Dispatch stopped at STOPPED: " +
			"it could not be sent within 24 hours of its write. " + sendAgain},
		{"tried by a build that did not record when", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
			rig.exec(t, `
				update delivery_intents set created_at = now() - interval '25 hours', attempt_count = 3, last_error = 'envoy listener: no answer'
				where post_id = $1
			`, post.ID)
		}, "Dispatch did not deliver POST to the role `ROLE`. The time of its first try is not known, and Dispatch stopped at STOPPED: " +
			"envoy listener: no answer. " + sendAgain},
	} {
		for _, place := range []string{"comment", "message", "comment on a document"} {
			t.Run(row.name+", "+place, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				rig.reads.set(nobodyHolds)
				kind, _, onDocument := strings.Cut(place, " on ")
				post := rig.seed(t, kind)
				owner, about := rig.issue, "dispatch://"+rig.issue
				if onDocument {
					document := rig.onDocument(t, post)
					owner, about = document.ID, "dispatch://TEST/artifact/"+document.Slug
				}
				row.arrange(t, rig, post)
				requireRelayed(t, rig.server, post.ID)

				intent := intentOfPost(t, rig.database, post.ID)
				if intent.SettledAt == nil {
					t.Fatalf("the intent is %+v, want it ended", intent)
				}
				minute := func(at *time.Time) string {
					if at == nil {
						return "no time"
					}
					return at.UTC().Format("2006-01-02 15:04 UTC")
				}
				want := owner + ": " + strings.NewReplacer(
					"POST", "the "+kind+" "+about+"/"+kind+"/"+post.ID, "ROLE", servedRole,
					"FIRST", minute(intent.FirstTriedAt), "STOPPED", minute(intent.SettledAt),
				).Replace(row.want)
				if comments := rig.undeliveredComments(t); len(comments) != 1 || comments[0] != want {
					t.Errorf("the undelivered comments are\n%q, want one\n%q", comments, want)
				}
			})
		}
	}
}

func TestAPostsEndAndItsCommentCommitTogether(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, kind)
			rig.exec(t, `
				create function refuse_the_comment() returns trigger language plpgsql as $$ begin raise exception 'no comment today'; end $$;
				create trigger refuse_the_comment before insert on comments for each row
				when (new.author ->> 'kind' = 'system') execute function refuse_the_comment();
			`)
			rig.sender.tell(keyTaken, keyTaken)
			if err := relayOnce(t, rig.server, rig.database, post.ID); err == nil || !strings.Contains(err.Error(), "no comment today") {
				t.Fatalf("the relay whose comment cannot be written answered %v, want the comment's failure", err)
			}
			intent, attempt := intentOfPost(t, rig.database, post.ID), attemptOfPost(t, rig.database, post, 1)
			if intent.State != model.IntentPending || attempt.state != model.DeliveryStatePending {
				t.Fatalf("without its comment the intent is %+v and the attempt %+v, want both still pending", intent, attempt)
			}
			rig.exec(t, `drop trigger refuse_the_comment on comments`)
			requireRelayed(t, rig.server, post.ID)
			if comments := rig.undeliveredComments(t); len(comments) != 1 {
				t.Errorf("the next relay left the undelivered comments %q, want one", comments)
			}
			if attempt := attemptOfPost(t, rig.database, post, 1); attempt.state != model.DeliveryStateFailed {
				t.Errorf("the next relay left the attempt %+v, want it failed", attempt)
			}
		})
	}
}
