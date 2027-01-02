package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

const itemBodyBytes = 600

const askQuestionBlock = "b1"

func (r *seedRun) writeAsks(ctx context.Context) error {
	seqs := r.askEventSeqs()
	return r.inItemBatches(ctx, "asks", len(r.plan.asks), batchItems, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		batch := make([]askRow, 0, to-from)
		owners := make([]store.Owner, 0, to-from)
		for index := from; index < to; index++ {
			row, err := r.drawAsk(index)
			if err != nil {
				return err
			}
			batch = append(batch, row)
			if owner := r.askOwner(row.plan); owner != nil {
				owners = append(owners, *owner)
			}
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("the asks' owners: %w", err)
		}
		nodes, tuples, marked, err := r.askStoreWrite(batch)
		if err != nil {
			return err
		}
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			return fmt.Errorf("the asks' nodes: %w", err)
		}
		mentions := newMentionRows("ask")
		followers := make([][]any, 0, len(batch))
		followerNodes := make([]graphstore.Node, 0, len(batch))
		followedBy := make([]graphstore.Tuple, 0, len(batch))
		followed := map[string]struct{}{}
		opened := make([][]any, 0, len(batch))
		for position, row := range batch {
			ask, index := row.plan, row.index
			var issueKey, blockID *string
			var artifactID, blockArtifact *string
			if ask.Issue >= 0 {
				issueKey = &r.plan.issues[ask.Issue].Key
			}
			if ask.Document >= 0 {
				artifactID = &r.plan.documents[ask.Document].ID
			}
			if ask.BlockDoc >= 0 {
				blockArtifact = &r.plan.documents[ask.BlockDoc].ID
				blockID = &r.plan.asks[index].BlockID
			}
			optionsJSON, err := json.Marshal(row.options)
			if err != nil {
				return fmt.Errorf("ask %s: encode its options: %w", ask.ID, err)
			}
			var answerJSON, resolutionJSON *string
			if row.answer != nil {
				encoded, err := json.Marshal(row.answer)
				if err != nil {
					return fmt.Errorf("ask %s: encode its answer: %w", ask.ID, err)
				}
				answerJSON = new(string(encoded))
			}
			if row.resolution != nil {
				encoded, err := json.Marshal(row.resolution)
				if err != nil {
					return fmt.Errorf("ask %s: encode its resolution: %w", ask.ID, err)
				}
				resolutionJSON = new(string(encoded))
			}
			nodeKind, nodeAddress := graphstore.AskRowNode(ask.ID, marked[position])
			if _, err := tx.Exec(ctx, `
				insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency,
				                  anchor, state, answer, resolution, created_at, kind, block_id, block_artifact_id,
				                  node_kind, node_address)
				values ($1, $2, $3, $4::jsonb, $5, $6::jsonb, false, 'med', $7::jsonb, $8, $9::jsonb, $10::jsonb, $11, 'question', $12, $13,
				        $14, $15)
			`, ask.ID, issueKey, artifactID, seedAuthor, row.question, string(optionsJSON), row.anchor, ask.State,
				answerJSON, resolutionJSON, ask.CreatedAt, blockID, blockArtifact, nodeKind, nodeAddress); err != nil {
				return fmt.Errorf("ask %s: %w", ask.ID, err)
			}
			// The ask's own references as the server's write reads them: an ask a document block
			// holds writes none, its question being the document's to index
			// (refs.AskIndexedText). The seed writes no ask block - each ask it makes points at a
			// paragraph of a brief or notes document - and the server counts an ask as held only
			// where the document's block index holds its block under a type that waits on a person
			// (refs.AskBlockHeldSQL), so each of these asks is read whole, as refs.RebuildAll reads
			// it.
			question := refs.AskIndexedText(model.Ask{Question: row.question, BlockID: blockID}, false).Question
			mentions.add(ask.ID, text.Refs(text.ExtractAt(question, seedOrigins)), ask.CreatedAt)
			if index < r.sizes.AskFollowers {
				followers = append(followers, []any{ask.ID, ask.Follower, ask.CreatedAt, graphstore.KindAsk, ask.ID})
				followedBy = append(followedBy,
					asks.FollowedBy(ask.ID, ask.Follower, true, seedAuthor, ask.CreatedAt, graphstore.NoEvent))
				if _, written := followed[ask.Follower]; !written {
					followed[ask.Follower] = struct{}{}
					followerNodes = append(followerNodes,
						graphstore.SessionNode(ask.Follower, seedAuthor, ask.CreatedAt, graphstore.NoEvent))
				}
			}
			opening := model.Ask{
				ID:              ask.ID,
				IssueKey:        issueKey,
				ArtifactID:      artifactID,
				BlockID:         blockID,
				BlockArtifactID: blockArtifact,
				Author:          seedAuthor,
				Kind:            "question",
				Question:        row.question,
				Options:         row.options,
				Urgency:         "med",
				Anchor:          row.anchorValue,
				State:           "open",
				CreatedAt:       ask.CreatedAt,
			}
			spec := ""
			if ask.Issue >= 0 {
				if primary := r.plan.issues[ask.Issue].Primary; primary >= 0 && primary < len(r.plan.documents) {
					spec = r.plan.documents[primary].ID
				}
			}
			payload, err := askOpenedPayload(opening, refs.AskScopeOf(opening, spec))
			if err != nil {
				return err
			}
			stored := opening
			stored.State, stored.Answer = ask.State, row.answer
			if err := indexAskParts(ctx, tx, stored, ask.CreatedAt); err != nil {
				return err
			}
			opened = append(opened, []any{
				r.askOpenedEventID(index), issueKey, artifactID, nil, seqs[index],
				"ask.opened", seedActor, payload, false, ask.CreatedAt,
			})
		}
		if err := writeFollowerNodes(ctx, tx, followerNodes, followedBy); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"ask_followers"},
			[]string{"ask_id", "session_id", "since", "node_kind", "node_address"}, pgx.CopyFromRows(followers)); err != nil {
			return fmt.Errorf("ask followers: %w", err)
		}
		if err := r.copyEvents(ctx, tx, opened, unaddressed(len(opened))); err != nil {
			return fmt.Errorf("ask opening events: %w", err)
		}
		return mentions.write(ctx, tx)
	})
}

