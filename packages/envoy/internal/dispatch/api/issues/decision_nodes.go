package issues

import (
	"context"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// IssueDecisions are the decisions of one issue, open questions among them, before any of their trees is
// built.
type IssueDecisions struct {
	key     string
	entries []decisionEntry
}

// ReadIssueDecisions reads every decision of the issue key, or with specMarks those that shaped a block of
// its spec.
func (s *Server) ReadIssueDecisions(ctx context.Context, who model.Actor, key string, specMarks bool) (IssueDecisions, error) {
	decisions := IssueDecisions{key: key}
	var spec string
	var err error
	if specMarks {
		if spec, err = s.specRefKey(ctx, key); err != nil || spec == "" {
			return decisions, err
		}
	}
	decisions.entries, _, err = s.readDecisionEntries(ctx, who, key, spec)
	return decisions, err
}

// Targets names the node of each decision.
func (decisions IssueDecisions) Targets() []refs.Target {
	targets := make([]refs.Target, len(decisions.entries))
	for index, entry := range decisions.entries {
		targets[index] = entry.target()
	}
	return targets
}

// NameUnindexed adds to names each decision that they lack, from its own text. It is a block of a document
// that no block index holds yet, so nothing says when it was made or by whom.
func (decisions IssueDecisions) NameUnindexed(names map[refs.Target]refs.TargetName, origins text.Origins) {
	for _, entry := range decisions.entries {
		target := entry.target()
		if _, named := names[target]; named {
			continue
		}
		line, _ := refs.Title(entry.Text, origins)
		names[target] = refs.TargetName{Name: refs.BlockExcerpt(entry.Text, origins), Piece: true, Line: line, LinePiece: true, Node: model.GraphNode{
			Kind: entry.Node.Kind, ID: entry.Node.ID, Ref: entry.Ref, IssueKey: &decisions.key, State: entry.State,
		}}
	}
}

// FillDecisions writes into each of items, which are nodes of decisions, what it decided, and the block of
// the document that it stands in. It resolves reader.
func (s *Server) FillDecisions(ctx context.Context, decisions IssueDecisions, items []ops.Node, reader *texttrees.Reader) error {
	byTarget := make(map[refs.Target]decisionEntry, len(decisions.entries))
	for _, entry := range decisions.entries {
		byTarget[entry.target()] = entry
	}
	chosen := make([]decisionEntry, len(items))
	for index, item := range items {
		chosen[index] = byTarget[refs.Target{Kind: item.Kind, ID: item.ID}]
	}
	if _, err := s.shapeDecisionEntries(ctx, decisions.key, chosen, reader); err != nil {
		return err
	}
	reader.Resolve()
	for index, entry := range chosen {
		item := &items[index]
		item.Decision = entry.node()
		if place := entry.Document; place != nil {
			if item.Document == nil {
				item.Document = &ops.Document{ArtifactID: place.ArtifactID, Address: place.Ref}
			}
			item.Document.BlockID = place.BlockID
		}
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
		QuestionDocument: ops.TextScope{TextScope: entry.QuestionDocument}, Readings: make([]ops.Reading, len(entry.Readings)),
	}
	for index, reading := range entry.Readings {
		decision.Readings[index] = ops.Reading{
			Node: ops.Named(reading.Node), State: reading.State, ArtifactID: reading.ArtifactID, BlockID: reading.BlockID,
			Text: reading.Text, TextTree: reading.TextTree, AuthoredBy: (*ops.Named)(reading.AuthoredBy),
		}
	}
	return decision
}
