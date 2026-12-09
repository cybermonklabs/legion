package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A read of one thread - GET /api/v1/comments/{id}, GET /api/v1/messages/{id} and GET
// /api/v1/asks/{id} - answers every reply of the thread. Under ?replies_limit= it answers a page
// of them instead (dispatch://INFRA-6935, S10), as root R40 pages a node's comments: the newest
// replies up to the limit, how many stand before them, the position the next page reads from,
// and the author of each parent a shown reply answers that the page does not show (content
// REC-8's "in reply to"). Threads' opened record reads its replies so, 200 at a time
// (contracts.MaxReplyPageLimit), and reads the earlier ones only when the reader asks for them.
// A read without the parameters answers byte for byte what it answered before them (root R33).

// asOfReplyWindowAtACut is what each of the three reads of one thread says at a cut of its
// reply window (replyWindowOf).
const asOfReplyWindowAtACut = "At a cut, from as_of or from a token, replies_limit and replies_before are 400 " + contracts.DispatchAsOfNotServed + ", because a page of a thread's replies is answered at the present only."

// replyWindow is the page of a thread's replies a read of one thread answers under
// ?replies_limit= (parseReplyWindow): at most limit replies, the newest of those that stand
// before before, the position of the oldest reply the last page held, or the newest of all
// where before is nil.
type replyWindow struct {
	limit  int
	before *threadPosition
}

// replyWindowAnswer is what a read of one thread answers beside its replies under
// ?replies_limit=, and what no other read carries: RepliesRemaining, how many replies stand
// before the ones it holds; RepliesBefore, the position of the oldest reply it holds, in the form
// ?replies_before= takes, where any stand before it, and absent where none does; and
// ReplyParents, the author of each reply's parent that the answer does not hold, by the parent's
// id, where any reply it holds answers one (absent where none does). Authors names every actor
// of the thread in first-entry order, including entries outside this window. ThreadWriters
// names the people whose writes establish a personal read mark, excluding a resolution alone.
// Each member is optional, so an unwindowed read answers none of them.
type replyWindowAnswer struct {
	Authors          []model.Actor          `json:"authors,omitempty"`
	RepliesBefore    *string                `json:"replies_before,omitempty"`
	RepliesRemaining *int                   `json:"replies_remaining,omitempty"`
	ReplyParents     map[string]model.Actor `json:"reply_parents,omitempty"`
	ThreadWriters    *[]model.Actor         `json:"thread_writers,omitempty"`
}

// replyEntry is one reply of a thread as a read under ?replies_limit= cuts its page from it,
// before it reads any reply whole: its id, the id of the entry it answers ("" where it answers
// the thread's first entry alone), who wrote it, and when.
type replyEntry struct {
	id     string
	parent string
	author model.Actor
	at     time.Time
}

// parseReplyWindow reads ?replies_limit= and ?replies_before= of a read of one thread. Without
// replies_limit it answers nil, and the read answers every reply as it always did. replies_limit
// is one integer from 1 to contracts.MaxReplyPageLimit; replies_before is one position this API
// wrote (parseThreadPosition), the replies_before an earlier page answered, and it is refused
// without replies_limit, so no read silently answers every reply to a caller that asked for a
// page. Each refusal is 400 INVALID_QUERY, naming the parameter and the values it takes.
func parseReplyWindow(query url.Values) (*replyWindow, error) {
	const beforeValues = "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID"
	if !query.Has("replies_limit") {
		if query.Has("replies_before") {
			return nil, errorf(apicode.InvalidQuery, "replies_before must be absent without replies_limit; with it, %s", beforeValues)
		}
		return nil, nil
	}
	limit, _, valid := parseQueryInt(query, "replies_limit", 1, contracts.MaxReplyPageLimit)
	if !valid {
		return nil, errorf(apicode.InvalidQuery, "replies_limit must be one integer from 1 to %d", contracts.MaxReplyPageLimit)
	}
	window := &replyWindow{limit: limit}
	if query.Has("replies_before") {
		pos, valid := parseThreadPosition(query.Get("replies_before"))
		if len(query["replies_before"]) > 1 || !valid {
			return nil, errorf(apicode.InvalidQuery, "replies_before must be %s", beforeValues)
		}
		window.before = &pos
	}
	return window, nil
}

// replyWindowOf is the reply window a read of one thread names (parseReplyWindow), refused at a
// cut with 400 AS_OF_NOT_SERVED (refuseParameterAtCut): a page of a thread's replies is answered
// at the present only, as a page of an issue's threads is. ok is false once it has written the
// refusal.
func (s *server) replyWindowOf(w http.ResponseWriter, r *http.Request) (*replyWindow, bool) {
	const reason = "a page of a thread's replies is answered at the present only, so a read at a past time answers every reply"
	if refuseParameterAtCut(w, r, "replies_limit", reason) || refuseParameterAtCut(w, r, "replies_before", reason) {
		return nil, false
	}
	window, err := parseReplyWindow(r.URL.Query())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	return window, true
}

