package core

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func blockEditsArguments(arguments json.RawMessage) []goingplan.BlockEdit {
	var args struct {
		Edits []goingplan.BlockEdit `json:"edits"`
	}
	_ = json.Unmarshal(arguments, &args)
	return args.Edits
}

func docsBlockEdits(edits []goingplan.BlockEdit) []docs.BlockEdit {
	converted := make([]docs.BlockEdit, len(edits))
	for at, edit := range edits {
		converted[at] = docs.BlockEdit{Block: edit.Block, Before: edit.Before, After: edit.After}
	}
	return converted
}

func (b *PlanBackend) observeBlockEdits(ctx context.Context, issue model.Issue, artifact model.Artifact, base goingDocumentBase,
	edits []goingplan.BlockEdit, summary string,
) (goingplan.Observation, error) {
	var shown goingplan.Observation
	found, err := b.server.Deps.Docs.SuggestBlocks(ctx, artifact.ID, docsBlockEdits(edits))
	if err != nil {
		if docs.IsProposalRefusal(err) {
			return shown, goingplan.Refusal{Reason: err.Error()}
		}
		return shown, err
	}
	base.Token = found.Token
	title := "Suggest a change to " + artifact.Name
	if IsSpecDocument(artifact) {
		title = "Suggest a change to the spec"
	}
	after := goingplan.BlockEditsAfter{Title: title, Summary: summary, Project: artifact.Project}
	return blockEditsShown(issue, artifact, base, edits, found.Now, after), nil
}

func blockEditsShown(issue model.Issue, artifact model.Artifact, base goingDocumentBase, edits []goingplan.BlockEdit, now []string,
	after goingplan.BlockEditsAfter,
) goingplan.Observation {
	var shown goingplan.Observation
	after.Edits = make([]goingplan.BlockEdit, len(edits))
	for at, edit := range edits {
		after.Edits[at] = goingplan.BlockEdit{Block: edit.Block, Before: now[at], After: edit.After}
	}
	shown.Item, shown.Issue = artifact.ID, issue.Key
	shown.Fields = []string{string(goingtools.DocumentEdit)}
	if issue.Claim != nil {
		shown.Claim = &goingplan.Holder{Kind: issue.Claim.Actor.Kind, ID: issue.Claim.Actor.ID}
	}
	shown.Before = GoingValue(base)
	shown.After = GoingValue(after)
	return shown
}

func (b *PlanBackend) suggestion(ctx context.Context, artifact string, edits []goingplan.BlockEdit) (goingplan.Suggestion, error) {
	found, err := b.server.Deps.Docs.SuggestBlocks(ctx, artifact, docsBlockEdits(edits))
	if err != nil {
		if docs.IsProposalRefusal(err) {
			return goingplan.Suggestion{}, goingplan.Refusal{Reason: err.Error()}
		}
		return goingplan.Suggestion{}, err
	}
	return goingplan.Suggestion{Quote: found.Quote, Occurrence: found.Occurrence, ReplaceWith: found.ReplaceWith}, nil
}

func goingKeptDocument(row goingplan.Row, reversal *goingplan.UndoLine) string {
	if row.State != "done" || row.Class != goingtools.DocumentEdit && row.Tool != "dispatch_artifact" || reversal == nil || len(reversal.Fields) == 0 ||
		slices.ContainsFunc(reversal.Fields, func(field goingplan.UndoField) bool { return field.OK }) {
		return ""
	}
	return reversal.Fields[0].Message
}
