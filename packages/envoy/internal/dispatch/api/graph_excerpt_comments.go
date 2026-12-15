package api

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A checked or unchecked task whose first paragraph is empty is written with the box and the
// comment `<!-- -->` on its marker line and its blocks on the lines after (pmdoc.TaskFormComment).
// The tree a graph excerpt carries (graphEdgeReads) leaves out each such comment of its cut that
// is all a task's first paragraph holds in the text the cut was made from, so the box, its
// checked state and its blocks draw, and the comment draws as nothing. The excerpt's text, the
// stored cut and the text it was cut from keep every byte; the tree is built at the read and
// stored nowhere. Each comment is decided in one of two ways, and both read the parse pmdoc builds
// for the display read, before its conversion (pmdoc.DisplayGrammar.ReadTaskFormComments), so a
// display fallback that shows part of a text as literal text decides nothing. Both read in the
// grammar of the text the excerpt was cut from (graphExcerptSource), the grammar its tree is drawn
// in, so a block that only that grammar's math opens or closes decides as the drawing reads it:
// the cut is read as the drawing reads it, cut, and a piece spelled as one (pmdoc.PieceMarkdown),
// and the whole text whole, spelled the same way, and a comment of one is found in the other by
// its bytes of the markdown (pmdoc.TaskFormPlace.Source), since the two readings can keep
// different carriage returns in a formula the cut leaves open:
//
//   - On the cut. Where a whole line of the cut, its line feed included, stands after the
//     comment's paragraph, that line closed the paragraph, no text after the cut can add to it,
//     and the cut's own reading decides the comment. No whole text is read for it.
//   - On the whole text. Where the paragraph runs to the cut's end, or the line that would close
//     it is cut short, the text after the cut decides, so the comment is read in the text the cut
//     was made from, and only in a text proven to be that text: the head of an item, which the read
//     cut from the string the node's loader scanned (refs.ExcerptSource.Head), and a document
//     block's stored cut whose block's latest recorded text has the SHA-256 the cut was written
//     with (refs.ExcerptSource.BlockSum), read for the request in one statement of the references
//     list read's transaction (graphExcerptBlockTexts). The text must hold the cut as its prefix,
//     so that each comment of the cut stands at its own bytes in it, and its parse must be whole.
//
// A comment the cut's own reading holds as no task's empty paragraph keeps its node: what stands
// before it, or after it on its line, in the cut stands there in the whole text too. A comment
// taking the whole-text way with no such text at hand keeps its node, and draws as the tree of the
// cut alone draws it: a mention's stored cut (refs.StoredExcerpts), which an earlier build's
// reconciliation could cut from live text that no version held (this build cuts one only from the
// text of the version it stamps), an ask part's and every other stored cut carry no proof
// (graphExcerptMissNoProof), and so does a block's whose text does not have its sum or does not
// hold the cut as its prefix; a document block of which no text is recorded at all is a gone source
// (graphExcerptMissGone); and a whole text whose parse the element guard stopped part-way is
// read no further (graphExcerptMissGuard). An excerpt read in the body mode, the head or a block of a
// comment or a message, draws no HTML comment at all (pmdoc.DisplayBody), so it takes neither way.
//
// Each graph excerpt a read draws whose cut holds the comment logs one event
// (graphExcerptCommentEvent), and one event more for each cause by which a comment of it missed
// (graphExcerptMissEvent), however many comments missed by that cause, so a window of the log
// counts the excerpts holding the comment beside the misses by cause, and a repeated read counts
// again on both sides.

// graphExcerptCommentEvent is the line logged for each graph excerpt a read draws whose cut holds
// pmdoc.TaskFormComment, and graphExcerptMissEvent the line logged for each cause by which one or
// more of that excerpt's comments kept their node with no whole text to decide them.
const (
	graphExcerptCommentEvent = "dispatch: a graph excerpt's cut holds the task form's empty comment"
	graphExcerptMissEvent    = "dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it"
)

// The causes a miss names: no proven whole text, a gone source, and a whole-text parse the element
// guard stopped. graphExcerptMissCauses is all three, in the order an excerpt's misses are logged.
const (
	graphExcerptMissNoProof = "no proven whole text"
	graphExcerptMissGone    = "gone source"
	graphExcerptMissGuard   = "guard stopped"
)

var graphExcerptMissCauses = []string{graphExcerptMissNoProof, graphExcerptMissGone, graphExcerptMissGuard}

