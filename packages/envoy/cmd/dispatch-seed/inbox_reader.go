package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	inboxReaderAsksOfEachType      = 50
	inboxReaderAnswered            = 300
	inboxReaderThreads             = 600
	inboxReaderUnread              = 80
	inboxReaderMentions            = 30
	inboxReaderDismissed           = 1000
	inboxReaderConversations       = 40
	inboxReaderUnreadConversations = 10
)

const (
	inboxReaderAsks        = 3*inboxReaderAsksOfEachType + inboxReaderAnswered
	inboxReaderComments    = inboxReaderThreads + inboxReaderDismissed
	inboxReaderDirectPosts = 2 * inboxReaderConversations
)

const (
	inboxReaderReadSession   = "inbox-reader-read-session"
	inboxReaderUnreadSession = "inbox-reader-unread-session"
)

func readerRows(s sizes, rows int) int {
	if s.inboxReader == "" {
		return 0
	}
	return rows
}

type readerPlan struct {
	login                                     string
	firstAsk, firstComment                    int
	questions, decisions, approvals, answered []int
	roots                                     []int
}

func (reader readerPlan) holdsAsk(index int) bool {
	return reader.login != "" && index >= reader.firstAsk
}

func (reader readerPlan) holdsComment(index int) bool {
	return reader.login != "" && index >= reader.firstComment
}

func (p *seedPlan) planInboxReader(login string) error {
	private := p.expertPressPrivateProjects()
	isPrivate := func(project int) bool {
		key := p.projects[project].Key
		return key == private[0].Key || key == private[1].Key
	}
	var open, specced []int
	for index, issue := range p.issues {
		if issue.closed() || isPrivate(issue.Project) {
			continue
		}
		open = append(open, index)
		if issue.Primary >= 0 && issue.Primary < len(p.documents) && p.documents[issue.Primary].Versions > 0 {
			specced = append(specced, index)
		}
	}
	if len(open) == 0 || len(specced) == 0 {
		return fmt.Errorf("--inbox-reader needs an open public issue with a spec, and this scale plans %d open public issues, %d with a spec", len(open), len(specced))
	}
	taken := map[[2]string]bool{}
	for _, ask := range p.asks {
		if ask.BlockDoc >= 0 {
			taken[[2]string{p.documents[ask.BlockDoc].ID, ask.BlockID}] = true
		}
	}
	var blocks [][2]int
	for document := len(p.issues); document < len(p.documents) && len(blocks) < inboxReaderAsksOfEachType; document++ {
		if isPrivate(p.documents[document].Project) {
			continue
		}
		if owner := p.documents[document].Issue; owner >= 0 && p.issues[owner].closed() {
			continue
		}
		for paragraph := 0; paragraph < paragraphsPerVersion && len(blocks) < inboxReaderAsksOfEachType; paragraph++ {
			if !taken[[2]string{p.documents[document].ID, fmt.Sprintf("b%d", 2+paragraph)}] {
				blocks = append(blocks, [2]int{document, paragraph})
			}
		}
	}
	if len(blocks) < inboxReaderAsksOfEachType {
		return fmt.Errorf("--inbox-reader needs %d free paragraphs of public briefs and notes for its decisions, and this scale plans %d", inboxReaderAsksOfEachType, len(blocks))
	}
	total := len(p.asks) + inboxReaderAsks
	p.reader = readerPlan{login: login, firstAsk: len(p.asks), firstComment: len(p.comments)}
	for k := range inboxReaderAsks {
		index := len(p.asks)
		ask := askPlan{
			ID: uuidFor("inbox-reader-ask", k), Issue: open[k%len(open)], Document: -1, BlockDoc: -1,
			State: "open", CreatedAt: timeAt(index, total), Follower: p.sessions[k%len(p.sessions)],
		}
		switch {
		case k < inboxReaderAsksOfEachType:
			p.reader.questions = append(p.reader.questions, index)
		case k < 2*inboxReaderAsksOfEachType:
			block := blocks[k-inboxReaderAsksOfEachType]
			ask.BlockDoc, ask.BlockID = block[0], fmt.Sprintf("b%d", 2+block[1])
			ask.Issue = p.documents[block[0]].Issue
			if ask.Issue < 0 {
				ask.Document = block[0]
			}
			p.reader.decisions = append(p.reader.decisions, index)
		case k < 3*inboxReaderAsksOfEachType:
			ask.Issue = specced[k%len(specced)]
			p.reader.approvals = append(p.reader.approvals, index)
		default:
			ask.State = "answered"
			p.reader.answered = append(p.reader.answered, index)
		}
		p.asks = append(p.asks, ask)
	}
	totalComments := len(p.comments) + inboxReaderComments
	for k := range inboxReaderComments {
		index := len(p.comments)
		comment := commentPlan{
			ID: uuidFor("inbox-reader-comment", k), Issue: open[k%len(open)], Document: -1, ReplyTo: -1, Ask: -1,
			RepliesTo: -1, Blocks: 2, CreatedAt: timeAt(index, totalComments), MentionTo: -1,
		}
		if k < inboxReaderMentions {
			comment.MentionsPerson = login
		}
		p.reader.roots = append(p.reader.roots, index)
		p.comments = append(p.comments, comment)
	}
	return nil
}

