package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	RankInvalidRefusal = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
)
