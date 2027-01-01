//go:build testhooks

package documents

var ParsePremortemForTest = parsePremortem

var ArtifactAnswersStatementForTest = artifactAnswersStatement

var ParseSpecRootsForTest = parseSpecRoots

type SpecFormReadForTest = specFormRead

const UnguardedFileReplacementsMetricForTest = unguardedFileReplacementsMetric

type ArtifactUploadResponseForTest = ArtifactUploadResponse

type ArtifactVersionTextForTest = ArtifactVersionText

type EditArtifactResponseForTest = EditArtifactResponse

var PremortemLensVerdictForTest = Premortem.LensVerdict

func PremortemRiskEarlyWarningForTest(v *PremortemRiskForAPI) string { return v.EarlyWarning }

func PremortemRiskHeadingForTest(v *PremortemRiskForAPI) string { return v.Heading }

func PremortemRiskPreventionForTest(v *PremortemRiskForAPI) string { return v.Prevention }

func PremortemRisksForTest(v *Premortem) []PremortemRiskForAPI { return v.Risks }
