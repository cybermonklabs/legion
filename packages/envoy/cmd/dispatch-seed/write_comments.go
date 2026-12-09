package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// writeComments writes the comments, indexes each one's blocks with the server's own indexer
// (refs.PlanItemIndex and refs.PlanNewItemIndex, queued as refs.IndexItem queues them), writes
// the windows of those blocks as the window arm writes them (refs.ItemIndexing.QueueWindows, the
// statement of refs.WriteItemWindows) and writes the comment's own mentions. An edited comment is
// indexed twice, as its write and its edit indexed it: the blocks the edit dropped keep their rows
// with a null position. A shape's comment settles what it owes the re-index queues in its batch
// (settleRefsOwed).
//
// Each batch is one transaction, as before, and its comments' statements are the ones a comment
// at a time sent, in the same order, but for the reads of what the batch itself wrote, which it
// plans from the plan instead: the index a comment just inserted holds (none), the owner its row
// names, its body and its blocks. They are queued on one write phase (store.WriteBatch) and sent
// as a pipeline, so a batch of 250 comments costs a few round trips rather than eight to twelve
// a comment. The queue is sent before each read that must see what it holds, and only then: an
// edited comment's read of its index (refs.ReadItemIndex), which reads the edited_at its queued
// row holds; a resolving reader (refs.NewReader, commentPlan.ResolveMentions), which resolves among
// the rows the batch has written so far, its own comment's and the earlier comments' included; and
// the first lock of each owner (store.LockOwner), taken where refs.WriteItemWindows took it, after
// the comment's own rows.
//
// A reply names the block it answers in replies_to_block, as the create route writes it
// (api/reply_blocks.go): a block of the comment it replies to, or the part of the ask it answers,
// whose node id starts `ask/`. The view reads the two as edges to a comment_block and to an
// ask_block, telling them apart by that prefix.
//
// Who wrote a comment is written as the server's comment write writes it (api/comment_create.go).
// The row holds the author as the model encodes it, which is the value the comment's node holds
// as made_by, and the batch states what graphstore.QueueAuthored states of each comment
// (graphstore.AuthorFacts): the author's node, the comment's authored_by tuple to it and the
// aliases the server proved of the author (commentStoreWrite). The store census holds each
// comment row to its node and its authored_by, so a seeded comment answers it as a comment the
// server wrote does. seedActor's display name is a key no model.Actor carries, so a row holding
// seedActor would disagree with its own node.
func (r *seedRun) writeComments(ctx context.Context) error {
	hasAnswers, err := r.commentsCarryAnswers(ctx)
	if err != nil {
		return err
	}
	columns := "id, issue_key, artifact_id, author, body, anchor, reply_to, resolved, created_at, ask_id, replies_to_block, edited_at"
	parameters := "$1, $2, $3, $4::jsonb, $5, $6::jsonb, $7, $8, $9, $10, $11, $12"
	next := 13
	if hasAnswers {
		columns += ", answers"
		parameters += fmt.Sprintf(", $%d", next)
		next++
	}
	// The address of the comment's own node, which the batch writes before its first row.
	columns += ", node_kind, node_address"
	parameters += fmt.Sprintf(", $%d, $%d", next, next+1)
	insert := "insert into comments (" + columns + ") values (" + parameters + ")"
	// AuthorFacts states nothing of an author that names nobody, so a comment of such an author
	// would name an author on its row and hold no authored_by. The seed refuses each comment whose
	// author names nobody, and encodes each comment's author, before its first batch, and
	// commentStoreWrite relies on the refusal.
	for _, comment := range r.plan.comments {
		actor := commentAuthor(comment)
		if _, _, ok := graphstore.AuthorOf(actor); !ok {
			return fmt.Errorf("comment %s: its author %s names nobody the store can name", comment.ID, actor.ID)
		}
		if _, err := r.actorJSON(actor); err != nil {
			return fmt.Errorf("comment %s: its author: %w", comment.ID, err)
		}
	}
	return r.inBatches(ctx, "comments", len(r.plan.comments), batchItems, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		// The nodes the batch's rows project, their author's node, and what each of them
		// states, written before any row names one: the composite foreign key on
		// (node_kind, node_address) is checked inside the statement that writes the row, so a
		// node written after it would be too late. The seed appends no event of its own, so
		// all of it takes the sentinel.
		nodes, tuples := r.commentStoreWrite(from, to)
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			return fmt.Errorf("write the comment nodes of %d to %d: %w", from, to, err)
		}
		titles, err := r.commentIssueTitles(ctx, tx, from, to)
		if err != nil {
			return err
		}
		// pending is the batch's write phase, sent where a read or a lock has to follow what it
		// holds (writeComments), and locked each owner whose lock the transaction holds.
		var pending store.WriteBatch
		locked := map[store.Owner]bool{}
		mentions := newMentionRows("comment")
		for index := from; index < to; index++ {
			comment := r.plan.comments[index]
			body := comment.Body
			if body == "" {
				mention := ""
				if comment.MentionTo >= 0 {
					mention = r.plan.mentionText(comment.MentionTo, comment.MentionNth)
				}
				body = r.plan.itemBody(r.random, comment.Blocks, mention, itemBodyBytes)
			}
			var issueKey, artifactID, anchor, repliesTo, askID *string
			var editedAt any
			if comment.Issue >= 0 {
				issueKey = &r.plan.issues[comment.Issue].Key
			}
			if comment.Document >= 0 {
				artifactID = &r.plan.documents[comment.Document].ID
			}
			if comment.Anchored {
				document := r.plan.documents[comment.Document]
				block := firstParagraphBlock
				if comment.TableRow {
					block = r.tableRow
				}
				value := anchorJSON(document.ID, block, document.Versions, r.plan.vocabulary.phrase(r.random, 4))
				anchor = &value
			} else if comment.AnchorAt != nil {
				document := r.plan.documents[comment.AnchorAt.Document]
				value := anchorJSON(document.ID, comment.AnchorAt.Block, document.Versions, r.plan.vocabulary.phrase(r.random, 4))
				anchor = &value
			}
			if comment.RepliesTo >= 0 {
				node := "comment/" + r.plan.comments[comment.RepliesTo].ID + "#b1"
				repliesTo = &node
			}
			if comment.Ask >= 0 {
				askID = &r.plan.asks[comment.Ask].ID
			}
			if comment.AskPart {
				node := "ask/" + r.plan.asks[comment.Ask].ID + "#" + askQuestionBlock
				repliesTo = &node
			}
			var replyTo *string
			if comment.ReplyTo >= 0 {
				replyTo = &r.plan.comments[comment.ReplyTo].ID
			}
			answers := replyTo
			if comment.RepliesTo >= 0 {
				answers = &r.plan.comments[comment.RepliesTo].ID
			}
			if comment.Edited {
				editedAt = comment.CreatedAt.Add(time.Hour)
			}
			actor := commentAuthor(comment)
			author, err := r.actorJSON(actor)
			if err != nil {
				return fmt.Errorf("comment %s: its author: %w", comment.ID, err)
			}
			arguments := []any{comment.ID, issueKey, artifactID, author, body, anchor, replyTo, index%5 == 0,
				comment.CreatedAt, askID, repliesTo, editedAt}
			if hasAnswers {
				arguments = append(arguments, answers)
			}
			arguments = append(arguments, graphstore.KindComment, comment.ID)
			pending.Queue("comment "+comment.ID, insert, arguments...)
			var edited refs.ItemIndex
			if comment.Edited {
				// The body before the edit held one block more. Indexing it first and the
				// stored body second is the order the write and the edit ran in, and it leaves
				// the dropped block with a null position. The first index is planned against the
				// index read off the comment's row, which reads its edited_at, so its blocks
				// record no making time; the second against what the first leaves (Held).
				longer := body + "\n\n" + r.plan.vocabulary.phrase(r.random, 12) + "."
				if err := pending.Send(ctx, tx); err != nil {
					return err
				}
				read, err := refs.ReadItemIndex(ctx, tx, refs.ItemComment, comment.ID)
				if err != nil {
					return fmt.Errorf("index comment %s before its edit: %w", comment.ID, err)
				}
				before, err := refs.PlanItemIndex(read, refs.ItemComment, comment.ID, longer, seedOrigins,
					comment.CreatedAt, text.ExtractAt(longer, seedOrigins), nil)
				if err != nil {
					return fmt.Errorf("index comment %s before its edit: %w", comment.ID, err)
				}
				before.Queue(&pending)
				edited = before.Held()
			}
			at := comment.CreatedAt
			if comment.Edited {
				at = comment.CreatedAt.Add(time.Hour)
			}
			var located []text.Located
			if comment.ResolveMentions {
				if err := pending.Send(ctx, tx); err != nil {
					return err
				}
				located = refs.NewReader(ctx, tx, actor, "comment", comment.ID, seedOrigins).Mentions(body)
			} else {
				located = text.ExtractAt(body, seedOrigins)
			}
			var indexing refs.ItemIndexing
			if comment.Edited {
				indexing, err = refs.PlanItemIndex(edited, refs.ItemComment, comment.ID, body, seedOrigins, at, located, nil)
			} else {
				var plan refs.NewItemPlan
				if plan, err = refs.PlanNewItemIndex(refs.ItemComment, body, seedOrigins, located); err == nil {
					indexing = plan.For(comment.ID, at)
				}
			}
			if err != nil {
				return fmt.Errorf("index comment %s: %w", comment.ID, err)
			}
			// A shape's comment settles its row of refs_forms_owed (settleRefsOwed) in the last
			// statement of this index, the comment's last (an edited comment's second), so the
			// settle follows every delete of the comment's block edges. The batch's mentions,
			// written after it (mentionRows.write), only insert into refs, and only a delete from
			// refs owes that queue (20261117025906), so no write after the settle owes it again.
			if r.settleRefsOwed {
				indexing = indexing.SettlingForms()
			}
			indexing.Queue(&pending)
			// The windows the index no longer writes, as the tick's window arm writes them
			// (refs.WriteItemWindows): one set, over the body the comment is left holding, under
			// its owner's lock. An owner's first lock is the one that call takes, after the
			// comment's own rows; the transaction holds it to its commit, so each later comment
			// of the owner takes it again in the queue (store.QueueLockOwner), which returns at
			// once.
			if owner := store.OwnerOf(issueKey, artifactID); owner != nil {
				if locked[*owner] {
					store.QueueLockOwner(&pending, *owner)
				} else {
					if err := pending.Send(ctx, tx); err != nil {
						return err
					}
					if err := store.LockOwner(ctx, tx, *owner); err != nil {
						return fmt.Errorf("write the windows of comment %s: %w", comment.ID, err)
					}
					locked[*owner] = true
				}
			}
			title := ""
			if issueKey != nil {
				title = titles[*issueKey]
			}
			if err := indexing.QueueWindows(&pending, title); err != nil {
				return fmt.Errorf("write the windows of comment %s: %w", comment.ID, err)
			}
			mentions.add(comment.ID, text.Refs(located), comment.CreatedAt)
		}
		if err := pending.Send(ctx, tx); err != nil {
			return err
		}
		if err := mentions.write(ctx, tx); err != nil {
			return err
		}
		if !r.settleRefsOwed {
			return nil
		}
		ids := make([]string, 0, to-from)
		for _, comment := range r.plan.comments[from:to] {
			ids = append(ids, comment.ID)
		}
		return settleGrammarOwed(ctx, tx, refs.ItemComment, ids)
	})
}

