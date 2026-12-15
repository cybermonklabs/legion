package api

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// blockAskText is one text of a block ask a read shows: the row's flat text, and assign, which
// takes its tree. A zero blockAskText is a text the read does not show.
type blockAskText struct {
	text   string
	assign func(json.RawMessage)
}

// blockAskOption is one option of a block ask a read shows: its row's label and description.
type blockAskOption struct {
	label, description blockAskText
}

// fieldText is text shown in field.
func fieldText(field *displaymodel.DisplayTree, text string) blockAskText {
	return blockAskText{text: text, assign: func(tree json.RawMessage) { *field = displaymodel.DisplayTree(tree) }}
}

// optionFields is the options of reads, each shown in its own label and description fields.
func optionFields(reads []askOptionRead) []blockAskOption {
	options := make([]blockAskOption, len(reads))
	for index := range reads {
		read := &reads[index]
		options[index] = blockAskOption{
			label:       fieldText(&read.LabelTree, read.Label),
			description: fieldText(&read.DescriptionTree, read.Description),
		}
	}
	return options
}

// nativeAskRead is a block ask whose texts a read shows in mode, whose trees its document's block
// can give (resolveNativeAsks): its question, where the read shows it, and its options.
type nativeAskRead struct {
	artifactID, blockID string
	mode                pmdoc.DisplayMode
	question            blockAskText
	options             []blockAskOption
}

// blockAsk registers the question and the options of the block ask of blockID in the document
// artifactID names, read in mode. A read that does not know the document reads each text from
// the row.
func (r *displayTreeReader) blockAsk(mode pmdoc.DisplayMode, artifactID *string, blockID string, question blockAskText, options []blockAskOption) {
	if r == nil {
		return
	}
	if artifactID == nil {
		r.flatInto(mode, question)
		for _, option := range options {
			r.flatInto(mode, option.label)
			r.flatInto(mode, option.description)
		}
		return
	}
	r.nativeAsks = append(r.nativeAsks, nativeAskRead{
		artifactID: *artifactID, blockID: blockID, mode: mode, question: question, options: options,
	})
}

// blockAskFields is blockAsk for a read that shows the question in question, nil for none, and
// each option in its own fields of options, read in the reader's mode.
func (r *displayTreeReader) blockAskFields(artifactID *string, blockID string, question *displaymodel.DisplayTree, questionText string, options []askOptionRead) {
	if r == nil {
		return
	}
	var shown blockAskText
	if question != nil {
		shown = fieldText(question, questionText)
	}
	r.blockAsk(r.mode, artifactID, blockID, shown, optionFields(options))
}

// resolveNativeAsks registers the trees of each block ask's question and options. The document's
// block is a source of formulas, never of other drawing: the question, and an option's label and
// description each, draw from the document only where that text holds a formula, and otherwise
// from the row's flat text (flatInto); a build that creates math writes every line in the math
// grammar, so the grammar decides nothing. Every text draws from its row where the document no
// longer holds its block - a retracted ask keeps its block pointer - and where settlement cannot
// read the block; the question where the document's question is not the row's, and the options
// where the document's options are not the row's, since the row follows the document only when
// settlement writes it. A reader with no sources reads every text from its row.
func (r *displayTreeReader) resolveNativeAsks() error {
	if len(r.nativeAsks) == 0 {
		return nil
	}
	renderings, err := r.readAskRenderings()
	if err != nil {
		return err
	}
	for _, read := range r.nativeAsks {
		block, held := renderings[read.artifactID][read.blockID]
		var question docs.AskTextRendering
		if held && block.QuestionText == read.question.text {
			question = block.Question
		}
		r.nativeInto(read.mode, read.question, question)
		options := held && slices.EqualFunc(block.Options, read.options, func(native docs.AskOptionRendering, option blockAskOption) bool {
			return native.Option.Label == option.label.text && native.Option.Description == option.description.text
		})
		for index, option := range read.options {
			var native docs.AskOptionRendering
			if options {
				native = block.Options[index]
			}
			r.nativeInto(read.mode, option.label, native.Label)
			r.nativeInto(read.mode, option.description, native.Description)
		}
	}
	return nil
}

