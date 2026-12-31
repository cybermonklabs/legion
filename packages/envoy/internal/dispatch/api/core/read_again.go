package core

import (
	"context"
	"errors"

	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	errGrantsChanged = errors.New("api: the caller's grants changed between the gates of this read and its snapshot, so it starts again")
)

var observeSnapshotOnceBegan func(ctx context.Context)

type ReadAttempt struct {
	mu                 sync.Mutex
	began, again, Last bool `json:"-" dispatch:"private"`
}

type ReadAttemptKey struct{}

func ReadAttemptOf(ctx context.Context) *ReadAttempt {
	attempt, _ := ctx.Value(ReadAttemptKey{}).(*ReadAttempt)
	return attempt
}

func refuseChangedGrants(ctx context.Context, gates, snapshot model.Viewer) error {
	attempt := ReadAttemptOf(ctx)
	if attempt == nil {
		return nil
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	if attempt.began {
		if observeSnapshotOnceBegan != nil {
			observeSnapshotOnceBegan(ctx)
		}
		return nil
	}
	if sameViewer(gates, snapshot) {
		return nil
	}
	attempt.again = true
	return errGrantsChanged
}

func StartsAgain(ctx context.Context) bool {
	attempt := ReadAttemptOf(ctx)
	if attempt == nil {
		return false
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	return attempt.again
}

func answeredByALaterAttempt(ctx context.Context) bool {
	return StartsAgain(ctx) && !ReadAttemptOf(ctx).Last
}

func (a *ReadAttempt) Answers() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.began = !a.again
	return a.began
}

func sameViewer(a, b model.Viewer) bool {
	return a.Person == b.Person && a.Session == b.Session && a.HeldTo == b.HeldTo &&
		a.Restricted == b.Restricted && a.Open == b.Open && a.All == b.All && a.AnyPrivate == b.AnyPrivate &&
		slices.Equal(a.Sees, b.Sees) && slices.Equal(a.Lists, b.Lists)
}

// WithoutReadAttempt is ctx for the parts of a stream, each of which decides by itself what its reader sees.
func WithoutReadAttempt(ctx context.Context) context.Context {
	return context.WithValue(ctx, ReadAttemptKey{}, (*ReadAttempt)(nil))
}
