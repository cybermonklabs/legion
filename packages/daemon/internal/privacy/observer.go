package privacy

import "context"

type observerKey struct{}

// ObserveReads supplies the daemon's independent diagnostic sink before Run starts. In the
// output child this writes the state pipe, not stderr. The ordinary identifier-only logger is
// used when no observer is supplied.
func ObserveReads(ctx context.Context, observe func(Read)) context.Context {
	return context.WithValue(ctx, observerKey{}, observe)
}
func ReadObserver(ctx context.Context) func(Read) {
	observe, _ := ctx.Value(observerKey{}).(func(Read))
	return observe
}
