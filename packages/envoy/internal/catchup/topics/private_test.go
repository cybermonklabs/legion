package topics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/privatelist"
)

func TestAStoreThatDoesNotAnswerLeavesACallHalfItsTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn := &nats.Conn{}
		private := NewPrivate(clock.Real(), slog.New(slog.DiscardHandler))
		private.readers[conn] = privatelist.New(conn, clock.Real(), private.ended, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		asked := time.Now()
		require.Equal(t, privatelist.List{}, private.List(ctx, conn))
		require.Equal(t, 2*time.Second, time.Since(asked))
	})
}

func TestAListThatDispatchDidNotWriteIsLoggedOncePerFault(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	private := NewPrivate(clock.Real(), slog.New(slog.NewTextHandler(logs, nil)))
	synced := fmt.Errorf("%w: synced", privatelist.ErrProvenance)
	for i, step := range []struct {
		ended error
		lines int
	}{
		{privatelist.ErrUnsynced, 0},
		{synced, 1},
		{synced, 1},
		{errors.New("no answer"), 1},
		{privatelist.ErrUnsynced, 1},
		{synced, 1},
		{nil, 1},
		{synced, 2},
		{fmt.Errorf("%w: AA", privatelist.ErrProvenance), 3},
	} {
		private.ended(step.ended)
		require.Equal(t, step.lines, strings.Count(logs.String(), "Dispatch did not write one of its keys"), "after reading %d: %s", i, logs)
	}
}
