//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

type CollaboratorsListener struct {
	Kind  apitest.CollaboratorsListenerKind
	envoy *envoytest.Envoy
}

func (l *CollaboratorsListener) Serve(t *testing.T) TestServerOptions {
	t.Helper()
	l.envoy = envoytest.New(t)
	l.envoy.Before(func(ctx context.Context, call envoytest.Call) error {
		switch {
		case l.Kind == apitest.ListenerHolding:
			<-ctx.Done()
			return ctx.Err()
		case call.LooksUp(""):
			return nil
		case l.Kind == apitest.ListenerFailing:
			return envoytest.Unavailable("no responders")
		}
		t.Errorf("Envoy was asked %s", call)
		return nil
	})
	options := TestServerOptions{EnvoyURL: l.envoy.URL}
	if l.Kind == apitest.ListenerHolding {
		options.EnvoyTimeout = 100 * time.Millisecond
	}
	return options
}

func (l *CollaboratorsListener) RequestCount() int {
	if l == nil {
		return 0
	}
	return len(l.envoy.Asked())
}
