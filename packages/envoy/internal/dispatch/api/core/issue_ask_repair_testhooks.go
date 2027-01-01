//go:build testhooks

package core

import "context"

type restoredAsksKey struct{}

// WithRestoredAsks returns a context whose ask repair writes the asks that it restored to restored.
func WithRestoredAsks(ctx context.Context, restored *[]string) context.Context {
	return context.WithValue(ctx, restoredAsksKey{}, restored)
}

func (*ServerHooks) AfterAskRepair(ctx context.Context, restored []string) {
	if into, asked := ctx.Value(restoredAsksKey{}).(*[]string); asked {
		*into = restored
	}
}
