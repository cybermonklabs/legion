//go:build testhooks

package sight_test

import "github.com/cybermonklabs/legion/dispatch/internal/api/apitest"

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/issues",
	"GET /api/v2/issues: a first page that keeps a continuation",
	"GET /api/v2/issues: a later page by its page_token",
	"GET /api/v2/issues: across projects, every filter",
	"GET /api/v2/issues: by an issue reference",
	"GET /api/v2/issues: include=steps,plan_facts",
	"POST /api/v2/delivery-rank",
	"POST /api/v2/issues",
	"POST /api/v2/issues: an import of a reference already imported",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"DELETE /api/v2/settings/new-issue",
	"GET /api/v2/issues: cut after the route_status filter",
	"GET /api/v2/issues: the caller's pins",
	"GET /api/v2/settings/new-issue",
	"PUT /api/v2/settings/new-issue",
})
