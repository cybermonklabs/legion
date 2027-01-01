package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// pacedSides is a router on the clock of a bubble. Both groups have the record that says was last given.
type pacedSides struct {
	*roleSides
	mu    sync.Mutex
	rest  keyAnswer
	reads []time.Time
}

func newPacedSides(rest keyAnswer) *pacedSides {
	paced := &pacedSides{rest: rest}
	paced.roleSides = &roleSides{
		read: func(_ context.Context, key string) (rolestore.GroupRead, error) {
			paced.mu.Lock()
			defer paced.mu.Unlock()
			if key == bus.RoleGroupSmall {
				return onSide(roles.GroupListener, 1, sidesSmall).read, nil
			}
			paced.reads = append(paced.reads, time.Now())
			return paced.rest.read, paced.rest.err
		},
		others: func(context.Context) (bool, error) { return false, nil },
		clk:    clock.Real(), logger: logging.NewWithWriter("test", &logtest.Buffer{}),
		tryAgain: metrics.New().NewCounter("test_try_again_total", "for the test"), keys: map[string]roleKey{},
	}
	return paced
}

func (p *pacedSides) says(rest keyAnswer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rest = rest
}

func (p *pacedSides) runs(t testing.TB) (end func()) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	if err := p.start(ctx); err != nil {
		t.Fatal(err)
	}
	followed := p.follow(ctx)
	return func() {
		stop()
		<-followed
	}
}

func movingRecord(from roles.GroupSide, number uint64) keyAnswer {
	return keyAnswer{read: groupRead(roles.Group{Side: roles.GroupMoving, From: from, Number: number, StartedAt: time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)})}
}

func TestAListenerReadsTheRecordOfAGroupThatMovesFiveTimesASecondAndAnyOtherEveryTwoSeconds(t *testing.T) {
	t.Parallel()
	started := onSide(roles.GroupListener, 2)
	started.read.StartedAt = time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name        string
		record      keyAnswer
		apart       time.Duration
		least, most int
	}{
		{"a group at rest", onSide(roles.GroupListener, 1), 2 * time.Second, 5, 7},
		{"a group that moves", movingRecord(roles.GroupListener, 2), 200 * time.Millisecond, 50, 53},
		{"a group whose record names the start of a move", started, 200 * time.Millisecond, 50, 53},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				paced := newPacedSides(row.record)
				end := paced.runs(t)
				testwait.Idle(t, 10*time.Second+time.Millisecond, "the pauses between two reads, five or fifty of them")
				end()
				if got := len(paced.reads); got < row.least || got > row.most {
					t.Errorf("in ten seconds the record was read %d times, want from %d to %d", got, row.least, row.most)
				}
				for i, at := range paced.reads[1:] {
					if since := at.Sub(paced.reads[i]); since > row.apart {
						t.Errorf("read %d came %s after the one before, want at most %s", i+2, since, row.apart)
					}
				}
			})
		})
	}
}

func TestAChangeOfARecordIsFollowedWithinASecondOfAMoveAndEndsAnActThatIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		before, then keyAnswer
		within       time.Duration
		away         roleAway
	}{
		{"a move that begins", onSide(roles.GroupListener, 1), movingRecord(roles.GroupListener, 2), roleKeyPause, roleMoves},
		{"a move that ends", movingRecord(roles.GroupListener, 2), onSide(roles.GroupService, 3), time.Second, roleAtService},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				paced := newPacedSides(row.before)
				end := paced.runs(t)
				defer end()
				testwait.Idle(t, roleKeyServes+50*time.Millisecond, "the time for which the first record serves, so that a later read holds the role")
				if side := paced.of(sidesRole); side.side != row.before.read.Side {
					t.Fatalf("UNKNOWN: before the change the role is on %q (%q), want %q", side.side, side.away, row.before.read.Side)
				}
				paced.says(row.then)
				changed := time.Now()
				for {
					away, refused := awayOf(paced.serves(sidesRole))
					if refused && away.why == row.away {
						break
					}
					if since := time.Since(changed); since > row.within {
						t.Fatalf("%s after the change the guard still answers %v, want the act refused since the role is %q", since, paced.serves(sidesRole), row.away)
					}
					testwait.Idle(t, 10*time.Millisecond, "the pause before the next read, a step at a time")
				}
			})
		})
	}
}
