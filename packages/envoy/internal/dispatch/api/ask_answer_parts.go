package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// askAnswerPartRead is a copy of the text of the answer part of the block ask askID that a read
// shows in mode, and into, which takes its tree (askAnswerPart); hidden is the Start in text of
// each task-form comment its tree leaves out (askAnswerPartWithout).
type askAnswerPartRead struct {
	askID  string
	mode   pmdoc.DisplayMode
	text   string
	hidden []int
	into   func(json.RawMessage)
}

// hiddenIn is the Starts of read's hidden comments that run's markdown holds, counted from its own
// start: each that falls in a stretch run copies byte for byte from read's text (answerSpan) - the
// answerer's words, a label it draws as its own text, a join - wherever that stretch stands in run.
// A comment in a label run draws from its stored rendering holds none. The Starts were found in
// this build's input grammar; a stretch read in another leaves out the same comments, which only a
// block that math alone opens or closes could have moved.
func (read askAnswerPartRead) hiddenIn(run answerPartRun) []int {
	var hidden []int
	for _, start := range read.hidden {
		for _, span := range run.spans {
			if start >= span.at && start < span.at+span.size {
				hidden = append(hidden, span.from+start-span.at)
			}
		}
	}
	return hidden
}

// askAnswerPart registers text, a copy of the text of the answer part of the block ask askID or a
// head of it (refs.BlockExcerpt) - a graph node's text or its pin's, an edge's excerpt at the
// part, a reference target's text, the excerpt a reply naming the part stored - to be read in
// mode. The part joins the labels the answer chose, copies of its options' flat text, and the
// answerer's own words, a request's text (refs.AskAnswerPieces), and each piece draws as its own
// reading does: a label as the answer's chosen label draws (labelRead), the answerer's words in
// this build's input grammar. Pieces that read alike are read as one text, so a part whose pieces
// all read alike is read whole (answerPartRuns). Which answer the ask holds, and the label
// renderings it stored, are read at resolve, in one query each for the whole read
// (resolveAnswerParts).
func (r *displayTreeReader) askAnswerPart(mode pmdoc.DisplayMode, askID, text string, into func(json.RawMessage)) {
	r.askAnswerPartWithout(mode, askID, text, nil, into)
}

// askAnswerPartWithout is askAnswerPart for an edge's excerpt whose tree leaves out the task-form
// comments at the Starts hidden names, which graphExcerptsHidden found in the excerpt read whole
// in this build's input grammar: they are left out of the stretch of it that holds them (hiddenIn,
// excerptTreeWithout).
func (r *displayTreeReader) askAnswerPartWithout(mode pmdoc.DisplayMode, askID, text string, hidden []int, into func(json.RawMessage)) {
	if r != nil && text != "" {
		r.answerParts = append(r.answerParts, askAnswerPartRead{askID: askID, mode: mode, text: text, hidden: hidden, into: into})
	}
}

// resolveAnswerParts registers the runs of every answer part askAnswerPart took, split by the
// answer its ask holds now and read as that answer's stored label renderings say
// (answerPartRuns): a part of one run as the one text it is, and one of several as the tree its
// runs' trees lay out (answerPartTree), made once resolve has them. A text that answer cannot
// split - a pin to a revision an earlier answer made, the part of an answer since replaced, any
// text a reader with no sources cannot read the answer of - draws whole as the flat text it is a
// copy of, as the cut it may be; and so does every part where the read of the answers or of their
// stored renderings fails, which is logged (drawsFromRows), but where the request's context has
// ended, which fails the read.
func (r *displayTreeReader) resolveAnswerParts() error {
	if len(r.answerParts) == 0 {
		return nil
	}
	answers, sources, err := r.readAnswerPartSources()
	if err != nil {
		if !r.drawsFromRows() {
			return err
		}
		slog.Warn("dispatch: read the answers of the block asks whose answer part a read copies failed; drawing each copy from its row",
			"parts", len(r.answerParts), "error", err)
	}
	for _, read := range r.answerParts {
		answer, answered := answers[read.askID]
		pieces, split := refs.AskAnswerPieces(read.text, answer)
		if !answered || !split {
			whole := answerPartRun{text: pmdoc.FlatText(read.text), cut: true, spans: []answerSpan{{size: len(read.text)}}}
			r.answerText(read, whole, read.into)
			continue
		}
		r.answerRuns(read, answerPartRuns(pieces, sources[chosenKey(read.askID, answer)]))
	}
	return nil
}

