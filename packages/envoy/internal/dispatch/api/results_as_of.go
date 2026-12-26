package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func refuseResultsCommitAtCut(w http.ResponseWriter, r *http.Request) bool {
	return refuseParameterAtCut(w, r, "at",
		"a read of the results at a past time compares no result with a commit, because where a commit stands is a GitHub read now")
}

// The index can be written after the cut and records no write time, so it cannot prove a version or digest at the cut.
func (s *server) checkBlocksAtTheCut(ctx context.Context, artifact model.Artifact, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
	version, err := approvedVerificationVersion(ctx, s.deps.Store.Pool, artifact.ID)
	if err != nil {
		return nil, err
	}
	stored, _, recorded, err := s.versionAtTheCut(ctx, artifact.ID, version, true)
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s at the cut: %w", artifact.ID, err)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, fmt.Errorf("read the check blocks of document %s: %w", artifact.ID, err)
	}
	checks := checkBlocksOfTree(artifact.ID, tree, recorded, trees)
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	addressChecks(checks, artifact)
	return checks, nil
}

func checkBlocksOfRendering(artifactID, markdown string, texts map[string]string, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
	tree, err := parseTypedBlocks(artifactID, "check", markdown)
	if err != nil {
		return nil, err
	}
	return checkBlocksOfTree(artifactID, tree, texts, trees), nil
}

func checkBlocksOfTree(artifactID string, tree *pmdoc.Node, texts map[string]string, trees *displayTreeReader) []displaymodel.CheckBlock {
	var checks []displaymodel.CheckBlock
	var typedTrees []typedBlockTree
	visitTypedBlocks(tree, "check", texts, trees != nil, func(node *pmdoc.Node, _ string, tree typedBlockTree) {
		check := docs.CheckBlockOf(node)
		check.ArtifactID, check.Text, check.Results = artifactID, blockWords(node), []displaymodel.CheckResult{}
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

func checksAtTheCut(ctx context.Context, checks []displaymodel.CheckBlock) {
	at := elementsOf("/checks")
	for index := range checks {
		check := &checks[index]
		place := at(index)
		leaveOut(ctx, place+"/version", place+"/sha256")
		leaveOut(ctx, place+"/compared_with", place+"/compared_nothing", place+"/pass_stands")
		leaveOut(ctx, place+"/repo")
		if validCICheck(*check, hasOrdinaryResult(check.Results)) {
			leaveOut(ctx, place+"/ci")
		}
		resultAt := elementsOf(place + "/results")
		live := readsTheLiveDeploy(*check)
		for number := range check.Results {
			result := resultAt(number)
			leaveOut(ctx, result+"/commit_stands", result+"/currency", result+"/check_words_moved")
			recorded := &check.Results[number]
			if live || (recorded.CIAbsent && recorded.Role != "" && recorded.Role != workflowstore.RoleAcceptance) {
				leaveOut(ctx, result+"/not_counted")
			}
		}
	}
}
