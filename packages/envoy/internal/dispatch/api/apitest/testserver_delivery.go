//go:build testhooks

package apitest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type DeliveryTestOptions struct {
	CommitHistories      *delivery.CommitHistories
	MergeWindowRepos     []string
	MergeWindowQueueCaps mergewindow.QueueCaps
	NoMergeBot           bool
	ConflictWorker       *conflicts.Client
	PageWaits            interface {
		Sleep(ctx context.Context, d time.Duration) error
	}
}
