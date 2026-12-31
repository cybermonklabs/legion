package agentrun

import (
	"context"
	"net"
	"time"
)

const UnsavedTurns = unsavedTurns

func RunOn(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon, listener, clients net.Listener, now func() time.Time) error {
	return run(ctx, settings, program, host, daemon, func(socket string) (net.Listener, error) {
		if socket == settings.Clients {
			return clients, nil
		}
		return listener, nil
	}, now)
}
