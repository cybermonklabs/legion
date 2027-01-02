package sightkit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/podview"
)

// PodReader reads the pods the agents' sessions run in (podview.Reader). StoredBindings and StoredReadings answer from memory
// alone, so a caller asks them first. Each answer of Bindings and of Read counts as a wait.
type PodReader interface {
	Bindings(context.Context) (map[string]podview.Binding, error)
	Read(ctx context.Context, sessions []podview.Session) ([]podview.Reading, error)
	StoredBindings() (map[string]podview.Binding, bool)
	StoredReadings(sessions []podview.Session) ([]podview.Reading, bool)
}
