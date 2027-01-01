//go:build testhooks

package apitest

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

type DeliveryTestOptions struct {
	MergeWindowRepos     []string
	MergeWindowQueueCaps mergewindow.QueueCaps
	NoMergeBot           bool
	ConflictWorker       *conflicts.Client
	PageWaits            interface {
		Sleep(ctx context.Context, d time.Duration) error
	}
}
