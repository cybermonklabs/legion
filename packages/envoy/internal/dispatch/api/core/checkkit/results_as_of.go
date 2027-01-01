package checkkit

import (
	"context"
	"fmt"

	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

// The index can be written after the cut and records no write time, so it cannot prove a version or digest at the cut.
func (s *Server) checkBlocksAtTheCut(ctx context.Context, artifact model.Artifact, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	version, err := approvedVerificationVersion(ctx, s.Deps.Store.Pool, artifact.ID)
	if err != nil {
		return nil, err
	}
	stored, _, texts, err := documentkit.Of(s.Server).VersionAtTheCut(ctx, artifact.ID, version, documentkit.CheckTextsAtTheCutStatement)
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s at the cut: %w", artifact.ID, err)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, fmt.Errorf("read the check blocks of document %s: %w", artifact.ID, err)
	}
	checks := documentkit.CheckBlocksOfTree(artifact.ID, tree, texts, trees)
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	AddressChecks(checks, artifact)
	return checks, nil
}

func checkBlocksOfRendering(artifactID, markdown string, texts map[string]string, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	tree, err := documentkit.ParseTypedBlocks(artifactID, "check", markdown)
	if err != nil {
		return nil, err
	}
	return documentkit.CheckBlocksOfTree(artifactID, tree, texts, trees), nil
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
	return !ciResultRoleRefused(result) && (result.CIAbsent || ReadsTheLiveDeploy(*check))
}