func personMention(login string) string {
	return "[@Inbox reader](dispatch://person/" + login + ")"
}

func (r *seedRun) writeInboxReader(ctx context.Context) error {
	reader := r.plan.reader
	if reader.login == "" {
		return nil
	}
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		asks := r.askIDs(reader.questions, reader.decisions, reader.approvals, reader.answered)
		if tag, err := tx.Exec(ctx, `update asks set asked_of = $1 where id = any($2::uuid[])`, reader.login, asks); err != nil {
			return fmt.Errorf("the reader's asks: %w", err)
		} else if tag.RowsAffected() != int64(len(asks)) {
			return fmt.Errorf("the reader's asks: %d of %d rows", tag.RowsAffected(), len(asks))
		}
		approvals := r.askIDs(reader.approvals)
		if tag, err := tx.Exec(ctx, `
			update asks a set kind = 'approval', options = '[]'::jsonb, approval = jsonb_build_object(
				'artifact_id', d.id::text, 'name', d.name, 'version', v.number, 'requested_version', v.number,
				'documents', jsonb_build_array(jsonb_build_object(
					'artifact_id', d.id::text, 'name', d.name, 'version', v.number, 'requested_version', v.number)))
			from artifacts d
			cross join lateral (select max(number) as number from artifact_versions where artifact_id = d.id) v
			where a.id = any($1::uuid[]) and d.issue_key = a.issue_key and d.is_primary`, approvals); err != nil {
			return fmt.Errorf("the reader's approval requests: %w", err)
		} else if tag.RowsAffected() != int64(len(approvals)) {
			return fmt.Errorf("the reader's approval requests: %d of %d rows", tag.RowsAffected(), len(approvals))
		}
		if err := r.writeReaderThreads(ctx, tx); err != nil {
			return err
		}
		return r.writeReaderConversations(ctx, tx)
	})
}

func (r *seedRun) askIDs(lists ...[]int) []string {
	var ids []string
	for _, list := range lists {
		for _, index := range list {
			ids = append(ids, r.plan.asks[index].ID)
		}
	}
	return ids
}

func (r *seedRun) writeReaderThreads(ctx context.Context, tx pgx.Tx) error {
	reader := r.plan.reader
	var threads, kinds []string
	var readOffsets, dismissedOffsets []int64
	for k, index := range reader.roots {
		threads, kinds = append(threads, r.plan.comments[index].ID), append(kinds, "comment")
		switch {
		case k < inboxReaderUnread:
			readOffsets, dismissedOffsets = append(readOffsets, -int64(time.Hour/time.Second)), append(dismissedOffsets, 0)
		case k < inboxReaderThreads:
			readOffsets, dismissedOffsets = append(readOffsets, 60), append(dismissedOffsets, 0)
		default:
			readOffsets, dismissedOffsets = append(readOffsets, 60), append(dismissedOffsets, 120)
		}
	}
	for _, index := range reader.answered {
		threads, kinds = append(threads, r.plan.asks[index].ID), append(kinds, "ask")
		readOffsets, dismissedOffsets = append(readOffsets, 60), append(dismissedOffsets, 120)
	}
	tag, err := tx.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id, dismissed_at)
		select $1, t.id, t.kind, i.project_key, i.key, w.at + make_interval(secs => t.read_offset), w.at, t.id,
		       case when t.dismissed_offset > 0 then w.at + make_interval(secs => t.dismissed_offset) end
		from unnest($2::uuid[], $3::text[], $4::bigint[], $5::bigint[]) as t (id, kind, read_offset, dismissed_offset)
		cross join lateral (
			select c.issue_key, c.created_at as at from comments c where t.kind = 'comment' and c.id = t.id
			union all
			select a.issue_key, a.created_at from asks a where t.kind = 'ask' and a.id = t.id
		) w
		join issues i on i.key = w.issue_key`, reader.login, threads, kinds, readOffsets, dismissedOffsets)
	if err != nil {
		return fmt.Errorf("the reader's thread marks: %w", err)
	}
	if tag.RowsAffected() != int64(len(threads)) {
		return fmt.Errorf("the reader's thread marks: %d of %d rows", tag.RowsAffected(), len(threads))
	}
	return nil
}

func (r *seedRun) writeReaderConversations(ctx context.Context, tx pgx.Tx) error {
	reader := model.Actor{Kind: "user", ID: r.plan.reader.login}
	author, err := json.Marshal(reader)
	if err != nil {
		return err
	}
	nodes, tuples := readerConversationNodes(reader)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return fmt.Errorf("the reader's direct posts' nodes: %w", err)
	}
	var newest time.Time
	for k := range inboxReaderConversations {
		session, at, root, reply := readerConversation(k)
		replyAuthor, err := json.Marshal(model.Actor{Kind: "session", ID: session})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into comments (id, direct_session_id, author, body, created_at, reply_to, node_kind, node_address, send_key_form)
			values ($1, $5, $2::jsonb, $3, $4, null, $10, $11, 'message'),
			       ($6, $5, $7::jsonb, $8, $9, $1::uuid, $10, $12, 'message')
		`, root, string(author), r.plan.vocabulary.phrase(r.random, 8)+".", at, session,
			reply, string(replyAuthor), r.plan.vocabulary.phrase(r.random, 8)+".", at.Add(time.Minute),
			graphstore.KindComment, root, reply); err != nil {
			return fmt.Errorf("the reader's direct post %s and its reply: %w", root, err)
		}
		newest = at.Add(time.Minute)
	}
	if _, err := tx.Exec(ctx, `insert into user_agent_read (login, session_id, read_through) values ($1, $2, $3)`,
		r.plan.reader.login, inboxReaderReadSession, newest.Add(time.Minute)); err != nil {
		return fmt.Errorf("the reader's read mark: %w", err)
	}
	return nil
}