// cut is the window's page of entries, every reply of a thread oldest first by its time and then
// its id, as the statements order them: the ids of the replies it holds, oldest first, and what
// the read answers of them (replyWindowAnswer). A parent named in ReplyParents is a reply of the
// thread itself; the thread's first entry, which every read holds, is named by none.
func (w replyWindow) cut(entries []replyEntry) ([]string, replyWindowAnswer) {
	end := len(entries)
	if w.before != nil {
		end, _ = slices.BinarySearchFunc(entries, *w.before, func(entry replyEntry, pos threadPosition) int {
			if order := entry.at.Compare(pos.at); order != 0 {
				return order
			}
			return strings.Compare(entry.id, pos.id)
		})
	}
	start := max(0, end-w.limit)
	kept := entries[start:end]
	answer := replyWindowAnswer{RepliesRemaining: new(start)}
	if start > 0 {
		answer.RepliesBefore = new(threadPosition{at: kept[0].at, id: kept[0].id}.cursor())
	}
	ids := make([]string, len(kept))
	held := make(map[string]bool, len(kept))
	for index, entry := range kept {
		ids[index] = entry.id
		held[entry.id] = true
	}
	var authors map[string]model.Actor
	for _, entry := range kept {
		if entry.parent == "" || held[entry.parent] {
			continue
		}
		if authors == nil {
			authors = make(map[string]model.Actor, len(entries))
			for _, reply := range entries {
				authors[reply.id] = model.Actor{Kind: reply.author.Kind, ID: reply.author.ID}
			}
		}
		if author, ofThread := authors[entry.parent]; ofThread {
			if answer.ReplyParents == nil {
				answer.ReplyParents = make(map[string]model.Actor)
			}
			answer.ReplyParents[entry.parent] = author
		}
	}
	return ids, answer
}

// readReplyEntries reads the rows of a light walk of a thread's replies - each reply's id, the
// id of the entry it answers or null, its author and its time, oldest first - into its entries.
func readReplyEntries(ctx context.Context, q queryer, statement, seed string) ([]replyEntry, error) {
	rows, err := q.Query(ctx, statement, seed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (replyEntry, error) {
		var entry replyEntry
		var parent *string
		var author []byte
		if err := row.Scan(&entry.id, &parent, &author, &entry.at); err != nil {
			return replyEntry{}, err
		}
		if parent != nil {
			entry.parent = *parent
		}
		if err := json.Unmarshal(author, &entry.author); err != nil {
			return replyEntry{}, fmt.Errorf("decode reply author: %w", err)
		}
		return entry, nil
	})
}

// replyChainEntriesQuery is replyChainQuery's walk, %s its seed column, light: each reply's id,
// the comment it answers, its author and its time, oldest first, the entries a comment's or an
// ask's read under ?replies_limit= cuts its page from (readReplyWindow).
const replyChainEntriesQuery = `
		with recursive replies as (
			select c.id, c.reply_to, c.answers, c.author, c.created_at
			from comments c where c.%s = $1
			union
			select c.id, c.reply_to, c.answers, c.author, c.created_at
			from comments c join replies r on c.reply_to = r.id
		)
		select id::text, answers::text, author, created_at
		from replies
		order by created_at, id`

// focusedReplyChainEntriesQuery is focusedReplyChainQuery's walk, light as
// replyChainEntriesQuery is: the read of a comment that is itself a reply.
const focusedReplyChainEntriesQuery = `
		with recursive replies as (
			select c.id, c.reply_to, c.answers, c.author, c.created_at
			from comments c where c.answers = $1 or c.reply_to = $1
			union
			select c.id, c.reply_to, c.answers, c.author, c.created_at
			from comments c join replies r on c.answers = r.id or c.reply_to = r.id
		)
		select id::text, answers::text, author, created_at
		from replies
		order by created_at, id`

