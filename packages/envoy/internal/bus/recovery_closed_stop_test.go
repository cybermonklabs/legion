package bus

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAClosedStopEndsRecoveryWithoutLeavingItsStopAdapter(t *testing.T) {
	t.Parallel()
	stop := make(chan struct{})
	close(stop)
	client := &Client{stopCh: stop}
	returned := make(chan []string, 1)
	go func() {
		owner := goroutinetest.ID()
		client.recoverUntilHealthy()
		// Other parallel recoveries may still own adapters; only this caller must leave none.
		created := fmt.Sprintf("created by github.com/sjawhar/envoy/internal/serviceboot.FromStop in goroutine %d\n", owner)
		var stranded []string
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, created) {
				stranded = append(stranded, trace)
			}
		}
		returned <- stranded
	}()
	if stranded := testwait.Receive(t, "recovery on a closed stop to return with its adapter ended", returned); len(stranded) != 0 {
		t.Fatalf("recovery returned with a stranded stop adapter:\n%s", strings.Join(stranded, "\n"))
	}
}
