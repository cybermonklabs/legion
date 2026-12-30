package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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
	Muted         bool      `json:"muted,omitempty"`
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

func AgentMark(session string, state UserAgentState) MarkV2 {
	return MarkV2{
		Kind: "agent", ID: session, ClearedBefore: state.ClearedBefore, ReadThrough: state.ReadThrough,
		UnreadReplies: new(state.UnreadReplies), Pinned: new(state.PinnedAt != nil), PinnedAt: state.PinnedAt,
	}
}

func StoredDocumentMark(id string, version int, readAt time.Time) MarkV2 {
	return MarkV2{Kind: "document", ID: id, ReadVersion: &version, ReadAt: new(apiform.Timestamp(readAt))}
}

func StoredThreadMark(id string, readThrough, dismissedAt *time.Time, version *int64, muted bool) MarkV2 {
	return MarkV2{
		Kind: "thread", ID: id, ReadThrough: apiform.TimestampPtr(readThrough),
		Dismissed: new(dismissedAt != nil), DismissedAt: apiform.TimestampPtr(dismissedAt), Muted: muted, Version: version,
	}
}

func StoredMessageMark(id string, dismissedAt time.Time, muted bool) MarkV2 {
	return MarkV2{Kind: "message", ID: id, Dismissed: new(true), DismissedAt: new(apiform.Timestamp(dismissedAt)), Muted: muted}
}

func StoredAskMark(id string, snoozedUntil time.Time) MarkV2 {
	return MarkV2{Kind: "ask", ID: id, SnoozedUntil: new(apiform.Timestamp(snoozedUntil))}
}

func defaultMark(kind, id string) MarkV2 {
	switch kind {
	case "issue":
		return IssueMark(id, model.UserIssueState{})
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
	messageMarksQuery = `select message_id::text, dismissed_at, muted from user_agent_thread_dismissed
		where login = $1 and message_id::text = $2`
)

var askMarksQuery = `select s.ask_id::text, s.snoozed_until from ` + askrows.SnoozedUnchecked + ` s
	where s.login = $1 and s.ask_id::text = $2`

var VisibleThreadTarget = `
	with reader as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select $1::uuid as id, reader.arg from reader
	where exists (select 1 from ` + askrows.Seen("reader.arg", askrows.ID) + ` a where a.id = $1)
	   or exists (select 1 from comments c where c.id = $1 and c.ask_id is null and c.reply_to is null
	        and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "reader.arg") + `)
	   or exists (select 1 from messages m where m.id = $1 and m.in_reply_to is null
	        and ` + access.MessageClause("m", "reader.arg") + `)`

func MissingThreadMark(id string) error {
	return Errorf(apicode.ThreadNotFound, "no ask, root comment or root message has the id %s", id)
}

var threadMarksQuery = `
	select target.id::text, t.read_through, t.dismissed_at, t.version, coalesce(t.muted, false)
	from (` + VisibleThreadTarget + `) target
	left join user_threads t on t.login = $3 and t.thread_id = target.id
	where t.thread_id is null or ` + inboxsql.ThreadVisible("t.project_key", "target.arg")

func (s *Server) MarksOf(r *http.Request, actor model.Actor, kind, id string) ([]MarkV2, error) {
	ctx := r.Context()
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
		credential, credentialErr := s.RequestCredentialArgument(r)
		if credentialErr != nil {
			return nil, credentialErr
		}
		rows, err = s.Deps.Store.Pool.Query(ctx, threadMarksQuery, id, credential, login)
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
		var state model.UserIssueState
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
		var readThrough, dismissedAt *time.Time
		var version *int64
		var muted bool
		if err := row.Scan(&id, &readThrough, &dismissedAt, &version, &muted); err != nil {
			return MarkV2{}, err
		}
		return StoredThreadMark(id, readThrough, dismissedAt, version, muted), nil
	case "message":
		var dismissedAt time.Time
		var muted bool
		if err := row.Scan(&id, &dismissedAt, &muted); err != nil {
			return MarkV2{}, err
		}
		return StoredMessageMark(id, dismissedAt, muted), nil
	case "ask":
		var snoozedUntil time.Time
		if err := row.Scan(&id, &snoozedUntil); err != nil {
			return MarkV2{}, err
		}
		return StoredAskMark(id, snoozedUntil), nil
	}
	return MarkV2{Kind: kind}, nil
}

func (s *Server) MarkOf(r *http.Request, actor model.Actor, kind, id string) (MarkV2, error) {
	marks, err := s.MarksOf(r, actor, kind, id)
	switch {
	case err != nil:
		return MarkV2{}, err
	case len(marks) == 0 && kind == "thread":
		return MarkV2{}, MissingThreadMark(id)
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}
