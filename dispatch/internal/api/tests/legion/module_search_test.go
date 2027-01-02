//go:build testhooks

package legion_test

import "github.com/cybermonklabs/legion/dispatch/internal/api/apitest"

var _ = apitest.AddRows(delegationComputationRows, "delegationComputationRows", map[string]bool{
	"POST /api/v2/projects/{key}/related-searches": true,
})
