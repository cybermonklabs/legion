//go:build !testhooks

package core

import "context"

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

type ServerHooks struct{}

func (TestHooks) noteBrokerTokenAdmission(context.Context) {}
