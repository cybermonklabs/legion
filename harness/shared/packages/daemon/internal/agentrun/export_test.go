package agentrun

import (
	"context"
	"net"
	"time"
)

const UnsavedTurns = unsavedTurns

func RunOn(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon, listener net.Listener, now func() time.Time) error {
	return run(ctx, settings, program, host, daemon, func() (net.Listener, error) { return listener, nil }, now)
}
