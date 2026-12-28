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
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	graphExcerptCommentEvent = "dispatch: a graph excerpt's cut holds the task form's empty comment"
	graphExcerptMissEvent    = "dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it"
)

const (
	graphExcerptMissNoProof = "no proven whole text"
	graphExcerptMissGone    = "gone source"
	graphExcerptMissGuard   = "guard stopped"
)

var graphExcerptMissCauses = []string{graphExcerptMissNoProof, graphExcerptMissGone, graphExcerptMissGuard}

const graphExcerptTextsTimeout = time.Second

type graphEdgeList struct {
	edges              []refs.Edge
	texts              graphExcerptTexts
	statusCommentTexts map[string]string
}

type graphExcerptTexts struct {
	asked    []refs.Target
	texts    map[refs.Target]string
	timedOut bool
}

func graphExcerptBlockTexts(ctx context.Context, tx pgx.Tx, who model.Actor, edges []refs.Edge, versions *refs.VersionTexts) (graphExcerptTexts, error) {
	type versionedBlock struct {
		artifactID, blockID string
		version             int
	}
	var asked, indexed []refs.Target
	var owed map[refs.Target]versionedBlock
	for _, edge := range edges {
		if edge.Source().BlockSum == "" || edge.Excerpt == nil || graphTextMode(edge.Node) == pmdoc.DisplayBody ||
			!commentEndsTheCut(edge.Excerpt.Text) {
			continue
		}
		if target := (refs.Target{Kind: "block", ID: edge.Node.ID}); !slices.Contains(asked, target) {
			asked = append(asked, target)
			if version := edge.Source().OwedVersion; version > 0 && edge.Node.Parent != nil {
				if owed == nil {
					owed = make(map[refs.Target]versionedBlock)
				}
				owed[target] = versionedBlock{edge.Node.Parent.ID, edge.Node.BlockID, version}
			} else {
				indexed = append(indexed, target)
			}
		}
	}
	if len(asked) == 0 {
		return graphExcerptTexts{}, nil
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(graphExcerptTextsTimeout)); err != nil {
		return graphExcerptTexts{}, err
	}
	texts, _, err := refs.BlockTexts(ctx, tx, who, indexed)
	if err == nil && len(owed) > 0 {
		if texts == nil {
			texts = make(map[refs.Target]string)
		}
		for target, source := range owed {
			var text string
			var found, admitted bool
			text, found, admitted, err = versions.OwedBlockText(ctx, tx, source.artifactID, source.version, source.blockID)
			if err != nil {
				break
			}
			if found && admitted {
				texts[target] = text
			}
		}
	}
	switch {
	case searchStatementEnded(err):
		slog.Warn("dispatch: leave the whole texts of graph excerpts unread past their bound",
			"blocks", len(asked), "bound", graphExcerptTextsTimeout, "error", err)
		return graphExcerptTexts{asked: asked, timedOut: true}, nil
	case err != nil:
		return graphExcerptTexts{}, err
	}
	return graphExcerptTexts{asked: asked, texts: texts}, nil
}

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

type excerptWhole struct {
	text, sum, cause string
}

func (whole excerptWhole) read(cut string) (pmdoc.TaskFormReading, string) {
	switch {
	case whole.cause != "":
		return pmdoc.TaskFormReading{}, whole.cause
	case whole.sum != "" && refs.BlockTextSum(whole.text) != whole.sum, !strings.HasPrefix(whole.text, cut):
		return pmdoc.TaskFormReading{}, graphExcerptMissNoProof
	}
	reading := pmdoc.ReadTaskFormComments(whole.text)
	switch {
	case reading.Stopped:
		return pmdoc.TaskFormReading{}, graphExcerptMissGuard
	case reading.Unread:
		return pmdoc.TaskFormReading{}, graphExcerptMissNoProof
	}
	return reading, ""
}

type excerptDrawing struct {
	hidden   []int
	comments int
	misses   map[string]int
}

func drawExcerptComments(cut string, whole excerptWhole) excerptDrawing {
	reading := pmdoc.ReadTaskFormComments(cut)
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
			wholeReading, cause = whole.read(cut)
			read = true
		}
		if cause != "" {
			if drawing.misses == nil {
				drawing.misses = map[string]int{}
			}
			drawing.misses[cause]++
			continue
		}
		at := slices.IndexFunc(wholeReading.Comments, func(place pmdoc.TaskFormPlace) bool { return place.Start == comment.Start })
		if at >= 0 && wholeReading.Comments[at].Form {
			drawing.hidden = append(drawing.hidden, comment.Start)
		}
	}
	return drawing
}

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
			if comments := strings.Count(edge.Excerpt.Text, pmdoc.TaskFormComment); comments > 0 {
				logExcerptComments(s.graphExcerptLog(), edge.GraphEdge, excerptDrawing{comments: comments})
			}
			continue
		}
		if !strings.Contains(edge.Excerpt.Text, pmdoc.TaskFormComment) {
			continue
		}
		drawing := drawExcerptComments(edge.Excerpt.Text, list.wholeTextOf(index))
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

func logExcerptComments(log *slog.Logger, edge model.GraphEdge, drawing excerptDrawing) {
	log.Info(graphExcerptCommentEvent, "node_kind", edge.Node.Kind, "node", edge.Node.ID,
		"comments", drawing.comments, "hidden", len(drawing.hidden))
	for _, cause := range graphExcerptMissCauses {
		if missed := drawing.misses[cause]; missed > 0 {
			log.Info(graphExcerptMissEvent, "cause", cause, "node_kind", edge.Node.Kind, "node", edge.Node.ID, "comments", missed)
		}
	}
}

func (s *server) graphExcerptLog() *slog.Logger {
	if s.graphExcerptLogs == nil {
		return slog.Default()
	}
	return s.graphExcerptLogs
}

func excerptTreeWithout(mode pmdoc.DisplayMode, markdown string, piece bool, source blockTreeSource, hidden []int) displaymodel.DisplayTree {
	if piece {
		markdown, hidden = pieceHidden(markdown, hidden)
	}
	if len(source.labels) > 0 {
		tree := pmdoc.DisplayJSONWithout(pmdoc.WithStandInDefinitions(markdown, source.labels), mode, hidden)
		if shown, ok := withoutStandInDefinitions(tree, len(source.labels)); ok {
			return displaymodel.DisplayTree(shown)
		}
	}
	return displaymodel.DisplayTree(pmdoc.DisplayJSONWithout(markdown, mode, hidden))
}

func pieceHidden(markdown string, hidden []int) (string, []int) {
	spelled := pmdoc.PieceMarkdown(markdown)
	if len(spelled) == len(markdown) {
		return markdown, hidden
	}
	lead := len(spelled) - len(markdown) + len(text.ByteOrderMark)
	form := map[int]bool{}
	for _, place := range pmdoc.ReadTaskFormComments(spelled).Comments {
		form[place.Start] = place.Form
	}
	var kept []int
	for _, start := range hidden {
		if form[start+lead] {
			kept = append(kept, start+lead)
		}
	}
	return spelled, kept
}
