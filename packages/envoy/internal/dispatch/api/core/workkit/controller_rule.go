package workkit

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

const ControllerRoleName = "controller"

func ControllerRole(ctx context.Context, q wirekit.Queryer, writer IssueWriter, project string) (string, error) {
	matched, err := projectP0ControllerMatches(ctx, q, writer, project)
	if err != nil {
		return "", fmt.Errorf("read the controller of %s: %w", project, err)
	}
	if !matched {
		return "", nil
	}
	return ControllerRoleName, nil
}
