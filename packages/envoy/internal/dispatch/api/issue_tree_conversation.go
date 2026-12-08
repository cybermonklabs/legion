package api

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Which items of an issue are its conversation, the back-and-forth a person and the issue's agents
// had, and so stand in its tree. An ask always is one. A comment or a message is one when a person
// wrote it, or when it sits in a thread a person wrote in. Any other comment or message an agent
// wrote - a status note, a round report, a handoff remark - is not, and neither is a message of the
// Legion daemon's own session, wherever it sits, nor any message of a thread whose root that
// session posted, whoever wrote it, a person's reply included.
//
// A person is an author of kind `user`. A thread a person wrote in is, for a comment, the comments
// of one head - the comment its reply_to chain climbs to - or, for a comment in an ask's thread
// (ask_id), the comments of that ask; a person wrote in an ask's thread too where the ask is
// theirs, a person answered it, or a person declined it with a note of their own, which an agent's
// reply under it answers (a decline with no note holds no words, and is none). For a message it is
// the messages of one root, the message its in_reply_to chain climbs to.
//
// The read classifies the rows it already holds and the ask node's current answered_by and
// resolution facts, since an ask's answer is held on its node alone.

// treeAsk holds an issue ask's identity, question, author and optional document/block placement.
type treeAsk struct {
	id, question      string
	author            model.Actor
	artifactID, block string
}

// issueTreeAsksStatement reads the issue's asks in creation order.
const issueTreeAsksStatement = `select k.id::text, k.question, k.author, k.block_artifact_id::text, k.block_id
	from asks k where k.issue_key = $1 order by k.created_at, k.id`

// readTreeAsks reads every ask of the issue (issueTreeAsksStatement).
func (b *issueTreeBuilder) readTreeAsks() ([]treeAsk, error) {
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, issueTreeAsksStatement, b.key)
	if err != nil {
		return nil, fmt.Errorf("read the asks of %s: %w", b.key, err)
	}
	defer rows.Close()
	var asks []treeAsk
	for rows.Next() {
		var ask treeAsk
		var author []byte
		var artifactID, block *string
		if err := rows.Scan(&ask.id, &ask.question, &author, &artifactID, &block); err != nil {
			return nil, fmt.Errorf("read an ask of %s: %w", b.key, err)
		}
		if err := json.Unmarshal(author, &ask.author); err != nil {
			return nil, fmt.Errorf("read the author of ask %s of %s: %w", ask.id, b.key, err)
		}
		if artifactID != nil && block != nil {
			ask.artifactID, ask.block = *artifactID, *block
		}
		asks = append(asks, ask)
	}
	return asks, rows.Err()
}

// treePersonAuthor reports whether actor is a person.
func treePersonAuthor(actor model.Actor) bool { return actor.Kind == "user" }

// treeDaemonAuthor reports whether actor is the Legion daemon's own session, the one its status
// and lifecycle messages are written under (legion-daemon:<PROJECT>).
func treeDaemonAuthor(actor model.Actor) bool {
	return actor.Kind == "session" && strings.HasPrefix(actor.ID, legionDaemonSessionPrefix)
}

// conversationComments is the comments of comments, every comment of the issue, that are its
// conversation, in their order: each a person wrote, and each in a thread a person wrote in (the
// thread of a comment is the ask its reply_to chain reaches, else the comment the chain climbs to,
// at most refs.IssueDepthCap links up). An ask's thread also qualifies when its author, answer
// or declined note is a person's (voiceAskThreads).
func (b *issueTreeBuilder) conversationComments(comments []model.Comment, asks []treeAsk) ([]model.Comment, error) {
	byID := make(map[string]model.Comment, len(comments))
	for _, comment := range comments {
		byID[comment.ID] = comment
	}
	threadOf := func(comment model.Comment) string {
		for range refs.IssueDepthCap {
			if comment.AskID != nil {
				return "ask:" + *comment.AskID
			}
			if comment.ReplyTo == nil {
				break
			}
			parent, held := byID[*comment.ReplyTo]
			if !held {
				return "comment:" + *comment.ReplyTo
			}
			comment = parent
		}
		return "comment:" + comment.ID
	}
	voiced := map[string]bool{}
	threads := make([]string, len(comments))
	for index, comment := range comments {
		threads[index] = threadOf(comment)
		if treePersonAuthor(comment.Author) {
			voiced[threads[index]] = true
		}
	}
	authors := make(map[string]model.Actor, len(asks))
	for _, ask := range asks {
		authors[ask.id] = ask.author
	}
	asked := map[string]bool{}
	var pending []string
	for index, comment := range comments {
		thread := threads[index]
		if treePersonAuthor(comment.Author) || voiced[thread] || asked[thread] {
			continue
		}
		if askID, isAsk := strings.CutPrefix(thread, "ask:"); isAsk {
			asked[thread] = true
			if treePersonAuthor(authors[askID]) {
				voiced[thread] = true
			} else {
				pending = append(pending, askID)
			}
		}
	}
	if err := b.voiceAskThreads(pending, voiced); err != nil {
		return nil, err
	}
	conversation := make([]model.Comment, 0, len(comments))
	for index, comment := range comments {
		if treePersonAuthor(comment.Author) || voiced[threads[index]] {
			conversation = append(conversation, comment)
		}
	}
	return conversation, nil
}

