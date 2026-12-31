//go:build testhooks

package testserver

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func WithKnownIDs(step api.PlannedStepForTest) api.PlannedStepForTest {
	for _, held := range api.CommandCallStandInsForTest(api.PlannedStepCallForTest(&step)) {
		if core.StandInNamesForTest(&held) != nil && core.NamedTargetDocumentForTest(core.StandInNamesForTest(&held)) != "" {
			encoded, _ := json.Marshal(core.NamedTargetDocumentForTest(core.StandInNamesForTest(&held)))
			(*api.PlannedStepPathForTest(&step)) = strings.ReplaceAll((*api.PlannedStepPathForTest(&step)), core.StandInIdForTest(&held), core.NamedTargetDocumentForTest(core.StandInNamesForTest(&held)))
			(*api.PlannedStepBodyForTest(&step)) = bytes.ReplaceAll((*api.PlannedStepBodyForTest(&step)), []byte(`"`+core.StandInIdForTest(&held)+`"`), encoded)
		}
	}
	return step
}
