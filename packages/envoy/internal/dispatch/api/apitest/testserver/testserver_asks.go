//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func asksTestServed(options apitest.AsksTestOptions, served *api.ServerForTest) {
	(*api.ServerInboxStatementBoundForTest(served)) = options.InboxStatementBound
}
