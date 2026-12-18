package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// blockAskText is one text of a block ask a read shows: the row's flat text, and assign, which
// takes its tree. A zero blockAskText is a text the read does not show. hidden is the Start of each
// task-form comment a copy's tree leaves out where it is read as the flat text it is (flatInto),
// for an edge's excerpt (askRef.hidden).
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
// can give (resolveNativeAsks): its question, where the read shows it, and its options.
// mathDocument says the read already knows its document's newest version reads math by its stamp
// (resolveAskQuestions); any other's stamp is read at resolve (readMathDocuments).
type nativeAskRead struct {
	artifactID, blockID string
	mode                pmdoc.DisplayMode
	question            blockAskText
	options             []blockAskOption
	mathDocument        bool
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
// grammar, so the grammar decides nothing. Every text draws from its row where the document's
// newest version does not read math by its stamp, which is then not read (readAskRenderings),
// where the document no longer holds its block - a retracted ask keeps its block pointer - and
// where settlement cannot read the block, and the question and the options each where the
// document's are not the row's (docs.AskBlockRendering.Matching). A reader with no sources reads
// every text from its row, and so does a failed read of the documents, which only a request that
// ended fails (drawsFromRows).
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
		r.into(mode, text.assign, pmdoc.RenderedText(native.Markdown, native.Read.Math))
		return
	}
	r.flatInto(mode, text)
}

// flatInto registers text, the flat text of a document's block - a block ask's row's question or
// option - read in the flat-text grammar (pmdoc.FlatText). A copy whose tree leaves
// task-form comments out (blockAskText.hidden) is read as the cut it is, as an edge's excerpt is
// (excerptTreeWithout): the positions count the bytes of the same text.
func (r *displayTreeReader) flatInto(mode pmdoc.DisplayMode, text blockAskText) {
	switch {
	case text.assign == nil:
	case len(text.hidden) > 0:
		text.assign(json.RawMessage(excerptTreeWithout(mode, blockTreeSource{text: pmdoc.FlatText(text.text)}, text.hidden)))
	default:
		r.into(mode, text.assign, pmdoc.FlatText(text.text))
	}
}

// readAskRenderings reads the block of every block ask this read shows whose document's newest
// version reads math by its stamp, by document and block id, reading each such document once for
// all of its asks: at a cut, the version the cut shows. The stamps the read does not know are read
// in one query (readMathDocuments). A version that does not parse gives no block
// (docs.AskBlockRenderings). A failed read of the stamps gives the asks of each document whose
// stamp it reads no block, and a failed read of one document - one the document service did not
// read (docs.ErrAskBlocksNotRead), a live event's read past its own bound or one its page read past
// it before (liveEventPage), and at a cut a version that holds no text (versionAtTheCut's
// refusal), among them - gives its asks none: each is logged and marks the read degraded, and
// only a request that ended fails it (drawsFromRows).
func (r *displayTreeReader) readAskRenderings() (map[string]map[string]docs.AskBlockRendering, error) {
	renderings := map[string]map[string]docs.AskBlockRendering{}
	if r.sources == nil {
		return renderings, nil
	}
	blocks := map[string][]string{}
	math := map[string]bool{}
	for _, read := range r.nativeAsks {
		blocks[read.artifactID] = append(blocks[read.artifactID], read.blockID)
		math[read.artifactID] = math[read.artifactID] || read.mathDocument
	}
	var unknown []string
	for artifactID, known := range math {
		if !known {
			unknown = append(unknown, artifactID)
		}
	}
	if len(unknown) > 0 {
		stamped, err := r.readMathDocuments(unknown)
		if err != nil {
			if !r.drawsFromRows() {
				return nil, err
			}
			slog.Warn("dispatch: read which documents of a read's block asks read math failed; drawing their asks from their rows",
				"documents", len(unknown), "error", err)
		}
		for _, artifactID := range stamped {
			math[artifactID] = true
		}
	}
	for artifactID, blockIDs := range blocks {
		if !math[artifactID] {
			continue
		}
		byBlock, err := r.readDocumentAsks(artifactID, blockIDs)
		if err != nil {
			if !r.drawsFromRows() {
				return nil, err
			}
			if !errors.Is(err, docs.ErrAskBlocksNotRead) {
				slog.Warn("dispatch: read a document's block asks failed; drawing them from their rows", "artifact", artifactID, "error", err)
			}
			continue
		}
		renderings[artifactID] = byBlock
	}
	return renderings, nil
}

