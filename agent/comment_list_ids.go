package conversations

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// commentListing is which comments a list has: the conditions on the rows that its statements name listed, over the tables of with.
// Where threads is set, these are first comments of threads, and replies is the condition of the rows named reply that the reader may
// know of. unread is the condition of a row that holds something new, and empty in a list that does not say it. sender is the person
// who is told the request keys of what they sent, and nil in a list that tells none.
type commentListing struct {
	with, where     []string
	replies, unread string
	threads         bool
	sender          *model.Actor
	arguments       []any
}

func (listing *commentListing) argument(value any) string {
	listing.arguments = append(listing.arguments, value)
	return fmt.Sprintf("$%d", len(listing.arguments))
}

func (listing *commentListing) keep(condition string) {
	listing.where = append(listing.where, condition)
}

func (listing *commentListing) ofIssue(in *comments.ListInput) {
	issue := listing.argument(in.Issue)
	listing.keep("listed.issue_key = " + issue)
	if in.Ask == "none" {
		listing.keep("listed.ask_id is null")
	}
	if in.Among != "" {
		view, daemon := listing.argument(map[string]string{"people": "in", "agents": "none"}[in.Among]), listing.argument(core.LegionDaemonSessionOf(in.Issue))
		listing.keep(`listed.id in (select coalesce(reply_to, id) from comments where issue_key = ` + issue + `
			group by coalesce(reply_to, id) having ` + conversationkit.ThreadInView(view, daemon) + `)`)
	}
}

func (listing *commentListing) onTheTextOf(issue, document string) {
	listing.keep("listed.issue_key = " + listing.argument(issue) + " and listed.anchor->>'artifact_id' = " + listing.argument(document))
}

func (listing *commentListing) ofDocument(document string) {
	listing.keep("listed.artifact_id = " + listing.argument(document) + "::uuid")
}

func (listing *commentListing) byID(who model.Actor, viewer model.Viewer, ids []string) {
	readable := listing.readable(who, viewer)
	listing.keep("listed.id = any(" + listing.argument(ids) + "::uuid[]) and " + readable("listed"))
	listing.replies = " and " + readable("reply")
}

// withAgent gives the listing the conversations with the agent that in names, as who sees them. It is the first of a listing's
// conditions, since agentCommentRoots names its arguments by their numbers.
func (listing *commentListing) withAgent(who model.Actor, viewer model.Viewer, in *comments.ListInput) {
	listing.sender = &who
	listing.arguments = []any{model.CanonicalLogin(who.ID), who.ID, in.Agent, access.VisibilityArgument(viewer)}
	listing.with = []string{strings.TrimPrefix(strings.TrimSpace(agentCommentRoots), "with ")}
	listing.keep("listed.id in (select id from roots)")
	listing.unread = "listed.id in (select root_id from unread_roots)"
	if in.Unread {
		listing.keep(listing.unread)
	}
}

func (listing *commentListing) readable(who model.Actor, viewer model.Viewer) func(post string) string {
	person, session := refs.DirectPostReader(who)
	sight, holdsPerson, proved := listing.argument(access.VisibilityArgument(viewer)), listing.argument(person), listing.argument(session)
	return func(post string) string {
		return `(` + access.EveryRowSeen(sight) + ` or ` + access.PostClause(post, sight) + `) and ` + refs.DirectPostPartySQL(post, holdsPerson, proved)
	}
}

// firstAlone leaves the first comments of threads in the listing.
func (listing *commentListing) firstAlone() {
	listing.threads = true
	listing.keep("listed.reply_to is null")
}

// wholeThreads gives the listing each comment of the threads whose first comment meets its conditions.
func (listing *commentListing) wholeThreads() {
	listing.with = append(listing.with, `thread as (
		select listed.id from comments listed where `+strings.Join(listing.where, " and ")+` and listed.reply_to is null
		union
		select reply.id from thread join comments reply on reply.reply_to = thread.id
	)`)
	listing.where = []string{"listed.id in (select id from thread)"}
}

// listedComment is one row of a page. active is zero where the list is not of threads, and unread is nil where the list does not say it.
type listedComment struct {
	id     string
	place  keyset.Place
	active time.Time
	unread *bool
}

func placeOfListed(row listedComment) keyset.Place { return row.place }

// read gives the comments behind the place of page, in its order and one more than it holds, and how many the list has.
func (listing commentListing) read(ctx context.Context, q core.Queryer, page resource.PlacePage) (listed []listedComment, total int, err error) {
	with, from, where := "", ` from comments listed`, ` where `+strings.Join(listing.where, " and ")
	if len(listing.with) > 0 {
		with = `with recursive ` + strings.Join(listing.with, ", ") + ` `
	}
	var reads pgx.Batch
	reads.Queue(with+`select count(*)`+from+where, listing.arguments...).QueryRow(func(row pgx.Row) error { return row.Scan(&total) })
	if page.Limit > 0 {
		active, unread := `null::timestamptz`, `null::boolean`
		if listing.threads {
			from += ` cross join lateral (select greatest(listed.created_at, max(reply.created_at)) as at
				from comments reply where reply.reply_to = listed.id` + listing.replies + `) activity`
			active = `activity.at`
			if listing.unread != "" {
				unread = listing.unread
			}
		}
		limit := len(listing.arguments) + 1
		behind, place := page.Behind(limit + 1)
		reads.Queue(with+`select listed.id::text, `+active+`, `+unread+`, `+page.Order.Place()+from+where+` and `+behind+
			` order by `+page.Order.Terms()+fmt.Sprintf(` limit $%d`, limit),
			slices.Concat(listing.arguments, []any{page.Fetch()}, place)...).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var row listedComment
				var at *time.Time
				var place []*string
				if err := rows.Scan(&row.id, &at, &row.unread, &place); err != nil {
					return err
				}
				if at != nil {
					row.active = *at
				}
				if row.place, err = page.Order.ReadPlace(place); err != nil {
					return err
				}
				listed = append(listed, row)
			}
			return rows.Err()
		})
	}
	if err := q.SendBatch(ctx, &reads).Close(); err != nil {
		return nil, 0, fmt.Errorf("list comments: %w", err)
	}
	return listed, total, nil
}
