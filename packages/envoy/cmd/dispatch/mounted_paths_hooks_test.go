//go:build testhooks

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheProcessMountsNoAPIAddress(t *testing.T) {
	t.Parallel()
	mux := &routing.RecordingMux{}
	mountDispatchHandlers(mux, http.NotFoundHandler(), metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, issuers{}, nil)
	if faults := routing.CompareMounts(mux.Mounts, routing.All(), routing.ProcessMux); len(faults) != 0 {
		t.Errorf("process mount faults: %q", faults)
	}
	for _, row := range routing.All() {
		if row.Mux != routing.ProcessMux {
			continue
		}
		_, address, _ := strings.Cut(row.Pattern, "/")
		first, _, _ := strings.Cut(address, "/")
		if first == "api" || strings.HasPrefix(first, "{") && first != "{$}" {
			t.Errorf("the process serves %q beside the Dispatch router, where the lists of API routes do not see it: mount it on the router", row.Pattern)
		}
	}
}
