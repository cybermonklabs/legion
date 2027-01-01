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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/privatelist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
)

func TestAStoreThatDoesNotAnswerLeavesACallHalfItsTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conns := stores.Conns{Log: &nats.Conn{}}
		private := NewPrivate(slog.New(slog.DiscardHandler))
		private.readers[conns] = privatelist.New(conns.Log, clock.Real(), private.ended, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		asked := time.Now()
		require.Equal(t, visible.PrivateList{}, private.List(ctx, conns))
		require.Equal(t, 2*time.Second, time.Since(asked))
	})
}

func TestAFaultOfTheListIsLoggedOnce(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	private := NewPrivate(slog.New(slog.NewTextHandler(logs, nil)))
	synced := fmt.Errorf("the key synced: %w", privatelist.ErrProvenance)
	deleted := fmt.Errorf("the key AA: %w", privatelist.ErrProvenance)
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
		{deleted, 3, []string{"AA"}},
		{errors.Join(synced, deleted), 4, []string{"synced", "AA"}},
		{errors.Join(synced, deleted), 4, nil},
		{nil, 4, nil},
		{deleted, 5, []string{"AA"}},
	} {
		private.ended(step.ended)
		require.Equal(t, step.lines, strings.Count(logs.String(), "one of its keys is not as Dispatch writes it"), "after reading %d: %s", i, logs)
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		for _, name := range step.names {
			require.Contains(t, lines[len(lines)-1], "the key "+name+": ", "after reading %d", i)
		}
	}
}
