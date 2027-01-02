package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
)

var NotAuthorRefusal = apicode.Refusal{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor}