// voiceAskThreads reads answered_by for all unvoiced, non-person-authored ask threads, then
// resolution only for those with no person answer. It retains CurrentOut's per-end latest
// assertion and tuple validation, and CurrentValue's single latest value, retracted or not.
func (b *issueTreeBuilder) voiceAskThreads(ids []string, voiced map[string]bool) error {
	if len(ids) == 0 {
		return nil
	}
	answerError := func(id string, err error) error {
		return fmt.Errorf("read who answered ask %s of %s: %w", id, b.key, err)
	}
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, `
		select seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted
		from (`+graphstore.CurrentTupleRead(`t.from_id, t.to_kind, t.to_id`,
		`t.seq, t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.who, t.source_event, t.legacy_source_seq, t.asserted`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = any($1::text[])
			and t.kind = '`+graphstore.TupleAnsweredBy+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`) newest
		where asserted
		order by from_id, to_kind, to_id`, ids)
	if err != nil {
		return answerError(ids[0], fmt.Errorf("read current relations out of %s/%s: %w", graphstore.KindAsk, ids[0], err))
	}
	// Keep errors by ask until its turn below: an earlier resolution failure must still
	// precede a later ask's malformed tuple, as in the individual readers.
	var answerErrors map[string]error
	for rows.Next() {
		var tuple graphstore.Tuple
		var who []byte
		if err := rows.Scan(&tuple.Seq, &tuple.FromKind, &tuple.FromID, &tuple.Kind, &tuple.ToKind,
			&tuple.ToID, &tuple.At, &who, &tuple.SourceEvent, &tuple.LegacySourceSeq, &tuple.Asserted); err != nil {
			rows.Close()
			return answerError(tuple.FromID, fmt.Errorf("read tuple: %w", err))
		}
		if err := json.Unmarshal(who, &tuple.Who); err != nil {
			if answerErrors[tuple.FromID] == nil {
				if answerErrors == nil {
					answerErrors = map[string]error{}
				}
				answerErrors[tuple.FromID] = fmt.Errorf("decode tuple writer: %w", err)
			}
		}
		if tuple.ToKind == graphstore.KindPerson {
			voiced["ask:"+tuple.FromID] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return answerError(ids[0], fmt.Errorf("read tuples: %w", err))
	}
	var unresolved []string
	for _, id := range ids {
		if answerErrors[id] != nil {
			// CurrentOut validates every tuple before the person-answer shortcut.
			break
		}
		if !voiced["ask:"+id] {
			unresolved = append(unresolved, id)
		}
	}
	resolutions := map[string]string{}
	if len(unresolved) > 0 {
		rows, err := b.s.deps.Store.Pool.Query(b.ctx, `
			select from_id, to_id from (`+graphstore.CurrentTupleRead(`t.from_id`,
			`t.from_id, t.to_id, t.asserted`,
			`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = any($1::text[])
				and t.kind = '`+graphstore.TupleResolution+`' and t.to_kind = '`+graphstore.KindValue+`'`)+`) newest
			where asserted`, unresolved)
		if err != nil {
			return fmt.Errorf("read attribute %s of %s/%s: %w", graphstore.TupleResolution, graphstore.KindAsk, unresolved[0], err)
		}
		for rows.Next() {
			var id, written string
			if err := rows.Scan(&id, &written); err != nil {
				rows.Close()
				return fmt.Errorf("read attribute %s of %s/%s: %w", graphstore.TupleResolution, graphstore.KindAsk, id, err)
			}
			resolutions[id] = written
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return fmt.Errorf("read attribute %s of %s/%s: %w", graphstore.TupleResolution, graphstore.KindAsk, unresolved[0], err)
		}
	}
	for _, id := range ids {
		if err := answerErrors[id]; err != nil {
			return answerError(id, err)
		}
		var resolution model.AskResolution
		if err := json.Unmarshal([]byte(resolutions[id]), &resolution); err == nil &&
			resolution.Kind == model.AskResolutionDeclined && treePersonAuthor(resolution.Actor) && strings.TrimSpace(resolution.Reason) != "" {
			voiced["ask:"+id] = true
		}
	}
	return nil
}

// conversationMessages is the messages of messages, every message of the issue, that are its
// conversation: each that is no message of the Legion daemon's session and of no thread whose root
// that session posted, and that a person wrote or whose thread (the root its in_reply_to chain
// climbs to, at most refs.IssueDepthCap links up) a person wrote in.
func conversationMessages(messages []model.Message) []model.Message {
	byID := make(map[string]model.Message, len(messages))
	for _, message := range messages {
		byID[message.ID] = message
	}
	rootOf := func(message model.Message) model.Message {
		for range refs.IssueDepthCap {
			if message.InReplyTo == nil {
				break
			}
			parent, held := byID[*message.InReplyTo]
			if !held {
				break
			}
			message = parent
		}
		return message
	}
	roots := make([]model.Message, len(messages))
	voiced := map[string]bool{}
	for index, message := range messages {
		roots[index] = rootOf(message)
		if treePersonAuthor(message.Author) {
			voiced[roots[index].ID] = true
		}
	}
	conversation := make([]model.Message, 0, len(messages))
	for index, message := range messages {
		root := roots[index]
		if treeDaemonAuthor(message.Author) || treeDaemonAuthor(root.Author) {
			continue
		}
		if treePersonAuthor(message.Author) || voiced[root.ID] {
			conversation = append(conversation, message)
		}
	}
	return conversation
}

// commentsOnReturnedText retains admitted conversation and, as context, every otherwise
// unvoiced comment thread anchored in returned typed text. It does not open other documents or
// recursively import the context of the text it finds.
func (b *issueTreeBuilder) commentsOnReturnedText(comments, conversation []model.Comment) ([]model.Comment, map[string]bool) {
	admitted := make(map[string]bool, len(conversation))
	for _, comment := range conversation {
		admitted[comment.ID] = true
	}
	byID := make(map[string]model.Comment, len(comments))
	for _, comment := range comments {
		byID[comment.ID] = comment
	}
	onText := map[string]bool{}
	kept := make([]model.Comment, 0, len(comments))
	for _, comment := range comments {
		if admitted[comment.ID] {
			kept = append(kept, comment)
			continue
		}
		parent := comment
		for range refs.IssueDepthCap {
			anchor := parent.Anchor
			if anchor != nil && !anchor.Orphaned && anchor.BlockID != nil {
				if target, held := b.textTargets[[2]string{anchor.ArtifactID, *anchor.BlockID}]; held {
					if _, visible := b.nodes[target]; visible {
						onText[comment.ID] = true
						kept = append(kept, comment)
					}
				}
				break
			}
			if parent.ReplyTo == nil {
				break
			}
			above, held := byID[*parent.ReplyTo]
			if !held {
				break
			}
			parent = above
		}
	}
	return kept, onText
}

// treeCommentParent is the node a comment stands under in the tree, read off the facts its row
// holds: the comment its request answered (answers), else the head of its thread (reply_to), else
// its ask (ask_id). It answers false for a comment that names none of them, which stands where
// the existing comment loader places it, its document or its issue. The block a reply names
// (replies_to_block) is never its parent: the tree answers it as the reply's pointer
// (issueTreeBuilder.resolveReplyBlocks). The shared loaders' ordering stays unchanged.
func treeCommentParent(comment model.Comment) (refs.Target, bool) {
	switch {
	case comment.Answers != nil:
		return refs.Target{Kind: graphstore.KindComment, ID: *comment.Answers}, true
	case comment.ReplyTo != nil:
		return refs.Target{Kind: graphstore.KindComment, ID: *comment.ReplyTo}, true
	case comment.AskID != nil:
		return refs.Target{Kind: graphstore.KindAsk, ID: *comment.AskID}, true
	}
	return refs.Target{}, false
}

// treeMessageParent is the node an issue's message stands under in the tree: the message it
// answers (in_reply_to), else the issue. A direct message has no issue and is no node of a tree.
func treeMessageParent(message model.Message, issue refs.Target) refs.Target {
	if message.InReplyTo != nil {
		return refs.Target{Kind: graphstore.KindMessage, ID: *message.InReplyTo}
	}
	return issue
}

// recordReply keeps the tree's own parent of a conversation node and the block it names, which
// resolveItems, resolveContexts and resolveReplyBlocks read.
func (b *issueTreeBuilder) recordReply(target, parent refs.Target, chosen bool, block *string) {
	if chosen {
		b.replied[target] = parent
	}
	if block != nil {
		b.replyBlocks[target] = *block
	}
}
