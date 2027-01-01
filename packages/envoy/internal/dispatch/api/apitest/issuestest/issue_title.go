//go:build testhooks

package issuestest

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func DistinctIdeographs(seed uint32) string {
	const first, span = 0x4e00, 0x9fff - 0x4e00 + 1
	seen := make(map[rune]bool, contracts.IssueTitleMax)
	var title strings.Builder
	for x := seed; len(seen) < contracts.IssueTitleMax; {
		x = x*1664525 + 1013904223
		if r := rune(first + x%span); !seen[r] {
			seen[r] = true
			title.WriteRune(r)
		}
	}
	return title.String()
}
