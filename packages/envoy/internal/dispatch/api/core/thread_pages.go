package core

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const ThreadActivityTime = "2006-01-02T15:04:05.000000Z"

type ThreadPage struct {
	limit  int
	before *threadPosition
	author string
	Person string `json:"-" dispatch:"private"`
}

type threadPosition struct {
	at time.Time
	id string
}

func (p threadPosition) Activity() string { return p.at.UTC().Format(ThreadActivityTime) }

func (p threadPosition) cursor() string { return p.Activity() + "," + p.id }

func ParseThreadPage(query url.Values, people ...string) (*ThreadPage, error) {
	invalid := func(key string) error {
		return Errorf(apicode.InvalidQuery, "%s must be %s", key, threadPageValues(key, people))
	}
	for _, key := range []string{"order", "limit", "before", "author", "person"} {
		if len(query[key]) > 1 {
			return nil, invalid(key)
		}
	}
	if !query.Has("order") {
		for _, key := range []string{"limit", "before", "author", "person"} {
			if !query.Has(key) {
				continue
			}
			if key == "person" && len(people) == 0 {
				return nil, invalid(key)
			}
			return nil, Errorf(apicode.InvalidQuery, "%s must be absent without order=activity; with it, %s", key, threadPageValues(key, people))
		}
		return nil, nil
	}
	if query.Get("order") != "activity" {
		return nil, invalid("order")
	}
	p := &ThreadPage{limit: contracts.DefaultThreadPageLimit, author: query.Get("author"), Person: query.Get("person")}
	if limit, present, valid := ParseQueryInt(query, "limit", 1, contracts.MaxThreadPageLimit); present {
		if !valid {
			return nil, invalid("limit")
		}
		p.limit = limit
	}
	if query.Has("before") {
		before := query.Get("before")
		at, id, _ := strings.Cut(before, ",")
		stamp, timeErr := time.Parse(ThreadActivityTime, at)
		parsed, idErr := uuid.Parse(id)
		pos := threadPosition{at: stamp, id: parsed.String()}
		if timeErr != nil || idErr != nil || pos.cursor() != before {
			return nil, invalid("before")
		}
		p.before = &pos
	}
	if query.Has("author") && p.author == "" {
		return nil, invalid("author")
	}
	if query.Has("person") && !slices.Contains(people, p.Person) {
		return nil, invalid("person")
	}
	return p, nil
}

var threadPageFixedValues = map[string]string{
	"order":  "activity",
	"limit":  fmt.Sprintf("one integer from 1 to %d", contracts.MaxThreadPageLimit),
	"before": "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID",
	"author": "one non-empty login or session ID",
}

func threadPageValues(key string, people []string) string {
	if key != "person" {
		return threadPageFixedValues[key]
	}
	if len(people) == 0 {
		return "absent (this route does not take a person filter)"
	}
	return "one value: " + strings.Join(people, " or ")
}

const SelectThreadPage = `
 select id::text, last_activity_at, count(*) over ()
 from threads
 where $3::timestamptz is null or (last_activity_at, id) < ($3, $4::uuid)
 order by last_activity_at desc, id desc
 limit $5`

func (p ThreadPage) Args(key string) []any {
	var at, id any
	if p.before != nil {
		at, id = p.before.at, p.before.id
	}
	return []any{key, p.author, at, id, p.limit}
}

func (p ThreadPage) commentArgs(key, artifact string) []any {
	return append(p.Args(key), artifact, p.Person)
}

type selectedThreads struct {
	Positions []threadPosition `json:"-" dispatch:"private"`
	Before    *string          `json:"-" dispatch:"private"`
	Remaining int              `json:"-" dispatch:"private"`
}

func (s selectedThreads) Ids() []string {
	ids := make([]string, len(s.Positions))
	for i, pos := range s.Positions {
		ids[i] = pos.id
	}
	return ids
}

func SelectThreads(ctx context.Context, q Queryer, statement string, args ...any) (selectedThreads, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return selectedThreads{}, err
	}
	defer rows.Close()
	var result selectedThreads
	var total int
	for rows.Next() {
		var pos threadPosition
		if err := rows.Scan(&pos.id, &pos.at, &total); err != nil {
			return selectedThreads{}, err
		}
		result.Positions = append(result.Positions, pos)
	}
	if err := rows.Err(); err != nil {
		return selectedThreads{}, err
	}
	result.Remaining = total - len(result.Positions)
	if result.Remaining > 0 {
		result.Before = new(result.Positions[len(result.Positions)-1].cursor())
	}
	return result, nil
}