func (r *seedRun) askOpenedEventID(index int) int64 {
	return r.askEventIDBase() + int64(index) + 1
}

type askRow struct {
	plan        askPlan
	index       int
	question    string
	options     []model.AskOption
	anchor      *string
	anchorValue *model.Anchor
	answer      *model.AskAnswer
	resolution  *model.AskResolution
}

func (r *seedRun) drawAsk(index int) (askRow, error) {
	ask := r.plan.asks[index]
	row := askRow{plan: ask, index: index}
	mention := ""
	if nth := share(index, len(r.plan.asks), r.sizes.AskMentions); nth > 0 {
		mention = r.plan.mentionText(index%len(mentionKinds), index)
	}
	row.question = r.plan.askQuestion(r.random, mention, itemBodyBytes)
	row.options = r.plan.askOptions(r.random, ask.Options)
	if ask.Anchored {
		row.anchor = r.drawAnchor(ask.Document, ask.TableRow)
		row.anchorValue = &model.Anchor{}
		if err := model.DecodeAnchor([]byte(*row.anchor), row.anchorValue); err != nil {
			return askRow{}, fmt.Errorf("ask %s: decode the anchor it is written with: %w", ask.ID, err)
		}
	}
	switch ask.State {
	case asks.StateAnswered:
		given := seedAskAnswer(row.options, r.plan.vocabulary.phrase(r.random, 6), ask.CreatedAt)
		row.answer = &given
	case asks.StateResolved:
		var resolution model.AskResolution
		if ask.Withdrawn {
			resolution = asks.Resolution(model.AskResolutionWithdrawn, asking.WithdrawnReason(r.plan.issues[ask.Issue].Key), seedAuthor, ask.CreatedAt)
		} else {
			resolution = asks.Resolution("resolved", r.plan.vocabulary.phrase(r.random, 4), seedAuthor, ask.CreatedAt)
		}
		row.resolution = &resolution
	}
	return row, nil
}

