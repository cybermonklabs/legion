package main

import (
	"context"
	"encoding/json"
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

// itemBodyBytes is roughly how much text a comment, a message or an ask carries. It is the size
// of the items the production tables hold, not a figure the spec gives: what the measurements
// read of an item is its tsvector and its first block, both of which this size exercises.
const itemBodyBytes = 600

// askQuestionBlock is the part id of an ask's question, the part a reply under an ask names. The
// question is the first part of every ask (refs.AskParts), and a part the index has not seen
// before takes the next id of the ask's state row, counted from one (itemblocks.Align), so b1 is
// the question of every ask the seed writes, as it is the first block of every comment and
// message it writes.
const askQuestionBlock = "b1"

// writeAsks writes the asks with their options, their followers, their mentions, the parts the
// ask is indexed into and the `ask.opened` event each one is read through.
//
// The parts - the question, each option and the answer the ask holds - are recorded with the
// server's own indexer (refs.PlanAskParts), in the ask's own transaction, as every route that
// writes an ask records them (api/references.go's queueAskParts). The insert owes that index
// (migration 20261101143212's asks_item_blocks_owed trigger), so an ask the seed left unindexed
// is work a started server would do for itself, rewriting rows a measurement is being read from.
// A mention the question carries is then a row of `refs`, the ask's own, and a row of
// `ask_block_refs`, held by the part the text is in.
//
// The opening event is written in the ask's own transaction, as the create route writes it
// (api/asks.go), because its payload carries the question the row was written with. Every read
// of an ask resolves that event (events.OpenedEventIDs, through api.attachOpenedEventIDs) and
// fails the whole request when the ask has none, so an ask written without one answers 500 on
// every route that lists or reads it.
func (r *seedRun) writeAsks(ctx context.Context) error {
	seqs := r.askEventSeqs()
	hasAskedOf := false
	for _, ask := range r.plan.asks {
		if ask.AskedOf != "" {
			hasAskedOf = true
			break
		}
	}
	askColumns := "id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, state, answer, resolution, created_at, kind, block_id, block_artifact_id"
	askParams := "$1, $2, $3, $4::jsonb, $5, $6::jsonb, false, 'med', $7::jsonb, $8, $9::jsonb, $10::jsonb, $11, 'question', $12, $13"
	if hasAskedOf {
		askColumns += ", asked_of, asked_of_by, asked_of_at"
		askParams += ", $14, $15, $16"
	}
	askInsert := "insert into asks (" + askColumns + ") values (" + askParams + ")"
	// An ask costs a part index as a comment costs a block index, so the asks go in the smaller
	// batches the indexed items are written in.
	return r.inBatches(ctx, "asks", len(r.plan.asks), batchItems, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		mentions := newMentionRows("ask")
		followers := make([][]any, 0, to-from)
		followerNodes := make([]graphstore.Node, 0, to-from)
		followed := map[string]struct{}{}
		opened := make([][]any, 0, to-from)
		// Each ask's node goes in before any row of the batch, in its project, as the server's
		// ask create writes it; the seed records no event of it here, so it takes the sentinel.
		// The owner lock of every ask of the batch comes first, in owner key order, as the
		// store's lock order has it: the window write below takes each ask's owner lock
		// (refs.WriteItemWindows), which a batch holding the asks' nodes would otherwise take
		// after them.
		nodes := make([]graphstore.Node, 0, to-from)
		owners := make([]store.Owner, 0, to-from)
		for index := from; index < to; index++ {
			ask := r.plan.asks[index]
			author, _, err := r.actorOrSeed(ask.Author)
			if err != nil {
				return fmt.Errorf("ask %s: its author: %w", ask.ID, err)
			}
			nodes = append(nodes, graphstore.AskNode(ask.ID, r.itemProject(ask.Issue, ask.Document), nil, author, ask.CreatedAt))
			if owner := r.askOwner(ask); owner != nil {
				owners = append(owners, *owner)
			}
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("the asks' owners: %w", err)
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return fmt.Errorf("the asks' nodes: %w", err)
		}
		for index := from; index < to; index++ {
			ask := r.plan.asks[index]
			author, authorJSON, err := r.actorOrSeed(ask.Author)
			if err != nil {
				return fmt.Errorf("ask %s: its author: %w", ask.ID, err)
			}
			question := ask.Question
			if question == "" {
				mention := ""
				if nth := share(index, len(r.plan.asks), r.sizes.AskMentions); nth > 0 {
					mention = r.plan.mentionText(index%len(mentionKinds), index)
				}
				question = r.plan.askQuestion(r.random, mention, itemBodyBytes)
			}
			options := r.plan.askOptions(r.random, ask.Options)
			var issueKey, anchor, blockID *string
			var artifactID, blockArtifact *string
			if ask.Issue >= 0 {
				issueKey = &r.plan.issues[ask.Issue].Key
			}
			if ask.Document >= 0 {
				artifactID = &r.plan.documents[ask.Document].ID
			}
			var anchorValue *model.Anchor
			if ask.Anchored {
				document := r.plan.documents[ask.Document]
				block := firstParagraphBlock
				if ask.TableRow {
					block = r.tableRow
				}
				value := anchorJSON(document.ID, block, document.Versions, r.plan.vocabulary.phrase(r.random, 4))
				anchor = &value
				// The payload carries the anchor the row holds, read back with the server's own
				// reader of a stored anchor, so the two cannot describe different marks.
				anchorValue = &model.Anchor{}
				if err := model.DecodeAnchor([]byte(value), anchorValue); err != nil {
					return fmt.Errorf("ask %s: decode the anchor it is written with: %w", ask.ID, err)
				}
			}
			if ask.BlockDoc >= 0 {
				blockArtifact = &r.plan.documents[ask.BlockDoc].ID
				blockID = &r.plan.asks[index].BlockID
			}
			var answer *model.AskAnswer
			var resolution any
			switch ask.State {
			case "answered":
				given := r.askAnswer(ask, options)
				answer = &given
			case "resolved":
				_, closer, err := r.actorOrSeed(ask.Closer)
				if err != nil {
					return fmt.Errorf("ask %s: who resolved it: %w", ask.ID, err)
				}
				resolution = fmt.Sprintf(`{"reason":%q,"by":%s}`, r.plan.vocabulary.phrase(r.random, 4), closer)
			}
			optionsJSON, err := json.Marshal(options)
			if err != nil {
				return fmt.Errorf("ask %s: encode its options: %w", ask.ID, err)
			}
			var answerJSON any
			if answer != nil {
				encoded, err := json.Marshal(answer)
				if err != nil {
					return fmt.Errorf("ask %s: encode its answer: %w", ask.ID, err)
				}
				answerJSON = string(encoded)
			}
			args := []any{ask.ID, issueKey, artifactID, authorJSON, question, string(optionsJSON), anchor, ask.State,
				answerJSON, resolution, ask.CreatedAt, blockID, blockArtifact}
			if hasAskedOf {
				var askedOf, askedOfBy *string
				var askedOfAt *time.Time
				if ask.AskedOf != "" {
					askedOf = &ask.AskedOf
					askedOfBy = &ask.AskedOfBy
					askedOfAt = &ask.CreatedAt
				}
				args = append(args, askedOf, askedOfBy, askedOfAt)
			}
			if _, err := tx.Exec(ctx, askInsert, args...); err != nil {
				return fmt.Errorf("ask %s: %w", ask.ID, err)
			}
			mentions.add(ask.ID, text.Refs(text.ExtractAt(question, seedOrigins)), ask.CreatedAt)
			if index < r.sizes.AskFollowers {
				followers = append(followers, []any{ask.ID, ask.Follower, ask.CreatedAt})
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
				Author:          author,
				Kind:            "question",
				Question:        question,
				Options:         options,
				Urgency:         "med",
				Anchor:          anchorValue,
				State:           "open",
				CreatedAt:       ask.CreatedAt,
			}
			// The ask's question map document, as an ask the routes write names it: its block's
			// document, else its anchor's, else its own, else its issue's spec (refs.AskScopeOf).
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
			// The parts are read from the ask as its row stands, answer and all, not from the ask
			// as it opened: the index records what a reader of the row finds now. The time is the
			// ask's own, which is the time its row was last written (coalesce(edited_at,
			// created_at)), so a re-index of it would date its parts as this one did.
			stored := opening
			stored.State, stored.Answer = ask.State, answer
			if err := indexAskParts(ctx, tx, stored, ask.CreatedAt); err != nil {
				return err
			}
			// The event is owned by the ask's own owner and dated at the ask, as one appended
			// with the ask is, and it is published (`notify` false, `published_at` set) like
			// every other event the seed writes.
			eventID := ask.EventID
			if eventID == 0 {
				eventID = r.askEventIDBase() + int64(index) + 1
			}
			eventSeq := ask.EventSeq
			if eventSeq == 0 {
				eventSeq = seqs[index]
			}
			opened = append(opened, []any{
				eventID, issueKey, artifactID, nil, eventSeq,
				"ask.opened", authorJSON, payload, false, ask.CreatedAt, ask.CreatedAt,
			})
		}
		if err := writeFollowerNodes(ctx, tx, followerNodes); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"ask_followers"},
			[]string{"ask_id", "session_id", "since"}, pgx.CopyFromRows(followers)); err != nil {
			return fmt.Errorf("ask followers: %w", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, eventColumns, pgx.CopyFromRows(opened)); err != nil {
			return fmt.Errorf("ask opening events: %w", err)
		}
		return mentions.write(ctx, tx)
	})
}

