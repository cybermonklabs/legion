package paneuser_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// standInAccount is the pane user a stand-in helper runs as: this process's own user, which a
// switch with no sudo runs every helper as.
func standInAccount(t *testing.T) paneuser.Account {
	return paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
}

// Host holds every op to its bound, whatever its caller's context: a helper the pane user stopped
// with SIGSTOP, and one that writes a line with no end, each hold the call only to that bound.
// The call then fails naming the op and the bound, and the helper is gone, ended rather than left
// behind, though it neither exits nor reads the close of its input.
//
// Not parallel: the rows give the op a bound of their own (paneusertest.Bound).
func TestHostEndsAHelperAtItsOpsBound(t *testing.T) {
	// Not parallel: it shortens paneuser's op bounds and procgroup's stop, variables of the whole test binary (paneusertest.Bound).
	for _, row := range []struct{ name, helper string }{
		{"a helper that stopped itself", paneusertest.Stops()},
		{"a helper that writes an endless line", paneusertest.WritesAnEndlessLine()},
	} {
		t.Run(row.name, func(t *testing.T) {
			paneusertest.Bound(t, paneuser.OpSelfTest, paneusertest.RowBound)
			helper := paneusertest.StandIn(t, standInAccount(t), row.helper)
			read := 0
			err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
				return helper.Switch.Host(context.Background(), paneuser.OpSelfTest, nil, func([]byte) error {
					read++
					return nil
				})
			})
			paneusertest.NamesTheBound(t, err, paneuser.OpSelfTest)
			if read != 0 {
				t.Errorf("the op handed its caller %d lines, want none: the helper wrote no whole line", read)
			}
			helper.Gone(t)
		})
	}
}

// The end of a helper that does not stop is a helper of the pane user's too, so a pane can stop
// it, or have it fail before it answers, as it stopped the helper it ends. The process the daemon
// started for the op is its own child all the same — sudo, or here, with no sudo, the helper
// itself — which the daemon's user may signal: the call still sends it SIGCONT, kills it where it
// does not exit, and reaps it, and the end's own the same, so an act leaves no process of the
// daemon's stopped for good and no wait of the daemon's on one. The act fails at the op's bound,
// naming it.
//
// Not parallel: the rows give the ops bounds of their own (paneusertest.Bound).
func TestHostReapsWhatItStartedWhereTheEndOfAHelperFails(t *testing.T) {
	// Not parallel: it shortens paneuser's op bounds and procgroup's stop, variables of the whole test binary (paneusertest.Bound).
	for _, row := range []struct{ name, end string }{
		{"an end that stops itself", "kill -STOP $$\nexec sleep 600\n"},
		{"an end that fails before it answers", "exit 3\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			paneusertest.Bound(t, paneuser.OpSelfTest, paneusertest.RowBound)
			paneusertest.Bound(t, paneuser.OpEnd, paneusertest.RowBound)
			ends := filepath.Join(t.TempDir(), "end-pid")
			helper := paneusertest.StandInWithEnd(t, standInAccount(t), "echo $$ >"+shellprefix.Literal(ends)+"\n"+row.end, paneusertest.Stops())
			err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
				return helper.Switch.Host(context.Background(), paneuser.OpSelfTest, nil, func([]byte) error { return nil })
			})
			paneusertest.NamesTheBound(t, err, paneuser.OpSelfTest)
			helper.Reaped(t)
			paneusertest.ReapedAt(t, "the end's helper", ends)
		})
	}
}

// A switch with a stop of its own (paneuser.NewSwitchStopping, paneusertest.StandInStopping) gives
// a helper that has not stopped once it is told to that stop, its end op's helper too, and reads
// none of procgroup's, which every boot's switch takes: a row that runs beside others ends a
// stopped helper in a second or two without shortening procgroup's for the whole test binary.
// The control is procgroup's grace and delay set to procgroupPlanted each: a call that read them,
// in the switch or in the end it runs, would hold its caller at least that long past its deadline.
// How much less than that the call took is the machine's, not the switch's. A grace or a delay
// that is not positive is no stop, and is refused.
func TestASwitchsOwnStopEndsAHelperThatWillNotStop(t *testing.T) {
	// Not parallel: it gives procgroup's grace and delay values of its own, variables of the whole test binary.
	for _, span := range []*time.Duration{&procgroup.StopGraceBound, &procgroup.WaitDelayBound} {
		previous := *span
		*span = procgroupPlanted
		t.Cleanup(func() { *span = previous })
	}
	account := standInAccount(t)
	for _, stop := range [][2]time.Duration{{0, time.Second}, {time.Second, 0}, {-time.Second, time.Second}} {
		if _, err := paneuser.NewSwitchStopping(account, []string{"PATH=/usr/bin:/bin"}, "", "/usr/bin/legion", stop[0], stop[1]); err == nil {
			t.Errorf("a switch whose own stop is a grace of %s and a delay of %s was built, want it refused", stop[0], stop[1])
		}
	}
	helper := paneusertest.StandInStopping(t, account, paneusertest.Stops())
	ctx, cancel := context.WithTimeout(context.Background(), paneusertest.RowBound)
	defer cancel()
	began := time.Now()
	err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
		return helper.Switch.Host(ctx, paneuser.OpSelfTest, nil, func([]byte) error { return nil })
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the self-test of a helper that stopped itself answered %v, want the end of its caller's deadline", err)
	}
	if took := time.Since(began); took >= paneusertest.RowBound+procgroupPlanted {
		t.Errorf("the self-test of a helper that stopped itself answered %s after it began, past its caller's deadline and procgroup's planted %s: "+
			"the switch or the end it runs read a stop other than the row's own", took.Round(time.Second), procgroupPlanted)
	}
	helper.Gone(t)
}

// procgroupPlanted is the grace and the delay TestASwitchsOwnStopEndsAHelperThatWillNotStop gives
// procgroup, which no call of that row may wait.
const procgroupPlanted = 10 * time.Minute
