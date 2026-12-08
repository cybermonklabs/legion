package daemon

import (
	"context"
	"log/slog"
	"os"

	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
)

// alertRouteFromEnvironment is the alert route of the daemon of project: its alert topic is the
// value of alertline.TopicVariable in the daemon's environment, and none where that is unset. A
// value that names no topic is refused, and the boot stops on it. opts reach the Pub/Sub client,
// none in production.
func alertRouteFromEnvironment(ctx context.Context, log *slog.Logger, project string, opts ...option.ClientOption) (*alertline.Route, error) {
	return alertline.NewRoute(ctx, log, project, os.Getenv(alertline.TopicVariable), opts...)
}
