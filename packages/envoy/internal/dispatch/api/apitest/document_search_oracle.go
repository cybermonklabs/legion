//go:build testhooks

package apitest

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
)

func PairVectorSQL(axis, other, similarity string) string {
	return fmt.Sprintf(`('[' || repeat('0,', (%[1]s) - 1) || ((%[3]s)::float8)::text
	        || ',' || repeat('0,', (%[2]s) - (%[1]s) - 1) || sqrt(1 - ((%[3]s)::float8) ^ 2)::text
	        || repeat(',0', %[4]d - (%[2]s)) || ']')::vector`, axis, other, similarity, embed.Dimension)
}
