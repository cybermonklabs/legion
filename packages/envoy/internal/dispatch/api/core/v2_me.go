package core

import (
	"encoding/json"

	"fmt"
	"maps"
	"net/http"

	"slices"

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
	"message": {
		rows: `select r.message_id::text, r.dismissed_at, r.muted from user_agent_thread_dismissed r
		where r.login = $1 and ($2::text is null or r.message_id::text = $2)`,
		seen:  `exists (select 1 from messages marked where marked.id = r.message_id and ` + access.MessageClause("marked", "$3") + ` offset 0)`,
		order: ` order by r.message_id`,
	},
	"ask": {
		rows: `select s.ask_id::text, s.snoozed_until from ` + askrows.SnoozedUnchecked + ` s
	where s.login = $1 and ($2::text is null or s.ask_id::text = $2)`,
		seen:  `exists (select 1 from ` + askrows.Seen("$3", askrows.ID) + ` marked where marked.id = s.ask_id offset 0)`,
		order: ` order by s.ask_id`,
	},
}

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
	with reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select t.thread_id::text, t.read_through, t.dismissed_at, t.version, t.muted
	from user_threads t
	where t.login = $1
	  and ` + inboxsql.ThreadVisible("t.project_key", "(select arg from reply_visibility)") + `
	order by t.thread_id`

var singleThreadMarkQuery = `
	select target.id::text, t.read_through, t.dismissed_at, t.version, coalesce(t.muted, false)
	from (` + VisibleThreadTarget + `) target
	left join user_threads t on t.login = $3 and t.thread_id = target.id
	where t.thread_id is null or ` + inboxsql.ThreadVisible("t.project_key", "target.arg")

func (s *Server) MarksOf(r *http.Request, actor model.Actor, kind string, only *string) ([]MarkV2, error) {
	ctx := r.Context()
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
	login := model.CanonicalLogin(actor.ID)
	var rows pgx.Rows
	var err error
	if kind == "thread" {
		credential, credentialErr := s.RequestCredentialArgument(r)
		if credentialErr != nil {
			return nil, credentialErr
		}
		if only == nil {
			rows, err = s.Deps.Store.Pool.Query(ctx, threadMarksQuery, login, credential)
		} else {
			rows, err = s.Deps.Store.Pool.Query(ctx, singleThreadMarkQuery, *only, credential, login)
		}
	} else {
		stored, ok := storedMarksOf[kind]
		if !ok {
			return nil, fmt.Errorf("no mark has the kind %q", kind)
		}
		if kind == "issue" {
			login = actor.ID
		}
		statement, args := HeldStatement(ctx, stored.rows+stored.order, stored.rows+" and "+stored.seen+stored.order, login, only)
		rows, err = s.Deps.Store.Pool.Query(ctx, statement, args...)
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
		var readThrough, dismissedAt *time.Time
		if err := row.Scan(&mark.ID, &readThrough, &dismissedAt, &mark.Version, &mark.Muted); err != nil {
			return MarkV2{}, err
		}
		mark.ReadThrough, mark.Dismissed, mark.DismissedAt = apiform.TimestampPtr(readThrough), new(dismissedAt != nil), apiform.TimestampPtr(dismissedAt)
	case "message":
		var dismissedAt time.Time
		if err := row.Scan(&mark.ID, &dismissedAt, &mark.Muted); err != nil {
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

func (s *Server) MarkOf(r *http.Request, actor model.Actor, kind, id string) (MarkV2, error) {
	marks, err := s.MarksOf(r, actor, kind, &id)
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
