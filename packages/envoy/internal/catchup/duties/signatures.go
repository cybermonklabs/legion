// Package duties does what one replica at a time does for all sessions.
package duties

import (
	"context"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

type Settings struct {
	Clock  clock.Clock
	Logger *slog.Logger
	Places *stores.Places
	// Holder is the replica's word, 32 random hexadecimal digits.
	Holder string
	// Hold gives the standing storage connection, and keeps its login open until release is called.
	Hold func() (conn *nats.Conn, release func())
	// Holds tells whether this replica holds the duty now, and Ran when a run ended.
	Holds func(name string, held bool)
	Ran   func(name string)
}

// Work runs until ctx ends or its duty is lost. An error is logged, and the work begins again after 5 seconds.
type Work func(ctx context.Context, store *stores.Store, held *Held) error

// Keep does the duty name whenever this replica holds it, until ctx ends.
func Keep(ctx context.Context, s Settings, name string, work Work) {
	panic("signature only")
}

// Held is a duty that this replica holds. Its key has one writer.
type Held struct{}

func (h *Held) Duty() stores.Duty {
	panic("signature only")
}

// Note changes the duty's key on the lease's own revision.
func (h *Held) Note(ctx context.Context, change func(*stores.Duty)) error {
	panic("signature only")
}

func Renewal(c clock.Clock, k *lists.Keeper, seen func(ctx context.Context, session string) (lists.Attendance, error)) Work {
	panic("signature only")
}

// Comparison rests while serving returns an error.
func Comparison(c clock.Clock, k *lists.Keeper, serving func(context.Context) error) Work {
	panic("signature only")
}