func (r *seedRun) drawAnchor(documentIndex int, tableRow bool) *string {
	document := r.plan.documents[documentIndex]
	block := firstParagraphBlock
	if tableRow {
		block = r.tableRow
	}
	value := anchorJSON(document.ID, block, document.Versions, r.plan.vocabulary.phrase(r.random, 4))
	return &value
}

func (r *seedRun) askStoreWrite(batch []askRow) ([]graphstore.Node, []graphstore.Tuple, []bool, error) {
	nodes := make([]graphstore.Node, 0, len(batch)+1)
	tuples := make([]graphstore.Tuple, 0, 4*len(batch))
	marked := make([]bool, len(batch))
	people := map[[2]string]struct{}{}
	addPeople := func(made []graphstore.Node) {
		for _, node := range made {
			key := [2]string{node.Type.Kind(), node.ID}
			if _, held := people[key]; held {
				continue
			}
			people[key] = struct{}{}
			node.Restates = true
			nodes = append(nodes, node)
		}
	}
	for position, row := range batch {
		ask := row.plan
		made, facts, fits := graphstore.AskFacts(ask.ID, r.itemProject(ask.Issue, ask.Document), nil, seedAuthor,
			ask.CreatedAt, r.askOpenedEventID(row.index), r.askPlaces(ask))
		nodes = append(nodes, made[0])
		addPeople(made[1:])
		tuples = append(tuples, facts...)
		marked[position] = fits
		if !fits || ask.State == asks.StateOpen {
			continue
		}
		change := asks.Change{State: ask.State, Answer: row.answer, Resolution: row.resolution}
		change.Who, change.At, change.Event = seedAuthor, ask.CreatedAt, r.askOpenedEventID(row.index)
		answerers, answerFacts, err := asks.AnswerFacts(ask.ID, change, nil, nil)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("ask %s: %w", ask.ID, err)
		}
		addPeople(answerers)
		tuples = append(tuples, answerFacts...)
	}
	return nodes, tuples, marked, nil
}

func (r *seedRun) askPlaces(ask askPlan) graphstore.AskPlaces {
	var places graphstore.AskPlaces
	if ask.Document >= 0 {
		places.Owner = r.plan.documents[ask.Document].RefKey
		if ask.Anchored {
			places.Anchor = places.Owner
		}
	}
	if ask.BlockDoc >= 0 {
		places.Document = r.plan.documents[ask.BlockDoc].RefKey
		places.Anchor = places.Document
	}
	return places
}

func (r *seedRun) itemProject(issue, document int) string {
	if issue >= 0 {
		return r.plan.projects[r.plan.issues[issue].Project].Key
	}
	if document >= 0 {
		return r.plan.projects[r.plan.documents[document].Project].Key
	}
	return ""
}

func (r *seedRun) askOwner(ask askPlan) *store.Owner {
	var issueKey, artifactID *string
	if ask.Issue >= 0 {
		issueKey = &r.plan.issues[ask.Issue].Key
	}
	if ask.Document >= 0 {
		artifactID = &r.plan.documents[ask.Document].ID
	}
	return store.OwnerOf(issueKey, artifactID)
}

func writeFollowerNodes(ctx context.Context, tx pgx.Tx, nodes []graphstore.Node, relations []graphstore.Tuple) error {
	for index := range nodes {
		nodes[index].Restates = true
	}
	if err := graphstore.Write(ctx, tx, nodes, relations); err != nil {
		return fmt.Errorf("the ask followers' nodes: %w", err)
	}
	return nil
}

