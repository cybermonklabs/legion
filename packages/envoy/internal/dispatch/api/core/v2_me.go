package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	AskMissingRefusal = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
)
