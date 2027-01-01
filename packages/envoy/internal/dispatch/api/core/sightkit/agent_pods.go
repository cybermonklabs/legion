package sightkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/podview"
)

// PodReader reads the pods the agents' sessions run in (podview.Reader).
type PodReader interface {
	Bindings(context.Context) (map[string]podview.Binding, error)
	Read(ctx context.Context, sessions []podview.Session) ([]podview.Reading, error)
}
