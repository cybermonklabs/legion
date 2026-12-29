//go:build testhooks

package testserver

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func DetachedWorkRuns(srv *api.ServerForTest) bool {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return api.ServerDetachedForTest(srv).WaitContext(ended) != nil
}