// readAnswerPartSources is the answer each ask askAnswerPart took holds now and the renderings of
// the labels those answers chose (readCurrentAnswers, readChosenSourcesOf), both nil where either
// read fails.
func (r *displayTreeReader) readAnswerPartSources() (map[string]model.AskAnswer, map[chosenAnswerKey][]chosenLabelSource, error) {
	answers, err := r.readCurrentAnswers()
	if err != nil {
		return nil, nil, err
	}
	var labeled []chosenLabelRead
	for _, read := range r.answerParts {
		if answer := answers[read.askID]; len(answer.Selected) > 0 {
			labeled = append(labeled, chosenLabelRead{askID: read.askID, block: true, answer: answer})
		}
	}
	sources, err := r.readChosenSourcesOf(labeled)
	if err != nil {
		return nil, nil, err
	}
	return answers, sources, nil
}

// answerText registers into the tree of run, read's whole text or a stretch of it, read back as
// its reading says and as a cut where it says so, with the task-form comments of read it holds left
// out (hiddenIn) and read as a cut then, as an edge's excerpt is (excerptTreeWithout). A run that
// continues the line a run before it opened is read as that line's text
// (pmdoc.DisplayGrammar.ContinuedDisplayJSON).
func (r *displayTreeReader) answerText(read askAnswerPartRead, run answerPartRun, into func(json.RawMessage)) {
	hidden := read.hiddenIn(run)
	text := run.text
	if run.cut || len(hidden) > 0 {
		text = text.Cut()
	}
	switch {
	case run.continues:
		into(text.Grammar().ContinuedDisplayJSON(text.Markdown(), read.mode, hidden))
	case len(hidden) > 0:
		into(text.Grammar().DisplayJSONWithout(text.Markdown(), read.mode, hidden))
	default:
		r.into(read.mode, into, text)
	}
}

// answerRuns registers runs, read's text split into the stretches that read alike: one run as
// read's own text, several each read alone and their trees laid out as one text for read once
// resolve has them.
func (r *displayTreeReader) answerRuns(read askAnswerPartRead, runs []answerPartRun) {
	if len(runs) == 1 {
		r.answerText(read, runs[0], read.into)
		return
	}
	trees := make([]json.RawMessage, len(runs))
	for index, run := range runs {
		if run.join == "" {
			r.answerText(read, run, func(tree json.RawMessage) { trees[index] = tree })
		}
	}
	r.composed = append(r.composed, func() {
		if tree := answerPartTree(runs, trees); tree != nil {
			read.into(tree)
		}
	})
}

// answerPartRun is a stretch of an answer part's pieces that reads as one text: text, the
// pieces' readings one after another with the joins between them, read as its first piece reads,
// and as a cut where cut says the part's text stops inside it or in a join after it; or join, a
// join between two stretches that read apart, which is drawn as the text it is. continues says
// the run stands after another on the part's one line, so it is read as that line's text whatever
// it starts with, as the part read whole reads it; spans are the stretches of text that copy the
// part's text byte for byte.
type answerPartRun struct {
	text      pmdoc.Text
	cut       bool
	join      string
	continues bool
	spans     []answerSpan
}

// answerSpan is size bytes of an answer part's text, from at, that a run's markdown holds byte for
// byte from from: a join, the answerer's words, a label drawn as its own text.
type answerSpan struct {
	at, from, size int
}

// parse is run parsed as its reading reads it back: as Parse reads a request's text where it
// reads in this build's input grammar, the grammar the part was read whole in before its pieces
// were read apart, and as the line's text where it continues one (pmdoc.ParseContinuing).
func (run answerPartRun) parse() (*pmdoc.Node, error) {
	parse := run.text.RenderingRead().Parse
	if run.text.Grammar() == pmdoc.InputText("").Grammar() {
		parse = pmdoc.Parse
	}
	if run.continues {
		return pmdoc.ParseContinuing(parse, run.text.Markdown())
	}
	return parse(run.text.Markdown())
}