// graphExcerptTextsTimeout is the statement_timeout of the one statement of whole texts the
// references list read sends (graphExcerptBlockTexts). The statement reads the latest recorded text
// of each block it names by its primary key, one block for each excerpt of the answer that needs
// one; past the bound each of those excerpts keeps its comments as they stand.
const graphExcerptTextsTimeout = time.Second

// graphEdgeList is what the references list read answers (inReferencesListRead): its edges, each
// with what its excerpt was cut from (refs.Edge.Source), and the whole texts its one statement of
// whole texts read (graphExcerptBlockTexts).
type graphEdgeList struct {
	edges []refs.Edge
	texts graphExcerptTexts
}

// graphExcerptTexts is what the statement of whole texts read: the blocks it was asked for, by
// their node, the latest recorded text of each that has one, and whether the statement ended at its
// bound (graphExcerptTextsTimeout), which leaves every text it was asked for unread.
type graphExcerptTexts struct {
	asked    []refs.Target
	texts    map[refs.Target]string
	timedOut bool
}

// graphExcerptBlockTexts reads, in tx, the references list read's transaction, the latest recorded
// text of each document block whose stored cut among edges may take the whole-text way: one read
// in the latest mode that holds pmdoc.TaskFormComment on the last line of the cut
// (commentEndsTheCut). They are read in one statement (refs.BlockTexts), under
// graphExcerptTextsTimeout, and no statement is sent where no excerpt needs one. The test of a cut
// is a scan of its bytes: every parse, of a cut and of a text, runs once the transaction is over
// (graphExcerptsHidden), and a cut whose comment the parse then reads as no task's paragraph leaves
// its text unused.
func graphExcerptBlockTexts(ctx context.Context, tx pgx.Tx, who model.Actor, edges []refs.Edge) (graphExcerptTexts, error) {
	var asked []refs.Target
	for _, edge := range edges {
		if edge.Source().BlockSum == "" || edge.Excerpt == nil || graphTextMode(edge.Node) == pmdoc.DisplayBody ||
			!commentEndsTheCut(edge.Excerpt.Text) {
			continue
		}
		if target := (refs.Target{Kind: "block", ID: edge.Node.ID}); !slices.Contains(asked, target) {
			asked = append(asked, target)
		}
	}
	if len(asked) == 0 {
		return graphExcerptTexts{}, nil
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(graphExcerptTextsTimeout)); err != nil {
		return graphExcerptTexts{}, err
	}
	texts, _, _, err := refs.BlockTexts(ctx, tx, who, asked)
	switch {
	case searchStatementEnded(err): // query_canceled
		slog.Warn("dispatch: leave the whole texts of graph excerpts unread past their bound",
			"blocks", len(asked), "bound", graphExcerptTextsTimeout, "error", err)
		return graphExcerptTexts{asked: asked, timedOut: true}, nil
	case err != nil:
		return graphExcerptTexts{}, err
	}
	return graphExcerptTexts{asked: asked, texts: texts}, nil
}

// commentEndsTheCut says whether cut holds pmdoc.TaskFormComment on its last line: with no line
// feed after it, or with one and no whole line after that, read with line feeds alone as the
// display read reads it. It is true of every cut holding a comment that takes the whole-text way: a
// task's empty paragraph holds nothing after the comment, so it ends on the comment's line, and a
// whole line of the cut after that line is one that closed it, which sends the comment the cut's
// way.
func commentEndsTheCut(cut string) bool {
	cut = pmdoc.LineFeeds(cut)
	for at := strings.Index(cut, pmdoc.TaskFormComment); at >= 0; {
		rest := cut[at+len(pmdoc.TaskFormComment):]
		end := strings.IndexByte(rest, '\n')
		if end < 0 || strings.IndexByte(rest[end+1:], '\n') < 0 {
			return true
		}
		next := strings.Index(rest, pmdoc.TaskFormComment)
		if next < 0 {
			return false
		}
		at += len(pmdoc.TaskFormComment) + next
	}
	return false
}

