package api

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fillRebuildKeptValues(t *testing.T, database *store.Store) {
	t.Helper()
	for _, fill := range []struct {
		cursor string
		run    func(context.Context) (int64, error)
	}{
		{"agent_activity_fill", database.FillAgentProjection},
		{"user_agent_unread_fill", database.FillUserAgentUnread},
		{"comment_anchor_artifacts_fill", database.FillCommentAnchorArtifacts},
		{"comment_scope_facts_fill", database.FillCommentScopeFacts},
	} {
		if _, err := fill.run(testwait.Context(t)); err != nil {
			t.Fatalf("run the release fill for %s: %v", fill.cursor, err)
		}
		requireFillCursorEmpty(t, database, fill.cursor)
	}
}

func prepareKeptValuesRebuild(t *testing.T, runner frozenRunner) {
	t.Helper()
	const readme, heading = "../store/README.md", "### Rebuild after writes that skipped triggers"
	text, err := os.ReadFile(readme)
	if err != nil {
		t.Fatalf("read the store's rebuild statements: %v", err)
	}
	_, section, found := strings.Cut(string(text), "\n"+heading+"\n")
	if !found {
		t.Fatalf("%s has no section %q", readme, heading)
	}
	section, _, _ = strings.Cut(section, "\n#")
	_, block, opened := strings.Cut(section, "\n```sql\n")
	statements, _, closed := strings.Cut(block, "\n```\n")
	if !opened || !closed {
		t.Fatalf("%s's section %q has no closed sql block", readme, heading)
	}
	if strings.TrimSpace(statements) == "" {
		t.Fatalf("%s's section %q has an empty sql block", readme, heading)
	}
	for statement := range strings.SplitSeq(statements, ";") {
		if strings.TrimSpace(statement) != "" {
			execAll(t, runner, "prepare the kept-value rebuild", statement)
		}
	}
}

