package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var NotAuthorRefusal = apicode.NotAuthorRefusal

const CommentHeldSQL = `select exists (select 1 from comments where id = $1)`
