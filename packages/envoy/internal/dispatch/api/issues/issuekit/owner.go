package issuekit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func ProjectOwner(key string) core.Owner {
	return core.Owner{ProjectKey: new(key)}
}