func TestTheReleaseFillsRebuildKeptValuesAfterSkippedTriggers(t *testing.T) {
	t.Parallel()
	const goneLogin = "rebuild-gone"
	for _, tc := range []struct {
		name            string
		replica         bool
		emptyRoster     bool
		advancedCursors bool
	}{
		{name: "disabled-triggers/stored-roster"},
		{name: "disabled-triggers/empty-roster", emptyRoster: true, advancedCursors: true},
		{name: "replica-writes/stored-roster", replica: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCounterRig(t)
			database := rig.database
			issue := createInteractionIssue(t, rig.handler, "TEST", "Rebuild the kept list values", "The spec.\n")
			notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "notes.md", "The notes.\n").Artifact
			anchor := storedAnchor(t, issue.PrimaryArtifactID, "The spec.", "")
			changed := insertCommentAsBase(t, database.Pool, issue.Key, anchor)
			cleared := insertCommentAsBase(t, database.Pool, issue.Key, anchor)
			orphan := insertCommentAsBase(t, database.Pool, issue.Key, anchor)
			republished := insertCommentAsBase(t, database.Pool, issue.Key, anchor)
			insertCommentAsBase(t, database.Pool, issue.Key, anchor)
			ask := insertAskAs(t, database.Pool, issue.Key, "ses-rebuild-activity")
			event := appendEventAs(t, database.Pool, issue.Key, "", "ses-rebuild-activity")
			goneEvent := appendEventAs(t, database.Pool, issue.Key, "", "ses-rebuild-gone")
			goneRoot := uuid.NewString()
			at := rig.now(t)
			execNamed(t, database.Pool, "insert a direct message whose unread row will become stale", frozenInsertMessage,
				goneRoot, nil, []byte(`{"kind":"user","id":"`+goneLogin+`"}`), "Will be removed.", "session:"+counterSession, nil, nil, nil, nil, at)
			goneReply := insertReplyAs(t, database.Pool, model.Message{ID: goneRoot}, at)

			fillRebuildKeptValues(t, database)
			requireActivityKept(t, database, "before skipping triggers")
			requireUnreadKept(t, database, "before skipping triggers")
			requireAnchorArtifactsKept(t, database, "before skipping triggers")
			requireCommentHydrationRowsMatchWalk(t, database.Pool, true)
			roster := readStoredRoster(t, database)
			if !roster.present || !roster.answered {
				t.Fatalf("the fixture has no answered source roster: %+v", roster)
			}
			requireRosterKept(t, database, roster, "before skipping triggers")
			beforeActivity, beforeUnread := liveActivity(t, database), liveUnread(t, database)

			if !tc.replica {
				execAll(t, database.Pool, "disable the source triggers",
					`alter table public.events disable trigger agent_activity_event_moved_owed, disable trigger agent_activity_event_moved_settled, disable trigger agent_activity_event_deleted_owed, disable trigger agent_activity_event_deleted_settled`,
					`alter table public.asks disable trigger agent_activity_ask_changed_owed, disable trigger agent_activity_ask_changed_settled`,
					`alter table public.messages disable trigger user_agent_unread_message_updated_owed, disable trigger user_agent_unread_message_updated_settled, disable trigger user_agent_unread_message_deleted_owed, disable trigger user_agent_unread_message_deleted_settled`,
					`alter table public.comments disable trigger comment_anchor_artifacts_updated, disable trigger comments_hydration_collect`,
					`alter table public.route_roster disable trigger agent_roster_kept, disable trigger agent_roster_cleared`)
			}
			write := beginRowTx(t, database)
			if tc.replica {
				execAll(t, write, "switch to replica replication role", `set local session_replication_role = replica`)
			}
			settleAsk(t, write, ask, withdrawnBinds(t))
			execNamed(t, write, "move the session's activity time", `update public.events set created_at = created_at - interval '1 day' where id = $1`, event)
			execNamed(t, write, "delete a session's only activity source", `delete from public.events where id = $1`, goneEvent)
			if tc.replica {
				execNamed(t, write, "move a person's only direct root onto an issue", `update public.messages set issue_key = $2 where id = $1::uuid`, goneRoot, issue.Key)
			} else {
				execNamed(t, write, "delete a person's direct reply", `delete from public.messages where id = $1::uuid`, goneReply)
				execNamed(t, write, "delete a person's only direct root", `delete from public.messages where id = $1::uuid`, goneRoot)
			}
			execNamed(t, write, "move the other person's direct thread", `update public.messages set target = 'session:ses-rebuild-other' where id = $1::uuid`, rig.bobRoot.ID)
			execNamed(t, write, "move a comment's anchor", `update public.comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1::uuid`, changed, notes.ID)
			execNamed(t, write, "remove a comment's anchor", `update public.comments set anchor = null where id = $1::uuid`, cleared)
			if !tc.replica {
				execNamed(t, write, "leave orphaned scope facts and dependencies", `delete from public.comments where id = any($1::uuid[])`, []string{orphan, republished})
			}
			if tc.emptyRoster {
				execAll(t, write, "delete the source roster without clearing its kept rows", `delete from public.route_roster`)
			} else {
				execAll(t, write, "change the source roster without changing its sent_at",
					`update public.route_roster set sessions = jsonb_set(sessions, '{0,title}', '"Rebuilt title"'::jsonb)`)
			}
			commitTx(t, write, "source changes with skipped triggers")
			if !tc.replica {
				execAll(t, database.Pool, "restore the source triggers",
					`alter table public.events enable trigger agent_activity_event_moved_owed, enable trigger agent_activity_event_moved_settled, enable trigger agent_activity_event_deleted_owed, enable trigger agent_activity_event_deleted_settled`,
					`alter table public.asks enable trigger agent_activity_ask_changed_owed, enable trigger agent_activity_ask_changed_settled`,
					`alter table public.messages enable trigger user_agent_unread_message_updated_owed, enable trigger user_agent_unread_message_updated_settled, enable trigger user_agent_unread_message_deleted_owed, enable trigger user_agent_unread_message_deleted_settled`,
					`alter table public.comments enable trigger comment_anchor_artifacts_updated, enable always trigger comments_hydration_collect`,
					`alter table public.route_roster enable trigger agent_roster_kept, enable trigger agent_roster_cleared`)
			}

			requireMoved(t, beforeActivity, liveActivity(t, database), sameActivity, []string{"ses-rebuild-activity", "ses-rebuild-gone"})
			requireMoved(t, beforeUnread, liveUnread(t, database), sameCount,
				movedPairs(goneLogin, counterSession, "bob", counterSession, "bob", "ses-rebuild-other"))
			var staleActivity, staleUnread, staleAnchor, orphanFact, orphanDependency bool
			if err := database.Pool.QueryRow(testwait.Context(t), `select
				exists(select 1 from public.agent_activity where session_id = 'ses-rebuild-gone'),
				exists(select 1 from public.user_agent_unread where login = $1 and session_id = $2),
				exists(select 1 from public.comment_anchor_artifacts where comment_id = $3::uuid),
				exists(select 1 from public.comment_scope_facts where comment_id = $4::uuid),
				exists(select 1 from public.comment_scope_dependencies where comment_id = $4::uuid)`,
				goneLogin, counterSession, cleared, orphan).Scan(&staleActivity, &staleUnread, &staleAnchor, &orphanFact, &orphanDependency); err != nil {
				t.Fatalf("read the values left behind by the skipped triggers: %v", err)
			}
			if !staleActivity || !staleUnread || !staleAnchor {
				t.Fatalf("the skipped triggers left stale activity=%t unread=%t anchor=%t, want all true",
					staleActivity, staleUnread, staleAnchor)
			}
			if tc.replica {
				requireCommentHydrationRowsMatchWalk(t, database.Pool, true)
			} else {
				if !orphanFact || !orphanDependency {
					t.Fatalf("the disabled scope trigger left orphan fact=%t dependency=%t, want both true",
						orphanFact, orphanDependency)
				}
				requireCommentHydrationRowsMatchWalk(t, database.Pool, false)
			}
			requireRosterKept(t, database, roster, "source changes with the roster triggers skipped")
			if !tc.emptyRoster {
				source := readStoredRoster(t, database)
				if !source.sentAt.Equal(roster.sentAt) || string(source.sessions) == string(roster.sessions) {
					t.Fatal("the source roster must change its sessions but retain the kept state's sent_at")
				}
			}

			if tc.advancedCursors {
				execAll(t, database.Pool, "leave each fill's cursor at its last kept key",
					`insert into public.agent_activity_fill (session_id) select session_id from public.agent_activity order by session_id desc limit 1`,
					`insert into public.user_agent_unread_fill (login, session_id) select login, session_id from public.user_agent_unread order by login desc, session_id desc limit 1`,
					`insert into public.comment_anchor_artifacts_fill (id) select comment_id from public.comment_anchor_artifacts order by comment_id desc limit 1`,
					`insert into public.comment_scope_facts_fill (id) select comment_id from public.comment_scope_facts order by comment_id desc limit 1`)
			}
			if tc.replica {
				prepareKeptValuesRebuild(t, database.Pool)
			} else {
				cleanup := beginRowTx(t, database)
				prepareKeptValuesRebuild(t, cleanup)
				inserted := commitBehind(t, database, cleanup, "republication of the deleted comment under the same id", func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `insert into public.comments (id, issue_key, author, body, anchor)
						values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Republished during cleanup.', jsonb_build_object('artifact_id', $3::text))`,
						republished, issue.Key, notes.ID)
					return err
				})
				commitTx(t, cleanup, "orphan cleanup and the four cursor resets")
				if err := testwait.Receive(t, "the same-id comment publication after cleanup commits", inserted); err != nil {
					t.Fatalf("republish the comment during cleanup: %v", err)
				}
			}

			fillRebuildKeptValues(t, database)
			t.Run("activity", func(t *testing.T) { requireActivityKept(t, database, "the release rebuild") })
			t.Run("unread", func(t *testing.T) { requireUnreadKept(t, database, "the release rebuild") })
			t.Run("anchors", func(t *testing.T) { requireAnchorArtifactsKept(t, database, "the release rebuild") })
			t.Run("comment-scope", func(t *testing.T) {
				requireCommentHydrationRowsMatchWalk(t, database.Pool, true)
				if !tc.replica {
					var document string
					if err := database.Pool.QueryRow(testwait.Context(t),
						`select document_id::text from public.comment_scope_facts where comment_id = $1::uuid`, republished).Scan(&document); err != nil || document != notes.ID {
						t.Fatalf("republished comment fact document_id = %q, %v; want %s", document, err, notes.ID)
					}
				}
			})
			t.Run("roster", func(t *testing.T) {
				if tc.emptyRoster {
					requireRosterEmpty(t, database, "the release rebuild without a source roster")
				} else {
					requireRosterKept(t, database, readStoredRoster(t, database), "the release rebuild at the unchanged sent_at")
				}
			})
		})
	}
}