func indexAskParts(ctx context.Context, tx pgx.Tx, ask model.Ask, at time.Time) error {
	partIndex, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID)
	if err != nil {
		return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	held, _ := partIndex.HeldRefs()
	if err := writeAskParts(ctx, tx, ask, partIndex, held, at); err != nil {
		return err
	}
	if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemAsk, ask.ID); err != nil {
		return fmt.Errorf("write the windows of ask %s: %w", ask.ID, err)
	}
	return nil
}

func writeAskParts(ctx context.Context, tx pgx.Tx, ask model.Ask, from refs.ItemIndex, held []refs.Target, at time.Time) error {
	reader := refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, seedOrigins)
	// The seed writes no ask block, so no document block holds any ask of its own
	// (writeAsks, refs.AskBlockHeldSQL): each is read whole.
	indexed := refs.AskIndexedText(ask, false)
	parts, err := refs.PlanAskParts(from, reader, ask, indexed, at)
	if err != nil {
		return err
	}
	// The ask's own references are what refs.AskIndexedText reads of its text: its question, and
	// nothing for an ask a document block holds, whose question the document indexes.
	found := text.Refs(reader.Mentions(indexed.Question))
	questionRefs := refs.PlanReplaceFrom(held, "ask", ask.ID, found, &at).SettlingForms()
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		parts.Queue(b)
		questionRefs.Queue(b)
		return nil
	}); err != nil {
		return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	return nil
}

func seedAskAnswer(options []model.AskOption, given string, at time.Time) model.AskAnswer {
	selected := []string{}
	if len(options) > 0 {
		selected = []string{options[0].Label}
	}
	return model.AskAnswer{User: seedAuthor.ID, Selected: selected, Text: &given, At: at}
}

func (r *seedRun) drawItemBody(blocks, mentionTo, mentionNth int) string {
	mention := ""
	if mentionTo >= 0 {
		mention = r.plan.mentionText(mentionTo, mentionNth)
	}
	return r.plan.itemBody(r.random, blocks, mention, itemBodyBytes)
}

func (r *seedRun) drawLongerBody(body string) string {
	return body + "\n\n" + r.plan.vocabulary.phrase(r.random, 12) + "."
}

func (r *seedRun) drawComment(comment commentPlan) (body, beforeEdit string, anchor *string) {
	if comment.MentionsPerson != "" {
		body = r.plan.itemBody(r.random, comment.Blocks, personMention(comment.MentionsPerson), itemBodyBytes)
	} else {
		body = r.drawItemBody(comment.Blocks, comment.MentionTo, comment.MentionNth)
	}
	if comment.Anchored {
		anchor = r.drawAnchor(comment.Document, comment.TableRow)
	}
	if comment.Edited {
		beforeEdit = r.drawLongerBody(body)
	}
	return body, beforeEdit, anchor
}

