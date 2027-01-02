package issuekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func ProjectOwner(key string) core.Owner {
	return core.Owner{ProjectKey: new(key)}
}
