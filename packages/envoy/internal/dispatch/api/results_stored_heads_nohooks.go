//go:build !testhooks

package api

import "context"

// storedHeadsReadContext answers ctx: the production build has no hook to fail the results read's
// read of a commit's stored pull request heads.
func (*server) storedHeadsReadContext(ctx context.Context, _, _ string) context.Context { return ctx }
