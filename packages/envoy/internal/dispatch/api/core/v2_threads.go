package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var NotAuthorRefusal = apicode.Refusal{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor}
