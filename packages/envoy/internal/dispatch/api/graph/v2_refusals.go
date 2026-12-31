package graph

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	referenceInvalidRefusal = apicode.Refusal{Condition: apicode.ReferenceQueryInvalid, Code: apicode.InvalidReference}
)
