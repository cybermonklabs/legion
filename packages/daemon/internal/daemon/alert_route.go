package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"google.golang.org/api/option"

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
)

func alertRouteFromEnvironment(ctx context.Context, log *slog.Logger, project string, opts ...option.ClientOption) (*alertline.Route, error) {
	pubsubTopic := os.Getenv(alertline.TopicVariable)
	snsTopic := os.Getenv(alertline.SNSTopicVariable)
	if snsTopic == "" {
		return alertline.NewRoute(ctx, log, project, pubsubTopic, opts...)
	}
	if pubsubTopic != "" {
		return nil, fmt.Errorf("set only one of %s and %s", alertline.TopicVariable, alertline.SNSTopicVariable)
	}
	return alertline.NewSNSRoute(ctx, log, project, snsTopic)
}
