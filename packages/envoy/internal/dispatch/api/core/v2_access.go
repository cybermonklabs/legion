package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

var (
	AccessAccountRefusal = apicode.Refusal{Condition: apicode.AccessAccountMissing, Code: apicode.AccessAccountRequired}
)
