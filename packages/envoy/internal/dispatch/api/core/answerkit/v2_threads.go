package answerkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var NotAuthorRefusal = apicode.Refusal{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor}

const CommentHeldSQL = `select exists (select 1 from comments where id = $1)`
