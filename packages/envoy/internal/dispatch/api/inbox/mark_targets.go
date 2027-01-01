package inbox

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func threadsHeld(match string) string {
	return `
		select a.id::text from ` + askrows.Judged(askrows.ID) + ` a where a.id ` + match + `
		union all
		select id::text from comments where id ` + match + ` and ask_id is null and reply_to is null
		union all
		select id::text from messages where id ` + match + ` and in_reply_to is null`
}

func threadsSeen(match string) string {
	return `
		select a.id::text from ` + askrows.Seen("$2", askrows.ID) + ` a where a.id ` + match + `
		union all
		select c.id::text from comments c where c.id ` + match + ` and c.ask_id is null and c.reply_to is null
		  and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + `
		union all
		select m.id::text from messages m where m.id ` + match + ` and m.in_reply_to is null
		  and ` + access.ConversationClause("m", "$2")
}

const (
	anyMarkedID     = `= any($1::uuid[])`
	markedIssues    = `select i.key from issues i where i.key = any($1::text[])`
	markedMessages  = `select m.id::text from messages m where m.id ` + anyMarkedID
	markedDocuments = `select a.id::text from artifacts a where a.id ` + anyMarkedID + `
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)`
)

var markTargetsOf = map[string]struct{ held, seen string }{
	"issue":    {markedIssues, markedIssues + ` and ` + access.IssueProjectClause("i.key", "$2")},
	"document": {markedDocuments, markedDocuments + ` and ` + access.DocumentClause("a", "$2")},
	"thread":   {threadsHeld(anyMarkedID), threadsSeen(anyMarkedID)},
	"message":  {markedMessages, markedMessages + ` and ` + core.MarkedMessageSeen("m", "$2")},
	"ask": {
		`select a.id::text from ` + askrows.Judged(askrows.ID) + ` a where a.id ` + anyMarkedID,
		`select a.id::text from ` + askrows.Seen("$2", askrows.ID) + ` a where a.id ` + anyMarkedID,
	},
}

func seenMarkTargets(ctx context.Context, q core.Queryer, kind string, ids []string) ([]string, error) {
	if kind != "issue" {
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return uuid.Validate(id) != nil })
	}
	if len(ids) == 0 {
		return nil, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	statement, args := core.HeldStatement(ctx, markTargetsOf[kind].held, markTargetsOf[kind].seen, ids)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read which %s targets of the marks are there: %w", kind, err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which %s targets of the marks are there: %w", kind, err)
	}
	return seen, nil
}

func (s *Server) marksOfTargets(ctx context.Context, actor model.Actor, kind string, named []string, orDefault bool) ([]MarkV2, error) {
	ids, place := []string{}, map[string]int{}
	for _, id := range named {
		target := markTargetID(kind, id)
		if _, again := place[target]; !again {
			place[target] = len(ids)
			ids = append(ids, target)
		}
	}
	marks, err := s.MarksOf(ctx, actor, kind, ids)
	if err != nil {
		return nil, err
	}
	if orDefault {
		unmarked := maps.Clone(place)
		for _, mark := range marks {
			delete(unmarked, mark.ID)
		}
		defaults, err := s.defaultMarks(ctx, kind, slices.Collect(maps.Keys(unmarked)))
		if err != nil {
			return nil, err
		}
		marks = append(marks, defaults...)
	}
	slices.SortFunc(marks, func(a, b MarkV2) int { return cmp.Compare(place[a.ID], place[b.ID]) })
	return marks, nil
}

func (s *Server) defaultMarks(ctx context.Context, kind string, ids []string) ([]MarkV2, error) {
	var marks []MarkV2
	if kind == "agent" {
		states := UserAgentStates{}
		for _, id := range ids {
			states[id] = UserAgentState{}
		}
		states, err := s.LeaveOutUnseenAgents(ctx, states)
		if err != nil {
			return nil, err
		}
		for id := range states {
			marks = append(marks, defaultMark(kind, id))
		}
		return marks, nil
	}
	seen, err := seenMarkTargets(ctx, s.Database(), kind, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range seen {
		marks = append(marks, defaultMark(kind, id))
	}
	return marks, nil
}
