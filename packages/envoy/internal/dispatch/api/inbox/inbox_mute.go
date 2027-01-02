package inbox

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var threadTakesMute = inboxsql.ReplyIsNotOpenAskFor("t.thread_id", "$1")

func inboxMutePlan() inboxDismissPlan {
	return inboxDismissPlan{markThreads: muteFoundThreads}
}

func muteFoundThreads(ctx context.Context, tx pgx.Tx, login string, _ *string, read inboxReadThreads) ([]string, error) {
	return marks.MuteThreads(ctx, tx, login, threadTakesMute, read.foundAsSeen())
}

func writeThreadUnmuteIn(ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, project string) (*model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	ended, err := marks.UnmuteThread(ctx, tx, login, threadID, project)
	if err != nil || !ended {
		return nil, err
	}
	event := model.UserThreadStateUpdated.New(
		model.Event{ProjectKey: &project}, actor, model.UserThreadStateEventPayload{Login: login, ThreadID: threadID},
	)
	return &event, nil
}
