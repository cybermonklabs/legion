package documents

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
)

var (
	DocumentLiveRefusal = apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive}
)
