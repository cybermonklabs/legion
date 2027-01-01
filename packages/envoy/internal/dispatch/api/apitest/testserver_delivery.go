//go:build testhooks

package apitest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type DeliveryTestOptions struct {
	MergeWindowRepos []string
	NoMergeBot       bool
	ConflictWorker   *conflicts.Client
	PageWaits        interface {
		Sleep(ctx context.Context, d time.Duration) error
	}
}
