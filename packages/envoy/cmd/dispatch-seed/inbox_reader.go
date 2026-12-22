package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// --inbox-reader gives one login an Inbox of a heavy reader's size at every --scale, for the
// server benchmark of the Inbox's one read (TestMeInboxNoSlowerOnSeededCorpus in package api,
// INFRA-1152's plan, task A5). The sizes are the sources the plan names: about 600 Inbox threads
// (user_threads_inbox rows), 1,000 dismissed threads (api/inbox_dismissed_scale_test.go) and 179
// open asks (the performance research).
const (
	// inboxReaderAsksOfEachType open asks wait on the reader for each of the three ask types: a
	// question, a decision (a document's ask block) and an approval request.
	inboxReaderAsksOfEachType = 50
	// inboxReaderAnswered asks the reader answered, which their own answer took out of their
	// Inbox (INFRA-1152's R19).
	inboxReaderAnswered = 300
	// inboxReaderThreads comment threads are in the reader's Inbox, inboxReaderUnread of them
	// unread; inboxReaderMentions of them are threads whose root mentions the reader.
	inboxReaderThreads  = 600
	inboxReaderUnread   = 80
	inboxReaderMentions = 30
	// inboxReaderDismissed comment threads the reader dismissed.
	inboxReaderDismissed = 1000
	// inboxReaderConversations one-off messages the reader sent an agent session, each with the
	// session's reply; inboxReaderUnreadConversations of the replies are unread.
	inboxReaderConversations       = 40
	inboxReaderUnreadConversations = 10
)

// inboxReaderAsks is how many asks the flag adds to the plan, inboxReaderComments the comments
// and inboxReaderMessages the messages, which the profile's required counts grow by.
const (
	inboxReaderAsks     = 3*inboxReaderAsksOfEachType + inboxReaderAnswered
	inboxReaderComments = inboxReaderThreads + inboxReaderDismissed
	inboxReaderMessages = 2 * inboxReaderConversations
)

// The sessions the reader's conversations are with: one whose replies the reader read, one whose
// replies they did not.
const (
	inboxReaderReadSession   = "inbox-reader-read-session"
	inboxReaderUnreadSession = "inbox-reader-unread-session"
)

// readerRows is rows where s names an inbox reader, else 0: what a required count grows by.
func readerRows(s sizes, rows int) int {
	if s.inboxReader == "" {
		return 0
	}
	return rows
}

// readerPlan is where the flag's rows are in the plan: the plan indexes of the asks of each type
// and of the answered asks, and of the comment threads' roots, the Inbox threads first. firstAsk
// and firstComment are the first plan indexes of the flag's asks and comments, which come after
// every base row; the delivery plan draws none of them (holdsAsk, holdsComment), so the base
// corpus is the same with and without the flag, and no delivery answers or resolves a reader's
// open ask.
type readerPlan struct {
	login                                     string
	firstAsk, firstComment                    int
	questions, decisions, approvals, answered []int
	roots                                     []int
}

// holdsAsk says whether the plan's ask at index is one of the flag's.
func (reader readerPlan) holdsAsk(index int) bool {
	return reader.login != "" && index >= reader.firstAsk
}

// holdsComment says whether the plan's comment at index is one of the flag's.
func (reader readerPlan) holdsComment(index int) bool {
	return reader.login != "" && index >= reader.firstComment
}

// planInboxReader adds the reader's asks and comment threads at the end of the plan, after every
// base row and after the mention targets, so the base corpus at a scale is the same with and
// without the flag. The heavy reader has no private-project grant, so use public projects only.
// Each issue is open; decisions use free paragraphs of briefs and notes (asks_block_id_unique),
// and approval requests name their issue's spec.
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

// personMention is the editor's person-picker form of a mention of login.
func personMention(login string) string {
	return "[@Inbox reader](dispatch://person/" + login + ")"
}

// writeInboxReader writes the reader's part of the rows the plan's asks and comments do not: who
// each ask waits on and the approval requests' documents, the reader's thread marks, and their
// conversations with agents. It runs after the owed work settled: a one-off message's node, which
// a release before message nodes did not write, is the server's object pass's to mark, as for
// such a message of production.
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
		// An approval request names its issue's spec at its latest version, which the request
		// asked for, so the request is not moved and waits on the reader (WaitingOnExpression).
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

// askIDs is the ids of the plan's asks at the indexes of each of lists.
func (r *seedRun) askIDs(lists ...[]int) []string {
	var ids []string
	for _, list := range lists {
		for _, index := range list {
			ids = append(ids, r.plan.asks[index].ID)
		}
	}
	return ids
}

// writeReaderThreads writes the reader's thread marks: the Inbox threads, the first unread and the
// rest read just after the newest write; the dismissed threads, read and then dismissed; and the
// answered asks' threads, dismissed by the reader's own answer.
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
	// Each thread's newest write is its root's, the comment or the ask, by somebody else: the
	// mark's replied_at and last_reply_id. A dismissed offset of 0 is a thread not dismissed.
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

// writeReaderConversations writes the reader's one-off messages to agent sessions, each answered
// by its session a minute later, and the read mark of the session whose replies the reader read.
func (r *seedRun) writeReaderConversations(ctx context.Context, tx pgx.Tx) error {
	reader := r.plan.reader
	author, err := json.Marshal(map[string]string{"kind": "user", "id": reader.login})
	if err != nil {
		return err
	}
	var newest time.Time
	for k := range inboxReaderConversations {
		session := inboxReaderReadSession
		if k < inboxReaderUnreadConversations {
			session = inboxReaderUnreadSession
		}
		at := timeAt(k, inboxReaderConversations)
		root, reply := uuidFor("inbox-reader-message", 2*k), uuidFor("inbox-reader-message", 2*k+1)
		replyAuthor, err := json.Marshal(map[string]string{"kind": "session", "id": session})
		if err != nil {
			return err
		}
		// The message and the session's reply are one statement: the reply's in_reply_to finds the
		// message, since a foreign key is checked at the end of the statement that writes it.
		if _, err := tx.Exec(ctx, `
			insert into messages (id, author, body, created_at, target, in_reply_to)
			values ($1, $2::jsonb, $3, $4, 'session:' || $5, null),
			       ($6, $7::jsonb, $8, $9, 'session:' || $5, $1::uuid)
		`, root, string(author), r.plan.vocabulary.phrase(r.random, 8)+".", at, session,
			reply, string(replyAuthor), r.plan.vocabulary.phrase(r.random, 8)+".", at.Add(time.Minute)); err != nil {
			return fmt.Errorf("the reader's message %s and its reply: %w", root, err)
		}
		newest = at.Add(time.Minute)
	}
	if _, err := tx.Exec(ctx, `insert into user_agent_read (login, session_id, read_through) values ($1, $2, $3)`,
		reader.login, inboxReaderReadSession, newest.Add(time.Minute)); err != nil {
		return fmt.Errorf("the reader's read mark: %w", err)
	}
	return nil
}

// reportInboxReader prints the reader's Inbox as the seed left it.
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
