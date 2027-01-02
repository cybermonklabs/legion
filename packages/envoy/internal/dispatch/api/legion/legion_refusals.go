package legion

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var (
	legionStateURLInvalidRefusal = apicode.Refusal{Condition: apicode.LegionStateURLInvalid, Code: apicode.LegionSettingInput}
	legionDaemonUnsetRefusal     = apicode.Refusal{Condition: apicode.LegionDaemonUnset, Code: apicode.NotFound}
)
