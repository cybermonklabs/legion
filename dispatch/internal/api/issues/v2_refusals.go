package issues

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
)

var (
	RankInvalidRefusal = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
)
