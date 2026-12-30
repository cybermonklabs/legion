package core

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AgentReason is an entry that an agent is named for, by the actor that wrote it. At is the time of an entry on an ask. How
// is the way in which an entry of a comment thread names the agent, and Place where it puts the agent in the thread's list.
type AgentReason struct {
	By    model.Actor
	At    time.Time
	How   string
	Place int64
}

// AgentNaming is an agent that an answer would name and every entry that it would name the agent for.
type AgentNaming struct {
	Agent   string
	Reasons []AgentReason
}

// ShownReasons gives, for each naming, those of its reasons that let ctx's reader find the agent there. An entry that
// somebody else wrote does, whoever that is. An entry of the agent's own does only where the reader sees who wrote it:
// where each reason is one whose writer the reader sees as dispatch, the name alone would tell who wrote them.
func ShownReasons(ctx context.Context, q store.Queryer, namings []AgentNaming) ([][]AgentReason, error) {
	var writers []model.Actor
	for _, naming := range namings {
		for _, reason := range naming.Reasons {
			if AgentsOwn(reason.By, naming.Agent) {
				writers = append(writers, reason.By)
			}
		}
	}
	hides, err := HiddenActorsOf(ctx, q, writers...)
	if err != nil {
		return nil, err
	}
	shown := make([][]AgentReason, len(namings))
	for index, naming := range namings {
		for _, reason := range naming.Reasons {
			if !AgentsOwn(reason.By, naming.Agent) || !hides(reason.By) {
				shown[index] = append(shown[index], reason)
			}
		}
	}
	return shown, nil
}

// SeesEveryWriter is whether no entry shows ctx's reader dispatch in place of an agent: the reader is a full member and sees
// every project. A limited member who sees them all does not see an agent without a project. Such a reader's follower lists
// need no reason, so a follow that nobody is known to have made stays in them.
func SeesEveryWriter(ctx context.Context, q store.Queryer) (bool, error) {
	if ViewerHidesRows(ctx) && !ViewerFrom(ctx).Open {
		return false, nil
	}
	misses, err := CallerMissesProject(ctx, q)
	return err == nil && !misses, err
}

// AgentsOwn is whether the agent itself wrote what writer wrote.
func AgentsOwn(writer model.Actor, agent string) bool {
	return writer.Kind == "session" && writer.ID == agent
}

// AskFollowReasons reads what each follower of the asks follows them for, oldest first, by the ask's id and the session's.
func AskFollowReasons(ctx context.Context, q store.Queryer, askIDs []string) (map[string]map[string][]AgentReason, error) {
	entries, err := asks.FollowEntries(ctx, q, askIDs)
	if err != nil {
		return nil, err
	}
	reasons := make(map[string]map[string][]AgentReason, len(entries))
	for ask, bySession := range entries {
		reasons[ask] = make(map[string][]AgentReason, len(bySession))
		for session, made := range bySession {
			reasons[ask][session] = FollowReasonsAt(made, math.MaxInt64)
		}
	}
	return reasons, nil
}

// FollowReasonsAt is what a session followed an ask for at the event through, by its entries on the ask.
func FollowReasonsAt(entries []asks.FollowEntry, through int64) []AgentReason {
	var reasons []AgentReason
	for _, entry := range asks.FollowAt(entries, through) {
		reasons = append(reasons, AgentReason{By: entry.By, At: entry.At})
	}
	return reasons
}

// ThreadFollowReasons reads what the thread of each comment reaches a session for, by the comment's id and the session's:
// a follow, then what the session wrote in the thread, then its credits in the thread's document and in the issue's spec.
// at holds for each comment the time to read its thread at, and is nil for now. The credits are always those of now.
func ThreadFollowReasons(ctx context.Context, q store.Queryer, commentIDs []string, at []time.Time) (map[string]map[string][]AgentReason, error) {
	rows, err := q.Query(ctx, threadreach.ReasonsQuery, commentIDs, threadreach.MaxDepth, at)
	if err != nil {
		return nil, fmt.Errorf("read what the comments' threads reach their sessions for: %w", err)
	}
	reasons := map[string]map[string][]AgentReason{}
	var comment, session string
	var reason AgentReason
	if _, err := pgx.ForEachRow(rows, []any{&comment, &session, &reason.How, &reason.By, &reason.Place}, func() error {
		if reasons[comment] == nil {
			reasons[comment] = map[string][]AgentReason{}
		}
		reasons[comment][session] = append(reasons[comment][session], reason)
		reason.By = model.Actor{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the comments' threads reach their sessions for: %w", err)
	}
	return reasons, nil
}
