package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/signinends"
)

var errNoSignInClient = errors.New(config.NATSSignInListURLVariable + " is set, and this release has no client that reads a sign-in service's list of ends: unset it until a release has one")

// newSignInClient is replaced in the build for the tests (test_signin_client.go).
var newSignInClient = func(config.SignInList, []signinends.Kind) (signinends.Client, error) { return nil, errNoSignInClient }

func openSignInClient(list config.SignInList) (signinends.Client, error) {
	if !list.On() {
		return nil, nil
	}
	return newSignInClient(list, signinlist.Kinds())
}

// lookWaits has a caller wait for a look that begins after it asks, and wakes the looks for it.
type lookWaits struct {
	wake chan struct{}

	mu      sync.Mutex
	waiting []chan struct{}
}

func newLookWaits() *lookWaits { return &lookWaits{wake: make(chan struct{}, 1)} }

func (w *lookWaits) wait(ctx context.Context) error {
	begun := make(chan struct{})
	w.mu.Lock()
	w.waiting = append(w.waiting, begun)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	select {
	case <-begun:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// take is called before a look begins, and settle with its answer once the look is over.
func (w *lookWaits) take() []chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.wake:
	default:
	}
	taken := w.waiting
	w.waiting = nil
	return taken
}

func (w *lookWaits) settle(taken []chan struct{}, begun bool) {
	if begun {
		for _, one := range taken {
			close(one)
		}
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waiting = append(w.waiting, taken...)
}

func (w *lookWaits) sleep(ctx context.Context, on clock.Clock, d time.Duration) error {
	over := on.NewTimer(d)
	defer over.Stop()
	select {
	case <-over.C():
		return nil
	case <-w.wake:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// follow has the sign-ins of deps rest on list, and the cut read it. Without a list it changes nothing.
func (c *connectionCut) follow(list *signinlist.List, deps *natscallout.Deps) {
	if list != nil {
		c.list, deps.SignInList = list, list.Standing
	}
}
