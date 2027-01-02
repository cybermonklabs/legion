package checkkit

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	// VersionAtACutText names the version of the Verification document whose checks a read at a past time gives
	// (inboxsql.VerificationApprovalApplies).
	VersionAtACutText = "the version of the Verification document that was approved by the cut, or of its newest version at the cut where none was " +
		"or where an approval does not count (it counts where the issue has a parent in its own project, or where its project gates a step)"

	// TypelessVersionAtACutText follows a sentence that names a version as VersionAtACutText does.
	TypelessVersionAtACutText = "A version so read that stores no markdown, no bytes and no hash is refused as GET /api/v2/artifacts/{id}/versions/{number} refuses it: " +
		"500 FILE_MISSING, or 503 FILE_STORE_UNCONFIGURED where no file store is configured."
)

// RefuseCommitAtCut answers a read of an issue's checks at a past time that names a commit in at with its refusal, and says
// whether it did.
func RefuseCommitAtCut(w http.ResponseWriter, r *http.Request) bool {
	return core.RefuseAtCut(w, r, apiform.RefuseAtCut(r, "at",
		"a read of the results at a past time compares no result with a commit, because where a commit stands is a GitHub read now"))
}

// The index can be written after the cut and records no write time, so it cannot prove a version or digest at the cut.
func (s *Server) checkBlocksAtTheCut(ctx context.Context, q core.Queryer, artifact model.Artifact, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	version, err := approvedVerificationVersion(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	stored, _, texts, err := documentkit.Of(s.Server).VersionAtTheCut(ctx, q, artifact.ID, version, documentkit.CheckTextsAtTheCutStatement)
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
