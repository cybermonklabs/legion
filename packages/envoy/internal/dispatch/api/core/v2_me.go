package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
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

// MarkedMessageSeen passes the message at alias as what a mark names: the first message of a conversation by
// access.ConversationClause, as the lists take it, and each other one by access.MessageClause.
func MarkedMessageSeen(alias, viewer string) string {
	return `case when ` + alias + `.in_reply_to is null then ` + access.ConversationClause(alias, viewer) + ` else ` + access.MessageClause(alias, viewer) + ` end`
}

type pagedMarks struct {
	id, idType, columns, from string
	seen                      func(viewer string) string
}

var pagedMarksOf = map[string]pagedMarks{
	"issue": {
		id: "issue_key", idType: "text", columns: "pinned, last_read_seq, dismissed, seq",
		from: `from user_issue_state where login = $1`,
		seen: func(viewer string) string { return access.ProjectClause(access.KeyProjectSQL("issue_key"), viewer) },
	},
	"document": {
		id: "r.artifact_id", idType: "uuid", columns: "version, read_at",
		from: `from user_document_reads r where r.login = $1
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`,
		seen: func(viewer string) string {
			return `exists (select 1 from artifacts marked where marked.id = r.artifact_id and ` + access.DocumentClause("marked", viewer) + ` offset 0)`
		},
	},
	"thread": {
		id: "thread_id", idType: "uuid", columns: "read_through, dismissed_at, version",
		from: `from user_threads where login = $1`,
		seen: func(viewer string) string { return access.ProjectClause("project_key", viewer) },
	},
	"ask": {
		id: "s.ask_id", idType: "uuid", columns: "snoozed_until",
		from: `from ` + askrows.SnoozedUnchecked + ` s where s.login = $1`,
		seen: func(viewer string) string {
			return `exists (select 1 from ` + askrows.Seen(viewer, askrows.ID) + ` marked where marked.id = s.ask_id offset 0)`
		},
	},
}

func (marks pagedMarks) pageOf(list, id string) string {
	return `
	select counted.total, page.id::text, ` + marks.columns + `
	from (select count(*)::int as total ` + list + `) counted
	left join (select ` + id + ` as id ` + list + ` order by ` + id + ` limit $2 offset $3) page on true
	left join lateral (select ` + marks.columns + ` ` + marks.from + ` and ` + marks.id + ` = page.id offset 0) mark on true
	order by page.id`
}

func (marks pagedMarks) pageOfSeen(list string) string {
	return `
	with seen as materialized (select ` + marks.id + ` as id ` + list + `)` + marks.pageOf(`from seen`, `id`)
}

type totalledRow struct {
	pgx.CollectableRow
	total *int
}

func (row totalledRow) Scan(columns ...any) error {
	return row.CollectableRow.Scan(append([]any{row.total}, columns...)...)
}

// MarksPage answers the marks of kind that actor holds, in the order of their ids: at most limit of them from
// offset on, and how many the list holds in all. It holds every mark where ids is nil, else the marks on ids.
// The total and the offset pass over ids alone, and the row of a mark is read for the page alone. The access rule is
// asked once for each mark: asked in the count and again for the page, it would double the cost of a deep page.
func (s *Server) MarksPage(ctx context.Context, actor model.Actor, kind string, ids []string, limit, offset int) ([]MarkV2, int, error) {
	stored, paged := pagedMarksOf[kind]
	if !paged {
		marks, err := s.marksOf(ctx, actor, kind, nil)
		if ids != nil {
			marks = slices.DeleteFunc(marks, func(mark MarkV2) bool { return !slices.Contains(ids, mark.ID) })
		}
		start := min(offset, len(marks))
		return marks[start:min(start+limit, len(marks))], len(marks), err
	}
	login := model.CanonicalLogin(actor.ID)
	if kind == "issue" {
		login = actor.ID
	}
	args, list := []any{login, limit, offset}, stored.from
	if ids != nil {
		args = append(args, slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
			return stored.idType == "uuid" && uuid.Validate(id) != nil
		}))
		list += ` and ` + stored.id + ` = any($4::` + stored.idType + `[])`
	}
	seen := list + ` and ` + stored.seen(fmt.Sprintf("$%d", len(args)+1))
	statement, args := HeldStatement(ctx, stored.pageOf(list, stored.id), stored.pageOfSeen(seen), args...)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("read a page of the %s marks: %w", kind, err)
	}
	total := 0
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MarkV2, error) {
		if values := row.RawValues(); values[1] == nil {
			return MarkV2{}, row.Scan(append([]any{&total}, make([]any, len(values)-1)...)...)
		}
		return scanMark(kind, totalledRow{row, &total})
	})
	if err != nil {
		return nil, 0, fmt.Errorf("read a page of the %s marks: %w", kind, err)
	}
	return slices.DeleteFunc(marks, func(mark MarkV2) bool { return mark.Kind == "" }), total, nil
}

var storedMarksOf = map[string]storedMarks{
	"message": {
		rows: `select r.message_id::text, r.dismissed_at from user_agent_thread_dismissed r
		where r.login = $1 and ($2::text is null or r.message_id::text = $2)`,
		seen:  `exists (select 1 from messages marked where marked.id = r.message_id and ` + access.ConversationClause("marked", "$3") + ` offset 0)`,
		order: ` order by r.message_id`,
	},
}

func (s *Server) marksOf(ctx context.Context, actor model.Actor, kind string, only *string) ([]MarkV2, error) {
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
	statement, args := HeldStatement(ctx, stored.rows+stored.order, stored.rows+" and "+stored.seen+stored.order,
		model.CanonicalLogin(actor.ID), only)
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
	var marks []MarkV2
	var err error
	if _, paged := pagedMarksOf[kind]; paged {
		marks, _, err = s.MarksPage(ctx, actor, kind, []string{id}, 1, 0)
	} else {
		marks, err = s.marksOf(ctx, actor, kind, &id)
	}
	switch {
	case err != nil:
		return MarkV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}
