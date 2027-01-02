package documents

import (
	"context"

	"log/slog"

	"sync"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/poolguard"
)

const (
	decisionBlockCheckLimit = 5
)

func replayedDecisionBlockChecks(blocks []docs.AddedAskBlock) []displaymodel.DecisionBlockCheck {
	checks := make([]displaymodel.DecisionBlockCheck, len(blocks))
	for index, block := range blocks {
		checks[index] = displaymodel.DecisionBlockCheck{BlockID: block.ID, Question: block.Question, Suggestions: searchkit.ReplayedSuggestions()}
	}
	return checks
}

func (s *Server) DecisionBlockChecks(
	ctx context.Context, artifact model.Artifact, blocks []docs.AddedAskBlock, actor model.Actor, committed time.Time,
	viewer func(context.Context) (model.Viewer, error),
) []displaymodel.DecisionBlockCheck {
	if len(blocks) == 0 {
		return nil
	}
	bounded, cancel, _ := searchkit.Of(s.Server).RelatedBounds(ctx)
	defer cancel()
	viewerCtx, viewerCtxErr := poolguard.ForConcurrentRead(bounded)
	resolveViewer := sync.OnceValues(func() (model.Viewer, error) {
		if viewerCtxErr != nil {
			return model.Viewer{}, viewerCtxErr
		}
		return viewer(viewerCtx)
	})
	checks := make([]displaymodel.DecisionBlockCheck, len(blocks))
	var overflow []searchkit.RelatedCheckRecord
	var running duty.Work
	for index, block := range blocks {
		source := searchkit.SuggestionSource{Kind: "decision_block", BlockID: block.ID, Actor: actor}
		if artifact.IssueKey != nil {
			source.IssueKey = *artifact.IssueKey
		} else {
			source.ArtifactID = artifact.ID
		}
		input := searchkit.RelatedInput{
			Project: artifact.Project, Text: block.Question, Title: block.Question,
			Source: source, Question: true, Record: true,
			MeaningBy: searchkit.Of(s.Server).WriteMeaningDeadline(committed, 0),
			Viewer:    func(context.Context) (model.Viewer, error) { return resolveViewer() },
		}
		checks[index] = displaymodel.DecisionBlockCheck{BlockID: block.ID, Question: block.Question}
		if index >= decisionBlockCheckLimit {
			suggestions := searchkit.NotMadeSuggestions("more than five new ask blocks in one edit")
			checks[index].Suggestions = suggestions
			overflow = append(overflow, searchkit.RelatedCheckRecord{
				Source: source, Suggestions: suggestions,
				Record: searchkit.RelatedRecord{Project: artifact.Project, Reason: searchkit.RelatedReasonTooManyBlocks, Terms: []string{}},
			})
			continue
		}
		checkCtx, err := poolguard.ForConcurrentRead(bounded)
		if err != nil {
			slog.Warn("dispatch: related-item check not made", "error", err)
			checks[index].Suggestions = searchkit.Of(s.Server).RelatedCheckNotRun(ctx, input, searchkit.RelatedReasonSearchFailed, searchkit.RelatedSearchFailedMissing)
			continue
		}
		running.Go(func() {
			checks[index].Suggestions = searchkit.Of(s.Server).RelatedCheck(checkCtx, input)
		})
	}
	if len(overflow) > 0 {
		searchkit.Of(s.Server).RecordRelatedChecks(ctx, overflow...)
	}
	running.Wait()
	return checks
}
