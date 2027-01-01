//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func ChangedKeys(changed []core.StatusChangeEntryForTest) []string {
	keys := make([]string, 0, len(changed))
	for _, entry := range changed {
		keys = append(keys, entry.Key)
	}
	return keys
}
