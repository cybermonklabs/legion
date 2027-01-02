package core

import "context"

// CallerStands checks again, inside q, that the caller a request carries (ResolvedCallerKey) still
// stands. A request that the process makes on a resolved caller's behalf, as Dispatch's MCP server
// makes the route calls of a harness run's tools, carries no credential of its own, so a write's
// checks of the request's credential, before it writes and before it commits
// (usecases.Server.WithWriteCredentialCheck), ask this in its place.
type CallerStands func(ctx context.Context, q Queryer) error

type callerStandsKey struct{}

// WithCallerStands is ctx whose request a write checks with stands rather than with its credential.
func WithCallerStands(ctx context.Context, stands CallerStands) context.Context {
	return context.WithValue(ctx, callerStandsKey{}, stands)
}

// CallerStandsOf is the check WithCallerStands put on ctx, or nil for a request checked by its own
// credential.
func CallerStandsOf(ctx context.Context) CallerStands {
	stands, _ := ctx.Value(callerStandsKey{}).(CallerStands)
	return stands
}