// readerConversation is the reader's k-th direct conversation: its session, when the reader posted
// its root, and the ids of the root and of the session's reply a minute later.
func readerConversation(k int) (session string, at time.Time, root, reply string) {
	session = inboxReaderReadSession
	if k < inboxReaderUnreadConversations {
		session = inboxReaderUnreadSession
	}
	return session, timeAt(k, inboxReaderConversations), uuidFor("inbox-reader-message", 2*k), uuidFor("inbox-reader-message", 2*k+1)
}

// readerConversationNodes is what the store holds of the reader's direct posts, as the server's
// direct post states it (queueDirectPost): each post's node between the reader, who wrote the
// conversation's root, and its session (graphstore.CommentScope), its authored_by tuple, and each
// author's node once, restating what the store may already hold of it.
func readerConversationNodes(reader model.Actor) ([]graphstore.Node, []graphstore.Tuple) {
	nodes := make([]graphstore.Node, 0, inboxReaderDirectPosts+3)
	tuples := make([]graphstore.Tuple, 0, inboxReaderDirectPosts)
	authors := map[string]bool{}
	for k := range inboxReaderConversations {
		session, at, root, reply := readerConversation(k)
		_, parties := graphstore.CommentScope("", "", session, "", reader)
		for _, post := range []struct {
			id     string
			author model.Actor
			at     time.Time
		}{{root, reader, at}, {reply, model.Actor{Kind: "session", ID: session}, at.Add(time.Minute)}} {
			var node graphstore.Node
			node, tuples = graphstore.CommentFacts(tuples, post.id, post.author, post.at, graphstore.NoEvent, "", "", "", parties)
			nodes = append(nodes, node)
			made, facts, _ := graphstore.AuthorFacts(graphstore.KindComment, post.id, post.author, post.at, graphstore.NoEvent)
			tuples = append(tuples, facts...)
			for _, author := range made {
				if address := author.Kind + "/" + author.ID; !authors[address] {
					authors[address] = true
					author.Restates = true
					nodes = append(nodes, author)
				}
			}
		}
	}
	return nodes, tuples
}

func (r *seedRun) reportInboxReader(ctx context.Context) error {
	login := r.plan.reader.login
	if login == "" {
		return nil
	}
	var waiting, unreadThreads, inboxThreads, dismissed, others int
	if err := r.database.Pool.QueryRow(ctx, `
		select (select count(*) from asks where asked_of = $1 and state = 'open'),
		       (select count(*) from user_threads where login = $1 and unread and dismissed_at is null),
		       (select count(*) from user_threads where login = $1 and dismissed_at is null),
		       (select count(*) from user_threads where login = $1 and dismissed_at is not null),
		       (select count(*) from user_threads where login <> $1)`, login).Scan(&waiting, &unreadThreads, &inboxThreads, &dismissed, &others); err != nil {
		return fmt.Errorf("count the reader's Inbox: %w", err)
	}
	if _, err := fmt.Fprintf(r.out, "\ninbox reader %s: %d open asks waiting, %d Inbox threads (%d unread), %d dismissed threads, %d conversations; %d user_threads rows of other readers\n",
		login, waiting, inboxThreads, unreadThreads, dismissed, inboxReaderConversations, others); err != nil {
		return fmt.Errorf("print the reader's Inbox: %w", err)
	}
	return nil
}
