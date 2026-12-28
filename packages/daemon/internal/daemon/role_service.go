package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

const roleServiceProbe = "ask the Envoy role service who holds the controller's role"

// askRoleService asks the role service one question at the start, until an answer comes. Only the answer that the
// service does not know this daemon ends the start: a group of roles that moves, and a fresh loss of the leases,
// answer unavailable, and no project loses its daemon over them.
func askRoleService(ctx context.Context, service *notify.RoleServiceClient, project string, log *slog.Logger) error {
	return bootprobe.Run(ctx, roleServiceProbe, readinessRetry, log, readinessAttempt(func(attempt context.Context) error {
		_, err := service.RoleHolder(attempt, string(claim.ControllerToken(project)))
		setup := (*notify.SetupError)(nil)
		switch {
		case errors.Is(err, notify.ErrNoAnswer):
			return err
		case errors.As(err, &setup) && setup.Fault == notify.FaultCaller:
			return fmt.Errorf("role_service is true in legion.yaml, and the daemon can send to no role: %w", err)
		case err != nil:
			log.Warn("role service: it answers, and does not say who holds the controller's role; the start goes on", "error", err)
		}
		return nil
	}, bootTimeoutOf(ctx), func(err error) bool { return errors.Is(err, notify.ErrNoAnswer) }))
}
