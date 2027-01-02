//go:build testhooks

package documents

import "github.com/sjawhar/envoy/internal/dispatch/displaymodel"

var ParsePremortemForTest = parsePremortem

var ParseSpecRootsForTest = parseSpecRoots

type SpecFormReadForTest = displaymodel.SpecFormRead

const UnguardedFileReplacementsMetricForTest = unguardedFileReplacementsMetric

type ArtifactUploadResponseForTest = ArtifactUploadResponse

type ArtifactVersionTextForTest = ArtifactVersionText

type EditArtifactResponseForTest = EditArtifactResponse

var PremortemLensVerdictForTest = Premortem.LensVerdict

func PremortemRiskEarlyWarningForTest(v *PremortemRiskForAPI) string { return v.EarlyWarning }

func PremortemRiskHeadingForTest(v *PremortemRiskForAPI) string { return v.Heading }

func PremortemRiskPreventionForTest(v *PremortemRiskForAPI) string { return v.Prevention }

func PremortemRisksForTest(v *Premortem) []PremortemRiskForAPI { return v.Risks }
