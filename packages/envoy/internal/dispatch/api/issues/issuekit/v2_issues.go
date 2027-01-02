package issuekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const DependencyConflictText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "

var (
	GraphMovedRefusal = apicode.Refusal{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict}
)
