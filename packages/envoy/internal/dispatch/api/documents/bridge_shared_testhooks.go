//go:build testhooks

package documents

import "github.com/sjawhar/envoy/dispatchops/answers"

var ParsePremortemForTest = parsePremortem

var NewestArtifactAnswersStatementForTest = artifactAnswersStatement(pageOfReviews(answers.ByEvent.Reversed(), false))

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
