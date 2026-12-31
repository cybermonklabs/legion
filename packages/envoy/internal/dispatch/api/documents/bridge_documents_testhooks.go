//go:build testhooks

package documents

import (
	"context"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentArtifactsListMaxForTest = agentArtifactsListMax

type ArtifactBlockChangeForTest = artifactBlockChange

const ChangeChangedForTest = changeChanged

var CompareVersionsForTest = compareVersions

func CutVersionBlocksForTest(v *cutVersion) []cutBlock { return v.blocks }

const DocumentRepairsMetricForTest = documentRepairsMetric

var ErrSocketNotAdmittedForTest = errSocketNotAdmitted

var FileObjectOpenerForTest = fileObjectOpener

const FileTextBacklogItemWaitForTest = fileTextBacklogItemWait

var FileTextExtractorBacklogForTest = (*fileTextExtractor).backlog

var FileTextExtractorFreshForTest = (*fileTextExtractor).fresh

// kept for one release: file-search-roll-repair
const FileTextRollRetryForTest = fileTextRollRetry

const MaxApprovalVersionForTest = maxApprovalVersion

func NewFileTextExtractorForTest(database *store.Store, commit string, c clock.Clock) *fileTextExtractor {
	return &fileTextExtractor{database: database, commit: commit, clock: c}
}

var ReadArtifactMultipartHeaderForTest = readArtifactMultipartHeader

var ReadCutVersionForTest = readCutVersion

var RefuseLongSummaryForTest = RefuseLongSummary

var RepeatedUploadActorForTest = RepeatedUploadActor

var TextNotFoundForTest = textNotFound

type WritePauseStateForTest = writePauseState

var WrittenIDsInForTest = writtenIDsIn

var WrittenIDsNamesForTest = (*writtenIDs).names

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentOwnsFilesOnlyForTest = agentOwnsFilesOnly

type OutsideSchemaTextForTest = OutsideSchemaText

func PremortemFirstSliceForTest(v *Premortem) string { return v.FirstSlice }

func PremortemRiskNumberForTest(v *PremortemRiskForAPI) int { return v.Number }

func PremortemVerdictForTest(v *Premortem) string { return v.Verdict }

func PremortemWorldClassForTest(v *Premortem) string { return v.WorldClass }

var ServerNextArtifactSlugForTest = func(s *core.Server, ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (string, error) {
	return Of(s).nextArtifactSlug(ctx, q, target, name)
}

const UnguardedFileReplacementMessageForTest = unguardedFileReplacementMessage

var VersionAnswerTypeForTest = versionAnswerType
