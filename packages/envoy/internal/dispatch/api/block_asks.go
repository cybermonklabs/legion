package api

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// read the block, and the question and the options each where the document's are not the row's
// (docs.AskBlockRendering.Matching). A reader with no sources reads every text from its row.
func (r *displayTreeReader) resolveNativeAsks() error {
	if len(r.nativeAsks) == 0 {
		return nil
	}
	renderings, err := r.readAskRenderings()
	if err != nil {
		return err
	}
	for _, read := range r.nativeAsks {
		var question docs.AskTextRendering
		var options []docs.AskOptionRendering
		if block, held := renderings[read.artifactID][read.blockID]; held {
			rows := make([]model.AskOption, len(read.options))
			for index, option := range read.options {
				rows[index] = model.AskOption{Label: option.label.text, Description: option.description.text}
			}
			question, options = block.Matching(read.question.text, rows)
		}
		r.nativeInto(read.mode, read.question, question)
		for index, option := range read.options {
			var native docs.AskOptionRendering
			if options != nil {
				native = options[index]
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

// askQuestionRead is a copy of the question of the ask askID that a read shows - the question a
// reply's event carries, a person decision's text, the question part of a block ask - whose
// drawing turns on whether that ask is a block ask (askQuestion).
type askQuestionRead struct {
	askID string
	block bool
	mode  pmdoc.DisplayMode
	text  string
	into  func(json.RawMessage)
}

// askQuestion registers text, a copy of the question of the ask askID, to be read in mode: where
// that ask is a block ask, as each read of the ask draws its question (blockAsk), and else in
// this build's input grammar, the one the request that wrote the question was read in. Which asks
// are block asks, and their blocks, are read at resolve, in one query for the whole read
// (resolveAskQuestions). block says the caller read the ask as a block ask already: where the
// query finds no block for it, or the reader has no sources to query, its question is still read
// as the flat text it is (pmdoc.UnstampedRead).
func (r *displayTreeReader) askQuestion(mode pmdoc.DisplayMode, askID string, block bool, text string, into func(json.RawMessage)) {
	if r != nil && text != "" {
		r.askQuestions = append(r.askQuestions, askQuestionRead{askID: askID, block: block, mode: mode, text: text, into: into})
	}
}

// resolveAskQuestions registers every question askQuestion took. It hands a block ask's to
// blockAsk, so it runs before resolveNativeAsks.
func (r *displayTreeReader) resolveAskQuestions() error {
	if len(r.askQuestions) == 0 {
		return nil
	}
	blocks, err := r.readBlockAskPlaces()
	if err != nil {
		return err
	}
	for _, read := range r.askQuestions {
		place, block := blocks[read.askID]
		if !block {
			r.intoGrammar(read.mode, read.into, read.text, pmdoc.UnstampedRead(read.block).Grammar())
			continue
		}
		r.blockAsk(read.mode, place.artifactID, place.blockID, blockAskText{text: read.text, assign: read.into}, nil)
	}
	return nil
}

// blockAskPlace is where a block ask's block stands: its document, nil where the row names none,
// and the block's id.
type blockAskPlace struct {
	artifactID *string
	blockID    string
}

// readBlockAskPlaces is the block of each of the asks askQuestion took that is a block ask, read
// in one query.
func (r *displayTreeReader) readBlockAskPlaces() (map[string]blockAskPlace, error) {
	if r.sources == nil {
		return nil, nil
	}
	ids := make([]string, len(r.askQuestions))
	for index, read := range r.askQuestions {
		ids[index] = read.askID
	}
	rows, err := r.sources.deps.Store.Pool.Query(r.ctx,
		`select id::text, block_artifact_id::text, block_id from asks where id = any($1::uuid[]) and block_id is not null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read which asks are block asks: %w", err)
	}
	defer rows.Close()
	places := map[string]blockAskPlace{}
	for rows.Next() {
		var id string
		var place blockAskPlace
		if err := rows.Scan(&id, &place.artifactID, &place.blockID); err != nil {
			return nil, fmt.Errorf("read which asks are block asks: %w", err)
		}
		places[id] = place
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which asks are block asks: %w", err)
	}
	return places, nil
}
