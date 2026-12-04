//go:build !testhooks

package api

import "context"

// afterStartRead does nothing: the production build has no seam that holds a generation's start
// after its cursor read (the testhooks build's serverHooks.afterRelayStartRead).
func (r *eventStreamRelay) afterStartRead(context.Context) {}
