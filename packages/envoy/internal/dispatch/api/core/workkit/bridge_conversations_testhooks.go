//go:build testhooks

package workkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func RosterCacheBuiltForTest(v *RosterCache) *RouteRoster { return &v.Built }

func RouteRosterSessionsForTest(v *RouteRoster) []envoy.Session { return v.Sessions }