// readDocumentAsks reads the blocks blockIDs of the document artifactID: at a cut, from the
// version the cut shows, where a failure to read it, a version that holds no text among them,
// draws the rows as every failed read does; else from the document service
// (docs.Service.AskRenderings), which logs a document it did not read. A reader with a document
// read bound (liveEventPage) reads within it, and fails at once on a failed room rather than wait
// for its recovery (docs.WithoutRecoveryWait). A document whose read ended at that bound is read
// by none of its page's later events: each is answered at once that the document was not read
// (docs.ErrAskBlocksNotRead), which draws its asks from their rows with no second line, since
// the read that ended was logged (readAskRenderings).
func (r *displayTreeReader) readDocumentAsks(artifactID string, blockIDs []string) (map[string]docs.AskBlockRendering, error) {
	ctx := r.ctx
	if r.documentReadTimeout > 0 {
		if r.timedOut[artifactID] {
			return nil, fmt.Errorf("%w: a read of it ended at the live bound earlier in this page", docs.ErrAskBlocksNotRead)
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(docs.WithoutRecoveryWait(ctx), r.documentReadTimeout)
		defer cancel()
	}
	if _, atCut := asof.CutFrom(ctx); !atCut {
		renderings, err := r.sources.deps.Docs.AskRenderings(ctx, artifactID, blockIDs)
		if err != nil && r.documentReadTimeout > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			r.timedOut[artifactID] = true
		}
		return renderings, err
	}
	markdown, _, stamp, _, err := r.sources.versionAtTheCut(ctx, artifactID, false)
	if err != nil {
		return nil, fmt.Errorf("read native ask texts: %w", err)
	}
	return docs.AskBlockRenderings(markdown, blockIDs, stamp), nil
}

// readMathDocuments is which of the documents artifactIDs name read math by their newest version's
// stamp (documentReadsMathSQL), read in one query.
func (r *displayTreeReader) readMathDocuments(artifactIDs []string) ([]string, error) {
	rows, err := r.sources.deps.Store.Pool.Query(r.ctx, `select d.id::text from unnest($1::uuid[]) as d(id) where `+documentReadsMathSQL("d.id"), artifactIDs)
	if err != nil {
		return nil, fmt.Errorf("read which documents read math: %w", err)
	}
	stamped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which documents read math: %w", err)
	}
	return stamped, nil
}

// askQuestionRead is a copy of the question of the ask askID that a read shows - the question a
// reply's event carries, a person decision's text, the question part of a block ask - whose
// drawing turns on whether that ask is a block ask (askQuestionPart). block, head and hidden are
// the reference's it was registered with (askRef).
type askQuestionRead struct {
	askID  string
	block  bool
	head   bool
	mode   pmdoc.DisplayMode
	text   string
	hidden []int
	into   func(json.RawMessage)
}

// askRef names the text of an ask a copy is of: which ask, which of its texts, and how the copy
// stands to that text.
type askRef struct {
	ask  string
	part askPart
	// block, for a question, says the caller read the ask as a block ask already: where the query
	// finds no block for it, or the reader has no sources to query, its question is still read as
	// the flat text it is (unstampedText).
	block bool
	// head, for a question of a block ask, says the copy may be a head of it - an edge's excerpt at
	// the ask or at its question part, the name an issue's references give the ask, the head of a
	// proposed node, the excerpt a reply naming the question part stored, the subject of an Inbox
	// row - which is read as the cut it may be (pmdoc.DisplayGrammar.Cut). Where the copy is the
	// ask's whole question and its document's newest version reads math by its stamp, it draws as a
	// whole copy of the question draws, from that document; any other copy - one whose document can
	// hold no formula, a head its document renders no source of, a question since edited - is read
	// as the flat text it is a copy of, and no document is read for it. A failed read of the ask's
	// row or its document draws it so too (drawsFromRows).
	head bool
	// hidden is the Start of each task-form comment an edge's excerpt leaves out, which
	// graphExcerptsHidden found in it. A question's were found in the excerpt read as the flat text
	// it is, and are left out where it draws so (flatInto): a block question's flat text holds such
	// a comment where its document writes one as escaped text, which its document's own drawing
	// keeps as text. An answer part's were found in the excerpt read whole in this build's input
	// grammar, and are left out of the stretch of it that holds them (hiddenIn, excerptTreeWithout).
	hidden []int
}

// askPart is which text of an ask a copy is of. Its zero value names none, so a reference that
// names no part registers nothing.
type askPart uint8

const (
	// askQuestionPart is the ask's question. A copy of it draws, where that ask is a block ask, as
	// each read of the ask draws its question (blockAsk), and else in this build's input grammar,
	// the one the request that wrote the question was read in. Only a block ask whose document's
	// newest version reads math by its stamp has its document read, since no other document gives
	// the question a formula; every other draws as the flat text it is, as blockAsk draws a question
	// its document gives no formula. Which asks are block asks, their blocks and their documents'
	// stamps are read at resolve, in one query for the whole read (resolveAskQuestions).
	askQuestionPart askPart = iota + 1
	// askAnswerPart is the answer part of a block ask, of which a copy or a head (refs.BlockExcerpt)
	// is a graph node's text or its pin's, an edge's excerpt at the part, a reference target's text
	// or the excerpt a reply naming the part stored. The part joins the labels the answer chose,
	// copies of its options' flat text, and the answerer's own words, a request's text
	// (refs.AskAnswerPieces), and each piece draws as its own reading does: a label as the answer's
	// chosen label draws (labelRead), the answerer's words in this build's input grammar. Pieces
	// that read alike are read as one text, so a part whose pieces all read alike is read whole
	// (answerPartRuns). Which answer the ask holds, and the label renderings it stored, are read at
	// resolve, in one query each for the whole read (resolveAnswerParts).
	askAnswerPart
)

