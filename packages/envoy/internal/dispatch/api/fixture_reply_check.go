package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The strict check of a historical reply's quoted block. A source reply records the id of the
// block it quotes and that block's stored excerpt, but a copied parent's block ids are its own
// index's, so the id alone may name another block in the copy, and an ordinary reply naming a
// block without a quote is accepted for any current id. The check finds the quoted block by its
// excerpt instead: the copied parent's blocks, as the copy stores them, read with the server's
// excerpt function under the source's origins and again under the copy's. One match is the
// reply's block under the copy's id, whatever the source's; more than one is decided by the
// source's whole block list (matchWholeList). The fixture reply import runs it under the parent's
// owner lock, and envoy-dispatch fixture-reply-check runs it over a whole planned copy before its
// first write.

// The stops the check names.
const (
	replyStopInput      = "INVALID_INPUT"
	replyStopDeleted    = "DELETED_POST"
	replyStopRemoved    = "REMOVED_BLOCK"
	replyStopNoMatch    = "NO_MATCHING_BLOCK"
	replyStopDuplicate  = "DUPLICATE_BLOCKS"
	replyStopNotAMatch  = "COPY_BLOCK_ID_NOT_A_MATCH"
	replyStopOrigins    = "EXCERPT_DIFFERS_UNDER_COPY_ORIGINS"
	replyStopAskPart    = "ASK_PART_ABSENT"
	replyStopNotIndexed = "COPY_PARENT_NOT_INDEXED"
)

// fixtureReplyStop is one named stop of the check.
type fixtureReplyStop struct {
	code, reason string
}

func (s *fixtureReplyStop) Error() string { return s.code + ": " + s.reason }

func replyStop(code, format string, args ...any) *fixtureReplyStop {
	return &fixtureReplyStop{code: code, reason: fmt.Sprintf(format, args...)}
}

// fixtureCopyBlock is one block of a copied parent: its id in the copy and its whole text.
type fixtureCopyBlock struct {
	id, text string
}

// fixtureOrigins is an explicit origins list, canonical first, as text.ServerOrigins reads one.
func fixtureOrigins(list []string) text.Origins {
	if len(list) == 0 {
		return text.ServerOrigins("", nil, nil)
	}
	return text.ServerOrigins(list[0], list[1:], nil)
}

// checkFixtureReplyState stops a quoted block whose source state no copy can show: a removed
// block, or a block of a deleted post, whose text is hidden.
func checkFixtureReplyState(block model.ReplyBlock) *fixtureReplyStop {
	if block.DeletedAt != nil || block.DeletedBy != nil {
		return replyStop(replyStopDeleted, "the quoted post is deleted; its block text is hidden")
	}
	if block.Removed {
		return replyStop(replyStopRemoved, "block %s is removed from the quoted post", block.BlockID)
	}
	return nil
}

// replyBlockMatches is each copied block whose excerpt under the source's origins is the reply's
// stored excerpt, in the copy's order.
func replyBlockMatches(block model.ReplyBlock, copied []fixtureCopyBlock, source text.Origins) []fixtureCopyBlock {
	matches := []fixtureCopyBlock{}
	for _, candidate := range copied {
		if refs.BlockExcerpt(candidate.text, source) == block.Text {
			matches = append(matches, candidate)
		}
	}
	return matches
}

// chooseFixtureReplyBlock answers the copy's id of the block a reply quotes among matches
// (replyBlockMatches). With no want, it is the one match, and more than one waits on the source's
// whole block list; a want, the id that list answered, must be a match, and is then the block.
// The chosen block's excerpt under the copy's origins must be the reply's too.
func chooseFixtureReplyBlock(block model.ReplyBlock, matches []fixtureCopyBlock, want string, copyOrigins text.Origins) (string, *fixtureReplyStop) {
	if len(matches) == 0 {
		return "", replyStop(replyStopNoMatch, "no copied block of the quoted post has the reply's stored excerpt")
	}
	chosen := fixtureCopyBlock{}
	switch {
	case want == "" && len(matches) > 1:
		return "", replyStop(replyStopDuplicate, "%d copied blocks have the reply's stored excerpt; the source's whole block list decides", len(matches))
	case want == "":
		chosen = matches[0]
	default:
		for _, match := range matches {
			if match.id == want {
				chosen = match
			}
		}
		if chosen.id == "" {
			return "", replyStop(replyStopNotAMatch, "copied block %s is not one whose excerpt is the reply's", want)
		}
	}
	if refs.BlockExcerpt(chosen.text, copyOrigins) != block.Text {
		return "", replyStop(replyStopOrigins, "copied block %s's excerpt under the copy's origins is not the reply's", chosen.id)
	}
	return chosen.id, nil
}

