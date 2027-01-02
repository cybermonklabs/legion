//go:build testhooks

package callerfixture

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/issues/{key}/_test/ask-repair", func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		return CallerSend{Target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key), Body: map[string]any{"ask_id": callerAsk(t, tour)}}
	}),
)