// answerPartRuns is pieces, an answer part's text split by its answer, as the stretches that read
// alike. A whole label reads as its answer's chosen label does, from labels, the renderings that
// answer stored, where it stored them (labelRead); a cut one as the flat text it is a head of,
// since no source renders a head of it; the answerer's words in this build's input grammar; and
// a join as the pieces on either side of it read. Each piece after the first that reads in its
// neighbour's grammar is read with it, joins and all, so the part whose pieces all read alike is
// one run, its own text; a join between two pieces that read apart stands as the text it is, and
// every run after the first continues the line. A whole part ends in a piece, never a join, so a
// text that ends in one is a head cut in or after it, read with the piece before it as the cut it
// is.
func answerPartRuns(pieces []refs.AskAnswerPiece, labels []chosenLabelSource) []answerPartRun {
	var runs []answerPartRun
	var markdown strings.Builder
	var joins string
	joinsAt, at := 0, 0
	// finish gives run, which holds the text of its first piece, the rest of markdown.
	finish := func(run *answerPartRun) {
		run.text = run.text.Joined(markdown.String()[len(run.text.Markdown()):])
	}
	for _, piece := range pieces {
		if piece.Kind == refs.AskAnswerJoin {
			if joins == "" {
				joinsAt = at
			}
			joins += piece.Text
			at += len(piece.Text)
			continue
		}
		text := pmdoc.InputText(piece.Text)
		if piece.Kind == refs.AskAnswerLabel {
			text = pmdoc.FlatText(piece.Text)
			if !piece.Cut {
				text = labelRead(piece.Text, true, labels, piece.Label)
			}
		}
		if last := len(runs) - 1; last >= 0 && runs[last].text.Grammar() == text.Grammar() {
			if joins != "" {
				runs[last].spans = append(runs[last].spans, answerSpan{at: joinsAt, from: markdown.Len(), size: len(joins)})
			}
			markdown.WriteString(joins)
		} else {
			if last >= 0 {
				finish(&runs[last])
			}
			if joins != "" {
				runs = append(runs, answerPartRun{join: joins})
			}
			markdown.Reset()
			runs = append(runs, answerPartRun{text: text, continues: last >= 0})
		}
		joins = ""
		run := &runs[len(runs)-1]
		if text.Markdown() == piece.Text {
			run.spans = append(run.spans, answerSpan{at: at, from: markdown.Len(), size: len(piece.Text)})
		}
		markdown.WriteString(text.Markdown())
		run.cut = piece.Cut
		at += len(piece.Text)
	}
	run := &runs[len(runs)-1]
	if joins != "" {
		run.spans = append(run.spans, answerSpan{at: joinsAt, from: markdown.Len(), size: len(joins)})
		run.cut = true
	}
	markdown.WriteString(joins)
	finish(run)
	return runs
}

