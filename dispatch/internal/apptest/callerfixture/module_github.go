//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/github/githubtest"
)

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/github/_test/age", func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		githubtest.EnsurePublic(t, tour.Database.Pool, "acme/widgets", 3130, 1)
		return CallerSend{Target: pattern, Body: map[string]any{"kind": "visibility", "repository": "acme/widgets", "github_user_id": "10", "age_ms": 1000}}
	}),
)
