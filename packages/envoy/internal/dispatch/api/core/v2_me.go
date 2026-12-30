package core

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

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

func IssueMark(key string, state UserIssueState) MarkV2 {
	items := state.Dismissed
	if items == nil {
		items = []string{}
	}
	return MarkV2{
		Kind: "issue", ID: key, Pinned: new(state.Pinned), LastReadSeq: new(state.LastReadSeq), PinnedItems: &items,
		Seq: new(state.Seq),
	}
}

func AgentMark(session string, state UserAgentState) MarkV2 {
	return MarkV2{
		Kind: "agent", ID: session, ClearedBefore: state.ClearedBefore, ReadThrough: state.ReadThrough,
		UnreadReplies: new(state.UnreadReplies), Pinned: new(state.PinnedAt != nil), PinnedAt: state.PinnedAt,
	}
}

func StoredDocumentMark(id string, version int, readAt time.Time) MarkV2 {
	return MarkV2{Kind: "document", ID: id, ReadVersion: &version, ReadAt: new(apiform.Timestamp(readAt))}
}

func StoredThreadMark(id string, readThrough time.Time, dismissedAt *time.Time, version int64) MarkV2 {
	return MarkV2{
		Kind: "thread", ID: id, ReadThrough: new(apiform.Timestamp(readThrough)),
		Dismissed: new(dismissedAt != nil), DismissedAt: apiform.TimestampPtr(dismissedAt), Version: &version,
	}
}

func StoredMessageMark(id string, dismissedAt time.Time) MarkV2 {
	return MarkV2{Kind: "message", ID: id, Dismissed: new(true), DismissedAt: new(apiform.Timestamp(dismissedAt))}
}

func StoredAskMark(id string, snoozedUntil time.Time) MarkV2 {
	return MarkV2{Kind: "ask", ID: id, SnoozedUntil: new(apiform.Timestamp(snoozedUntil))}
}

func defaultMark(kind, id string) MarkV2 {
	switch kind {
	case "issue":
		return IssueMark(id, UserIssueState{})
	case "agent":
		return AgentMark(id, UserAgentState{})
	case "thread", "message":
		return MarkV2{Kind: kind, ID: id, Dismissed: new(false)}
	}
	return MarkV2{Kind: kind, ID: id}
}

const (
	issueMarksQuery = `select issue_key, pinned, last_read_seq, dismissed, seq from user_issue_state
		where login = $1 and issue_key = $2`
	documentMarksQuery = `select r.artifact_id::text, r.version, r.read_at from user_document_reads r
		where r.login = $1 and r.artifact_id::text = $2
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`
	threadMarksQuery = `select thread_id::text, read_through, dismissed_at, version from user_threads
		where login = $1 and thread_id::text = $2`
	messageMarksQuery = `select message_id::text, dismissed_at from user_agent_thread_dismissed
		where login = $1 and message_id::text = $2`
)

var askMarksQuery = `select s.ask_id::text, s.snoozed_until from ` + askrows.SnoozedUnchecked + ` s
	where s.login = $1 and s.ask_id::text = $2`

func (s *Server) MarksOf(ctx context.Context, actor model.Actor, kind, id string) ([]MarkV2, error) {
	if kind == "agent" {
		states, err := s.LoadUserAgentStates(ctx, actor.ID, &id)
		if err != nil {
			return nil, err
		}
		marks := make([]MarkV2, 0, len(states))
		for session, state := range states {
			marks = append(marks, AgentMark(session, state))
		}
		return marks, nil
	}
	login := model.CanonicalLogin(actor.ID)
	var rows pgx.Rows
	var err error
	switch kind {
	case "issue":
		rows, err = s.Deps.Store.Pool.Query(ctx, issueMarksQuery, actor.ID, id)
	case "document":
		rows, err = s.Deps.Store.Pool.Query(ctx, documentMarksQuery, login, id)
	case "thread":
		rows, err = s.Deps.Store.Pool.Query(ctx, threadMarksQuery, login, id)
	case "message":
		rows, err = s.Deps.Store.Pool.Query(ctx, messageMarksQuery, login, id)
	case "ask":
		rows, err = s.Deps.Store.Pool.Query(ctx, askMarksQuery, login, id)
	default:
		return nil, fmt.Errorf("no mark has the kind %q", kind)
	}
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
	var id string
	switch kind {
	case "issue":
		var state UserIssueState
		var pinnedItems []byte
		if err := row.Scan(&id, &state.Pinned, &state.LastReadSeq, &pinnedItems, &state.Seq); err != nil {
			return MarkV2{}, err
		}
		if err := json.Unmarshal(pinnedItems, &state.Dismissed); err != nil {
			return MarkV2{}, err
		}
		return IssueMark(id, state), nil
	case "document":
		var version int
		var at time.Time
		if err := row.Scan(&id, &version, &at); err != nil {
			return MarkV2{}, err
		}
		return StoredDocumentMark(id, version, at), nil
	case "thread":
		var readThrough time.Time
		var dismissedAt *time.Time
		var version int64
		if err := row.Scan(&id, &readThrough, &dismissedAt, &version); err != nil {
			return MarkV2{}, err
		}
		return StoredThreadMark(id, readThrough, dismissedAt, version), nil
	case "message":
		var dismissedAt time.Time
		if err := row.Scan(&id, &dismissedAt); err != nil {
			return MarkV2{}, err
		}
		return StoredMessageMark(id, dismissedAt), nil
	case "ask":
		var snoozedUntil time.Time
		if err := row.Scan(&id, &snoozedUntil); err != nil {
			return MarkV2{}, err
		}
		return StoredAskMark(id, snoozedUntil), nil
	}
	return MarkV2{Kind: kind}, nil
}

func (s *Server) MarkOf(ctx context.Context, actor model.Actor, kind, id string) (MarkV2, error) {
	marks, err := s.MarksOf(ctx, actor, kind, id)
	switch {
	case err != nil:
		return MarkV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}
