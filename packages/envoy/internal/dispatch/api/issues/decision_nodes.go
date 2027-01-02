package issues

import (
	"context"
	"strings"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// IssueDecisions is one page of the decisions of one issue, open questions among them, before any of their
// trees is built.
type IssueDecisions struct {
	// Nodes is the node of each decision, and the document that holds it.
	Nodes []DecisionNode
	// Total counts the whole list, with a decision whose stored words do not parse, which no page holds.
	Total int
	Next  *string

	key      string
	byTarget map[refs.Target]decisionEntry
}

// DecisionNode is a decision as the graph knows it: Node, and the document that it stands in as the
// decision says it, nil where no document holds it now.
type DecisionNode struct {
	Target   refs.Target
	Node     model.GraphNode
	Document *ops.Document
}

// ReadIssueDecisions reads page of the decisions of the issue key, or with specMarks of those that shaped a
// block of its spec.
func (s *Server) ReadIssueDecisions(ctx context.Context, who model.Actor, key string, specMarks bool, page keyset.Page) (IssueDecisions, error) {
	var spec string
	var err error
	if specMarks {
		if spec, err = s.specRefKey(ctx, key); err != nil || spec == "" {
			return IssueDecisions{}, err
		}
	}
	decisions := IssueDecisions{key: key, byTarget: map[refs.Target]decisionEntry{}}
	cut := func(entries []decisionEntry) []decisionEntry {
		decisions.Total = len(entries)
		entries, decisions.Next = keyset.Sort(page, entries, decisionEntry.place)
		return entries
	}
	chosen := cut
	if specMarks {
		chosen = func(entries []decisionEntry) []decisionEntry { return entries }
	}
	entries, _, err := s.readDecisionEntries(ctx, who, key, spec, chosen)
	if err != nil {
		return IssueDecisions{}, err
	}
	if specMarks {
		entries = cut(entries)
	}
	project, _, _ := strings.Cut(key, "-")
	for _, entry := range entries {
		decisions.byTarget[entry.target()] = entry
		decisions.Nodes = append(decisions.Nodes, entry.graphNode(key, project))
	}
	return decisions, nil
}

func (entry decisionEntry) place() keyset.Place {
	return ops.PlaceOf(entry.made.at, entry.Node.Kind, entry.Node.ID, 0)
}

func (entry decisionEntry) graphNode(issue, project string) DecisionNode {
	read := DecisionNode{Target: entry.target(), Node: model.GraphNode{
		Kind: entry.Node.Kind, ID: entry.Node.ID, Ref: entry.Ref, IssueKey: &issue, Project: project,
		State: entry.State, Visibility: entry.made.visibility, MadeAt: entry.made.at,
	}}
	if entry.made.by != nil {
		read.Node.MadeBy = []model.Actor{*entry.made.by}
	}
	if entry.made.document != nil {
		read.Node.Parent = &model.NodeParent{Kind: graphstore.KindArtifact, ID: *entry.made.document}
	}
	if place := entry.Document; place != nil {
		read.Document = &ops.Document{ArtifactID: place.ArtifactID, Address: place.Ref, Name: entry.made.documentName, BlockID: place.BlockID}
	}
	return read
}

// Title is the title of the decision target, as a read of its address answers it, and whether it starts
// inside the decision's text.
func (decisions IssueDecisions) Title(target refs.Target, origins text.Origins) (title string, piece bool) {
	entry := decisions.byTarget[target]
	if entry.Question != nil {
		return refs.Title(*entry.Question, origins)
	}
	return refs.Title(refs.BlockExcerpt(entry.Text, origins), origins)
}

// FillDecisions writes into each of items, which are nodes of decisions, what it decided. It resolves
// reader.
func (s *Server) FillDecisions(ctx context.Context, decisions IssueDecisions, items []ops.Node, reader *texttrees.Reader) error {
	chosen := make([]decisionEntry, len(items))
	for index, item := range items {
		chosen[index] = decisions.byTarget[refs.Target{Kind: item.Kind, ID: item.ID}]
	}
	if _, err := s.shapeDecisionEntries(ctx, decisions.key, chosen, reader); err != nil {
		return err
	}
	reader.Resolve()
	for index, entry := range chosen {
		items[index].Decision = entry.node()
	}
	return nil
}

func (entry decisionEntry) target() refs.Target {
	return refs.Target{Kind: entry.Node.Kind, ID: entry.Node.ID}
}

func (entry decisionEntry) node() *ops.Decision {
	decision := &ops.Decision{
		Kind: entry.Kind, Text: entry.Text, TextTree: entry.TextTree, TextSHA256: entry.TextSHA256,
		Question: entry.Question, Options: entry.Options, Urgency: entry.Urgency, Multiple: entry.Multiple, AnswerState: entry.AnswerState,
		Answer: entry.Answer, AnswerTree: entry.AnswerTree, Selected: entry.Selected, SelectedTrees: entry.SelectedTrees,
		AnsweredBy: entry.AnsweredBy, AnsweredAt: entry.AnsweredAt, Resolution: entry.Resolution,
		Declined: entry.Declined, DeclinedNote: entry.DeclinedNote,
		Uncertainty: entry.Uncertainty, UncertaintyReason: entry.UncertaintyReason, DecidedBy: (*ops.Decider)(entry.DecidedBy),
		KeptBy: entry.KeptBy, KeptTextSum: entry.KeptTextSum,
		Replaced: entry.Replaced, Kept: entry.Kept, WaitingReview: entry.WaitingReview,
		ChangedVersion: entry.ChangedVersion, ChangedAt: entry.ChangedAt, Shaped: entry.Shaped, FromAsk: entry.FromAsk,
		QuestionDocument: entry.QuestionDocument, Readings: make([]ops.Reading, len(entry.Readings)),
	}
	for index, reading := range entry.Readings {
		decision.Readings[index] = ops.Reading{
			Node: ops.Named(reading.Node), State: reading.State, ArtifactID: reading.ArtifactID, BlockID: reading.BlockID,
			Text: reading.Text, TextTree: reading.TextTree, AuthoredBy: (*ops.Named)(reading.AuthoredBy),
		}
	}
	return decision
}
