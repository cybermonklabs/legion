package issuekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func ProjectOwner(key string) core.Owner {
	return core.Owner{ProjectKey: new(key)}
}
