package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type MarkV2 struct {
	Kind          string                  `json:"kind" enum:"issue,agent,artifact,thread,message,ask,answer"`
	ID            string                  `json:"id"`
	Pinned        *bool                   `json:"pinned,omitempty"`
	LastReadSeq   *int                    `json:"last_read_seq,omitempty"`
	PinnedItems   *[]pinnedItemV2         `json:"pinned_items,omitempty"`
	Seq           *int64                  `json:"seq,omitempty"`
	ClearedBefore *string                 `json:"cleared_before,omitempty"`
	UnreadReplies *int                    `json:"unread_replies,omitempty"`
	PinnedAt      *string                 `json:"pinned_at,omitempty"`
	ReadThrough   *string                 `json:"read_through,omitempty"`
	ReadVersion   *int                    `json:"read_version,omitempty"`
	ReadAt        *string                 `json:"read_at,omitempty"`
	Dismissed     *bool                   `json:"dismissed,omitempty"`
	DismissedAt   *string                 `json:"dismissed_at,omitempty"`
	Muted         *bool                   `json:"muted,omitempty"`
	Version       *int64                  `json:"version,omitempty"`
	SnoozedUntil  *string                 `json:"snoozed_until,omitempty"`
	Agreed        *bool                   `json:"agreed,omitempty"`
	AgreedAt      *string                 `json:"agreed_at,omitempty"`
	AnswerAt      *string                 `json:"answer_at,omitempty"`
	AskID         *string                 `json:"ask_id,omitempty"`
	Current       *bool                   `json:"current,omitempty"`
	ThroughToken  *model.MyAgreementToken `json:"through_token,omitempty"`
}

func IssueMark(key string, state model.UserIssueState) MarkV2 {
	return MarkV2{
		Kind: "issue", ID: key, Pinned: new(state.Pinned), LastReadSeq: new(state.LastReadSeq),
		PinnedItems: new(pinnedItemsOf(state.Dismissed)), Seq: new(state.Seq),
	}
}

func agentMark(session string, state UserAgentState) MarkV2 {
	return MarkV2{
		Kind: "agent", ID: session, ClearedBefore: state.ClearedBefore, ReadThrough: state.ReadThrough,
		UnreadReplies: new(state.UnreadReplies), Pinned: new(state.PinnedAt != nil), PinnedAt: state.PinnedAt,
	}
}

func answerMark(event int64, askID string, answerAt time.Time) MarkV2 {
	return MarkV2{
		Kind: "answer", ID: strconv.FormatInt(event, 10), Agreed: new(false),
		AnswerAt: new(apiform.Timestamp(answerAt)), AskID: &askID,
	}
}

func unagreedMark(answer asks.NamedAnswer) MarkV2 {
	return answerMark(answer.Event, answer.AskID, answer.At)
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

type storedMarks struct{ rows, seen, order string }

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
	"artifact": {
		id: "r.artifact_id", idType: "uuid", columns: "version, read_at",
		from: `from user_document_reads r where r.login = $1
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`,
		seen: func(viewer string) string {
			return `exists (select 1 from artifacts marked where marked.id = r.artifact_id and ` + access.DocumentClause("marked", viewer) + ` offset 0)`
		},
	},
	"thread": {
		id: "thread_id", idType: "uuid", columns: "read_through, dismissed_at, version, muted",
		from: `from user_threads where login = $1 and ` + store.ProjectThreadPartSQL("user_threads"),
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

func cutMarks(marks []MarkV2, limit, offset int) []MarkV2 {
	start := min(offset, len(marks))
	return marks[start:min(start+limit, len(marks))]
}

func (s *Server) marksPage(ctx context.Context, actor model.Actor, kind string, ids, has []string, limit, offset int) ([]MarkV2, int, error) {
	if kind == "answer" {
		return s.answerMarksPage(ctx, actor, ids, limit, offset)
	}
	stored, paged := pagedMarksOf[kind]
	if !paged {
		marks, err := s.marksOf(ctx, actor, kind, ids)
		if len(has) > 0 {
			marks = slices.DeleteFunc(marks, func(mark MarkV2) bool { return !mark.holdsAny(has) })
		}
		return cutMarks(marks, limit, offset), len(marks), err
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
	if slices.Contains(has, "pinned") {
		list += ` and pinned`
	}
	seen := list + ` and ` + stored.seen(fmt.Sprintf("$%d", len(args)+1))
	statement, args := core.HeldStatement(ctx, stored.pageOf(list, stored.id), stored.pageOfSeen(seen), args...)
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
		rows: `select r.comment_id::text, r.dismissed_at from user_agent_comment_thread_dismissed r
		where r.login = $1 and ($2::uuid[] is null or r.comment_id = any($2))`,
		seen:  `exists (select 1 from comments marked where marked.id = r.comment_id and ` + access.ConversationClause("marked", "$3") + ` offset 0)`,
		order: ` order by r.comment_id`,
	},
}

func (s *Server) marksOf(ctx context.Context, actor model.Actor, kind string, ids []string) ([]MarkV2, error) {
	if kind == "agent" {
		var only *string
		if len(ids) == 1 {
			only = &ids[0]
		}
		states, err := s.LoadUserAgentStates(ctx, actor.ID, only)
		if err != nil {
			return nil, err
		}
		named := make(map[string]bool, len(ids))
		for _, id := range ids {
			named[id] = true
		}
		marks := make([]MarkV2, 0, len(states))
		for _, session := range slices.Sorted(maps.Keys(states)) {
			if ids == nil || named[session] {
				marks = append(marks, agentMark(session, states[session]))
			}
		}
		return marks, nil
	}
	stored, ok := storedMarksOf[kind]
	if !ok {
		return nil, fmt.Errorf("no mark has the kind %q", kind)
	}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return uuid.Validate(id) != nil })
	statement, args := core.HeldStatement(ctx, stored.rows+stored.order, stored.rows+" and "+stored.seen+stored.order,
		model.CanonicalLogin(actor.ID), ids)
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

func (s *Server) answerMarksPage(ctx context.Context, actor model.Actor, ids []string, limit, offset int) ([]MarkV2, int, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, 0, err
	}
	var events []int64
	if ids != nil {
		events = answerEventIDs(ids)
	}
	defer core.AuthTimeOf(ctx).Span()()
	agreed, total, err := s.AskReads().AgreedAnswers(ctx, model.CanonicalLogin(actor.ID), viewer, events, asks.Page{Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	marks := make([]MarkV2, len(agreed))
	for index, one := range agreed {
		marks[index] = answerMark(one.Event, one.AskID, one.AnswerAt)
		marks[index].Agreed, marks[index].AgreedAt = new(true), new(apiform.Timestamp(one.At))
		marks[index].Current, marks[index].ThroughToken = &one.Current, one.Token
	}
	return marks, total, nil
}

func answerEventID(id string) (int64, bool) {
	event, err := strconv.ParseInt(id, 10, 64)
	return event, err == nil && event > 0 && strconv.FormatInt(event, 10) == id
}

func answerEventIDs(ids []string) []int64 {
	events := []int64{}
	for _, id := range ids {
		if event, named := answerEventID(id); named {
			events = append(events, event)
		}
	}
	return events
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
	case "artifact":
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
	marks, _, err := s.marksPage(ctx, actor, kind, []string{id}, nil, 1, 0)
	switch {
	case err != nil:
		return MarkV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}
