package access

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	sessionIDMalformedRefusal = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}
)
