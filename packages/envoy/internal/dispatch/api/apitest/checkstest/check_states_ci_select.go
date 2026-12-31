//go:build testhooks

package checkstest

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func CiWholeReadAsks(counter *apitest.StatementCounter, since int) int {
	counter.Mu.Lock()
	defer counter.Mu.Unlock()
	asks := 0
	for _, statement := range counter.Sent[since:] {
		if strings.Contains(statement.Sql, "set ci_read_whole_sha = v.sha") {
			asks++
		}
	}
	return asks
}
