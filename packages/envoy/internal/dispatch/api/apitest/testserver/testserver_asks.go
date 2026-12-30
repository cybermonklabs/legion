//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func asksTestServed(options apitest.AsksTestOptions, served *api.ServerForTest) {
	(*api.ServerInboxStatementBoundForTest(served)) = options.InboxStatementBound
}
