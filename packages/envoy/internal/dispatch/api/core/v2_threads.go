package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var NotAuthorRefusal = apicode.Refusal{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor}