func ThreadAuthorMatches(actor string) string {
	return fmt.Sprintf(`(case %[1]s->>'kind'
  when 'user' then user_threads_login(%[1]s->>'id') = user_threads_login($2)
  when 'session' then %[1]s->>'id' = $2
  else false end)`, actor)
}

type commentThreadRow struct {
	CommentRead    `dispatch:"private"`
	LastActivityAt string `json:"last_activity_at"`
}

type CommentThreadPage struct {
	Threads   []commentThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

var commentThreadsWith = `
 with threads as (
  select coalesce(reply_to, id) as id, max(created_at) as last_activity_at
  from comments
  where issue_key = $1 and ask_id is null
  group by coalesce(reply_to, id)
  having bool_or(reply_to is null)
   and ($2 = '' or bool_or(` + ThreadAuthorMatches("author") + `))
   and ($6 = '' or bool_or(reply_to is null and anchor->>'artifact_id' = $6))
   and ($7 = '' or bool_or(author->>'kind' = 'user' or
    (reply_to is null and anchor is not null) or replies_to_quote is not null))
 )`

// Historical replies can point to other replies. Walk only the descendants
// of this artifact page's selected roots, without changing unscoped pages.
const scopedCommentThreadRows = `
 with recursive thread_ids as (
  select id from comments where id = any($1::uuid[]) and issue_key = $2 and ask_id is null
  union all
  select c.id from comments c join thread_ids parent on c.reply_to = parent.id
  where c.issue_key = $2 and c.ask_id is null
 )
 select ` + inboxsql.CommentColumns + `
 from comments where id in (select id from thread_ids) order by created_at, id`

var commentThreadPageQuery = commentThreadsWith + SelectThreadPage

func (s *Server) readCommentThreadPage(ctx context.Context, who model.Actor, key, artifact string, page ThreadPage, trees bool) (CommentThreadPage, error) {
	answer, _, err := PrepareDisplayResponse(ctx, func(ctx context.Context, _ pmdoc.Schema) (CommentThreadPage, error) {
		return s.readCommentThreadPageUnder(ctx, who, key, artifact, page, trees)
	})
	return answer, err
}

func (s *Server) readCommentThreadPageUnder(ctx context.Context, who model.Actor, key, artifact string, page ThreadPage, trees bool) (CommentThreadPage, error) {
	pool := s.Deps.Store.Pool
	selected, err := SelectThreads(ctx, pool, commentThreadPageQuery, page.commentArgs(key, artifact)...)
	if err != nil {
		return CommentThreadPage{}, err
	}
	result := CommentThreadPage{Threads: make([]commentThreadRow, len(selected.Positions)), Before: selected.Before, Remaining: selected.Remaining}
	if len(selected.Positions) == 0 {
		return result, nil
	}
	statement := `select ` + inboxsql.CommentColumns + `
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`
	if artifact != "" {
		statement = scopedCommentThreadRows
	}
	rows, err := pool.Query(ctx, statement, selected.Ids(), key)
	if err != nil {
		return CommentThreadPage{}, err
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return ScanComment(row) })
	if err != nil {
		return CommentThreadPage{}, err
	}
	comments, err = s.hydrateCommentReads(ctx, pool, EveryReader, who, comments)
	if err != nil {
		return CommentThreadPage{}, err
	}
	indexes := make(map[string]int, len(selected.Positions))
	for i, pos := range selected.Positions {
		indexes[pos.id] = i
		result.Threads[i] = commentThreadRow{CommentRead: CommentRead{Replies: []ShapedComment{}}, LastActivityAt: pos.Activity()}
	}
	parents := make(map[string]string)
	if artifact != "" {
		for _, comment := range comments {
			if comment.ReplyTo != nil {
				parents[comment.ID] = *comment.ReplyTo
			}
		}
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := ShapedComments(comments, reader)
	reader.Resolve()
	for _, read := range reads {
		if read.ReplyTo == nil {
			result.Threads[indexes[read.ID]].Comment = read
		} else {
			index, ok := indexes[*read.ReplyTo]
			if !ok {
				ancestor := *read.ReplyTo
				for ancestor != "" && !ok {
					ancestor = parents[ancestor]
					index, ok = indexes[ancestor]
				}
				if !ok {
					continue
				}
			}
			indexes[read.ID] = index
			thread := &result.Threads[index]
			thread.Replies = append(thread.Replies, read)
		}
	}
	return result, nil
}
