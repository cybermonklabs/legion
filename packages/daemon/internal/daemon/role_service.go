package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const roleServiceProbe = "ask the Envoy role service who holds the controller's role"

func (p plan) askRoleService(ctx context.Context, envoyURL string, pool *store.Pool, log *slog.Logger) error {
	service := p.roles(envoyURL, pool, log)
	return bootprobe.Run(ctx, roleServiceProbe, readinessRetry, log, readinessAttempt(func(attempt context.Context) error {
		holder, err := service.RoleHolder(attempt, string(claim.ControllerToken(p.project)))
		setup := (*notify.SetupError)(nil)
		switch {
		case errors.Is(err, notify.ErrNoAnswer):
			return err
		case errors.As(err, &setup) && setup.Fault == notify.FaultCaller:
			return fmt.Errorf("role_service is true in legion.yaml, and the daemon can send to no role: %w", err)
		case err != nil:
			log.Warn("role service: it answers, and does not say who holds the controller's role; the start goes on", "error", err)
		default:
			log.Info("role service: it said who holds the controller's role", "holder", holder.Session)
		}
		return nil
	}, bootTimeoutOf(ctx), func(err error) bool { return errors.Is(err, notify.ErrNoAnswer) }))
}
