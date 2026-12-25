//go:build !legion_worker

package main

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
)

const ghCheckedOnlyVisibility = "checked-only"

const ghNoRulesVisibility = "no-rules"

var ghProvenCheckSHA256 = ghroute.ReadsProvenCheckSHA256

func ghRateLimitRead(argv []string) bool {
	return slices.Equal(argv, []string{"api", "rate_limit"})
}
