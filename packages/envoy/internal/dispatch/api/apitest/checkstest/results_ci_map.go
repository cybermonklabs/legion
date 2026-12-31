//go:build testhooks

package checkstest

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func CiMapReads(counter *apitest.StatementCounter, since int) int {
	counter.Mu.Lock()
	defer counter.Mu.Unlock()
	reads := 0
	for _, statement := range counter.Sent[since:] {
		if strings.Contains(statement.Sql, "ci_check_map") {
			reads++
		}
	}
	return reads
}
