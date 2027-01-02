package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	Muted         *bool     `json:"muted,omitempty"`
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
	case "thread":
		return MarkV2{Kind: kind, ID: id, Dismissed: new(false), Muted: new(false)}
	case "message":
		return MarkV2{Kind: kind, ID: id, Dismissed: new(false)}
	}
	return MarkV2{Kind: kind, ID: id}
}

type pagedMarks struct {
	id, idType, columns, from string
	listed                    func(viewer string) string
	seen                      func(id, listed, viewer string) string
}

func (marks pagedMarks) list(viewer string) string {
	if marks.listed == nil {
		return marks.from
	}
	return marks.listed(viewer)
}

func seenWhere(clause func(id, viewer string) string) func(id, listed, viewer string) string {
	return func(id, listed, viewer string) string {
		return `seen as materialized (select ` + id + ` as id ` + listed + ` and ` + clause(id, viewer) + `)`
	}
}

var pagedMarksOf = map[string]pagedMarks{
	"issue": {
		id: "issue_key", idType: "text", columns: "pinned, last_read_seq, pinned_items, seq",
		from: `from user_issue_state where login = $1`,
		seen: seenWhere(func(id, viewer string) string { return access.ProjectClause(access.KeyProjectSQL(id), viewer) }),
	},
	"document": {
		id: "r.artifact_id", idType: "uuid", columns: "version, read_at",
		from: `from user_document_reads r where r.login = $1
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`,
		seen: seenWhere(func(id, viewer string) string {
			return `exists (select 1 from artifacts marked where marked.id = ` + id + ` and ` + access.DocumentClause("marked", viewer) + ` offset 0)`
		}),
	},
	"thread": {
		id: "thread_id", idType: "uuid", columns: "read_through, dismissed_at, version, muted",
		from: `from user_threads where login = $1 and ` + store.ProjectThreadPartSQL("user_threads"),
		seen: seenWhere(func(_, viewer string) string { return access.ProjectClause("project_key", viewer) }),
	},
	"message": {
		id: "r.thread_id", idType: "uuid", columns: "dismissed_at",
		from:   `from user_threads r where r.login = $1 and r.agent_session_id is not null and r.dismissed_at is not null`,
		listed: func(viewer string) string { return `from ` + inboxsql.AgentDismissals(viewer) + ` r where true` },
		seen: func(id, listed, viewer string) string {
			return `marked as materialized (
		` + access.FirstPostsSQL(`select `+id+` `+listed) + `
	),
	` + access.AskedSessions(access.FirstPostSessions("marked"), viewer) + `,
	seen as materialized (select id from marked where ` + access.ConversationClauseAmongAsked("marked", viewer) + `
		and ` + inboxsql.MyAgentRootAnswered("marked", viewer) + `)`
		},
	},
	"ask": {
		id: "s.ask_id", idType: "uuid", columns: "snoozed_until",
		from: `from ` + askrows.SnoozedUnchecked + ` s where s.login = $1`,
		seen: seenWhere(func(id, viewer string) string {
			return `exists (select 1 from ` + askrows.Seen(viewer, askrows.ID) + ` marked where marked.id = ` + id + ` offset 0)`
		}),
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

func (marks pagedMarks) pageOfSeen(list, viewer string) string {
	return `
	with ` + marks.seen(marks.id, list, viewer) + marks.pageOf(`from seen`, `id`)
}

func (s *Server) marksPage(ctx context.Context, actor model.Actor, kind string, ids []string, limit, offset int) ([]MarkV2, int, error) {
	if kind == "agent" {
		states, total, err := s.agentStates(ctx, actor.ID, ids, &limit, offset)
		if err != nil {
			return nil, 0, err
		}
		marks := make([]MarkV2, 0, len(states))
		for _, agent := range states {
			marks = append(marks, agentMark(agent.session, agent.state))
		}
		return marks, total, nil
	}
	stored, ok := pagedMarksOf[kind]
	if !ok {
		return nil, 0, fmt.Errorf("no mark has the kind %q", kind)
	}
	login := model.CanonicalLogin(actor.ID)
	if kind == "issue" {
		login = actor.ID
	}
	args, asked := []any{login, limit, offset}, ""
	if ids != nil {
		args = append(args, slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
			return stored.idType == "uuid" && uuid.Validate(id) != nil
		}))
		asked = ` and ` + stored.id + ` = any($4::` + stored.idType + `[])`
	}
	viewer := fmt.Sprintf("$%d", len(args)+1)
	statement, args := core.HeldStatement(ctx,
		stored.pageOf(stored.list(inboxsql.EveryRow)+asked, stored.id), stored.pageOfSeen(stored.list(viewer)+asked, viewer), args...)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("read a page of the %s marks: %w", kind, err)
	}
	marks, total, err := core.CollectPage(rows, func(row pgx.CollectableRow) (MarkV2, error) { return scanMark(kind, row) })
	if err != nil {
		return nil, 0, fmt.Errorf("read a page of the %s marks: %w", kind, err)
	}
	return marks, total, nil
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
		var muted bool
		if err := row.Scan(&mark.ID, &readThrough, &dismissedAt, &version, &muted); err != nil {
			return MarkV2{}, err
		}
		mark.ReadThrough, mark.Dismissed, mark.DismissedAt = new(apiform.Timestamp(readThrough)), new(dismissedAt != nil), apiform.TimestampPtr(dismissedAt)
		mark.Version, mark.Muted = &version, &muted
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
	marks, _, err := s.marksPage(ctx, actor, kind, []string{id}, 1, 0)
	switch {
	case err != nil:
		return MarkV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}
