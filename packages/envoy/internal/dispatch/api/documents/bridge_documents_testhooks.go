//go:build testhooks

package documents

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentArtifactsListMaxForTest = agentArtifactsListMax

type ArtifactBlockChangeForTest = artifactBlockChange

type BlockEditsResponseForTest = blockEditsResponse

const ChangeChangedForTest = changeChanged

var CompareVersionsForTest = compareVersions

func CutVersionBlocksForTest(v *cutVersion) []cutBlock { return v.blocks }

const DocumentRepairsMetricForTest = documentRepairsMetric

type EditedBlockForTest = editedBlock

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
