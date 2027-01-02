//go:build natslive

package duties

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

type passes struct {
	mu    sync.Mutex
	times map[string]int
}

func (p *passes) goesThrough(_ context.Context, _ *stores.Store, session string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.times == nil {
		p.times = map[string]int{}
	}
	p.times[session]++
	if session == "ses_00" {
		return errors.New("the look cannot be read")
	}
	return nil
}

func (p *passes) gone() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.times)
}

func TestLooksAreGoneThroughOnceAMinute(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	const looks = atOnce + 4
	for n := range looks {
		hub.put(t, recordsPrefix+fmt.Sprintf("look.ses_%02d", n), []byte(`{}`))
	}
	hub.put(t, recordsPrefix+"list.ses_none", []byte(`{}`))
	each := func(times int) map[string]int {
		all := map[string]int{}
		for n := range looks {
			all[fmt.Sprintf("ses_%02d", n)] = times
		}
		return all
	}
	ended := func(r *replica) {
		t.Helper()
		testwait.Next(t, "a pass of the looks to end", &r.ran, func(name string) bool { return name == "looks" })
	}
	first, second := hub.replica(t, "a"), hub.replica(t, "b")
	var byFirst, bySecond passes
	first.start(t, "the first replica", func(ctx context.Context) {
		Keep(ctx, first.settings, "looks", Looks(first.clock, byFirst.goesThrough, serves))
	})
	ended(first)
	require.Equal(t, each(1), byFirst.gone(), "one look that cannot be gone through stopped others")
	first.rests(t, time.Minute)
	first.rests(t, 5*time.Second)
	second.start(t, "the second replica", func(ctx context.Context) {
		Keep(ctx, second.settings, "looks", Looks(second.clock, bySecond.goesThrough, serves))
	})
	second.rests(t, 2*time.Second)

	for range 11 {
		first.writes(t)
	}
	first.clock.AwaitArmedCountAt(t, "the next write and the next pass to be", first.clock.Now().Add(5*time.Second), 2)
	require.Equal(t, each(1), byFirst.gone(), "a pass began before its minute was over")
	first.writes(t)
	ended(first)
	require.Equal(t, each(2), byFirst.gone())
	require.Equal(t, 2, strings.Count(first.logs.Lines("level=WARN"), "\n"), "one line for each pass with a failure")

	second.looks(t, 1)
	first.conn.Close()
	second.looks(t, 4)
	require.Empty(t, bySecond.gone(), "two replicas go through the looks")
	second.clock.Advance(2 * time.Second)
	ended(second)
	require.Equal(t, each(1), bySecond.gone(), "nobody goes on once the holder has stopped")
	require.Equal(t, each(2), byFirst.gone())
}

func TestLooksRestWhileTheServiceMayNotServe(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	hub.put(t, recordsPrefix+"look.ses_a", []byte(`{}`))
	only := hub.replica(t, "a")
	held := only.take(t, "looks")
	var refused atomic.Bool
	refused.Store(true)
	var looks passes
	only.start(t, "the looks", func(ctx context.Context) {
		_ = Looks(only.clock, looks.goesThrough, func(context.Context) error {
			if refused.Load() {
				return errors.New("the build is refused")
			}
			return nil
		})(ctx, hub.open, held)
	})
	only.rests(t, time.Minute)
	require.Empty(t, looks.gone())
	refused.Store(false)
	only.clock.Advance(time.Minute)
	testwait.Next(t, "a pass of the looks to end", &only.ran, func(name string) bool { return name == "looks" })
	require.Equal(t, map[string]int{"ses_a": 1}, looks.gone())
}
