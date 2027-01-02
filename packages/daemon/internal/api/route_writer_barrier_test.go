package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

var routeWriterRows = []struct {
	name    string
	prepare func(t *testing.T) (*store.Pool, func(context.Context) error)
}{
	{name: "API route: POST of the operator's project pause", prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		h := newPauseHarness(t)
		return h.store.Pool(), func(context.Context) error {
			h.requestUnsettled(http.MethodPost, operatorPauseRoute, OperatorPauseRequest{Reason: "an outage"}, bearer)
			return nil
		}
	}},
}

func TestEveryRouteWriterTakesTheSharedBarrier(t *testing.T) {
	t.Parallel()
	for _, row := range routeWriterRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			t.Run("with the barrier held", func(t *testing.T) {
				t.Parallel()
				pool, write := row.prepare(t)
				if !testpg.WaitsBehindTheBarrier(t, pool, write) {
					t.Errorf("%s did not wait behind the exclusive barrier", row.name)
				}
			})
			t.Run("control: with no barrier held", func(t *testing.T) {
				t.Parallel()
				_, control := row.prepare(t)
				if !testpg.ReturnsUnheld(t, control) {
					t.Errorf("%s did not return with no barrier held", row.name)
				}
			})
		})
	}
}