// fixtureReplyNode is a quoted block's node read apart: the kind and source id of the post it is
// part of, and the block's id, which must be the one reply_block names.
func fixtureReplyNode(block model.ReplyBlock) (refs.ItemKind, string, string, *fixtureReplyStop) {
	kind, owner, blockID, ok := refs.ParseItemBlockNode(block.Node)
	if !ok || blockID == "" || blockID != block.BlockID {
		return "", "", "", replyStop(replyStopInput, "reply_block.node %q and block_id %q name no one block", block.Node, block.BlockID)
	}
	return kind, owner, blockID, nil
}

// copiedAskParts is each part of the ask as its copy indexes it: its parts in order and the ids
// a fresh index gives them (refs.AskParts, itemblocks.Align), with the id the approved ask row
// names for each, "" for the question, whose id no row names.
func copiedAskParts(ask model.Ask) (parts []itemblocks.Block, copyIDs, sourceIDs []string) {
	parts = refs.AskParts(ask)
	copyIDs, _ = itemblocks.Align(nil, parts, 1, []string{refs.AskAnswerPart})
	sourceIDs = make([]string, len(parts))
	for index, option := range ask.Options {
		sourceIDs[index+1] = option.ID
	}
	if ask.Answer != nil {
		sourceIDs[len(parts)-1] = ask.Answer.ID
	}
	return parts, copyIDs, sourceIDs
}

// checkFixtureAskPart maps a reply under an ask by the part id the approved ask row names, to
// the id the copy's fresh index gives that part, and holds that part's text to the reply's
// excerpt as a body block's is held.
func checkFixtureAskPart(block model.ReplyBlock, ask model.Ask, source, copyOrigins text.Origins) (string, *fixtureReplyStop) {
	parts, copyIDs, sourceIDs := copiedAskParts(ask)
	for index, id := range sourceIDs {
		if id == "" || id != block.BlockID {
			continue
		}
		part := []fixtureCopyBlock{{id: copyIDs[index], text: parts[index].Text}}
		return chooseFixtureReplyBlock(block, replyBlockMatches(block, part, source), copyIDs[index], copyOrigins)
	}
	return "", replyStop(replyStopAskPart, "the approved ask row names no part %s", block.BlockID)
}

// checkCopiedReplyParent runs the check against the copied parent this transaction holds under
// its owner lock, and answers the copy's id of the quoted block: a comment's or a message's
// current blocks as its index places them, or the part of an ask want names (the source's id
// where want is empty).
func checkCopiedReplyParent(
	ctx context.Context, tx pgx.Tx, reply *fixtureReplyBlockWrite, copyOrigins text.Origins,
) (string, *fixtureReplyStop) {
	block := reply.block
	if stop := checkFixtureReplyState(block); stop != nil {
		return "", stop
	}
	if reply.kind == refs.ItemAsk {
		id := reply.want
		if id == "" {
			id = block.BlockID
		}
		current, err := refs.CurrentItemBlockText(ctx, tx, refs.ItemAsk, "ask/"+reply.parentID+"#"+id)
		if err != nil {
			return "", replyStop(replyStopInput, "read part %s of the copied ask: %v", id, err)
		}
		if current == "" {
			return "", replyStop(replyStopAskPart, "the copied ask holds no part %s", id)
		}
		part := []fixtureCopyBlock{{id: id, text: current}}
		return chooseFixtureReplyBlock(block, replyBlockMatches(block, part, reply.origins), id, copyOrigins)
	}
	stored, err := readItemBlockRows(ctx, tx, reply.kind, reply.parentID)
	if err != nil {
		return "", replyStop(replyStopInput, "read the copied %s %s: %v", reply.kind, reply.parentID, err)
	}
	placed, indexed, err := indexedBlocks(reply.kind, reply.parentID, stored)
	if err != nil || !indexed {
		return "", replyStop(replyStopNotIndexed, "the copied %s %s holds no index of its stored body", reply.kind, reply.parentID)
	}
	copied := make([]fixtureCopyBlock, len(placed))
	for index, current := range placed {
		copied[index] = fixtureCopyBlock{id: current.row.blockID, text: current.text}
	}
	return chooseFixtureReplyBlock(block, replyBlockMatches(block, copied, reply.origins), reply.want, copyOrigins)
}

