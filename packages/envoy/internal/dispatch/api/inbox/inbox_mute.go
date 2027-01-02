package inbox

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var inboxMuteThreads = `
	update user_threads t
	set dismissed_at = coalesce(t.dismissed_at, least($2::text::timestamptz, now())),
	    read_through = greatest(t.read_through, t.replied_at, now()),
	    muted = true
	from unnest($3::uuid[], $4::text[], $5::bigint[]) as seen(thread_id, project_key, version)
	where t.login = $1 and t.thread_id = seen.thread_id and t.project_key = seen.project_key
	  and not t.muted and t.version = seen.version and ` + store.ProjectThreadPartSQL("t") + `
	  and (t.replied_at is not null or t.dismissed_at is not null)
	  and ` + inboxsql.ReplyIsNotOpenAskFor("t.thread_id", "$1") + `
	returning t.project_key`

func inboxMutePlan() inboxDismissPlan {
	return inboxDismissPlan{markThreads: inboxMuteThreads}
}

func writeThreadUnmuteIn(ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, project string) (*model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	moved, err := tx.Exec(ctx, `
		update user_threads set muted = false
		where login = $1 and thread_id = $2 and project_key = $3 and muted`, login, threadID, project)
	if err != nil || moved.RowsAffected() == 0 {
		return nil, err
	}
	event := model.UserThreadStateUpdated.New(
		model.Event{ProjectKey: &project}, actor, model.UserThreadStateEventPayload{Login: login, ThreadID: threadID},
	)
	return &event, nil
}
