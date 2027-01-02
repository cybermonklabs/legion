//go:build testhooks

package apitest

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/conflicts"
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
