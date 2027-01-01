//go:build testhooks

package issuestest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func ReconcileTaskProgress(t *testing.T, service *docs.Service) (driftLeft bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	returned := make(chan bool, 1)
	go func() { returned <- service.ReconcileTaskProgress(ctx) }()
	return testwait.Receive(t, "the task progress reconciliation pass to return", returned)
}

func ListedTasks(t *testing.T, handler http.Handler, target, key string) *model.ProgressCount {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	for _, listed := range apitest.DecodeBody[[]displaymodel.IssueSummary](t, response) {
		if listed.Key == key {
			return listed.Progress.Tasks
		}
	}
	t.Fatalf("GET %s lists no %s", target, key)
	return nil
}
