//go:build testhooks

package apitest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// ShadowWorkflow is the staging workflow file the tests configure for the merge-bot shadow report.
const ShadowWorkflow = "group-verification.yml"

type DeliveryTestOptions struct {
	MergeWindowRepos       []string
	MergeWindowQueueCaps   mergewindow.QueueCaps
	NoMergeBot             bool
	MergeBotShadowWorkflow string
	ConflictWorker         *conflicts.Client
	PageWaits              interface {
		Sleep(ctx context.Context, d time.Duration) error
	}
}
