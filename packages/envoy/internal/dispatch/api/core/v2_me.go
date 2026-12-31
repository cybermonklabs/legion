package core

import (
	"context"
	"encoding/json"

	"fmt"
	"maps"

	"slices"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

var (
	AskMissingRefusal = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
)

type MarkV2 struct {
	Kind          string    `json:"kind" enum:"issue,agent,document,thread,message,ask"`
	ID            string    `json:"id"`
	Pinned        *bool     `json:"pinned,omitempty"`
	LastReadSeq   *int      `json:"last_read_seq,omitempty"`
	PinnedItems   *[]string `json:"pinned_items,omitempty"`
	Seq           *int64    `json:"seq,omitempty"`
	ClearedBefore *string   `json:"cleared_before,omitempty"`
	UnreadReplies *int      `json:"unread_replies,omitempty"`
	PinnedAt      *string   `json:"pinned_at,omitempty"`
	ReadThrough   *string   `json:"read_through,omitempty"`
	ReadVersion   *int      `json:"read_version,omitempty"`
	ReadAt        *string   `json:"read_at,omitempty"`
	Dismissed     *bool     `json:"dismissed,omitempty"`
	DismissedAt   *string   `json:"dismissed_at,omitempty"`
	Version       *int64    `json:"version,omitempty"`
	SnoozedUntil  *string   `json:"snoozed_until,omitempty"`
}

func IssueMark(key string, state model.UserIssueState) MarkV2 {
	items := state.Dismissed
	if items == nil {
		items = []string{}
	}
	return MarkV2{
		Kind: "issue", ID: key, Pinned: new(state.Pinned), LastReadSeq: new(state.LastReadSeq), PinnedItems: &items,
		Seq: new(state.Seq),
	}
}

func agentMark(session string, state UserAgentState) MarkV2 {
	return MarkV2{
		Kind: "agent", ID: session, ClearedBefore: state.ClearedBefore, ReadThrough: state.ReadThrough,
		UnreadReplies: new(state.UnreadReplies), Pinned: new(state.PinnedAt != nil), PinnedAt: state.PinnedAt,
	}
}

func defaultMark(kind, id string) MarkV2 {
	switch kind {
	case "issue":
		return IssueMark(id, model.UserIssueState{})
	case "agent":
		return agentMark(id, UserAgentState{})
	case "thread", "message":
		return MarkV2{Kind: kind, ID: id, Dismissed: new(false)}
	}
	return MarkV2{Kind: kind, ID: id}
}

type storedMarks struct{ rows, seen, order string }

// MarkedMessageSeen passes the post at alias as what a mark names: the first post of a direct conversation by
// access.ConversationClause, as the lists take it, and each other post by access.PostClause.
func MarkedMessageSeen(alias, viewer string) string {
	return `case when ` + alias + `.reply_to is null then ` + access.ConversationClause(alias, viewer) + ` else ` + access.PostClause(alias, viewer) + ` end`
}

var storedMarksOf = map[string]storedMarks{
	"issue": {
		rows: `select issue_key, pinned, last_read_seq, dismissed, seq from user_issue_state
		where login = $1 and ($2::text is null or issue_key = $2)`,
		seen:  access.ProjectClause(access.KeyProjectSQL("issue_key"), "$3"),
		order: ` order by issue_key`,
	},
	"document": {
		rows: `select r.artifact_id::text, r.version, r.read_at from user_document_reads r
		where r.login = $1 and ($2::text is null or r.artifact_id::text = $2)
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`,
		seen:  `exists (select 1 from artifacts marked where marked.id = r.artifact_id and ` + access.DocumentClause("marked", "$3") + ` offset 0)`,
		order: ` order by r.artifact_id`,
	},
	"thread": {
		rows: `select thread_id::text, read_through, dismissed_at, version from user_threads
		where login = $1 and ($2::text is null or thread_id::text = $2)`,
		seen:  access.ProjectClause("project_key", "$3"),
		order: ` order by thread_id`,
	},
	"message": {
		rows: `select r.comment_id::text, r.dismissed_at from user_agent_comment_thread_dismissed r
		where r.login = $1 and ($2::text is null or r.comment_id::text = $2)`,
		seen:  `exists (select 1 from comments marked where marked.id = r.comment_id and ` + access.ConversationClause("marked", "$3") + ` offset 0)`,
		order: ` order by r.comment_id`,
	},
	"ask": {
		rows: `select s.ask_id::text, s.snoozed_until from ` + askrows.SnoozedUnchecked + ` s
	where s.login = $1 and ($2::text is null or s.ask_id::text = $2)`,
		seen:  `exists (select 1 from ` + askrows.Seen("$3", askrows.ID) + ` marked where marked.id = s.ask_id offset 0)`,
		order: ` order by s.ask_id`,
	},
}

func (s *Server) MarksOf(ctx context.Context, actor model.Actor, kind string, only *string) ([]MarkV2, error) {
	if kind == "agent" {
		states, err := s.LoadUserAgentStates(ctx, actor.ID, only)
		if err != nil {
			return nil, err
		}
		marks := make([]MarkV2, 0, len(states))
		for _, session := range slices.Sorted(maps.Keys(states)) {
			marks = append(marks, agentMark(session, states[session]))
		}
		return marks, nil
	}
	stored, ok := storedMarksOf[kind]
	if !ok {
		return nil, fmt.Errorf("no mark has the kind %q", kind)
	}
	login := model.CanonicalLogin(actor.ID)
	if kind == "issue" {
		login = actor.ID
	}
	statement, args := HeldStatement(ctx, stored.rows+stored.order, stored.rows+" and "+stored.seen+stored.order, login, only)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the %s marks: %w", kind, err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MarkV2, error) { return scanMark(kind, row) })
	if err != nil {
		return nil, fmt.Errorf("read the %s marks: %w", kind, err)
	}
	return marks, nil
}

func scanMark(kind string, row pgx.CollectableRow) (MarkV2, error) {
	mark := MarkV2{Kind: kind}
	switch kind {
	case "issue":
		var state model.UserIssueState
		var pinnedItems []byte
		if err := row.Scan(&mark.ID, &state.Pinned, &state.LastReadSeq, &pinnedItems, &state.Seq); err != nil {
			return MarkV2{}, err
		}
		if err := json.Unmarshal(pinnedItems, &state.Dismissed); err != nil {
			return MarkV2{}, err
		}
		return IssueMark(mark.ID, state), nil
	case "document":
		var version int
		var at time.Time
		if err := row.Scan(&mark.ID, &version, &at); err != nil {
			return MarkV2{}, err
		}
		mark.ReadVersion, mark.ReadAt = &version, new(apiform.Timestamp(at))
	case "thread":
		var readThrough time.Time
		var dismissedAt *time.Time
		var version int64
		if err := row.Scan(&mark.ID, &readThrough, &dismissedAt, &version); err != nil {
			return MarkV2{}, err
		}
		mark.ReadThrough, mark.Dismissed, mark.DismissedAt = new(apiform.Timestamp(readThrough)), new(dismissedAt != nil), apiform.TimestampPtr(dismissedAt)
		mark.Version = &version
	case "message":
		var dismissedAt time.Time
		if err := row.Scan(&mark.ID, &dismissedAt); err != nil {
			return MarkV2{}, err
		}
		mark.Dismissed, mark.DismissedAt = new(true), new(apiform.Timestamp(dismissedAt))
	case "ask":
		var snoozedUntil time.Time
		if err := row.Scan(&mark.ID, &snoozedUntil); err != nil {
			return MarkV2{}, err
		}
		mark.SnoozedUntil = new(apiform.Timestamp(snoozedUntil))
	}
	return mark, nil
}

func (s *Server) MarkOf(ctx context.Context, actor model.Actor, kind, id string) (MarkV2, error) {
	marks, err := s.MarksOf(ctx, actor, kind, &id)
	switch {
	case err != nil:
		return MarkV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}
