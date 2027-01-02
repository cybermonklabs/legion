//go:build testhooks

package issuestest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ReconcileTaskProgress(t *testing.T, service *docs.Service) (driftLeft bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	returned := make(chan bool, 1)
	go func() { returned <- service.ReconcileTaskProgress(ctx) }()
	return testwait.Receive(t, "the task progress reconciliation pass to return", returned)
}