func (r *seedRun) writeComments(ctx context.Context) error {
	const insert = `insert into comments (id, issue_key, artifact_id, author, body, anchor, reply_to, resolved, created_at, ask_id,
			replies_to_block, answers, node_kind, node_address)
		values ($1, $2, $3, $4::jsonb, $5, $6::jsonb, $7, $8, $9, $10, $11, $12, $13, $14)`
	author, err := json.Marshal(seedAuthor)
	if err != nil {
		return fmt.Errorf("encode the comments' author: %w", err)
	}
	if _, _, ok := graphstore.AuthorOf(seedAuthor); !ok {
		return fmt.Errorf("the seed's author %s names nobody the store can name", seedAuthor.ID)
	}
	return r.inItemBatches(ctx, "comments", len(r.plan.comments), batchItems, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		nodes, tuples := r.commentStoreWrite(from, to)
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			return fmt.Errorf("write the comment nodes of %d to %d: %w", from, to, err)
		}
		mentions := newMentionRows("comment")
		batch := store.NewWriteBatch(ctx)
		windowFrom := from
		flush := func(end int) error {
			if err := batch.Send(ctx, tx); err != nil {
				return err
			}
			for index := windowFrom; index < end; index++ {
				comment := r.plan.comments[index]
				if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, comment.ID); err != nil {
					return fmt.Errorf("write the windows of comment %s: %w", comment.ID, err)
				}
			}
			windowFrom = end
			return nil
		}
		for index := from; index < to; index++ {
			comment := r.plan.comments[index]
			body, beforeEdit, anchor := r.drawComment(comment)
			var issueKey, artifactID, repliesTo, askID *string
			if comment.Issue >= 0 {
				issueKey = &r.plan.issues[comment.Issue].Key
			}
			if comment.Document >= 0 {
				artifactID = &r.plan.documents[comment.Document].ID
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
			posted := body
			if comment.Edited {
				posted = beforeEdit
			}
			batch.Queue("comment "+comment.ID, insert, comment.ID, issueKey, artifactID, author, posted, anchor, replyTo, index%5 == 0,
				comment.CreatedAt, askID, repliesTo, answers, graphstore.KindComment, comment.ID)
			located := text.ExtractAt(body, seedOrigins)
			if comment.Edited {
				if err := flush(index); err != nil {
					return err
				}
				if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, comment.ID, beforeEdit, seedOrigins,
					comment.CreatedAt, text.ExtractAt(beforeEdit, seedOrigins), nil); err != nil {
					return fmt.Errorf("index comment %s before its edit: %w", comment.ID, err)
				}
				if err := editComment(ctx, tx, comment.ID, beforeEdit, body, comment.CreatedAt.Add(time.Hour), located); err != nil {
					return fmt.Errorf("edit comment %s: %w", comment.ID, err)
				}
				if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, comment.ID); err != nil {
					return fmt.Errorf("write the windows of comment %s: %w", comment.ID, err)
				}
				windowFrom = index + 1
			} else {
				indexing, err := refs.PlanItemIndex(refs.NeverIndexed(), refs.ItemComment, comment.ID, body, seedOrigins,
					comment.CreatedAt, located, nil)
				if err != nil {
					return fmt.Errorf("index comment %s: %w", comment.ID, err)
				}
				indexing.SettlingForms().Queue(&batch)
			}
			mentions.add(comment.ID, text.Refs(located), comment.CreatedAt)
		}
		if err := flush(to); err != nil {
			return err
		}
		return mentions.write(ctx, tx)
	})
}

func editComment(ctx context.Context, tx pgx.Tx, id, from, to string, at time.Time, located []text.Located) error {
	index, err := refs.ReadItemIndex(ctx, tx, refs.ItemComment, id)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update comments set body = $2, edited_at = $3 where id = $1::uuid`, id, to, at); err != nil {
		return err
	}
	indexing, err := refs.PlanItemIndex(index, refs.ItemComment, id, to, seedOrigins, at, located, nil)
	if err != nil {
		return err
	}
	if indexing, err = indexing.Replacing(from, seedAuthor); err != nil {
		return err
	}
	batch := store.NewWriteBatch(ctx)
	indexing.SettlingForms().Queue(&batch)
	return batch.Send(ctx, tx)
}

// reindexWithAnotherParser gives the thread post id the words body and the index of them. Its first index found one
// more part in the same words, which has no place in them.
func reindexWithAnotherParser(ctx context.Context, tx pgx.Tx, id, body string, at time.Time, located []text.Located) error {
	if _, err := tx.Exec(ctx, `select set_config('dispatch.copy_mirrors', 'on', true)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update comments set body = $2 where id = $1::uuid`, id, body); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update text_editions set text_sha256 = text_edition_sum($2), part_from[cardinality(part_ids)] = null, part_to[cardinality(part_ids)] = null
		where comment_id = $1::uuid and words_in = 'item'
	`, id, body); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.copy_mirrors', '', true)`); err != nil {
		return err
	}
	index, err := refs.ReadItemIndex(ctx, tx, refs.ItemComment, id)
	if err != nil {
		return err
	}
	indexing, err := refs.PlanItemIndex(index, refs.ItemComment, id, body, seedOrigins, at, located, nil)
	if err != nil {
		return err
	}
	batch := store.NewWriteBatch(ctx)
	indexing.SettlingForms().Queue(&batch)
	return batch.Send(ctx, tx)
}

