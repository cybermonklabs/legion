package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	answerPostAsk     = "ask"
	answerPostComment = "comment"
	answerPostMessage = "message"
)

// answerFactsQuery reads what the present rows say of why each item reached the session $1: the asks $2, the comments $3
// and the messages $4. told is what everybody reads who reads the item: that it or its thread names the session, or that
// the route of its issue does.
const answerFactsQuery = `
	with items as (
		select '` + answerPostAsk + `' as kind, a.id, a.id as ask_id, a.author as answers, a.issue_key, a.artifact_id, false as told
		from asks a where a.id = any(($2::text[])::uuid[])
		union all
		select '` + answerPostComment + `', c.id, c.ask_id, asked.author, c.issue_key, c.artifact_id,
			exists (select from comment_deliveries d where d.comment_id = c.id and d.session_id = $1::text)
		from comments c left join asks asked on asked.id = c.ask_id
		where c.id = any(($3::text[])::uuid[])
		union all
		select '` + answerPostMessage + `', m.id, null, answered.author, m.issue_key, null,
			m.target is not null or exists (
				with recursive above as (
					select p.in_reply_to, p.target from messages p where p.id = m.in_reply_to
					union
					select p.in_reply_to, p.target from above a join messages p on p.id = a.in_reply_to
				)
				select from above where above.target = 'session:' || $1::text)
		from messages m left join messages answered on answered.id = m.in_reply_to
		where m.id = any(($4::text[])::uuid[])
	)
	select x.kind, x.id::text, x.ask_id::text, x.answers, x.told or coalesce(i.route = 'session:' || $1::text, false), i.claimed_by,
		exists (select from issue_role_session_holders h where h.issue_key = i.key and h.session = $1::text),
		exists (select from ask_followers f where f.ask_id = x.ask_id and f.session_id = $1::text),
		(select jsonb_agg(c.author) from comments c
			where c.ask_id = x.ask_id and c.author->>'kind' = 'session' and c.author->>'id' = $1::text)
	from items x
	left join artifacts ar on ar.id = x.artifact_id
	left join issues i on i.key = coalesce(x.issue_key, ar.issue_key)
`

type answerFacts struct {
	Kind, ID   string
	Ask        *string
	Answers    *model.Actor
	Told       bool
	ClaimedBy  *model.Actor
	HoldsARole bool
	Follows    bool
	Comments   []model.Actor
}

// answerMomentsQuery reads, for the items of answerFactsQuery, each event of a person's words that could have delivered
// them, with the route and the claim that their issue had then.
var answerMomentsQuery = `
	select case said.type
			when 'comment.created' then '` + answerPostComment + `'
			when 'message.created' then '` + answerPostMessage + `'
			when 'message.answered' then '` + answerPostMessage + `'
			else '` + answerPostAsk + `' end,
		said.payload->>'id', said.id, said.created_at,
		coalesce(said.payload->'named_targets' ? ('session:' || $1::text), false)
			or coalesce(held.route = 'session:' || $1::text, false),
		held.claimant
	from (
		select e.id, e.type, e.created_at, e.payload, e.issue_key, e.artifact_id
		from events e
		where e.id = any(array(
			select found.id from public.dispatch_ask_state_event_keys($2::text[]) found
			union all
			select found.id from public.dispatch_comment_created_event_keys($3::text[]) found
			union all
			select found.id from public.dispatch_message_state_event_keys($4::text[]) found))
		offset 0
	) said
	left join artifacts ar on ar.id = said.artifact_id
	cross join lateral (select coalesce(said.issue_key, ar.issue_key) as key offset 0) x
	cross join lateral (` + asof.IssueReachAt("x", "said.created_at") + `) held
	where said.type in ` + model.PersonWordsEventTypesSQL

type answerMoment struct {
	Kind, ID  string
	Event     int64
	At        time.Time
	Told      bool
	ClaimedBy *model.Actor
}

// answerItem is an item that reached a session. owning are the entries by which the question or the message that it
// answers is the session's own, and reasons the other entries that the item can have reached the session for, until weigh
// has judged them.
type answerItem struct {
	ref                      model.SessionAnswerRef
	kind, ask                string
	follows                  bool
	owning, reasons          []agentReason
	owned, explained, hidden bool
}

