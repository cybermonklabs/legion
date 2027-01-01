package documents

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var (
	DocumentLiveRefusal = apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive}
)
