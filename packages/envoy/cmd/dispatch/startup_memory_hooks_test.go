//go:build testhooks

package main

import (
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/memorybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"GOMEMLIMIT": theServerLimitsGoAndKeepsItsShares,
})

func theServerLimitsGoAndKeepsItsShares(t *testing.T) {
	t.Parallel()
	const gib, mib = 1 << 30, 1 << 20
	database := storetest.Open(t).Pool.Config().ConnString()
	for _, test := range []struct {
		name, setting        string
		goLimit, readsBudget int64
	}{
		{"the container's memory alone", "", 24 * gib / 100 * memorybudget.GoLimitPercent, 256 * mib},
		{"GOMEMLIMIT beside it", "8GiB", 8 * gib, 512 * mib},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := startDispatchProcessWith(t, database, dispatchOptions{Env: map[string]string{
				memorybudget.LimitEnv: strconv.Itoa(24 * gib), "GOMEMLIMIT": test.setting,
			}})
			for message, limits := range map[string][]string{
				"dispatch: memory limits": {
					"memory_bytes", strconv.Itoa(24 * gib), "go_memory_limit_bytes", strconv.FormatInt(test.goLimit, 10),
				},
				"dispatch: document rooms' limits": {
					"open_documents_limit_bytes", strconv.Itoa(6 * gib), "read_budget_bytes", strconv.FormatInt(test.readsBudget, 10),
				},
			} {
				process.awaitLoggedLine(t, logLine(message))
				process.loggedLineAt(t, logLine(message, limits...))
			}
		})
	}
}