// answerTies judges the items that reached session for viewer, and is nil where viewer reads them all as they are. An
// item is unexplained where an entry of the session's own that viewer does not see it to have written is a reason for the
// delivery, and nothing that viewer sees is one, neither now nor at the event that delivered the item.
func answerTies(viewer model.Viewer, session string) sessionanswers.Judge {
	if access.SeesEveryRow(viewer) || viewer.Session == session {
		return nil
	}
	return func(ctx context.Context, q store.Queryer, refs []model.SessionAnswerRef) (map[model.SessionAnswerRef]sessionanswers.Tie, error) {
		ctx = withHeldViewer(asof.WithoutCut(ctx), viewer)
		if every, err := seesEveryWriter(ctx, q); err != nil || every {
			return nil, err
		}
		items := answerItemsOf(refs)
		if err := readPresentReasons(ctx, q, viewer, session, items); err != nil {
			return nil, err
		}
		follows, err := readFollowReasons(ctx, q, session, items)
		if err != nil {
			return nil, err
		}
		if err := readPastReasons(ctx, q, session, items, follows); err != nil {
			return nil, err
		}
		ties := make(map[model.SessionAnswerRef]sessionanswers.Tie, len(items))
		for _, item := range items {
			ties[item.ref] = sessionanswers.Tie{Unexplained: item.hidden && !item.explained, Disowned: !item.owned}
		}
		return ties, nil
	}
}

// answerItemsOf leaves out an id that is no uuid, which an event's payload can name and no row has.
func answerItemsOf(refs []model.SessionAnswerRef) []*answerItem {
	items := make([]*answerItem, 0, len(refs))
	for _, ref := range refs {
		if uuid.Validate(ref.ID) != nil {
			continue
		}
		item := &answerItem{ref: ref}
		switch ref.Kind {
		case model.SessionAnswerKindComment:
			item.kind = answerPostComment
		case model.SessionAnswerKindMessage:
			item.kind = answerPostMessage
		default:
			item.kind, item.ask = answerPostAsk, ref.ID
		}
		items = append(items, item)
	}
	return items
}

func readPresentReasons(ctx context.Context, q store.Queryer, viewer model.Viewer, session string, items []*answerItem) error {
	facts, err := queryAnswerItems[answerFacts](ctx, q, answerFactsQuery, session, items)
	if err != nil {
		return fmt.Errorf("read what explains the items of a session now: %w", err)
	}
	holds := func(string) bool { return false }
	if slices.ContainsFunc(facts, func(fact answerFacts) bool { return fact.HoldsARole }) {
		if holds, err = shownSessionsTo(ctx, q, viewer, []string{session}); err != nil {
			return err
		}
	}
	posts := itemsByPost(items)
	for _, fact := range facts {
		for _, item := range posts[answerPost{fact.Kind, fact.ID}] {
			if fact.Ask != nil {
				item.ask = *fact.Ask
			}
			item.follows = fact.Follows
			item.explained = fact.Told || fact.HoldsARole && holds(session)
			item.owning = entriesOf(session, fact.Answers)
			item.reasons = entriesOf(session, fact.ClaimedBy)
			for _, author := range fact.Comments {
				item.reasons = append(item.reasons, agentReason{By: author})
			}
		}
	}
	return weigh(ctx, q, session, items)
}

// readFollowReasons weighs the follows of today, which only the event log says who made: of an item that is not explained
// yet, and of a question that the session follows and that viewer does not know to be its own. It gives the entries that
// it read, by the ask's id and the session's.
func readFollowReasons(ctx context.Context, q store.Queryer, session string, items []*answerItem) (map[string]map[string][]asks.FollowEntry, error) {
	var asked, comments []string
	for _, item := range items {
		if item.ask != "" && (!item.explained || item.follows && !item.owned) {
			asked = append(asked, item.ask)
		}
		if item.kind == answerPostComment && !item.explained {
			comments = append(comments, item.ref.ID)
		}
	}
	var follows map[string]map[string][]asks.FollowEntry
	var threads map[string]map[string][]agentReason
	var err error
	if len(asked) != 0 {
		if follows, err = asks.FollowEntries(ctx, q, asked); err != nil {
			return nil, err
		}
	}
	if len(comments) != 0 {
		if threads, err = threadFollowReasons(ctx, q, comments, nil); err != nil {
			return nil, err
		}
	}
	for _, item := range items {
		item.owning = followReasonsAt(follows[item.ask][session], math.MaxInt64)
		item.reasons = threads[item.ref.ID][session]
	}
	return follows, weigh(ctx, q, session, items)
}