// commentsCarryAnswers reads whether the schema's comments table has the answers column
// (migration 20261105014808). A database migrated from a release before that column has none,
// and the seed fills it with --no-migrate, so every writer and reader of a comment row asks first.
func (r *seedRun) commentsCarryAnswers(ctx context.Context) (bool, error) {
	var hasAnswers bool
	if err := r.database.Pool.QueryRow(ctx, `select exists (
		select 1 from information_schema.columns
		where table_schema = current_schema() and table_name = 'comments' and column_name = 'answers'
	)`).Scan(&hasAnswers); err != nil {
		return false, fmt.Errorf("read whether comments carries answers: %w", err)
	}
	return hasAnswers, nil
}

// commentIssueTitles is the title of each issue a comment of from..to stands on, by key, read in
// the batch's transaction tx: the context the comments' windows embed their blocks under, which
// refs.WriteItemWindows reads beside each comment's body (refs.ItemIndexing.QueueWindows). No
// comment writes an issue's title, so one read serves the batch.
func (r *seedRun) commentIssueTitles(ctx context.Context, tx pgx.Tx, from, to int) (map[string]string, error) {
	var keys []string
	titles := map[string]string{}
	for index := from; index < to; index++ {
		if issue := r.plan.comments[index].Issue; issue >= 0 {
			if key := r.plan.issues[issue].Key; !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	if len(keys) == 0 {
		return titles, nil
	}
	rows, err := tx.Query(ctx, `select key, coalesce(title, '') from issues where key = any($1::text[])`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the titles of the comments' issues: %w", err)
	}
	var key, title string
	if _, err := pgx.ForEachRow(rows, []any{&key, &title}, func() error {
		titles[key] = title
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the titles of the comments' issues: %w", err)
	}
	return titles, nil
}

// commentStoreWrite is what the comments from..to are in the node and tuple store: each
// comment's node - project-visible, live, made by the comment's author (commentAuthor) at the
// row's own time - and the artifact the comment is anchored to and the artifact that owns it, each
// stated only where the comment has one (graphstore.CommentFacts), and who wrote the comment. The
// node write states the two base attributes every node carries (graphstore.Write). All of it is
// drawn from the plan alone, so the batch can state it before it writes a row.
//
// Who wrote a comment is what graphstore.AuthorFacts states of it, which is what
// graphstore.QueueAuthored writes for a comment of the server's: the comment's authored_by tuple
// and the aliases the server proved of its author go among the comment's own tuples, and each
// author's node goes among the batch's nodes once, as AuthorFacts makes it for the batch's first
// comment by that author. The batch's one graphstore.Write then takes every node row before it
// appends a tuple, which is the store's lock order. Every batch writes the node of each author of
// its comments again, so it restates the author (graphstore.Node's Restates), as the backfill's
// comment write does: no comment owns its author's state or visibility, so a later batch keeps the
// ones the store holds, and only the first batch that holds a comment by an author makes that
// author's node, at the time of the author's first comment the seed writes, as QueueAuthored
// makes it at the first comment that names them. writeComments refused every comment whose
// author names nobody before its first batch, so every comment here names one.
func (r *seedRun) commentStoreWrite(from, to int) ([]graphstore.Node, []graphstore.Tuple) {
	nodes := make([]graphstore.Node, 0, to-from+1)
	tuples := make([]graphstore.Tuple, 0, 3*(to-from))
	var authors []graphstore.Node
	seenAuthors := map[string]bool{}
	for index := from; index < to; index++ {
		comment := r.plan.comments[index]
		actor := commentAuthor(comment)
		// A seeded comment is anchored only to the document it belongs to, which is the
		// document whose address its row's artifact_id names.
		anchor, owner := "", ""
		if comment.Document >= 0 {
			owner = r.plan.documents[comment.Document].RefKey
			if comment.Anchored {
				anchor = owner
			}
		}
		if comment.AnchorAt != nil {
			anchor = r.plan.documents[comment.AnchorAt.Document].RefKey
		}
		var node graphstore.Node
		node, tuples = graphstore.CommentFacts(tuples, comment.ID, actor, comment.CreatedAt, graphstore.NoEvent,
			anchor, owner, r.itemProject(comment.Issue, comment.Document), nil)
		nodes = append(nodes, node)
		made, facts, _ := graphstore.AuthorFacts(graphstore.KindComment, comment.ID, actor, comment.CreatedAt, graphstore.NoEvent)
		if !seenAuthors[actor.ID] {
			seenAuthors[actor.ID] = true
			authors = append(authors, made...)
		}
		tuples = append(tuples, facts...)
	}
	for index := range authors {
		authors[index].Restates = true
	}
	nodes = append(nodes, authors...)
	return nodes, tuples
}

// commentAuthor is who wrote comment: the actor a --counts shape names (commentPlan.Author), or
// the seed's.
func commentAuthor(comment commentPlan) model.Actor {
	if comment.Author != nil {
		return *comment.Author
	}
	return seedAuthor
}