// readCurrentAnswers is the answer each ask askAnswerPart took holds now, as every read of an
// answer reads it (asks.ReadAnswer), in one query; an ask that holds none has no entry, and
// neither has any ask for a reader with no sources.
func (r *displayTreeReader) readCurrentAnswers() (map[string]model.AskAnswer, error) {
	if r.sources == nil {
		return nil, nil
	}
	ids := make([]string, len(r.answerParts))
	for index, read := range r.answerParts {
		ids[index] = read.askID
	}
	rows, err := r.sources.deps.Store.Pool.Query(r.ctx,
		`select a.id::text, a.state, a.answer, `+asks.NodeAnswerColumn("a")+` from asks a where a.id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the answers of block asks: %w", err)
	}
	defer rows.Close()
	answers := map[string]model.AskAnswer{}
	for rows.Next() {
		var id, state string
		var answer, nodeAnswer []byte
		if err := rows.Scan(&id, &state, &answer, &nodeAnswer); err != nil {
			return nil, fmt.Errorf("read the answers of block asks: %w", err)
		}
		ask, err := asks.ReadAnswer(id, state, answer, nodeAnswer)
		if err != nil {
			return nil, err
		}
		if ask.Answer != nil {
			answers[id] = *ask.Answer
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the answers of block asks: %w", err)
	}
	return answers, nil
}

// answerPartDocument is the document a reply's quote of the answer part of the block ask askID is
// matched in (namedBlock.setQuote): text, the part's whole text, read as a read draws it
// (askAnswerPart), each run parsed as its reading reads it back (answerPartRun.parse) and their
// documents laid out as one text (nodeLayout), on q. The ask's answer is read as every read of an
// answer reads it (asks.ReadAnswer). A part of one run is that run's document; a text the ask's
// answer cannot split is parsed whole as the flat text it is a copy of. The answer and its labels'
// renderings are read on q apart from its transaction (readApart): a read of them that fails, but
// for an ended request, is logged and the quote matched in the part parsed whole as its flat text,
// as a read that cannot read them draws it (resolveAnswerParts) and as main parses it on the
// ordinary build, so no reply is refused for a read main does not make.
func answerPartDocument(ctx context.Context, q queryer, askID, text string) (*pmdoc.Node, error) {
	var pieces []refs.AskAnswerPiece
	var labels []chosenLabelSource
	split := false
	err := readApart(ctx, q, func(q queryer) error {
		var state string
		var answer, nodeAnswer []byte
		if err := q.QueryRow(ctx, `select a.state, a.answer, `+asks.NodeAnswerColumn("a")+` from asks a where a.id = $1::uuid`, askID).
			Scan(&state, &answer, &nodeAnswer); err != nil {
			return fmt.Errorf("read the answer of ask %s: %w", askID, err)
		}
		ask, err := asks.ReadAnswer(askID, state, answer, nodeAnswer)
		if err != nil || ask.Answer == nil {
			return err
		}
		if pieces, split = refs.AskAnswerPieces(text, *ask.Answer); !split {
			return nil
		}
		labels, err = chosenLabelSourcesOf(ctx, q, askID, *ask.Answer)
		return err
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, err
	case err != nil:
		slog.Warn("dispatch: read the answer of a quoted answer part failed; matching the quote in its flat text",
			"ask", askID, "error", err)
		fallthrough
	case !split:
		flat := pmdoc.FlatText(text)
		return flat.RenderingRead().Parse(flat.Markdown())
	}
	runs := answerPartRuns(pieces, labels)
	if len(runs) == 1 {
		return runs[0].parse()
	}
	laid := make([]partPiece[*pmdoc.Node], len(runs))
	for index, run := range runs {
		if run.join != "" {
			laid[index].join = run.join
			continue
		}
		doc, err := run.parse()
		if err != nil {
			return nil, err
		}
		laid[index].blocks = doc.Children
	}
	return &pmdoc.Node{Type: "doc", Children: nodeLayout.blocks(laid)}, nil
}

// partPiece is one stretch of an answer part laid out as one text (partLayout): the blocks of its
// own reading, or join, the text between two stretches, which is never empty.
type partPiece[B any] struct {
	blocks []B
	join   string
}

// partLayout lays out an answer part's stretches as the blocks of one text, a block being of type
// B: a display tree's (displayLayout) or a parsed document's (nodeLayout). inline is the inline
// content of a paragraph, false for any other block; paragraph is a paragraph of inline content;
// text is a text node.
type partLayout[B any] struct {
	inline    func(block B) ([]B, bool)
	paragraph func(inline []B) B
	text      func(text string) B
}

// blocks lays out pieces as the part's line of text reads: a join is text on the line, and the
// first block of a stretch's reading, where it is a paragraph, puts its content on the line, as a
// label's one line does and as the first paragraph of the answerer's words does. Any other block
// stands after the line as its stretch's reading draws it, and a stretch after it starts a new
// line.
func (l partLayout[B]) blocks(pieces []partPiece[B]) []B {
	var blocks, line []B
	end := func() {
		if len(line) > 0 {
			blocks, line = append(blocks, l.paragraph(line)), nil
		}
	}
	for _, piece := range pieces {
		if piece.join != "" {
			line = append(line, l.text(piece.join))
			continue
		}
		for index, block := range piece.blocks {
			if inline, ok := l.inline(block); ok && index == 0 {
				line = append(line, inline...)
				continue
			}
			end()
			blocks = append(blocks, block)
		}
	}
	end()
	return blocks
}

// displayTreeNode is a node of a display tree with its content kept as the bytes its reading
// encoded.
type displayTreeNode struct {
	Type    string            `json:"type"`
	Content []json.RawMessage `json:"content,omitempty"`
	Text    string            `json:"text,omitempty"`
}

var displayLayout = partLayout[json.RawMessage]{
	inline: func(block json.RawMessage) ([]json.RawMessage, bool) {
		var node displayTreeNode
		if json.Unmarshal(block, &node) != nil || node.Type != "paragraph" {
			return nil, false
		}
		return node.Content, true
	},
	paragraph: func(inline []json.RawMessage) json.RawMessage {
		return encodedDisplayNode(displayTreeNode{Type: "paragraph", Content: inline})
	},
	text: func(text string) json.RawMessage {
		return encodedDisplayNode(displayTreeNode{Type: "text", Text: text})
	},
}

var nodeLayout = partLayout[*pmdoc.Node]{
	inline: func(block *pmdoc.Node) ([]*pmdoc.Node, bool) {
		return block.Children, block.Type == "paragraph"
	},
	paragraph: func(inline []*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: inline}
	},
	text: func(text string) *pmdoc.Node {
		return &pmdoc.Node{Type: "text", Text: text}
	},
}

// encodedDisplayNode is node's bytes. It holds a string and bytes a reading encoded, which no
// encoding refuses.
func encodedDisplayNode(node displayTreeNode) json.RawMessage {
	encoded, _ := json.Marshal(node)
	return encoded
}

// answerPartTree is the display tree of an answer part from the trees of its runs, one for each
// run but a join, nil where a run's reading gave none: their blocks laid out as one text
// (displayLayout), and nil for a part that lays out no block.
func answerPartTree(runs []answerPartRun, trees []json.RawMessage) json.RawMessage {
	laid := make([]partPiece[json.RawMessage], len(runs))
	for index, run := range runs {
		if run.join != "" {
			laid[index].join = run.join
			continue
		}
		var doc displayTreeNode
		if json.Unmarshal(trees[index], &doc) == nil {
			laid[index].blocks = doc.Content
		}
	}
	blocks := displayLayout.blocks(laid)
	if len(blocks) == 0 {
		return nil
	}
	return encodedDisplayNode(displayTreeNode{Type: "doc", Content: blocks})
}