// replyWindowAuthors applies S9's author rule to the already-read light entries. A resolution
// is a participant entry, but never by itself establishes a personal read mark.
func replyWindowAuthors(replies []replyEntry, resolution *threadEntry, first ...threadEntry) ([]model.Actor, []model.Actor) {
	entries := make([]threadEntry, 0, len(first)+len(replies)+1)
	type firstWrite struct {
		at    time.Time
		order int
	}
	written := make(map[string]firstWrite)
	add := func(entry threadEntry, writer bool) {
		if writer && entry.author.Kind == "user" {
			prior, held := written[entry.author.ID]
			if !held || entry.at.Before(prior.at) {
				written[entry.author.ID] = firstWrite{at: entry.at, order: len(entries)}
			}
		}
		entries = append(entries, entry)
	}
	for _, entry := range first {
		add(entry, true)
	}
	if resolution != nil {
		add(*resolution, false)
	}
	for _, reply := range replies {
		add(threadEntry{author: reply.author, at: reply.at}, true)
	}
	summaries, _ := summarizeThreadRows(entries)
	authors := summaries[""].Authors
	writers := make([]model.Actor, 0, len(written))
	for _, author := range authors {
		if _, held := written[author.ID]; author.Kind == "user" && held {
			writers = append(writers, author)
		}
	}
	slices.SortStableFunc(writers, func(one, two model.Actor) int {
		a, b := written[one.ID], written[two.ID]
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return a.order - b.order
	})
	return authors, writers
}

// readReplyWindow is the window's page of the replies a light walk (entriesQuery, seeded by
// seed) reaches, read whole and with their side tables for who (readCommentsByID), as
// readReplyChain reads a whole chain, and what the read answers of the page; no reply outside the
// page is read whole, and a page of no reply reads none.
func (s *server) readReplyWindow(ctx context.Context, q queryer, who model.Actor, entriesQuery, seed string, window replyWindow, resolution *threadEntry, first ...threadEntry) ([]model.Comment, replyWindowAnswer, error) {
	entries, err := readReplyEntries(ctx, q, entriesQuery, seed)
	if err != nil {
		return nil, replyWindowAnswer{}, err
	}
	ids, answer := window.cut(entries)
	authors, writers := replyWindowAuthors(entries, resolution, first...)
	answer.Authors, answer.ThreadWriters = authors, &writers
	replies := []model.Comment{}
	if len(ids) > 0 {
		if replies, err = s.readCommentsByID(ctx, q, who, ids); err != nil {
			return nil, replyWindowAnswer{}, err
		}
	}
	return replies, answer, nil
}

// messageReplyEntriesQuery is every message under the root $1 at any depth, light: each one's
// id, the message it answers, its author and its time, oldest first, the entries a message
// thread's read under ?replies_limit= cuts its page from (readMessageWindow).
const messageReplyEntriesQuery = `
		with recursive replies as (
			select id, in_reply_to, author, created_at
			from messages where in_reply_to = $1
			union all
			select m.id, m.in_reply_to, m.author, m.created_at
			from messages m join replies r on m.in_reply_to = r.id
		)
		select id::text, in_reply_to::text, author, created_at
		from replies
		order by created_at, id`

// readMessageWindow is the conversation rootID begins under window: the root with its
// deliveries, the window's page of its replies, read whole and shaped as hydrateMessageThreads
// shapes a whole thread, and what the read answers of the page, read for who; and every reply
// of the conversation, light, from which the read's rule of who may read a direct conversation
// reads the sessions that replied in it (readableThreadAs).
func (s *server) readMessageWindow(ctx context.Context, who model.Actor, rootID string, trees bool, window replyWindow) (messageRead, []replyEntry, error) {
	pool := s.deps.Store.Pool
	root, err := s.loadMessage(ctx, pool, "", rootID)
	if err != nil {
		return messageRead{}, nil, err
	}
	entries, err := readReplyEntries(ctx, pool, messageReplyEntriesQuery, root.ID)
	if err != nil {
		return messageRead{}, nil, err
	}
	ids, answer := window.cut(entries)
	replies, err := s.loadMessagesByID(ctx, pool, ids)
	if err != nil {
		return messageRead{}, nil, err
	}
	chains := map[string][]model.Message{root.ID: replies}
	deliveries, err := s.hydrateMessageThreadParts(ctx, who, []model.Message{root}, []string{root.ID}, chains)
	if err != nil {
		return messageRead{}, nil, err
	}
	read := s.shapeMessageThreads(ctx, []model.Message{root}, deliveries, chains, trees)[0]
	read.replyWindowAnswer = answer
	authors, writers := replyWindowAuthors(entries, nil, threadEntry{author: root.Author, at: root.CreatedAt})
	read.Authors, read.ThreadWriters = authors, &writers
	return read, entries, nil
}

// repliedAs reports whether session wrote one of entries, a conversation's replies.
func repliedAs(entries []replyEntry, session string) bool {
	return slices.ContainsFunc(entries, func(entry replyEntry) bool {
		return entry.author.Kind == "session" && entry.author.ID == session
	})
}
