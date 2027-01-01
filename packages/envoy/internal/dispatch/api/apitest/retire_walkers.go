//go:build testhooks

package apitest

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func LoggedSince(logs *storetest.LockedLog, from int, substring string) string {
	var said strings.Builder
	for line := range strings.Lines(logs.String()[from:]) {
		if strings.Contains(line, substring) {
			said.WriteString(line)
		}
	}
	return said.String()
}
