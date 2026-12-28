package accesslog

import (
	"context"
	"errors"
)

type closeHiddenKey struct{}

// ClosedByClientIn is ClosedByClient for a caller that holds the request's context but not its
// writer, such as an error constructor called after a handler returned: it reads the request's
// recorder from ctx, and on the same terms marks the request closed by its client and writes the
// one debug line. A context HideClientClose returned answers false, as the writer form answers
// behind a layer that hides the recorder.
func ClosedByClientIn(ctx context.Context, err error) bool {
	if !errors.Is(err, context.Canceled) || ctx.Value(closeHiddenKey{}) != nil {
		return false
	}
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil || !errors.Is(rec.request.Err(), context.Canceled) || rec.timedOut() {
		return false
	}
	rec.closedByClient = true
	rec.log().Debug(closedByClientMessage)
	return true
}

// HideClientClose returns ctx with its request's close by its client hidden from
// ClosedByClientIn, for a layer that answers in place of the writer it was given, as the keyed
// layer does.
func HideClientClose(ctx context.Context) context.Context {
	return context.WithValue(ctx, closeHiddenKey{}, struct{}{})
}