func (r *seedRun) commentStoreWrite(from, to int) ([]graphstore.Node, []graphstore.Tuple) {
	comments := make([]commentNode, 0, to-from)
	for index := from; index < to; index++ {
		comment := r.plan.comments[index]
		written := commentNode{id: comment.ID, createdAt: comment.CreatedAt, project: r.itemProject(comment.Issue, comment.Document)}
		if comment.Document >= 0 {
			written.owner = r.plan.documents[comment.Document].RefKey
			if comment.Anchored {
				written.anchor = written.owner
			}
		}
		comments = append(comments, written)
	}
	return commentNodes(comments)
}

type commentNode struct {
	id                     string
	createdAt              time.Time
	anchor, owner, project string
}

func commentNodes(comments []commentNode) ([]graphstore.Node, []graphstore.Tuple) {
	nodes := make([]graphstore.Node, 0, len(comments)+1)
	tuples := make([]graphstore.Tuple, 0, 3*len(comments))
	var authors []graphstore.Node
	for index, comment := range comments {
		var node graphstore.Node
		node, tuples = graphstore.CommentFacts(tuples, comment.id, seedAuthor, comment.createdAt, graphstore.NoEvent,
			comment.anchor, comment.owner, comment.project, nil)
		nodes = append(nodes, node)
		made, facts, _ := graphstore.AuthorFacts(graphstore.KindComment, comment.id, seedAuthor, comment.createdAt, graphstore.NoEvent)
		if index == 0 {
			authors = made
		}
		tuples = append(tuples, facts...)
	}
	for index := range authors {
		authors[index].Restates = true
	}
	nodes = append(nodes, authors...)
	return nodes, tuples
}

func (r *seedRun) drawMessage(message messagePlan) (body, beforeReindex string) {
	body = r.drawItemBody(message.Blocks, message.MentionTo, message.MentionNth)
	if message.Reindexed {
		beforeReindex = r.drawLongerBody(body)
	}
	return body, beforeReindex
}