// fixtureReplyBlockWrite is a fixture reply's quoted block once its request is read: the kind and
// copy id of the post it is part of, the source's reply_block, the source's origins, and want,
// the copy's block id envoy-dispatch fixture-reply-check answered ("" where none was named).
type fixtureReplyBlockWrite struct {
	kind     refs.ItemKind
	parentID string
	block    model.ReplyBlock
	origins  text.Origins
	want     string
}

// readFixtureReplyBlock reads a fixture reply's quoted block before any write. direct is, by the
// kind of post a reply can quote, the copy of the post the reply's record says it answers; the
// block's node must name that post.
func readFixtureReplyBlock(
	record, id, sourceID string, read *replyBlockRead, originsList []string, copyBlockID *string,
	mapped map[string]string, direct map[refs.ItemKind]*string,
) (*fixtureReplyBlockWrite, error) {
	refuse := func(stop *fixtureReplyStop) error { return fixtureReplyRefusal(record, id, sourceID, stop) }
	if read == nil {
		if copyBlockID != nil {
			return nil, refuse(replyStop(replyStopInput, "copy_block_id requires reply_block"))
		}
		return nil, nil
	}
	block := read.ReplyBlock
	if originsList == nil {
		return nil, refuse(replyStop(replyStopInput, "source_origins is required with reply_block"))
	}
	if copyBlockID != nil && *copyBlockID == "" {
		return nil, refuse(replyStop(replyStopInput, "copy_block_id names no block"))
	}
	if (block.Quote == nil) != (block.Occurrence == nil) {
		return nil, refuse(replyStop(replyStopInput, "reply_block.quote and occurrence are stored together"))
	}
	if stop := checkFixtureReplyState(block); stop != nil {
		return nil, refuse(stop)
	}
	kind, owner, _, stop := fixtureReplyNode(block)
	if stop != nil {
		return nil, refuse(stop)
	}
	from, err := importedUUID(record+".reply_block.node", owner)
	if err != nil {
		return nil, err
	}
	parent := direct[kind]
	copied, found := mapped[string(kind)+"/"+from]
	if parent == nil || !found || copied != *parent {
		return nil, refuse(replyStop(replyStopInput, "reply_block.node names %s %s, which is not the post the reply answers", kind, from))
	}
	return &fixtureReplyBlockWrite{kind: kind, parentID: copied, block: block, origins: fixtureOrigins(originsList), want: deref(copyBlockID)}, nil
}

// fixtureReplyRefusal is a stop as the fixture import answers it: 400 ARTIFACT_INPUT naming the
// copied reply, its source and the stop.
func fixtureReplyRefusal(record, id, sourceID string, stop *fixtureReplyStop) error {
	return errorf(apicode.ArtifactInput, "%s %s (source %s): %s", record, id, sourceID, stop.Error())
}

// fixtureBlockMapping is the source's id of a reply's quoted block and the copy's id it was
// written against, which a fixture receipt returns to its caller and the helper keeps nowhere.
type fixtureBlockMapping struct {
	Source string `json:"source" required:"true"`
	Copy   string `json:"copy" required:"true"`
}

// replyBlockMapping is the mapping of a fixture reply's quoted block, stored the block the reply
// was written against; nil for a reply that quotes no block.
func replyBlockMapping(reply *fixtureReplyBlockWrite, stored *model.ReplyBlock) *fixtureBlockMapping {
	if reply == nil || stored == nil {
		return nil
	}
	return &fixtureBlockMapping{Source: reply.block.BlockID, Copy: stored.BlockID}
}