// readPastReasons weighs what stood at the event that delivered each item, for the items that nothing explains now.
func readPastReasons(ctx context.Context, q store.Queryer, session string, items []*answerItem, follows map[string]map[string][]asks.FollowEntry) error {
	var open []*answerItem
	for _, item := range items {
		if !item.explained {
			open = append(open, item)
		}
	}
	if len(open) == 0 {
		return nil
	}
	moments, err := queryAnswerItems[answerMoment](ctx, q, answerMomentsQuery, session, open)
	if err != nil {
		return fmt.Errorf("read what explained the items of a session when they reached it: %w", err)
	}
	var comments []string
	var at []time.Time
	for _, moment := range moments {
		if moment.Kind == answerPostComment {
			comments, at = append(comments, moment.ID), append(at, moment.At)
		}
	}
	var threads map[string]map[string][]agentReason
	if len(comments) != 0 {
		if threads, err = threadFollowReasons(ctx, q, comments, at); err != nil {
			return err
		}
	}
	posts := itemsByPost(open)
	for _, moment := range moments {
		for _, item := range posts[answerPost{moment.Kind, moment.ID}] {
			item.explained = item.explained || moment.Told
			item.reasons = append(item.reasons, entriesOf(session, moment.ClaimedBy)...)
			item.reasons = append(item.reasons, followReasonsAt(follows[item.ask][session], moment.Event)...)
			item.reasons = append(item.reasons, threads[item.ref.ID][session]...)
		}
	}
	return weigh(ctx, q, session, open)
}

// weigh judges the entries of each item for ctx's reader and takes them off it.
func weigh(ctx context.Context, q store.Queryer, session string, items []*answerItem) error {
	namings := make([]agentNaming, 0, 2*len(items))
	for _, item := range items {
		namings = append(namings, agentNaming{Agent: session, Reasons: item.owning}, agentNaming{Agent: session, Reasons: item.reasons})
	}
	shown, err := shownReasons(ctx, q, namings)
	if err != nil {
		return err
	}
	for index, item := range items {
		owning, reasons := len(shown[2*index]), len(shown[2*index+1])
		item.owned = item.owned || owning != 0
		item.explained = item.explained || owning+reasons != 0
		item.hidden = item.hidden || owning+reasons < len(item.owning)+len(item.reasons)
		item.owning, item.reasons = nil, nil
	}
	return nil
}

func queryAnswerItems[Row any](ctx context.Context, q store.Queryer, statement, session string, items []*answerItem) ([]Row, error) {
	rows, err := q.Query(ctx, statement, session,
		idsOfPosts(items, answerPostAsk), idsOfPosts(items, answerPostComment), idsOfPosts(items, answerPostMessage))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Row])
}

type answerPost struct{ kind, id string }

func itemsByPost(items []*answerItem) map[answerPost][]*answerItem {
	posts := make(map[answerPost][]*answerItem, len(items))
	for _, item := range items {
		post := answerPost{item.kind, item.ref.ID}
		posts[post] = append(posts[post], item)
	}
	return posts
}

func idsOfPosts(items []*answerItem, kind string) []string {
	ids := []string{}
	for _, item := range items {
		if item.kind == kind {
			ids = append(ids, item.ref.ID)
		}
	}
	return ids
}

func entriesOf(session string, writer *model.Actor) []agentReason {
	if writer == nil || !agentsOwn(*writer, session) {
		return nil
	}
	return []agentReason{{By: *writer}}
}