func (r *seedRun) writeMessages(ctx context.Context) error {
	const insert = `insert into comments (id, issue_key, author, body, reply_to, replies_to_block, created_at, node_kind, node_address, answers)
		values ($1, $2, $3::jsonb, $4, $5, $6, $7, $8, $9, $10)`
	author, err := json.Marshal(seedAuthor)
	if err != nil {
		return fmt.Errorf("encode the thread posts' author: %w", err)
	}
	return r.inItemBatches(ctx, "issue threads", len(r.plan.messages), batchItems, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		mentions := newMentionRows("comment")
		posts := make([]commentNode, 0, to-from)
		owners := make([]store.Owner, 0, to-from)
		for index := from; index < to; index++ {
			post := r.plan.messages[index]
			posts = append(posts, commentNode{id: post.ID, createdAt: post.CreatedAt, project: r.itemProject(post.Issue, -1)})
			owners = append(owners, store.IssueOwner(r.plan.issues[post.Issue].Key))
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("the thread posts' owners: %w", err)
		}
		nodes, tuples := commentNodes(posts)
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			return fmt.Errorf("the thread posts' nodes: %w", err)
		}
		batch := store.NewWriteBatch(ctx)
		reindexed := map[string]func() error{}
		for index := from; index < to; index++ {
			post := r.plan.messages[index]
			body, beforeReindex := r.drawMessage(post)
			var replyTo, repliesTo *string
			if post.InReplyTo >= 0 {
				replyTo = &r.plan.messages[post.InReplyTo].ID
			}
			if post.RepliesTo >= 0 {
				node := "comment/" + r.plan.messages[post.RepliesTo].ID + "#b1"
				repliesTo = &node
			}
			located := text.ExtractAt(body, seedOrigins)
			indexedBody, indexedLocated := body, located
			if post.Reindexed {
				indexedBody, indexedLocated = beforeReindex, text.ExtractAt(beforeReindex, seedOrigins)
				reindexed[post.ID] = func() error { return reindexWithAnotherParser(ctx, tx, post.ID, body, post.CreatedAt, located) }
			}
			batch.Queue("thread post "+post.ID, insert, post.ID, r.plan.issues[post.Issue].Key, author, indexedBody, replyTo, repliesTo,
				post.CreatedAt, graphstore.KindComment, post.ID, replyTo)
			indexing, err := refs.PlanItemIndex(refs.NeverIndexed(), refs.ItemComment, post.ID, indexedBody, seedOrigins,
				post.CreatedAt, indexedLocated, nil)
			if err != nil {
				return fmt.Errorf("index thread post %s: %w", post.ID, err)
			}
			indexing.SettlingForms().Queue(&batch)
			mentions.add(post.ID, text.Refs(located), post.CreatedAt)
		}
		if err := batch.Send(ctx, tx); err != nil {
			return err
		}
		for index := from; index < to; index++ {
			post := r.plan.messages[index]
			if reindex := reindexed[post.ID]; reindex != nil {
				if err := reindex(); err != nil {
					return fmt.Errorf("reindex thread post %s: %w", post.ID, err)
				}
			}
			if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, post.ID); err != nil {
				return fmt.Errorf("write the windows of thread post %s: %w", post.ID, err)
			}
		}
		if err := mentions.write(ctx, tx); err != nil {
			return err
		}
		return r.writeSessionMention(ctx, tx, from, to)
	})
}

func (r *seedRun) writeSessionMention(ctx context.Context, tx pgx.Tx, from, to int) error {
	if from > 0 || to == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		values ('comment', $1, '', 'mentions', 'session', $2, $3)
		on conflict do nothing
	`, r.plan.messages[0].ID, r.plan.sessions[0], r.plan.messages[0].CreatedAt)
	return err
}

type mentionRows struct {
	kind                string
	ids, kinds, targets []string
	times               []time.Time
	seen                map[[3]string]struct{}
}

func newMentionRows(kind string) *mentionRows {
	return &mentionRows{kind: kind, seen: map[[3]string]struct{}{}}
}

func (m *mentionRows) add(id string, mentioned []text.Ref, at time.Time) {
	for _, ref := range mentioned {
		target, ok := refs.TargetOf(ref)
		if !ok {
			continue
		}
		key := [3]string{id, target.Kind, target.ID}
		if _, held := m.seen[key]; held {
			continue
		}
		m.seen[key] = struct{}{}
		m.ids = append(m.ids, id)
		m.kinds = append(m.kinds, graphstore.StoredLinkKind(target.Kind))
		m.targets = append(m.targets, target.ID)
		m.times = append(m.times, at)
	}
}

func (m *mentionRows) write(ctx context.Context, tx pgx.Tx) error {
	if len(m.ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		select $1, r.id, '', 'mentions', r.kind, r.target, r.at
		from unnest($2::uuid[], $3::text[], $4::text[], $5::timestamptz[]) as r (id, kind, target, at)
		where not exists (select from text_links b where b.from_kind = $1 and b.from_id = r.id and b.to_kind = r.kind and b.to_id = r.target and b.block_id <> '')
		on conflict do nothing
	`, m.kind, m.ids, m.kinds, m.targets, m.times)
	if err != nil {
		return fmt.Errorf("write %s mentions: %w", m.kind, err)
	}
	return nil
}
