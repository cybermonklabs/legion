package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	DocumentLiveRefusal = apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive}
)
