package capabilities_test

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
)

// Every command a capability read or a role overlay's check runs as the pane user waits on that
// user's helper, and ends at the run's bound whatever its caller's context: a helper the pane
// user stopped with SIGSTOP, and one that writes a line with no end, each hold the read only to
// that bound. The read then fails naming the run and the bound, and the helper is gone. The read
// is the boot gate's model-fallback read, as the daemon makes it under a pane user.
//
// Not parallel: each row gives the run a bound of its own (paneusertest.Bound).
func TestARunAsThePaneUserEndsAtItsBound(t *testing.T) {
	for _, row := range []struct{ name, helper string }{
		{"a helper that stopped itself", paneusertest.Stops()},
		{"a helper that writes an endless line", paneusertest.WritesAnEndlessLine()},
	} {
		t.Run(row.name, func(t *testing.T) {
			paneusertest.Bound(t, paneuser.OpRun, paneusertest.RowBound)
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
			stood := paneusertest.StandIn(t, account, row.helper)
			pane, err := paneuser.NewDeployment(account, stood.Switch, "")
			if err != nil {
				t.Fatal(err)
			}
			img := capabilities.Image{Launch: "omp", Env: []string{"PATH=/usr/bin:/bin"}, WorkDir: t.TempDir(), PaneUser: pane}
			err = paneusertest.Ended(t, paneuser.OpRun, func() error {
				_, err := capabilities.ReadModelFallback(context.Background(), img)
				return err
			})
			paneusertest.NamesTheBound(t, err, paneuser.OpRun)
			stood.Gone(t)
		})
	}
}
