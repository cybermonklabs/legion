package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var NearCopyOutcomes = []string{core.NearCopyRefused, core.NearCopyForced, core.NearCopyNudged, core.NearCopyPassed, core.NearCopyNotMade}

var NearCopyNotMadeReasons = []string{core.NearCopyNotMadeBound, core.NearCopyNotMadeFailed, core.NearCopyNotMadeUnrecorded}

var NearCopyReadStages = []string{core.NearCopyStageConnect, core.NearCopyStageTerms, core.NearCopyStageKeys, core.NearCopyStageScore}