// wholeTextOf is what the comments of the excerpt of list's edge index are read in where the cut
// cannot decide them (excerptWhole): the head's own text, the block's text with the sum it must
// have, or the cause of the miss where no whole text is at hand.
func (list graphEdgeList) wholeTextOf(index int) excerptWhole {
	edge := &list.edges[index]
	source := edge.Source()
	switch {
	case source.Head != "":
		return excerptWhole{text: source.Head}
	case source.BlockSum == "":
		return excerptWhole{cause: graphExcerptMissNoProof}
	}
	target := refs.Target{Kind: "block", ID: edge.Node.ID}
	if list.texts.timedOut || !slices.Contains(list.texts.asked, target) {
		return excerptWhole{cause: graphExcerptMissNoProof}
	}
	text, recorded := list.texts.texts[target]
	if !recorded {
		return excerptWhole{cause: graphExcerptMissGone}
	}
	return excerptWhole{text: text, sum: source.BlockSum}
}

// excerptWhole is the text a cut's comments are read in where the cut cannot decide them: text,
// proven where sum is "" and proven only by its SHA-256 (refs.BlockTextSum) where sum is the
// text_sha256 the cut was written with, or cause, where no text is at hand.
type excerptWhole struct {
	text, sum, cause string
}

// read is the reading of the whole text of cut in grammar, the grammar the cut was written in,
// spelled as a piece where cut is one (pmdoc.DisplayGrammar.ReadTaskFormComments,
// pmdoc.PieceMarkdown), or the cause of the miss where it has none: the text's own cause, a text
// without its sum or without cut as its prefix (no proven whole text), and a parse the element
// guard stopped (guard stopped) or that left no tree (no proven whole text).
func (whole excerptWhole) read(cut string, piece bool, grammar pmdoc.DisplayGrammar) (pmdoc.TaskFormReading, string) {
	switch {
	case whole.cause != "":
		return pmdoc.TaskFormReading{}, whole.cause
	case whole.sum != "" && refs.BlockTextSum(whole.text) != whole.sum, !strings.HasPrefix(whole.text, cut):
		return pmdoc.TaskFormReading{}, graphExcerptMissNoProof
	}
	text := whole.text
	if piece {
		text = pmdoc.PieceMarkdown(text)
	}
	reading := grammar.ReadTaskFormComments(text)
	switch {
	case reading.Stopped:
		return pmdoc.TaskFormReading{}, graphExcerptMissGuard
	case reading.Unread:
		return pmdoc.TaskFormReading{}, graphExcerptMissNoProof
	}
	return reading, ""
}

// excerptDrawing is what drawExcerptComments decided of one cut: the Start of each comment its
// tree leaves out (pmdoc.TaskFormPlace), how many comments the cut holds, and how many of them
// missed by each cause.
type excerptDrawing struct {
	hidden   []int
	comments int
	misses   map[string]int
}

// drawExcerptComments decides which comments of cut its tree leaves out, each by one of the two ways
// (the head of this file): a task's empty paragraph that a whole line of the cut closes on the cut,
// and one that runs to the cut's end on whole, which is read once, at the first comment that needs
// it. A comment whole holds at the same bytes of the markdown (pmdoc.TaskFormPlace.Source) as a
// task's empty paragraph is left out, one it holds otherwise keeps its node, and so does one it
// holds at no such bytes, which nothing can place. Both are read in grammar, the grammar of the text
// the cut was written from, the cut as a cut is (pmdoc.DisplayGrammar.Cut), and where piece, both
// spelled as a piece is (pmdoc.PieceMarkdown), so each decision and each Start left out is the
// drawing's own (excerptTreeWithout); the whole text is read whole, and is matched by its bytes
// rather than its Starts, which a formula the cut leaves open can move.
func drawExcerptComments(cut string, piece bool, grammar pmdoc.DisplayGrammar, whole excerptWhole) excerptDrawing {
	drawn := cut
	if piece {
		drawn = pmdoc.PieceMarkdown(cut)
	}
	reading := grammar.Cut().ReadTaskFormComments(drawn)
	drawing := excerptDrawing{comments: len(reading.Comments)}
	var read bool
	var wholeReading pmdoc.TaskFormReading
	var cause string
	for _, comment := range reading.Comments {
		switch {
		case !comment.Form:
			continue
		case comment.Closed:
			drawing.hidden = append(drawing.hidden, comment.Start)
			continue
		}
		if !read {
			wholeReading, cause = whole.read(cut, piece, grammar)
			read = true
		}
		if cause != "" {
			if drawing.misses == nil {
				drawing.misses = map[string]int{}
			}
			drawing.misses[cause]++
			continue
		}
		at := slices.IndexFunc(wholeReading.Comments, func(place pmdoc.TaskFormPlace) bool { return place.Source == comment.Source })
		if at >= 0 && wholeReading.Comments[at].Form {
			drawing.hidden = append(drawing.hidden, comment.Start)
		}
	}
	return drawing
}

