//go:build testhooks

package documents

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type BlockSchemaReadForTest = blockSchemaRead

var ParsePremortemForTest = parsePremortem

var ParseSpecRootsForTest = parseSpecRoots

type SpecFormReadForTest = specFormRead

const UnguardedFileReplacementsMetricForTest = unguardedFileReplacementsMetric

const UnguardedReplacementsMetricForTest = unguardedReplacementsMetric

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ArtifactUploadResponseForTest = ArtifactUploadResponse

type ArtifactVersionTextForTest = ArtifactVersionText

type EditArtifactResponseForTest = EditArtifactResponse

var LockAgentArtifactsForTest = lockAgentArtifacts

const MaxNewArtifactKeyBytesForTest = MaxNewArtifactKeyBytes

type MyReviewsReadForTest = MyReviewsRead

var PremortemLensVerdictForTest = Premortem.LensVerdict

func PremortemRiskEarlyWarningForTest(v *PremortemRiskForAPI) string { return v.EarlyWarning }

func PremortemRiskHeadingForTest(v *PremortemRiskForAPI) string { return v.Heading }

func PremortemRiskPreventionForTest(v *PremortemRiskForAPI) string { return v.Prevention }

func PremortemRisksForTest(v *Premortem) []PremortemRiskForAPI { return v.Risks }

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