// actorOrSeed is actor, the actor a --counts shape names (askPlan.Author and Closer,
// messagePlan.Author), or the seed's where it names none: as the model reads it, and as a row,
// its opening event and a resolution's `by` hold it, encoded (actorJSON), the seed's being
// seedActor, which the default data set's rows hold.
func (r *seedRun) actorOrSeed(actor *model.Actor) (model.Actor, string, error) {
	if actor == nil {
		return seedAuthor, seedActor, nil
	}
	encoded, err := r.actorJSON(*actor)
	return *actor, encoded, err
}

// actorJSON is actor as the model encodes it: the value an author or created_by column holds,
// which is the made_by its row's node holds, encoded once for the run (seedRun.actorJSONs).
func (r *seedRun) actorJSON(actor model.Actor) (string, error) {
	key := [2]string{actor.Kind, actor.ID}
	if encoded, ok := r.actorJSONs[key]; ok {
		return encoded, nil
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		return "", fmt.Errorf("encode %s: %w", actor.ID, err)
	}
	if r.actorJSONs == nil {
		r.actorJSONs = map[[2]string]string{}
	}
	r.actorJSONs[key] = string(encoded)
	return string(encoded), nil
}

// itemProject is the project of an item of the plan: its issue's, or its document's where it
// belongs to no issue.
func (r *seedRun) itemProject(issue, document int) string {
	if issue >= 0 {
		return r.plan.projects[r.plan.issues[issue].Project].Key
	}
	if document >= 0 {
		return r.plan.projects[r.plan.documents[document].Project].Key
	}
	return ""
}