// graphExcerptsHidden is, by the index of each edge of list whose excerpt's tree leaves comments
// out, the Start of each (drawExcerptComments), for a caller given trees; a caller given none is
// drawn no tree and is answered nil. It reads every cut and every whole text once the references
// list read's transaction is over, and logs each excerpt it reads (logExcerptComments) whose cut
// holds pmdoc.TaskFormComment.
func (s *server) graphExcerptsHidden(list graphEdgeList, trees bool) map[int][]int {
	if !trees {
		return nil
	}
	var hidden map[int][]int
	for index, edge := range list.edges {
		if edge.Excerpt == nil {
			continue
		}
		if graphTextMode(edge.Node) == pmdoc.DisplayBody {
			// The body renderer already drops HTML comments; classification would invent hides or misses.
			if comments := strings.Count(edge.Excerpt.Text, pmdoc.TaskFormComment); comments > 0 {
				logExcerptComments(s.graphExcerptLog(), edge.GraphEdge, excerptDrawing{comments: comments})
			}
			continue
		}
		if !strings.Contains(edge.Excerpt.Text, pmdoc.TaskFormComment) {
			continue
		}
		source := graphExcerptSource(edge.Node, *edge.Excerpt, blockTreeSource{})
		drawing := drawExcerptComments(edge.Excerpt.Text, source.piece, source.read.Grammar(), list.wholeTextOf(index))
		logExcerptComments(s.graphExcerptLog(), edge.GraphEdge, drawing)
		if len(drawing.hidden) > 0 {
			if hidden == nil {
				hidden = map[int][]int{}
			}
			hidden[index] = drawing.hidden
		}
	}
	return hidden
}

// logExcerptComments logs, to log, the event of edge's excerpt, whose cut holds the comment, and
// one event for each cause by which comments of it missed, naming how many did.
func logExcerptComments(log *slog.Logger, edge model.GraphEdge, drawing excerptDrawing) {
	log.Info(graphExcerptCommentEvent, "node_kind", edge.Node.Kind, "node", edge.Node.ID,
		"comments", drawing.comments, "hidden", len(drawing.hidden))
	for _, cause := range graphExcerptMissCauses {
		if missed := drawing.misses[cause]; missed > 0 {
			log.Info(graphExcerptMissEvent, "cause", cause, "node_kind", edge.Node.Kind, "node", edge.Node.ID, "comments", missed)
		}
	}
}

// graphExcerptLog is the logger the reference graph's read writes its excerpts' events to: its
// graphExcerptLogs, and slog.Default() while that is nil, as production's is.
func (s *server) graphExcerptLog() *slog.Logger {
	if s.graphExcerptLogs == nil {
		return slog.Default()
	}
	return s.graphExcerptLogs
}

// excerptTreeWithout is the tree registerBlockTree reads of an excerpt, markdown read in mode with
// source beside it, in the grammar of its read cut as an excerpt is, a piece spelled as one
// (pmdoc.PieceMarkdown), with the comments whose Starts in that spelling are hidden left out
// (pmdoc.DisplayGrammar.DisplayJSONWithout): read with a stand-in definition of each label source
// holds after it, the stand-ins then taken out (withoutStandInDefinitions), or, where that tree
// does not end in them, read alone. It is read where it stands, for one answer, and cached and
// stored nowhere.
func excerptTreeWithout(mode pmdoc.DisplayMode, markdown string, source blockTreeSource, hidden []int) displaymodel.DisplayTree {
	grammar := source.read.Grammar().Cut()
	if source.piece {
		markdown = pmdoc.PieceMarkdown(markdown)
	}
	if len(source.labels) > 0 {
		tree := grammar.DisplayJSONWithout(pmdoc.WithStandInDefinitions(markdown, source.labels, source.read.ReadsMath()), mode, hidden)
		if shown, ok := withoutStandInDefinitions(tree, len(source.labels)); ok {
			return displaymodel.DisplayTree(shown)
		}
	}
	return displaymodel.DisplayTree(grammar.DisplayJSONWithout(markdown, mode, hidden))
}
