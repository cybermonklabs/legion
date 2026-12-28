package api

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackgroundWaitHoldsProductionReadWorkerWithoutTestCounter(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		if served.readWorkers != nil {
			t.Fatal("the production server installed the optional test counter")
		}
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		served.goReadWorker(func() {
			close(started)
			<-release
		})
		testwait.Receive(t, "the production read worker to start", started)
		waited := make(chan struct{})
		go func() {
			defer close(waited)
			served.waitBackground()
			served.closeAfterDrain()
		}()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the background joins returned while the production read worker was held without an optional test counter")
		default:
		}
		release <- struct{}{}
		select {
		case <-waited:
		case <-time.After(time.Second):
			t.Fatal("the background joins did not return within 1 s after the production read worker returned")
		}
	})
}
