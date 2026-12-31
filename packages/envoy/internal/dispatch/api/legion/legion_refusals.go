package legion

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

var (
	legionUnconfiguredRefusal    = apicode.Refusal{Condition: apicode.LegionUnconfigured, Code: apicode.LegionNotConfigured}
	legionStateURLInvalidRefusal = apicode.Refusal{Condition: apicode.LegionStateURLInvalid, Code: apicode.LegionSettingInput}
	legionDaemonUnsetRefusal     = apicode.Refusal{Condition: apicode.LegionDaemonUnset, Code: apicode.NotFound}
	bearerNamesNoSessionRefusal  = apicode.Refusal{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind}
)
