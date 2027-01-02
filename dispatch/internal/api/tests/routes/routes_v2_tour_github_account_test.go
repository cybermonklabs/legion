//go:build testhooks

package routes_test

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
)

var _ identity.PrincipalIdentity = (*apitest.OnePrincipalIdentity)(nil)