// askOwner is the owner of ask, whose lock every writer of the ask takes (store.OwnerOf): its
// issue, or the document that owns it where no issue does. The window write of the ask's parts
// takes the same lock, read from the ask's row (refs.WriteItemWindows, refs.LockItemOwner), so a
// batch that writes those windows takes this one first: writeAsks for the asks it writes, and
// writeDeliveries for the asks it answers or declines.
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

// writeFollowerNodes writes the session nodes of the followers one ask batch copies. A session
// that follows an ask is a node of the store from the write that adds it (asks.Follow), and the
// batch's copy of the follower rows reaches no asks.Follow: so the batch writes each follower's
// node beside that copy, at the sentinel, as every write of the seed's is. A follower an earlier
// batch wrote is written again, so each node restates its session (graphstore.Node's Restates):
// the seed owns no session's state or visibility, so a node written again keeps the ones the
// store holds, and a node the store does not hold yet is made as graphstore.SessionNode states
// it. Without it a seeded ask's followed_by edges would answer no node in any read, and the
// census would report every follower. The nodes go in one graphstore.Write, which takes their
// rows in ascending (kind, id) and appends their base attributes after them; the follower rows
// carry no foreign key into the store, so where the copy falls beside this moves no lock of the
// store's order.
func writeFollowerNodes(ctx context.Context, tx pgx.Tx, nodes []graphstore.Node) error {
	for index := range nodes {
		nodes[index].Restates = true
	}
	if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
		return fmt.Errorf("the ask followers' nodes: %w", err)
	}
	return nil
}

