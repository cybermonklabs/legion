//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

func asksTestServed(options apitest.AsksTestOptions, served *api.ServerForTest) {
	(*api.ServerInboxStatementBoundForTest(served)) = options.InboxStatementBound
}
