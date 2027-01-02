package logindb

import "context"

// Place is the place of a sign-in at the hub among those that are decided at the same moment. A sign-in
// leaves it while a write of it waits for a commit, so a disk that stands still holds up nobody else.
type Place interface {
	// Ask takes the place again where the sign-in has left it, and answers the context of one question to the
	// database.
	Ask(ctx context.Context) (context.Context, context.CancelFunc, error)
	// Wait leaves the place, and answers the context of a write that shares its commit. Where the sign-in has
	// to keep its place it answers as Ask does.
	Wait(ctx context.Context) (context.Context, context.CancelFunc, error)
}

type placeKey struct{}

// WithPlace has the statements of a sign-in that get the context keep to place.
func WithPlace(ctx context.Context, place Place) context.Context {
	return context.WithValue(ctx, placeKey{}, place)
}

// Ask is Place.Ask for the sign-in that ctx belongs to. Any other caller asks within ctx alone.
func Ask(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if place, ok := ctx.Value(placeKey{}).(Place); ok {
		return place.Ask(ctx)
	}
	return ctx, func() {}, nil
}

// Wait is Place.Wait for the sign-in that ctx belongs to. Any other caller waits within ctx alone.
func Wait(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if place, ok := ctx.Value(placeKey{}).(Place); ok {
		return place.Wait(ctx)
	}
	return ctx, func() {}, nil
}