// indexAskParts records the parts of ask as its row stands - its question, each option and the
// answer it holds - at `at`, with the server's own indexer, in the caller's transaction. The
// seed's transaction joins no write phase of anyone's, so it reads the index the ask holds - none
// for an ask whose row was just inserted, the parts it was written with for an ask a delivery
// answers (writeDeliveries) - plans the parts against it and runs the plan's statements at once,
// as a batch of their own, the way a writer that queues no write phase indexes an item it wrote
// (refs.IndexItem). The parts are read through a reader of the ask's own (refs.NewReader), as
// every other write of an ask reads them.
//
// A write of the parts alone reconciles the question's own references after them and settles the
// ask's row of the forms queue there (refs.Replacement.SettlingForms), as the server's write of an
// answer does. It plans them with no read of its own (refs.PlanReplaceFrom), against the edges the
// read of the ask's index found (refs.ItemIndex.HeldRefs), and for each of its two callers those
// are every edge the ask holds. An ask whose row writeAsks has just inserted holds none: its
// mentions are written after its parts, at the end of the batch, and the read of an index the ask
// does not hold yet returns before it reads any reference, so it finds none. An ask that a
// delivery answers (transitionAsk) is one writeAsks indexed, and the read of an indexed ask's
// index reads its references, with the predicate refs.HeldTargets reads them by, in the statement
// that reads its parts' links.
func indexAskParts(ctx context.Context, tx pgx.Tx, ask model.Ask, at time.Time) error {
	partIndex, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID)
	if err != nil {
		return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	reader := refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, seedOrigins)
	parts, err := refs.PlanAskParts(partIndex, reader, ask, at)
	if err != nil {
		return err
	}
	found := text.Refs(reader.Mentions(ask.Question))
	held, _ := partIndex.HeldRefs()
	questionRefs := refs.PlanReplaceFrom(held, "ask", ask.ID, found, &at).SettlingForms()
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		parts.Queue(b)
		questionRefs.Queue(b)
		return nil
	}); err != nil {
		return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	// The index records the parts and leaves their windows to the block-index tick's window arm
	// (refs.queueRecordIndexed), so the seed writes them here as that arm would: a seeded
	// database a server has to window is one it would rewrite.
	if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemAsk, ask.ID); err != nil {
		return fmt.Errorf("write the windows of ask %s: %w", ask.ID, err)
	}
	return nil
}

