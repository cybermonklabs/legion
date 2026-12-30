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
		insertArguments := make([][]any, 0, len(batch))
		seeded := make([]model.Ask, 0, len(batch))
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
			insertArguments = append(insertArguments, []any{ask.ID, issueKey, artifactID, seedActor, row.question,
				string(optionsJSON), row.anchor, ask.State, answerJSON, resolutionJSON, ask.CreatedAt, blockID,
				blockArtifact, nodeKind, nodeAddress})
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
			seeded = append(seeded, stored)
			opened = append(opened, []any{
				r.askOpenedEventID(index), issueKey, artifactID, nil, seqs[index],
				"ask.opened", seedActor, payload, false, ask.CreatedAt, ask.CreatedAt,
			})
		}
		write := writeAsksAtOnce
		if r.sizes.perItem {
			write = writeAsksOneByOne
		}
		if err := write(ctx, tx, insertArguments, seeded); err != nil {
			return err
		}
		if err := writeFollowerNodes(ctx, tx, followerNodes, followedBy); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"ask_followers"},
			[]string{"ask_id", "session_id", "since", "node_kind", "node_address"}, pgx.CopyFromRows(followers)); err != nil {
			return fmt.Errorf("ask followers: %w", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, eventColumns, pgx.CopyFromRows(opened)); err != nil {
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
			key := [2]string{node.Kind, node.ID}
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
		answerers, answerFacts, err := asks.AnswerFacts(ask.ID, ask.State, row.answer, row.resolution, seedAuthor,
			ask.CreatedAt, r.askOpenedEventID(row.index))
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

const insertAsk = `
	insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency,
	                  anchor, state, answer, resolution, created_at, kind, block_id, block_artifact_id,
	                  node_kind, node_address)
	values ($1, $2, $3, $4::jsonb, $5, $6::jsonb, false, 'med', $7::jsonb, $8, $9::jsonb, $10::jsonb, $11, 'question', $12, $13,
	        $14, $15)
`

// writeAsksOneByOne inserts each ask of a batch with insertAsk's arguments, indexes its parts and
// writes its windows before it inserts the next: the per-item seed, which TestSeedAtASmallScale
// compares writeAsksAtOnce with (sizes.perItem).
func writeAsksOneByOne(ctx context.Context, tx pgx.Tx, arguments [][]any, asks []model.Ask) error {
	for position, ask := range asks {
		if _, err := tx.Exec(ctx, insertAsk, arguments[position]...); err != nil {
			return fmt.Errorf("ask %s: %w", ask.ID, err)
		}
		if err := indexAskParts(ctx, tx, ask, ask.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}

// writeAsksAtOnce writes what writeAsksOneByOne writes, sending each of its steps for the whole
// batch in one round trip rather than one for each ask: the inserts; the read of each ask's block
// state (refs.QueueItemIndex), which finds each never indexed, so its index is read no further;
// the index of every ask's parts and of its question's references, planned as indexAskParts plans
// them and queued on one write batch in the asks' order; and their windows (refs.WriteItemsWindows).
//
// Every ask is new, so each index is its ask's first and holds no block a reply could name: it
// marks no reply's comment list (refs.ItemIndexing.Queue), and the one write batch marks nothing
// the per-item writes did not.
func writeAsksAtOnce(ctx context.Context, tx pgx.Tx, arguments [][]any, asks []model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	first, last := asks[0].ID, asks[len(asks)-1].ID
	inserts := &pgx.Batch{}
	for _, values := range arguments {
		inserts.Queue(insertAsk, values...)
	}
	if err := tx.SendBatch(ctx, inserts).Close(); err != nil {
		return fmt.Errorf("asks %s to %s: %w", first, last, err)
	}
	reads := &pgx.Batch{}
	indexReads := make([]*refs.ItemIndexRead, len(asks))
	for position, ask := range asks {
		read, err := refs.QueueItemIndex(reads, refs.ItemAsk, ask.ID)
		if err != nil {
			return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
		indexReads[position] = read
	}
	if err := tx.SendBatch(ctx, reads).Close(); err != nil {
		return fmt.Errorf("read the part index of asks %s to %s: %w", first, last, err)
	}
	parts := make([]refs.ItemIndexing, len(asks))
	questions := make([]refs.Replacement, len(asks))
	for position, ask := range asks {
		partIndex, err := indexReads[position].Index(ctx, tx)
		if err != nil {
			return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
		held, _ := partIndex.HeldRefs()
		if parts[position], questions[position], err = planAskParts(ctx, tx, ask, partIndex, held, ask.CreatedAt); err != nil {
			return err
		}
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for position := range asks {
			parts[position].Queue(b)
			questions[position].Queue(b)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("index the parts of asks %s to %s: %w", first, last, err)
	}
	ids := make([]string, len(asks))
	for position, ask := range asks {
		ids[position] = ask.ID
	}
	if _, err := refs.WriteItemsWindows(ctx, tx, refs.ItemAsk, ids); err != nil {
		return fmt.Errorf("write the windows of asks %s to %s: %w", first, last, err)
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
	parts, questionRefs, err := planAskParts(ctx, tx, ask, from, held, at)
	if err != nil {
		return err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		parts.Queue(b)
		questionRefs.Queue(b)
		return nil
	}); err != nil {
		return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	return nil
}

// planAskParts plans the index of ask's parts against from, what its part index holds, and the
// reconciliation of its question's own references against held, both at `at`, which
// writeAskParts and writeAsksAtOnce write.
func planAskParts(ctx context.Context, tx pgx.Tx, ask model.Ask, from refs.ItemIndex, held []refs.Target, at time.Time) (refs.ItemIndexing, refs.Replacement, error) {
	reader := refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, seedOrigins)
	// The seed writes no ask block, so no document block holds any ask of its own
	// (writeAsks, refs.AskBlockHeldSQL): each is read whole.
	indexed := refs.AskIndexedText(ask, false)
	parts, err := refs.PlanAskParts(from, reader, ask, indexed, at)
	if err != nil {
		return refs.ItemIndexing{}, refs.Replacement{}, err
	}
	// The ask's own references are what refs.AskIndexedText reads of its text: its question, and
	// nothing for an ask a document block holds, whose question the document indexes.
	found := text.Refs(reader.Mentions(indexed.Question))
	return parts, refs.PlanReplaceFrom(held, "ask", ask.ID, found, &at).SettlingForms(), nil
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
	hasAnswers, err := r.hasColumn(ctx, "comments", "answers")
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
	columns += ", node_kind, node_address"
	parameters += fmt.Sprintf(", $%d, $%d", next, next+1)
	insert := "insert into comments (" + columns + ") values (" + parameters + ")"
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
			ids := make([]string, 0, end-windowFrom)
			for index := windowFrom; index < end; index++ {
				ids = append(ids, r.plan.comments[index].ID)
			}
			if err := writeItemsWindows(ctx, tx, refs.ItemComment, ids, r.sizes.perItem); err != nil {
				return err
			}
			windowFrom = end
			return nil
		}
		for index := from; index < to; index++ {
			comment := r.plan.comments[index]
			body, beforeEdit, anchor := r.drawComment(comment)
			var issueKey, artifactID, repliesTo, askID *string
			var editedAt *time.Time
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
			if comment.Edited {
				editedAt = new(comment.CreatedAt.Add(time.Hour))
			}
			arguments := []any{comment.ID, issueKey, artifactID, author, body, anchor, replyTo, index%5 == 0,
				comment.CreatedAt, askID, repliesTo, editedAt}
			if hasAnswers {
				arguments = append(arguments, answers)
			}
			arguments = append(arguments, graphstore.KindComment, comment.ID)
			batch.Queue("comment "+comment.ID, insert, arguments...)
			located := text.ExtractAt(body, seedOrigins)
			if comment.Edited {
				if err := flush(index); err != nil {
					return err
				}
				if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, comment.ID, beforeEdit, seedOrigins,
					comment.CreatedAt, text.ExtractAt(beforeEdit, seedOrigins), nil); err != nil {
					return fmt.Errorf("index comment %s before its edit: %w", comment.ID, err)
				}
				if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, comment.ID, body, seedOrigins,
					comment.CreatedAt.Add(time.Hour), located, nil); err != nil {
					return fmt.Errorf("index comment %s: %w", comment.ID, err)
				}
				if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, comment.ID); err != nil {
					return fmt.Errorf("write the windows of comment %s: %w", comment.ID, err)
				}
				windowFrom = index + 1
			} else {
				planned, err := refs.PlanNewItemIndex(refs.ItemComment, body, seedOrigins, located)
				if err != nil {
					return fmt.Errorf("index comment %s: %w", comment.ID, err)
				}
				planned.For(comment.ID, comment.CreatedAt).Queue(&batch)
			}
			mentions.add(comment.ID, text.Refs(located), comment.CreatedAt)
		}
		if err := flush(to); err != nil {
			return err
		}
		return mentions.write(ctx, tx)
	})
}

// writeItemsWindows writes the windows of the items ids names, of kind kind, in one
// refs.WriteItemsWindows, or one refs.WriteItemWindows each for the per-item seed (sizes.perItem).
func writeItemsWindows(ctx context.Context, tx pgx.Tx, kind refs.ItemKind, ids []string, perItem bool) error {
	if len(ids) == 0 {
		return nil
	}
	if perItem {
		for _, id := range ids {
			if _, err := refs.WriteItemWindows(ctx, tx, kind, id); err != nil {
				return fmt.Errorf("write the windows of %s %s: %w", kind, id, err)
			}
		}
		return nil
	}
	if _, err := refs.WriteItemsWindows(ctx, tx, kind, ids); err != nil {
		return fmt.Errorf("write the windows of %s %s to %s: %w", kind, ids[0], ids[len(ids)-1], err)
	}
	return nil
}

func (r *seedRun) commentStoreWrite(from, to int) ([]graphstore.Node, []graphstore.Tuple) {
	nodes := make([]graphstore.Node, 0, to-from+1)
	tuples := make([]graphstore.Tuple, 0, 3*(to-from))
	var authors []graphstore.Node
	for index := from; index < to; index++ {
		comment := r.plan.comments[index]
		anchor, owner := "", ""
		if comment.Document >= 0 {
			owner = r.plan.documents[comment.Document].RefKey
			if comment.Anchored {
				anchor = owner
			}
		}
		var node graphstore.Node
		node, tuples = graphstore.CommentFacts(tuples, comment.ID, seedAuthor, comment.CreatedAt, graphstore.NoEvent,
			anchor, owner, r.itemProject(comment.Issue, comment.Document), nil)
		nodes = append(nodes, node)
		made, facts, _ := graphstore.AuthorFacts(graphstore.KindComment, comment.ID, seedAuthor, comment.CreatedAt, graphstore.NoEvent)
		if index == from {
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
	return r.inItemBatches(ctx, "messages", len(r.plan.messages), batchItems, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		mentions := newMentionRows("message")
		nodes := make([]graphstore.Node, 0, to-from)
		owners := make([]store.Owner, 0, to-from)
		for index := from; index < to; index++ {
			message := r.plan.messages[index]
			nodes = append(nodes, graphstore.MessageNode(message.ID, r.itemProject(message.Issue, -1), nil, seedAuthor, message.CreatedAt))
			owners = append(owners, store.IssueOwner(r.plan.issues[message.Issue].Key))
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("the messages' owners: %w", err)
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return fmt.Errorf("the messages' nodes: %w", err)
		}
		batch := store.NewWriteBatch(ctx)
		for index := from; index < to; index++ {
			message := r.plan.messages[index]
			body, beforeReindex := r.drawMessage(message)
			var inReplyTo, repliesTo *string
			if message.InReplyTo >= 0 {
				inReplyTo = &r.plan.messages[message.InReplyTo].ID
			}
			if message.RepliesTo >= 0 {
				node := "message/" + r.plan.messages[message.RepliesTo].ID + "#b1"
				repliesTo = &node
			}
			batch.Queue("message "+message.ID, `
				insert into messages (id, issue_key, author, body, created_at, in_reply_to, replies_to_block)
				values ($1, $2, $3::jsonb, $4, $5, $6, $7)
			`, message.ID, r.plan.issues[message.Issue].Key, seedActor, body, message.CreatedAt,
				inReplyTo, repliesTo)
			located := text.ExtractAt(body, seedOrigins)
			indexedBody, indexedLocated := body, located
			if message.Reindexed {
				indexedBody, indexedLocated = beforeReindex, text.ExtractAt(beforeReindex, seedOrigins)
			}
			planned, err := refs.PlanNewItemIndex(refs.ItemMessage, indexedBody, seedOrigins, indexedLocated)
			if err != nil {
				return fmt.Errorf("index message %s: %w", message.ID, err)
			}
			indexing := planned.For(message.ID, message.CreatedAt)
			indexing.Queue(&batch)
			if message.Reindexed {
				reindexed, err := refs.PlanItemIndex(indexing.Held(), refs.ItemMessage, message.ID, body, seedOrigins,
					message.CreatedAt, located, nil)
				if err != nil {
					return fmt.Errorf("reindex message %s: %w", message.ID, err)
				}
				reindexed.Queue(&batch)
			}
			mentions.add(message.ID, text.Refs(located), message.CreatedAt)
		}
		if err := batch.Send(ctx, tx); err != nil {
			return err
		}
		ids := make([]string, 0, to-from)
		for index := from; index < to; index++ {
			ids = append(ids, r.plan.messages[index].ID)
		}
		if err := writeItemsWindows(ctx, tx, refs.ItemMessage, ids, r.sizes.perItem); err != nil {
			return err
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
		insert into refs (from_kind, from_id, to_kind, to_id, created_at)
		values ('message', $1, 'session', $2, $3)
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
		m.kinds = append(m.kinds, target.Kind)
		m.targets = append(m.targets, target.ID)
		m.times = append(m.times, at)
	}
}

func (m *mentionRows) write(ctx context.Context, tx pgx.Tx) error {
	if len(m.ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at)
		select $1, r.id, r.kind, r.target, r.at
		from unnest($2::text[], $3::text[], $4::text[], $5::timestamptz[]) as r (id, kind, target, at)
		on conflict (from_kind, from_id, to_kind, to_id) do nothing
	`, m.kind, m.ids, m.kinds, m.targets, m.times)
	if err != nil {
		return fmt.Errorf("write %s mentions: %w", m.kind, err)
	}
	return nil
}
