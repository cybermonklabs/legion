//go:build testhooks

package apitest

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func DecodeAsOfAnswer(t *testing.T, target string, response *httptest.ResponseRecorder) any {
	t.Helper()
	doc, err := DecodeAsOfBody(response.Body.Bytes())
	if err != nil {
		t.Fatalf("GET %s: decode the answer: %v: %s", target, err, AbbreviateAnswer(response.Body.Bytes()))
	}
	return doc
}

func PostsByID(doc any) map[string][]postAt {
	posts := map[string][]postAt{}
	EachPost(doc, "", func(path string, object map[string]any) {
		if id, _ := object["id"].(string); id != "" {
			posts[id] = append(posts[id], postAt{Path: path, Object: object})
		}
	}, func(string, map[string]any, string) {})
	return posts
}

type postAt struct {
	Path   string
	Object map[string]any
}

func NamedAbsent(absent []string, member string) bool {
	return slices.ContainsFunc(absent, func(pointer string) bool { return PointerMatches(pointer, member) })
}

func StringsHolding(doc any, words ...string) []string {
	var held []string
	var walk func(value any, path string)
	walk = func(value any, path string) {
		switch node := value.(type) {
		case map[string]any:
			for key, member := range node {
				walk(member, PointerJoin(path, key))
			}
		case []any:
			for index, element := range node {
				walk(element, PointerJoin(path, fmt.Sprint(index)))
			}
		case string:
			if slices.ContainsFunc(words, func(word string) bool { return strings.Contains(node, word) }) {
				held = append(held, OrRoot(path))
			}
		}
	}
	walk(doc, "")
	return held
}

func AskObjects(doc any) map[string][]postAt {
	found := map[string][]postAt{}
	var walk func(value any, path string)
	walk = func(value any, path string) {
		switch node := value.(type) {
		case map[string]any:
			if id, _ := node["id"].(string); id != "" {
				if _, ask := node["question"]; ask {
					found[id] = append(found[id], postAt{Path: path, Object: node})
				}
			}
			for key, member := range node {
				walk(member, PointerJoin(path, key))
			}
		case []any:
			for index, element := range node {
				walk(element, PointerJoin(path, strconv.Itoa(index)))
			}
		}
	}
	walk(doc, "")
	return found
}

type RowsRead struct {
	Answer    string
	Rows      float64
	Scans     []string
	Temporary float64
}

func RequireNoMoreWork(t *testing.T, targets []string, spare float64, read func(target string) RowsRead, lengthen func()) {
	t.Helper()
	lengthen()
	before := map[string]RowsRead{}
	for _, target := range targets {
		before[target] = read(target)
	}
	lengthen()
	for _, target := range targets {
		after := read(target)
		t.Logf("GET %s as of the cut read %.0f rows, and then %.0f", target, before[target].Rows, after.Rows)
		if after.Rows > before[target].Rows+spare {
			t.Errorf("GET %s as of the cut read %.0f rows, and %.0f once the database had thousands more that it is not built from:\n%s\nbefore:\n%s",
				target, before[target].Rows, after.Rows, strings.Join(after.Scans, "\n"), strings.Join(before[target].Scans, "\n"))
		}
		if after.Answer != before[target].Answer {
			t.Errorf("GET %s as of the cut answered other bytes once the database had rows that it is not built from", target)
		}
	}
}

const DeliveredPosts = `
	with post as (
		select gen_random_uuid() as id, gen_random_uuid() as message_id, g, $4 || case when $5 then '-' || g else '' end as session,
			$3::timestamptz + g * interval '1 millisecond' as at,
			case when $5 then '{"kind":"session","id":"another-author"}'::jsonb else '{"kind":"user","id":"alice"}'::jsonb end as author
		from generate_series(1, $2::int) g
	), commented as (
		insert into comments (id, issue_key, author, body, created_at) select id, $1, author, 'A mention.', at from post
	), mentioned as (
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		select id, 'session:' || session, 1, 'btw', session, 'sent', at from post
	), sent as (
		insert into comments (id, issue_key, author, body, created_at, moved)
		select message_id, $1, author, 'A message.', at, true from post
	), addressed as (
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		select message_id, 'session:' || session, 'btw', session from post
	), attempted as (
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, queues_unknown_session)
		select message_id, 'session:' || session, 1, 'btw', session, 'sent', at, true from post
	), written as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce((select max(seq) from events where issue_key = $1), 0) + row_number() over (order by g, e.n), e.type, author, e.payload, false, at
		from post cross join lateral (values
			(1, 'comment.created', jsonb_build_object('id', id, 'issue_key', $1, 'author', author, 'body', 'A mention.', 'created_at', at)),
			(2, 'comment.delivery', jsonb_build_object('comment_id', id, 'target', 'session:' || session, 'attempt', 1, 'delivery', 'btw',
				'session_id', session, 'state', 'sent')),
			(3, 'message.created', jsonb_build_object('id', message_id, 'issue_key', $1, 'author', author, 'body', 'A message.',
				'target', 'session:' || session, 'created_at', at)),
			(4, 'message.delivery', jsonb_build_object('message_id', message_id, 'target', 'session:' || session, 'attempt', 1, 'delivery', 'btw',
				'session_id', session, 'state', 'sent'))) e(n, type, payload)
		returning id, created_at
	)
	insert into event_delivery_state (id, published_at) select id, created_at from written`

const AskedQuestions = `
	with ask as (
		select gen_random_uuid() as id, g, $3::timestamptz + g * interval '1 millisecond' as at,
			jsonb_build_object('kind', 'session', 'id', $4::text) as author
		from generate_series(1, $2::int) g
	), answered as (
		select id, jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', 'Yes.', 'at', at) as answer from ask where $5
	), opened as (
		insert into asks (id, issue_key, author, question, created_at, state, answer)
		select id, $1, author, 'A question?', at, case when $5 then 'answered' else 'open' end, answer from ask left join answered using (id)
	), written as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce((select max(seq) from events where issue_key = $1), 0) + row_number() over (order by g, e.n), e.type, author,
			jsonb_build_object('id', id, 'issue_key', $1, 'author', author, 'question', 'A question?', 'options', '[]'::jsonb, 'created_at', at) || e.state,
			false, at
		from ask left join answered using (id) cross join lateral (values
			(1, 'ask.opened', jsonb_build_object('state', 'open')),
			(2, 'ask.answered', jsonb_build_object('state', 'answered', 'answer', answer))) e(n, type, state)
		where $5 or e.n = 1
		returning id, created_at
	)
	insert into event_delivery_state (id, published_at) select id, created_at from written`
