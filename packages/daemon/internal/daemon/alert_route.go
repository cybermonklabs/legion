package daemon

import (
	"context"
	"log/slog"
	"os"

	"google.golang.org/api/option"

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
)

func alertRouteFromEnvironment(ctx context.Context, log *slog.Logger, project string, opts ...option.ClientOption) (*alertline.Route, error) {
	return alertline.NewRoute(ctx, log, project, os.Getenv(alertline.TopicVariable), opts...)
}
