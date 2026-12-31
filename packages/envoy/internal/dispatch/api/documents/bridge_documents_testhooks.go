//go:build testhooks

package documents

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentArtifactsListMaxForTest = agentArtifactsListMax

type ArtifactBlockChangeForTest = artifactBlockChange

const ChangeChangedForTest = changeChanged

func CompareVersionsForTest(before, after versions.Stored, reads func(bytes int)) (artifactChanges, error) {
	return compareVersions(before, after, comparisonHooks{reads: reads})
}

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

func ReadCutVersionForTest(stored versions.Stored, reads func(bytes int)) (cutVersion, error) {
	return readCutVersion(stored, comparisonHooks{reads: reads})
}

var RefuseLongSummaryForTest = RefuseLongSummary

var RepeatedUploadActorForTest = RepeatedUploadActor

var TextNotFoundForTest = textNotFound

type WritePauseStateForTest = writePauseState

func WrittenIDsInForTest(stored string, reads func(bytes int)) *writtenIDs {
	return writtenIDsIn(stored, comparisonHooks{reads: reads})
}

var WrittenIDsNamesForTest = (*writtenIDs).names
