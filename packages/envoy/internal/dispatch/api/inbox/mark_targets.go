package inbox

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	markops "github.com/sjawhar/envoy/dispatchops/marks"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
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
	"artifact": {markedDocuments, markedDocuments + ` and ` + access.DocumentClause("a", "$2")},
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

func (s *Server) namedAnswers(ctx context.Context, ids []string) (map[int64]asks.NamedAnswer, error) {
	events := answerEventIDs(ids)
	if len(events) == 0 {
		return nil, nil
	}
	ctx, viewer, _, err := s.RequestViewerIn(ctx)
	if err != nil {
		return nil, err
	}
	defer core.AuthTimeOf(ctx).Span()()
	return asks.NamedAnswers(ctx, s.Database(), viewer, events)
}

type namedMarkTargets struct {
	ids     []string
	place   map[string]int
	answers map[string]asks.NamedAnswer
}

func (s *Server) markTargetsNamed(ctx context.Context, kind string, named []string) (namedMarkTargets, error) {
	targets := namedMarkTargets{ids: []string{}, place: map[string]int{}, answers: map[string]asks.NamedAnswer{}}
	var answers map[int64]asks.NamedAnswer
	if kind == "answer" {
		var err error
		if answers, err = s.namedAnswers(ctx, named); err != nil {
			return targets, err
		}
	}
	for _, id := range named {
		if kind == "agent" {
			if _, err := model.ParseRoute("session:" + id); err != nil {
				continue
			}
		}
		target := markTargetID(kind, id)
		if event, isEvent := answerEventID(id); isEvent {
			if answer, found := answers[event]; found {
				target = strconv.FormatInt(answer.Event, 10)
				targets.answers[target] = answer
			}
		}
		if _, again := targets.place[target]; !again {
			targets.place[target] = len(targets.ids)
			targets.ids = append(targets.ids, target)
		}
	}
	return targets, nil
}

func (s *Server) marksOfTargets(ctx context.Context, actor model.Actor, kind string, targets namedMarkTargets, has []string) ([]markops.MarkV2, error) {
	marks, _, err := s.marksPage(ctx, actor, kind, targets.ids, has, len(targets.ids), 0)
	if err != nil {
		return nil, err
	}
	if len(has) == 0 {
		unmarked := maps.Clone(targets.place)
		for _, mark := range marks {
			delete(unmarked, mark.ID)
		}
		defaults, err := s.defaultMarks(ctx, kind, slices.Collect(maps.Keys(unmarked)), targets.answers)
		if err != nil {
			return nil, err
		}
		marks = append(marks, defaults...)
	}
	slices.SortFunc(marks, func(a, b markops.MarkV2) int { return cmp.Compare(targets.place[a.ID], targets.place[b.ID]) })
	return marks, nil
}

func (s *Server) defaultMarks(ctx context.Context, kind string, ids []string, recorded map[string]asks.NamedAnswer) ([]markops.MarkV2, error) {
	var marks []markops.MarkV2
	switch kind {
	case "answer":
		for _, id := range ids {
			if answer, found := recorded[id]; found {
				marks = append(marks, unagreedMark(answer))
			}
		}
		return marks, nil
	case "agent":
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
