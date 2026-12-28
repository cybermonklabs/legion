// Package composedtest hands the server that package app composes to the tests inside package api.
// Those tests cannot import app, which imports api. Package register, which api's outside test file
// imports, says how the server is composed; this package imports neither.
package composedtest

import (
	"io"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Server is the server that app composed, for one test.
type Server struct {
	// Routes holds the []api.Route that app composed. This package cannot name that type.
	Routes any
	// Mux recorded what the server mounted.
	Mux *routing.RecordingMux
	// WriteRouteIndex is app.WriteRouteIndex.
	WriteRouteIndex func(w io.Writer, version int) error
}

var compose func(t testing.TB, testHooks bool) Server

// Register says how New composes a server. It is called once, as the test program starts.
func Register(composer func(t testing.TB, testHooks bool) Server) {
	if compose != nil {
		panic("composedtest: Register was called twice")
	}
	compose = composer
}

// New composes a server, with the test hooks or as a deployment serves it. It fails the test in a
// program that registers no composer.
func New(t testing.TB, testHooks bool) Server {
	t.Helper()
	if compose == nil {
		t.Fatal("composedtest: no composer is registered: an outside test file of package api must import composedtest/register")
	}
	return compose(t, testHooks)
}
