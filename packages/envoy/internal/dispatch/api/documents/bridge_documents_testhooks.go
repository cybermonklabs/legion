//go:build testhooks

package documents

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ArtifactBlockChangeForTest = artifactBlockChange

const ChangeChangedForTest = changeChanged

var CompareVersionsForTest = compareVersions

func CutVersionBlocksForTest(v *cutVersion) []cutBlock { return v.blocks }

const DocumentRepairsMetricForTest = documentRepairsMetric

var ErrSocketNotAdmittedForTest = errSocketNotAdmitted

var FileObjectOpenerForTest = fileObjectOpener

var ReadArtifactMultipartHeaderForTest = readArtifactMultipartHeader

var ReadCutVersionForTest = readCutVersion

var RepeatedUploadActorForTest = RepeatedUploadActor

var TextNotFoundForTest = textNotFound

type WritePauseStateForTest = writePauseState

var WrittenIDsInForTest = writtenIDsIn

var WrittenIDsNamesForTest = (*writtenIDs).names
