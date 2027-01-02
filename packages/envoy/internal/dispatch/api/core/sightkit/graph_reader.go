package sightkit

import (
	"context"

	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// CredentialArgumentIn is access.CredentialArgument of the caller that the request of ctx admitted.
func CredentialArgumentIn(ctx context.Context) ([]byte, error) {
	caller, _, ok := AdmittedCallerIn(ctx)
	if !ok {
		return nil, ErrNoAdmittedCaller
	}
	return access.CredentialArgument(caller)
}

type RequestViewerKey struct{}

type LazyViewer struct {
	Caller model.Actor     `json:"-" dispatch:"private"`
	Held   bool            `json:"-" dispatch:"private"`
	Once   sync.Once       `json:"-" dispatch:"private"`
	Read   atomic.Bool     `json:"-" dispatch:"private"`
	Viewer model.Viewer    `json:"-" dispatch:"private"`
	Err    error           `json:"-" dispatch:"private"`
	Epoch  <-chan struct{} `json:"-" dispatch:"private"`
	At     time.Time       `json:"-" dispatch:"private"`
	hold   atomic.Pointer[model.Viewer]
	Listed atomic.Pointer[string] `json:"-" dispatch:"private"`
}
