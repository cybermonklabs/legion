//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func NewCommandReplyFixture(t *testing.T, version int) apitest.CommandReplyFixture {
	t.Helper()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("s1", "s2")
	handler, db := NewTargetedMessageHandler(t, listener.Server.URL)
	return apitest.CommandReplyFixture{T: t, Handler: handler, Db: db, Version: version}
}
