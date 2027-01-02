package inbox

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func muteFoundThreads(ctx context.Context, tx pgx.Tx, login string, through *string, read inboxReadThreads) ([]string, error) {
	seen := make([]marks.SeenThread, 0, len(read.threads))
	for _, thread := range read.found() {
		seen = append(seen, marks.SeenThread{Thread: thread, Version: read.replyVersions[thread.ID]})
	}
	return marks.MuteThreads(ctx, tx, login, through, seen)
}

func inboxMutePlan() inboxDismissPlan {
	return inboxDismissPlan{markThreads: muteFoundThreads}
}

func writeThreadUnmuteIn(ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, project string) (*model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	moved, err := marks.UnmuteThread(ctx, tx, login, threadID, project)
	if err != nil || !moved {
		return nil, err
	}
	event := model.UserThreadStateUpdated.New(
		model.Event{ProjectKey: &project}, actor, model.UserThreadStateEventPayload{Login: login, ThreadID: threadID},
	)
	return &event, nil
}
