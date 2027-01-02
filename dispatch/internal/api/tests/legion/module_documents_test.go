//go:build testhooks

package legion_test

import "github.com/cybermonklabs/legion/dispatch/internal/api/apitest"

var _ = apitest.AddRows(delegationComputationRows, "delegationComputationRows", map[string]bool{
	"POST /api/v2/markdown-round-trips":      true,
	"POST /api/v2/markdown-file-round-trips": true,
})