// askAnswer is the answer an answered ask holds, in the shape the answer route writes
// (api/ask_transitions.go): the answerer, the option it chose when the ask offers any, the text
// it was given and its time. The part index reads the stored answer as a model.AskAnswer, takes
// it as a part of its own and records its answerer as that part's maker (refs.askPartMakers), so
// an answer of another shape would index as a part no answer of the server's ever is. Its time is
// the ask's own, the one time every row and event of a seeded ask carries. The answerer is the
// person a --counts shape names (askPlan.Closer), or the seed's.
func (r *seedRun) askAnswer(ask askPlan, options []model.AskOption) model.AskAnswer {
	selected := []string{}
	if len(options) > 0 {
		selected = []string{options[0].Label}
	}
	given := r.plan.vocabulary.phrase(r.random, 6)
	user := seedAuthor.ID
	if ask.Closer != nil {
		user = ask.Closer.ID
	}
	return model.AskAnswer{User: user, Selected: selected, Text: &given, At: ask.CreatedAt}
}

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
		node, tuples = graphstore.CommentFacts(tuples, comment.ID, actor, comment.CreatedAt, graphstore.NoEvent, anchor, owner,
			r.itemProject(comment.Issue, comment.Document), nil)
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

// writeMessages writes the issue threads and indexes each message's blocks. Every fiftieth
// message is indexed twice, the first time from a body one block longer: that is a reindex under
// a parser reading the same text as fewer blocks, which leaves a message block with a null
// position - the state the view's filter on message_blocks is written for. A shape's message
// settles what it owes the re-index queues in its batch (settleRefsOwed).
func (r *seedRun) writeMessages(ctx context.Context) error {
	return r.inBatches(ctx, "messages", len(r.plan.messages), batchItems, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		mentions := newMentionRows("message")
		// Each message's node goes in before any row of the batch, in its issue's project, as the
		// server's message create writes it; every seeded message is on an issue. The issues'
		// owner locks come first, as for the asks (writeAsks): the window write takes them.
		nodes := make([]graphstore.Node, 0, to-from)
		owners := make([]store.Owner, 0, to-from)
		for index := from; index < to; index++ {
			message := r.plan.messages[index]
			nodes = append(nodes, graphstore.MessageNode(message.ID, r.itemProject(message.Issue, -1), nil, messageAuthor(message), message.CreatedAt))
			owners = append(owners, store.IssueOwner(r.plan.issues[message.Issue].Key))
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("the messages' owners: %w", err)
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return fmt.Errorf("the messages' nodes: %w", err)
		}
		for index := from; index < to; index++ {
			message := r.plan.messages[index]
			mention := ""
			if message.MentionTo >= 0 {
				mention = r.plan.mentionText(message.MentionTo, message.MentionNth)
			}
			body := r.plan.itemBody(r.random, message.Blocks, mention, itemBodyBytes)
			var inReplyTo, repliesTo *string
			if message.InReplyTo >= 0 {
				inReplyTo = &r.plan.messages[message.InReplyTo].ID
			}
			if message.RepliesTo >= 0 {
				node := "message/" + r.plan.messages[message.RepliesTo].ID + "#b1"
				repliesTo = &node
			}
			_, author, err := r.actorOrSeed(message.Author)
			if err != nil {
				return fmt.Errorf("message %s: its author: %w", message.ID, err)
			}
			if _, err := tx.Exec(ctx, `
				insert into messages (id, issue_key, author, body, created_at, in_reply_to, replies_to_block)
				values ($1, $2, $3::jsonb, $4, $5, $6, $7)
			`, message.ID, r.plan.issues[message.Issue].Key, author, body, message.CreatedAt,
				inReplyTo, repliesTo); err != nil {
				return fmt.Errorf("message %s: %w", message.ID, err)
			}
			if message.Reindexed {
				longer := body + "\n\n" + r.plan.vocabulary.phrase(r.random, 12) + "."
				if _, err := refs.IndexItem(ctx, tx, refs.ItemMessage, message.ID, longer, seedOrigins,
					message.CreatedAt, text.ExtractAt(longer, seedOrigins), nil); err != nil {
					return fmt.Errorf("index message %s under the older parser: %w", message.ID, err)
				}
			}
			// The last index runs refs.IndexItem's own steps - the read of the index, its plan
			// and its write phase - so a shape's message can settle its row of refs_forms_owed
			// (settleRefsOwed) in the last statement of that write, which follows every delete of
			// the message's block edges. The batch's mentions and its session mention, written
			// after it, only insert into refs, and only a delete from refs owes that queue
			// (20261117025906), so no write after the settle owes it again.
			located := text.ExtractAt(body, seedOrigins)
			read, err := refs.ReadItemIndex(ctx, tx, refs.ItemMessage, message.ID)
			if err != nil {
				return fmt.Errorf("index message %s: %w", message.ID, err)
			}
			indexing, err := refs.PlanItemIndex(read, refs.ItemMessage, message.ID, body, seedOrigins, message.CreatedAt, located, nil)
			if err != nil {
				return fmt.Errorf("index message %s: %w", message.ID, err)
			}
			if r.settleRefsOwed {
				indexing = indexing.SettlingForms()
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				indexing.Queue(b)
				return nil
			}); err != nil {
				return fmt.Errorf("index message %s: %w", message.ID, err)
			}
			if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemMessage, message.ID); err != nil {
				return fmt.Errorf("write the windows of message %s: %w", message.ID, err)
			}
			mentions.add(message.ID, text.Refs(located), message.CreatedAt)
		}
		if err := mentions.write(ctx, tx); err != nil {
			return err
		}
		if r.settleRefsOwed {
			ids := make([]string, 0, to-from)
			for _, message := range r.plan.messages[from:to] {
				ids = append(ids, message.ID)
			}
			if err := settleGrammarOwed(ctx, tx, refs.ItemMessage, ids); err != nil {
				return err
			}
		}
		return r.writeSessionMention(ctx, tx, from, to)
	})
}

