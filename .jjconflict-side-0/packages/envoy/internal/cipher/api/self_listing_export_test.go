package api

import "context"

func SetBeforeLiveGrants(deps *Deps, hook func(context.Context, string)) {
	deps.beforeLiveGrants = hook
}
