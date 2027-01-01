package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var (
	RankInvalidRefusal = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
)
