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

func TestAFaultOfTheListIsLoggedOnce(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	private := NewPrivate(clock.Real(), slog.New(slog.NewTextHandler(logs, nil)))
	synced := fmt.Errorf("the key synced: %w", privatelist.ErrProvenance)
	unknown := fmt.Errorf("the key AA: %w", privatelist.ErrUnknownValue)
	for i, step := range []struct {
		ended error
		lines int
		names []string
	}{
		{privatelist.ErrUnsynced, 0, nil},
		{synced, 1, []string{"synced"}},
		{synced, 1, nil},
		{errors.New("no answer"), 1, nil},
		{privatelist.ErrUnsynced, 1, nil},
		{synced, 1, nil},
		{nil, 1, nil},
		{synced, 2, []string{"synced"}},
		{fmt.Errorf("the key AA: %w", privatelist.ErrProvenance), 3, []string{"AA"}},
		{unknown, 4, []string{"AA"}},
		{unknown, 4, nil},
		{errors.New("no answer"), 4, nil},
		{unknown, 4, nil},
		{errors.Join(synced, unknown), 5, []string{"synced", "AA"}},
		{errors.Join(synced, unknown), 5, nil},
		{nil, 5, nil},
		{unknown, 6, []string{"AA"}},
	} {
		private.ended(step.ended)
		require.Equal(t, step.lines, strings.Count(logs.String(), "one of its keys is not as Dispatch writes it"), "after reading %d: %s", i, logs)
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		for _, name := range step.names {
			require.Contains(t, lines[len(lines)-1], "the key "+name+": ", "after reading %d", i)
		}
	}
}
