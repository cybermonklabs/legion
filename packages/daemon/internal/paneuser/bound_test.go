package paneuser_test

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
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
