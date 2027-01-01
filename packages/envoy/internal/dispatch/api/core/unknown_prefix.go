package core

import "context"

type unknownPrefixKey struct{}

// WithUnknownPrefix keeps how the request is refused if the short id in its path is the start of no id that its caller
// may see after all. refuse gives the path its short id back, so that no header of the answer names the whole one.
func WithUnknownPrefix(ctx context.Context, refuse func() error) context.Context {
	return context.WithValue(ctx, unknownPrefixKey{}, refuse)
}

// UnknownPrefixOf is nil for a request whose path named a whole id.
func UnknownPrefixOf(ctx context.Context) (refuse func() error) {
	refuse, _ = ctx.Value(unknownPrefixKey{}).(func() error)
	return refuse
}
