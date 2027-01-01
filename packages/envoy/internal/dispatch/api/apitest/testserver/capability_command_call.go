//go:build testhooks

package testserver

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func WithKnownIDs(step requestkit.PlannedStepForTest) requestkit.PlannedStepForTest {
	for _, held := range requestkit.CommandCallStandInsForTest(requestkit.PlannedStepCallForTest(&step)) {
		if core.StandInNamesForTest(&held) != nil && core.NamedTargetDocumentForTest(core.StandInNamesForTest(&held)) != "" {
			encoded, _ := json.Marshal(core.NamedTargetDocumentForTest(core.StandInNamesForTest(&held)))
			(*requestkit.PlannedStepPathForTest(&step)) = strings.ReplaceAll((*requestkit.PlannedStepPathForTest(&step)), core.StandInIdForTest(&held), core.NamedTargetDocumentForTest(core.StandInNamesForTest(&held)))
			(*requestkit.PlannedStepBodyForTest(&step)) = bytes.ReplaceAll((*requestkit.PlannedStepBodyForTest(&step)), []byte(`"`+core.StandInIdForTest(&held)+`"`), encoded)
		}
	}
	return step
}
