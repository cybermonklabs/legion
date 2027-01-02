//go:build testhooks

package documents

import (
	"context"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const AgentArtifactsListMaxForTest = agentArtifactsListMax

func CompareVersionsForTest(ctx context.Context, before, after versions.Stored, reads func(bytes int)) (documents.ArtifactChanges, error) {
	return compareVersions(ctx, before, after, comparisonHooks{reads: reads})
}

func CutVersionBlocksForTest(v *cutVersion) []cutBlock { return v.blocks }

const DocumentRepairsMetricForTest = documentRepairsMetric

var ErrSocketNotAdmittedForTest = errSocketNotAdmitted

var FileObjectOpenerForTest = fileObjectOpener

const FileTextBacklogItemWaitForTest = fileTextBacklogItemWait

func FilePiecesLanesForTest(database *store.Store, c clock.Clock) (fresh, fill duty.WokenLoop) {
	writer := &filePiecesWriter{database: database, pause: func(context.Context) error { return nil }, clock: c}
	return writer.fresh(nil), writer.fill()
}

var FileTextExtractorBacklogForTest = (*fileTextExtractor).backlog

var FileTextExtractorFreshForTest = (*fileTextExtractor).fresh

// kept for one release: file-search-roll-repair
const FileTextRollRetryForTest = fileTextRollRetry

const MaxApprovalVersionForTest = maxApprovalVersion

func NewFileTextExtractorForTest(database *store.Store, commit string, c clock.Clock) *fileTextExtractor {
	return &fileTextExtractor{database: database, commit: commit, clock: c}
}

func NewPausedFileTextExtractorForTest(database *store.Store, pause func(context.Context) error, c clock.Clock) *fileTextExtractor {
	return &fileTextExtractor{database: database, pause: pause, clock: c}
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

const AgentOwnsFilesOnlyForTest = agentOwnsFilesOnly

type OutsideSchemaTextForTest = OutsideSchemaText

func PremortemFirstSliceForTest(v *Premortem) string { return v.FirstSlice }

func PremortemRiskNumberForTest(v *PremortemRiskForAPI) int { return v.Number }

func PremortemVerdictForTest(v *Premortem) string { return v.Verdict }

func PremortemWorldClassForTest(v *Premortem) string { return v.WorldClass }

const UnguardedFileReplacementMessageForTest = unguardedFileReplacementMessage

var VersionAnswerTypeForTest = versionAnswerType
