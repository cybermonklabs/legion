//go:build testhooks

package issuestest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func ReconcileTaskProgress(t *testing.T, service *docs.Service) (driftLeft bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	returned := make(chan bool, 1)
	go func() { returned <- service.ReconcileTaskProgress(ctx) }()
	return testwait.Receive(t, "the task progress reconciliation pass to return", returned)
}
