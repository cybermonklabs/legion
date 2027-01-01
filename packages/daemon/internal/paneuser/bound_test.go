package paneuser_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser/paneusertest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
)

func standInAccount(t *testing.T) paneuser.Account {
	return paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
}

//nolint:paralleltest // it shortens paneuser's op bounds and procgroup's stop, variables of the whole test binary (paneusertest.Bound).
func TestHostEndsAHelperAtItsOpsBound(t *testing.T) {
	paneusertest.Bound(t, paneuser.OpSelfTest, paneusertest.RowBound)
	for _, row := range []struct{ name, helper string }{
		{"a helper that stopped itself", paneusertest.Stops()},
		{"a helper that writes an endless line", paneusertest.WritesAnEndlessLine()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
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
	paneusertest.Bound(t, paneuser.OpSelfTest, paneusertest.RowBound)
	paneusertest.Bound(t, paneuser.OpEnd, paneusertest.RowBound)
	for _, row := range []struct{ name, end string }{
		{"an end that stops itself", paneusertest.StopsForGood},
		{"an end that fails before it answers", "exit 3\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ends := filepath.Join(t.TempDir(), "end-pid")
			helper := paneusertest.StandInWithEnd(t, standInAccount(t), "echo $$ >"+shellprefix.Literal(ends)+"\n"+row.end, paneusertest.Stops())
			err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
				return helper.Switch.Host(context.Background(), paneuser.OpSelfTest, nil, func([]byte) error { return nil })
			})
			paneusertest.NamesTheBound(t, err, paneuser.OpSelfTest)
			saysItCouldNotBeEnded(t, err)
			helper.Reaped(t)
			paneusertest.ReapedAt(t, "the end's helper", ends)
		})
	}
}

//nolint:paralleltest // it shortens paneuser's op bounds and procgroup's stop, variables of the whole test binary (paneusertest.Bound).
func TestHostReapsItsOwnSudoWhereTheEndOfAHelperFails(t *testing.T) {
	paneusertest.Bound(t, paneuser.OpSelfTest, paneusertest.RowBound)
	paneusertest.Bound(t, paneuser.OpEnd, paneusertest.RowBound)
	for _, row := range []struct{ name, end string }{
		{"an end that stops itself", paneusertest.StopsForGood},
		{"an end that fails before it answers", "exit 3\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			helper := paneusertest.StandInWithEndUnderSudo(t, standInAccount(t), row.end, paneusertest.Stops())
			err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
				return helper.Switch.Host(context.Background(), paneuser.OpSelfTest, nil, func([]byte) error { return nil })
			})
			paneusertest.NamesTheBound(t, err, paneuser.OpSelfTest)
			saysItCouldNotBeEnded(t, err)
			paneusertest.ReapedAt(t, "the sudo the run started", helper.SudoPIDs(paneuser.OpSelfTest))
			paneusertest.ReapedAt(t, "the sudo the end started", helper.SudoPIDs(paneuser.OpEnd))
		})
	}
}

func saysItCouldNotBeEnded(t *testing.T, err error) {
	t.Helper()
	if !strings.Contains(err.Error(), "could not be ended") {
		t.Errorf("the %s act answered %q, want it to say the helper could not be ended: its end failed", paneuser.OpSelfTest, err)
	}
}
