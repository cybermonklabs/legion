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

func standInAccount(t *testing.T) paneuser.Account {
	return paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
}

//nolint:paralleltest // it shortens paneuser's op bounds and procgroup's stop, variables of the whole test binary (paneusertest.Bound).
func TestHostEndsAHelperAtItsOpsBound(t *testing.T) {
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

//nolint:paralleltest // it shortens paneuser's op bounds and procgroup's stop, variables of the whole test binary (paneusertest.Bound).
func TestHostReapsWhatItStartedWhereTheEndOfAHelperFails(t *testing.T) {
	for _, row := range []struct{ name, end string }{
		{"an end that stops itself", paneusertest.StopsForGood},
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

//nolint:paralleltest // it gives procgroup's grace and delay values of its own, variables of the whole test binary.
func TestASwitchsOwnStopEndsAHelperThatWillNotStop(t *testing.T) {
	for _, span := range []*time.Duration{&procgroup.StopGraceBound, &procgroup.WaitDelayBound} {
		previous := *span
		*span = time.Hour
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
	err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
		return helper.Switch.Host(ctx, paneuser.OpSelfTest, nil, func([]byte) error { return nil })
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the self-test of a helper that stopped itself answered %v, want the end of its caller's deadline", err)
	}
	helper.Gone(t)
}
