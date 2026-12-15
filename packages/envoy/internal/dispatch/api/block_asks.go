package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// blockAskText is one text of a block ask a read shows: the row's flat text, and assign, which
// takes its tree. A zero blockAskText is a text the read does not show. hidden is the Start of each
// task-form comment a copy's tree leaves out where it is read as the flat text it is (flatInto),
// for an edge's excerpt (askQuestionHeadWithout).
type blockAskText struct {
	text   string
	assign func(json.RawMessage)
	hidden []int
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
// can give (resolveNativeAsks): its question, where the read shows it, and its options. copy says
// the question is a copy another read shows (askQuestionHead), which a failed read of the document
// draws from its row rather than failing the read.
type nativeAskRead struct {
	artifactID, blockID string
	mode                pmdoc.DisplayMode
	question            blockAskText
	options             []blockAskOption
	copy                bool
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
// (docs.AskBlockRendering.Matching). A reader with no sources reads every text from its row. A
// failed read of the documents fails the read, but for a reader whose every block ask is a copy
// (nativeAskRead.copy): that one is logged, and every copy drawn from its row (copiesDrawFlat).
func (r *displayTreeReader) resolveNativeAsks() error {
	if len(r.nativeAsks) == 0 {
		return nil
	}
	renderings, err := r.readAskRenderings()
	if err != nil {
		if slices.ContainsFunc(r.nativeAsks, func(read nativeAskRead) bool { return !read.copy }) || !r.copiesDrawFlat(err) {
			return err
		}
		slog.Warn("dispatch: read the documents of the block asks a read copies failed; drawing each copy from its row",
			"asks", len(r.nativeAsks), "error", err)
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
// option - read in the flat-text grammar (pmdoc.DisplayFlatTextGrammar). A copy whose tree leaves
// task-form comments out (blockAskText.hidden) is read as the cut it is, as an edge's excerpt is
// (excerptTreeWithout): the positions count the bytes of the same text.
func (r *displayTreeReader) flatInto(mode pmdoc.DisplayMode, text blockAskText) {
	switch {
	case text.assign == nil:
	case len(text.hidden) > 0:
		text.assign(json.RawMessage(excerptTreeWithout(mode, text.text, blockTreeSource{read: pmdoc.FlatTextRead()}, text.hidden)))
	default:
		r.intoGrammar(mode, text.assign, text.text, pmdoc.DisplayFlatTextGrammar())
	}
}

// readAskRenderings reads the block of every block ask this read shows, by document and block
// id, reading each document once for all of its asks: at a cut, the version the cut shows. A
// document's read fails it only where docs.Service.AskRenderings fails; at a cut, only where the
// store does not answer the version's read. A version that holds no text (versionAtTheCut's
// refusal) gives no block and is logged with the document's id, as a version that does not parse
// gives none (docs.AskBlockRenderings).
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
			var textless *apiError
			switch {
			case errors.As(err, &textless):
				slog.Warn("dispatch: read a document's asks at a cut from their rows: the version holds no text",
					"artifact", artifactID, "error", err)
				continue
			case err != nil:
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
// drawing turns on whether that ask is a block ask (askQuestion). head says the copy may be a head
// of the question, cut as an excerpt or a name is (askQuestionHead), and hidden is the Start of
// each task-form comment an edge's excerpt leaves out (askQuestionHeadWithout).
type askQuestionRead struct {
	askID  string
	block  bool
	head   bool
	mode   pmdoc.DisplayMode
	text   string
	hidden []int
	into   func(json.RawMessage)
}

// askQuestion registers text, a copy of the question of the ask askID, to be read in mode: where
// that ask is a block ask, as each read of the ask draws its question (blockAsk), and else in
// this build's input grammar, the one the request that wrote the question was read in. Only a
// block ask whose document's newest version reads math by its stamp has its document read, since
// no other document gives the question a formula; every other draws as the flat text it is, as
// blockAsk draws a question its document gives no formula. Which asks are block asks, their blocks
// and their documents' stamps are read at resolve, in one query for the whole read
// (resolveAskQuestions). block says the caller read the ask as a block ask already: where the
// query finds no block for it, or the reader has no sources to query, its question is still read
// as the flat text it is (pmdoc.UnstampedRead).
func (r *displayTreeReader) askQuestion(mode pmdoc.DisplayMode, askID string, block bool, text string, into func(json.RawMessage)) {
	if r != nil && text != "" {
		r.askQuestions = append(r.askQuestions, askQuestionRead{askID: askID, block: block, mode: mode, text: text, into: into})
	}
}

// askQuestionHead is askQuestion for text, a copy of the question of the block ask askID or a
// head of it - an edge's excerpt at the ask or at its question part, the name an issue's
// references give the ask, the head of a proposed node, the excerpt a reply naming the question
// part stored - which is read as the cut it may be (pmdoc.DisplayGrammar.Cut). Where text is the
// ask's whole question and its document's newest version reads math by its stamp, it draws as
// askQuestion draws it, from that document; any other text - one whose document can hold no
// formula, a head its document renders no source of, a question since edited - is read as the
// flat text it is a copy of, and no document is read for it. A failed read of the ask's row or its
// document draws it so too, where every text that read serves is such a copy, and fails the read
// otherwise (resolveAskQuestions, resolveNativeAsks).
func (r *displayTreeReader) askQuestionHead(mode pmdoc.DisplayMode, askID, text string, into func(json.RawMessage)) {
	r.askQuestionHeadWithout(mode, askID, text, nil, into)
}

// askQuestionHeadWithout is askQuestionHead for an edge's excerpt whose tree leaves out the
// task-form comments at the Starts hidden names, which graphExcerptsHidden found in the excerpt
// read as the flat text it is: they are left out where it draws so (flatInto). A block question's
// flat text holds such a comment where its document writes one as escaped text, which its
// document's own drawing keeps as text.
func (r *displayTreeReader) askQuestionHeadWithout(mode pmdoc.DisplayMode, askID, text string, hidden []int, into func(json.RawMessage)) {
	if r != nil && text != "" {
		r.askQuestions = append(r.askQuestions, askQuestionRead{askID: askID, block: true, head: true, mode: mode, text: text, hidden: hidden, into: into})
	}
}

// resolveAskQuestions registers every question askQuestion took. It hands a block ask's whose
// document reads math to blockAsk, so it runs before resolveNativeAsks. A failed read of the asks'
// rows fails the read, but for a reader whose every question is a copy askQuestionHead took: that
// one is logged, and every copy drawn as the flat text it is (copiesDrawFlat).
func (r *displayTreeReader) resolveAskQuestions() error {
	if len(r.askQuestions) == 0 {
		return nil
	}
	blocks, err := r.readBlockAskPlaces()
	if err != nil {
		if slices.ContainsFunc(r.askQuestions, func(read askQuestionRead) bool { return !read.head }) || !r.copiesDrawFlat(err) {
			return err
		}
		slog.Warn("dispatch: read the block asks whose question a read copies failed; drawing each copy from its row",
			"asks", len(r.askQuestions), "error", err)
	}
	for _, read := range r.askQuestions {
		place, block := blocks[read.askID]
		text := blockAskText{text: read.text, assign: read.into, hidden: read.hidden}
		switch {
		case read.head && (!block || read.text != place.question):
			r.flatHeadInto(read.mode, text)
		case read.head && !place.mathDocument:
			r.flatInto(read.mode, text)
		case read.head:
			r.nativeAsks = append(r.nativeAsks, nativeAskRead{artifactID: *place.artifactID, blockID: place.blockID, mode: read.mode,
				question: text, copy: true})
		case !block:
			r.intoGrammar(read.mode, read.into, read.text, pmdoc.UnstampedRead(read.block).Grammar())
		case !place.mathDocument:
			r.flatInto(read.mode, text)
		default:
			r.blockAsk(read.mode, place.artifactID, place.blockID, text, nil)
		}
	}
	return nil
}

// flatHeadInto registers text, a copy of a block ask's flat text or a head of it, read in the
// flat-text grammar as the cut it may be (pmdoc.DisplayGrammar.Cut), as flatInto reads one whose
// tree leaves task-form comments out.
func (r *displayTreeReader) flatHeadInto(mode pmdoc.DisplayMode, text blockAskText) {
	if len(text.hidden) > 0 {
		r.flatInto(mode, text)
		return
	}
	r.intoGrammar(mode, text.assign, text.text, pmdoc.DisplayFlatTextGrammar().Cut())
}

// blockAskPlace is where a block ask's block stands: its document, nil where the row names none,
// and the block's id; the question its row holds; and whether its document's newest version reads
// math by its stamp (blockDocumentReadsMathSQL).
type blockAskPlace struct {
	artifactID   *string
	blockID      string
	question     string
	mathDocument bool
}

// blockDocumentReadsMathSQL is whether the newest version of the document the block ask of asks
// row ask stands in (at a cut, its newest then) reads math by its renderer stamp, false where the
// row names no document. Only such a document can hold a formula a row's flat text matches, since
// settlement writes that version beside the row, so a copy of a block ask's question reads the
// document only where this holds (resolveAskQuestions); a read of the ask itself (blockAskFields)
// reads it whatever its stamp.
func blockDocumentReadsMathSQL(ask string) string {
	return fmt.Sprintf(`coalesce((select v.renderer_version >= %d from artifact_versions v
	           where v.artifact_id = %s.block_artifact_id order by v.number desc limit 1), false)`, pmdoc.MathRendererVersion, ask)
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
	rows, err := r.sources.deps.Store.Pool.Query(r.ctx, `
		select id::text, block_artifact_id::text, block_id, question, `+blockDocumentReadsMathSQL("asks")+`
		from asks where id = any($1::uuid[]) and block_id is not null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read which asks are block asks: %w", err)
	}
	defer rows.Close()
	places := map[string]blockAskPlace{}
	for rows.Next() {
		var id string
		var place blockAskPlace
		if err := rows.Scan(&id, &place.artifactID, &place.blockID, &place.question, &place.mathDocument); err != nil {
			return nil, fmt.Errorf("read which asks are block asks: %w", err)
		}
		places[id] = place
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which asks are block asks: %w", err)
	}
	return places, nil
}
