package checkkit

import (
	"context"
	"fmt"
	"maps"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type checkWordsAtTheCut struct {
	version int
	texts   map[string]string
	memo    CheckWordsMemo
}

// The index can be written after the cut and records no write time, so it cannot prove a version or digest at the cut.
func (s *Server) checkBlocksAtTheCut(ctx context.Context, artifact model.Artifact, trees *texttrees.Reader) ([]displaymodel.CheckBlock, *checkWordsAtTheCut, error) {
	version, err := approvedVerificationVersion(ctx, s.Deps.Store.Pool, artifact.ID)
	if err != nil {
		return nil, nil, err
	}
	stored, _, texts, err := documentkit.Of(s.Server).VersionAtTheCut(ctx, artifact.ID, version, documentkit.CheckTextsAtTheCutStatement)
	if err != nil {
		return nil, nil, fmt.Errorf("read the checks of %s at the cut: %w", artifact.ID, err)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, nil, fmt.Errorf("read the check blocks of document %s: %w", artifact.ID, err)
	}
	checks := documentkit.CheckBlocksOfTree(artifact.ID, tree, texts, trees)
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil, nil
	}
	AddressChecks(checks, artifact)
	words := &checkWordsAtTheCut{version: stored.Number, texts: make(map[string]string)}
	maps.Copy(words.texts, checkTextsOfTree(tree))
	maps.Copy(words.texts, texts)
	return checks, words, nil
}

func (w *checkWordsAtTheCut) hasOrdinaryResult(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock) (bool, error) {
	if w == nil || w.version <= 0 || w.texts[check.BlockID] == "" {
		return HasOrdinaryResult(check.Results), nil
	}
	text := w.texts[check.BlockID]
	key := checkWordsKey{check.ArtifactID, check.BlockID, w.version}
	if w.memo.checks == nil {
		w.memo.checks = make(map[checkWordsKey]checkWordsHistory)
	}
	w.memo.checks[key] = checkWordsHistory{current: []string{text}, stored: true, moved: make(map[checkWordStamp]bool)}
	words := displaymodel.CheckBlock{
		ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: w.version, SHA256: refs.BlockTextSum(text),
		Results: slices.Clone(check.Results),
	}
	if err := w.memo.Annotate(ctx, q, &words); err != nil {
		return false, err
	}
	return HasOrdinaryResult(words.Results), nil
}

func (w *checkWordsAtTheCut) hasOrdinaryResult(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock) (bool, error) {
	if w == nil || w.version <= 0 || w.texts[check.BlockID] == "" {
		return HasOrdinaryResult(check.Results), nil
	}
	text := w.texts[check.BlockID]
	key := checkWordsKey{check.ArtifactID, check.BlockID, w.version}
	if w.memo.checks == nil {
		w.memo.checks = make(map[checkWordsKey]checkWordsHistory)
	}
	w.memo.checks[key] = checkWordsHistory{current: []string{text}, stored: true, moved: make(map[checkWordStamp]bool)}
	words := displaymodel.CheckBlock{
		ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: w.version, SHA256: refs.BlockTextSum(text),
		Results: slices.Clone(check.Results),
	}
	if err := w.memo.Annotate(ctx, q, &words); err != nil {
		return false, err
	}
	return HasOrdinaryResult(words.Results), nil
}

func checkAtTheCut(ctx context.Context, check *displaymodel.CheckBlock, place string, ci bool) {
	asof.LeaveOut(ctx, place+"/version", place+"/sha256")
	asof.LeaveOut(ctx, place+"/compared_with", place+"/compared_nothing", place+"/pass_stands")
	asof.LeaveOut(ctx, place+"/repo")
	if ci {
		asof.LeaveOut(ctx, place+"/ci", place+"/ci_unread")
	}
	resultAt := asof.ElementsOf(place + "/results")
	for number := range check.Results {
		result := resultAt(number)
		asof.LeaveOut(ctx, result+"/commit_stands", result+"/currency", result+"/check_words_moved")
		if qualificationLeftOut(check, &check.Results[number]) {
			asof.LeaveOut(ctx, result+"/not_counted")
		}
	}
}

func keepResultsThatMayStand(check *displaymodel.CheckBlock) {
	count := len(check.Results)
	check.ResultCount = &count
	if count == 0 {
		return
	}
	newest := check.Results[0].ID
	check.Results = slices.DeleteFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.NotCounted != "" && result.ID != newest
	})
}

func qualificationLeftOut(check *displaymodel.CheckBlock, result *displaymodel.CheckResult) bool {
	return !ciResultRoleRefused(result) && (result.CIAbsent || ReadsTheLiveDeploy(*check))
}
