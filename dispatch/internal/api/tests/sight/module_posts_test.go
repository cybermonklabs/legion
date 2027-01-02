//go:build testhooks

package sight_test

import "github.com/cybermonklabs/legion/dispatch/internal/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/agents/{session_id}/messages",
	"GET /api/v2/agents/{session_id}/messages: the unread ones",
	"POST /api/v2/agents/{session_id}/messages",
	"POST /api/v2/broadcasts",
})