// nativeInto registers text as the document's text where that text holds a formula, in the
// grammar its render wrote, and as the row's flat text otherwise; a zero rendering holds none.
func (r *displayTreeReader) nativeInto(mode pmdoc.DisplayMode, text blockAskText, native docs.AskTextRendering) {
	if text.assign == nil {
		return
	}
	if native.Formula {
		r.intoGrammar(mode, text.assign, native.Markdown, pmdoc.DisplayRenderingGrammar(native.Read.Math))
		return
	}
	r.flatInto(mode, text)
}

// flatInto registers text, the flat text of a document's block - a block ask's row's question or
// option - read in the flat-text grammar (pmdoc.DisplayFlatTextGrammar).
func (r *displayTreeReader) flatInto(mode pmdoc.DisplayMode, text blockAskText) {
	if text.assign != nil {
		r.intoGrammar(mode, text.assign, text.text, pmdoc.DisplayFlatTextGrammar())
	}
}

// readAskRenderings reads the block of every block ask this read shows, by document and block
// id, reading each document once for all of its asks: at a cut, the version the cut shows.
func (r *displayTreeReader) readAskRenderings() (map[string]map[string]docs.AskBlockRendering, error) {
	renderings := map[string]map[string]docs.AskBlockRendering{}
	if r.sources == nil {
		return renderings, nil
	}
	blocks := map[string][]string{}
	for _, read := range r.nativeAsks {
		blocks[read.artifactID] = append(blocks[read.artifactID], read.blockID)
	}
	_, atCut := asof.CutFrom(r.ctx)
	for artifactID, blockIDs := range blocks {
		if atCut {
			markdown, _, stamp, _, err := r.sources.versionAtTheCut(r.ctx, artifactID, false)
			if err != nil {
				return nil, fmt.Errorf("read native ask texts: %w", err)
			}
			renderings[artifactID] = docs.AskBlockRenderings(markdown, blockIDs, stamp)
			continue
		}
		byBlock, err := r.sources.deps.Docs.AskRenderings(r.ctx, artifactID, blockIDs)
		if err != nil {
			return nil, fmt.Errorf("read native ask texts: %w", err)
		}
		renderings[artifactID] = byBlock
	}
	return renderings, nil
}

// askTextRead is a copy of one text of the ask askID that a read shows - its question, carried
// by a reply's event - whose grammar turns on whether that ask is a block ask (askText).
type askTextRead struct {
	askID string
	mode  pmdoc.DisplayMode
	text  string
	into  func(json.RawMessage)
}

// askText registers text, a copy of a text of the ask askID, to be read in mode: in the flat-text
// grammar where that ask is a block ask, whose texts are its block's flat text, and else in this
// build's grammar for unstamped text, the one the request that wrote the ask's text was read in.
// Which asks are block asks is read at resolve, in one query for the whole read
// (resolveAskTexts); a reader with no sources cannot read it and takes no ask for a block ask.
func (r *displayTreeReader) askText(mode pmdoc.DisplayMode, askID, text string, into func(json.RawMessage)) {
	if r != nil && text != "" {
		r.askTexts = append(r.askTexts, askTextRead{askID: askID, mode: mode, text: text, into: into})
	}
}

// resolveAskTexts registers every text askText took, in its ask's grammar.
func (r *displayTreeReader) resolveAskTexts() error {
	if len(r.askTexts) == 0 {
		return nil
	}
	blocks, err := r.readBlockAsks()
	if err != nil {
		return err
	}
	for _, read := range r.askTexts {
		grammar := pmdoc.DisplayGrammarNow()
		if blocks[read.askID] {
			grammar = pmdoc.DisplayFlatTextGrammar()
		}
		r.intoGrammar(read.mode, read.into, read.text, grammar)
	}
	return nil
}

// readBlockAsks is which of the asks askText took are block asks, read in one query.
func (r *displayTreeReader) readBlockAsks() (map[string]bool, error) {
	if r.sources == nil {
		return nil, nil
	}
	ids := make([]string, len(r.askTexts))
	for index, read := range r.askTexts {
		ids[index] = read.askID
	}
	rows, err := r.sources.deps.Store.Pool.Query(r.ctx, `select id::text from asks where id = any($1::uuid[]) and block_id is not null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read which asks are block asks: %w", err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which asks are block asks: %w", err)
	}
	held := make(map[string]bool, len(blocks))
	for _, id := range blocks {
		held[id] = true
	}
	return held, nil
}