// askCopy registers text, a copy of the text of an ask ref names, to be read in mode, and into,
// which takes its tree: a question's at resolveAskQuestions, an answer part's at
// resolveAnswerParts. It registers nothing on a nil reader or for an empty text.
func (r *displayTreeReader) askCopy(mode pmdoc.DisplayMode, ref askRef, text string, into func(json.RawMessage)) {
	if r == nil || text == "" {
		return
	}
	switch ref.part {
	case askQuestionPart:
		r.askQuestions = append(r.askQuestions, askQuestionRead{askID: ref.ask, block: ref.block, head: ref.head, mode: mode, text: text, hidden: ref.hidden, into: into})
	case askAnswerPart:
		r.answerParts = append(r.answerParts, askAnswerPartRead{askID: ref.ask, mode: mode, text: text, hidden: ref.hidden, into: into})
	}
}

// resolveAskQuestions registers every question askCopy took. It hands a block ask's whose
// document reads math to resolveNativeAsks, so it runs before that. A question whose caller does
// not know whether its ask is a block ask - the question a reply's event carries, whose payload
// does not say - is the one reason the read of the places runs for a read that may hold no block
// ask: only that read tells such a question's ask apart, and its document's formula with it. A
// failed read of the places is logged, marks the read degraded and draws each question from its
// row, as its caller's kind says (drawsFromRows).
func (r *displayTreeReader) resolveAskQuestions() error {
	if len(r.askQuestions) == 0 {
		return nil
	}
	blocks, err := r.readBlockAskPlaces()
	if err != nil {
		if !r.drawsFromRows() {
			return err
		}
		slog.Warn("dispatch: read the block asks whose question a read copies failed; drawing each from its row",
			"asks", len(r.askQuestions), "error", err)
	}
	for _, read := range r.askQuestions {
		place, block := blocks[read.askID]
		text := blockAskText{text: read.text, assign: read.into, hidden: read.hidden}
		switch {
		case read.head && (!block || read.text != place.question):
			r.flatHeadInto(read.mode, text)
		case !block:
			r.into(read.mode, read.into, unstampedText(read.text, read.block))
		case !place.mathDocument:
			r.flatInto(read.mode, text)
		default:
			r.nativeAsks = append(r.nativeAsks, nativeAskRead{artifactID: *place.artifactID, blockID: place.blockID, mode: read.mode,
				question: text, mathDocument: true})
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
	r.into(mode, text.assign, pmdoc.FlatText(text.text).Cut())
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

// documentReadsMathSQL is whether the newest version of the document artifact names (at a cut,
// its newest then) reads math by its renderer stamp, false where it names none. Only such a
// document can hold a formula a block ask's row's flat text matches, since settlement writes that
// version beside the row, so no read of a block ask's texts reads a document where this does not
// hold (resolveAskQuestions, readAskRenderings).
func documentReadsMathSQL(artifact string) string {
	return fmt.Sprintf(`coalesce((select v.renderer_version >= %d from artifact_versions v
	           where v.artifact_id = %s order by v.number desc limit 1), false)`, pmdoc.MathRendererVersion, artifact)
}

// readApart runs read on q, inside a savepoint where q is a transaction, so that a failed read
// leaves the caller's transaction usable: a write that reads what main's write does not read draws
// as main does where that read fails, rather than failing at its commit. The savepoint is opened,
// rolled back and released on a context no cancellation reaches, as claimLegionManagedStatus's is,
// so an ended request cannot leave it open for the commit to refuse.
func readApart(ctx context.Context, q queryer, read func(queryer) error) error {
	tx, inTransaction := q.(pgx.Tx)
	if !inTransaction {
		return read(q)
	}
	detached := context.WithoutCancel(ctx)
	savepoint, err := tx.Begin(detached)
	if err != nil {
		return err
	}
	if err := read(savepoint); err != nil {
		_ = savepoint.Rollback(detached)
		return err
	}
	return savepoint.Commit(detached)
}

// blockDocumentReadsMathSQL is documentReadsMathSQL of the document the block ask of asks row ask
// stands in.
func blockDocumentReadsMathSQL(ask string) string {
	return documentReadsMathSQL(ask + ".block_artifact_id")
}

// readBlockAskPlaces is the block of each of the asks whose question askCopy took that is a block
// ask, read in one query.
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