// messageAuthor is who wrote message, as its node holds it: the actor a --counts shape names
// (messagePlan.Author), or the seed's.
func messageAuthor(message messagePlan) model.Actor {
	if message.Author != nil {
		return *message.Author
	}
	return seedAuthor
}

// writeSessionMention writes the one mention whose target is a session. `session` is a node kind
// refs/graph.go's nodeRegistry resolves, but text/refs.go's grammar names no session, so no body
// can write this row: a build that addressed sessions would write it, and the backlink count
// reads `refs` for every kind the registry resolves, so the data set holds one.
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

// mentionRows collects the `refs` rows one batch of items writes. The targets are read out of
// each body by text.ExtractAt and refs.TargetOf, the same reading the server's own indexer makes,
// so the rows are the rows a write of that body would leave.
type mentionRows struct {
	kind                string
	ids, kinds, targets []string
	times               []time.Time
	seen                map[[3]string]struct{}
}

func newMentionRows(kind string) *mentionRows {
	return &mentionRows{kind: kind, seen: map[[3]string]struct{}{}}
}

// add collects the rows mentioned leaves for the item id, which is text.ExtractAt's reading of
// the item's body read as references: the caller already made that reading for the indexer, so
// the body is scanned once.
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

// settleGrammarOwed deletes the rows of refs_grammar_owed that the items ids of kind owe, which
// their inserts owed (20261103205038, 20261103205040), once their batch has read each one's text
// with this build's whole grammar: its block index and its mentions (mentionRows.write). It is
// the settle the server's write of a comment or a message makes in its own transaction, beside the
// refs it inserts (refs.Replacement.Queue), made for the whole batch in one statement, since the
// batch writes those refs in one statement too. Only a write of the item's own row owes that
// queue, so nothing the run writes after it owes the row again.
func settleGrammarOwed(ctx context.Context, tx pgx.Tx, kind refs.ItemKind, ids []string) error {
	if _, err := tx.Exec(ctx, `delete from refs_grammar_owed where kind = $1 and id = any($2::uuid[])`, string(kind), ids); err != nil {
		return fmt.Errorf("settle what the batch's %ss owe refs_grammar_owed: %w", kind, err)
	}
	return nil
}
