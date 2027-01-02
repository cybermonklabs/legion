package inbox

import (
	"context"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var inboxMuteAgentByID = inboxAgentRootsQuery(inboxsql.MyAgentMarks+inboxsql.ConversationMarks+`
	roots as (
		select c.id as root_id, held.dismissed_at, held.read_through
		from comments c
		left join conversation_marks held on held.thread_id = c.id
		where `+inboxsql.MyAgentRootFilter("c")+`
	)`, inboxAgentUnreadReplies, inboxDismissNamedRoots)

func muteFoundThreads(ctx context.Context, tx pgx.Tx, login string, through *string, read inboxReadThreads) ([]string, error) {
	seen := make([]marks.SeenThread, 0, len(read.threads))
	for _, thread := range read.found() {
		seen = append(seen, marks.SeenThread{Thread: thread, Version: read.replyVersions[thread.ID]})
	}
	return marks.MuteThreads(ctx, tx, login, through, seen, inboxsql.ReplyIsNotOpenAskFor("t.thread_id", "$1"))
}

func inboxMutePlan() inboxDismissPlan {
	return inboxDismissPlan{agentByID: inboxMuteAgentByID, markThreads: muteFoundThreads, mute: true}
}

func muteInboxAgentThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, read inboxReadThreads, credential []byte,
) ([]string, int, int, error) {
	muted, err := marks.MuteConversations(ctx, tx, model.CanonicalLogin(actor.ID), plan.through, read.agentRoots)
	if err != nil {
		return nil, 0, 0, err
	}
	sessions := map[string]struct{}{}
	for _, root := range muted {
		sessions[read.rootSessions[root]] = struct{}{}
	}
	moved, err := readConversations(ctx, tx, actor, read.replies, credential)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, session := range moved {
		sessions[session] = struct{}{}
	}
	return slices.Sorted(maps.Keys(sessions)), len(muted), len(muted), nil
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
