package streams

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// LimitsRetention sets ENVOY_NOTIFICATIONS to its row's limits retention (SetRetention). A held
// command that deletes one of its consumers runs it first: at interest retention the hub also deletes
// each message that no other consumer still wants.
func LimitsRetention(ctx context.Context, conn Requester) (changed bool, err error) {
	return SetRetention(ctx, conn, bus.Stream, nats.LimitsPolicy)
}

// SetRetention sets stream's retention to want by one update in place that changes nothing else, and
// reads the stream back. It changes nothing where the stream is at want already, or absent. An update
// the hub refuses is its error, which holds the hub's answer, and so is a stream that is not at want
// when it is read back. changed is true beside an error where the hub made the update and the read
// back failed.
func SetRetention(ctx context.Context, conn Requester, stream string, want nats.RetentionPolicy) (changed bool, err error) {
	read, found, err := reconcile.ReadStream(ctx, conn, stream)
	if err != nil {
		return false, fmt.Errorf("read %s's retention: %w", stream, err)
	}
	if !found || read.Config.Retention == want {
		return false, nil
	}
	if err := read.Set(ctx, conn, func(c *nats.StreamConfig) { c.Retention = want }); err != nil {
		return false, fmt.Errorf("set %s from %s to %s retention: %w", stream, read.Config.Retention, want, err)
	}
	after, found, err := reconcile.ReadStream(ctx, conn, stream)
	switch {
	case err != nil:
		return false, fmt.Errorf("read %s back after its change to %s retention: %w", stream, want, err)
	case !found:
		return false, fmt.Errorf("%s is absent after its change to %s retention", stream, want)
	case after.Config.Retention != want:
		return false, fmt.Errorf("%s reads %s retention after its change to %s", stream, after.Config.Retention, want)
	}
	return true, nil
}
