//go:build testhooks

package routes_test

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/repositories/{owner}/{repo}/snippet": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQuery("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/snippets": {
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "tour"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQueryReplaced("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
})
