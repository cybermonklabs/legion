package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func refuseResultsCommitAtCut(w http.ResponseWriter, r *http.Request) bool {
	return refuseAtCut(w, r, apiform.RefuseAtCut(r, "at",
		"a read of the results at a past time compares no result with a commit, because where a commit stands is a GitHub read now"))
}

// The index can be written after the cut and records no write time, so it cannot prove a version or digest at the cut.
func (s *server) checkBlocksAtTheCut(ctx context.Context, artifact model.Artifact, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	version, err := approvedVerificationVersion(ctx, s.deps.Store.Pool, artifact.ID)
	if err != nil {
		return nil, err
	}
	stored, _, texts, err := s.versionAtTheCut(ctx, artifact.ID, version, checkTextsAtTheCutStatement)
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s at the cut: %w", artifact.ID, err)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, fmt.Errorf("read the check blocks of document %s: %w", artifact.ID, err)
	}
	checks := checkBlocksOfTree(artifact.ID, tree, texts, trees)
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	addressChecks(checks, artifact)
	return checks, nil
}

func checkBlocksOfRendering(artifactID, markdown string, texts map[string]string, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	tree, err := parseTypedBlocks(artifactID, "check", markdown)
	if err != nil {
		return nil, err
	}
	return checkBlocksOfTree(artifactID, tree, texts, trees), nil
}

func checkBlocksOfTree(artifactID string, tree *pmdoc.Node, texts map[string]string, trees *texttrees.Reader) []displaymodel.CheckBlock {
	var checks []displaymodel.CheckBlock
	var typedTrees []typedBlockTree
	visitTypedBlocks(tree, "check", texts, trees != nil, func(node *pmdoc.Node, _ string, tree typedBlockTree) {
		check := docs.CheckBlockOf(node)
		check.ArtifactID, check.Text, check.Results = artifactID, blockWords(node), []displaymodel.CheckResult{}
		if check.When == docs.CheckWhenBeforeMerge {
			check.RequiredWords = checkapply.RequiredWords(node)
		}
		checks = append(checks, check)
		if trees != nil {
			typedTrees = append(typedTrees, tree)
		}
	})
	for index, tree := range typedTrees {
		registerBlockTree(trees, pmdoc.DisplayLatest, &checks[index].TextTree, tree.markdown, tree.source)
	}
	return checks
}

func checkAtTheCut(ctx context.Context, check *displaymodel.CheckBlock, index int, ci bool) {
	place := asof.ElementsOf("/checks")(index)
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
	return !ciResultRoleRefused(result) && (result.CIAbsent || readsTheLiveDeploy(*check))
}
