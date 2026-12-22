package tmux

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
)

// The launch's search for the session it resumes, and its carry of a session into the pane
// user's own sessions directory, each wait on a helper of the pane user's, and each ends at its
// op's bound whatever the launch's context: a helper the pane user stopped with SIGSTOP, and one
// that writes a line with no end, each hold the launch only to that bound. The search or the
// carry then fails naming the op and the bound, and the helper is gone. The launch's context is
// the background one, as a launch's start context has no deadline of its own.
//
//nolint:paralleltest // each row gives its op a bound of its own (paneusertest.Bound).
func TestTheSessionSearchAndCarryEndAtTheirBound(t *testing.T) {
	acts := []struct {
		name string
		op   string
		// first is what the helper writes before it stops or begins its endless line: the
		// carry asks for the session's first part, which the daemon answers on the helper's
		// input before the helper stops reading it.
		first []string
		act   func(t *testing.T, pane *paneuser.Deployment) error
	}{
		{"the search for the session a launch resumes", paneuser.OpFindSession, nil, func(t *testing.T, pane *paneuser.Deployment) error {
			r := &Runtime{pane: pane}
			_, _, _, err := r.searchForSession(context.Background(), paneuser.FindSessionRequest{
				ID: "0b7f6a1e-5d3c-4e2b-9a8f-1c2d3e4f5a6b", Dirs: []paneuser.SearchedDir{{Dir: t.TempDir()}},
			})
			return err
		}},
		{"the carry of a session the daemon can read", paneuser.OpCarrySession, []string{`{"kind":"bytes"}`}, func(t *testing.T, pane *paneuser.Deployment) error {
			_, err := SendSession(context.Background(), pane.Switch(), paneuser.CarrySessionRequest{
				Dir: filepath.Join(t.TempDir(), "sessions", "folder"), Name: "2026-12-03T00-00-00-000Z_0b7f6a1e.jsonl", Modified: time.Now(),
			}, strings.NewReader(`{"type":"session"}`+"\n"))
			return err
		}},
	}
	for _, act := range acts {
		for _, helper := range []struct{ name, body string }{
			{"a helper that stopped itself", paneusertest.Stops(act.first...)},
			{"a helper that writes an endless line", paneusertest.WritesAnEndlessLine(act.first...)},
		} {
			t.Run(act.name+"/"+helper.name, func(t *testing.T) {
				paneusertest.Bound(t, act.op, paneusertest.RowBound)
				account := thisAccount(t)
				account.Home = t.TempDir()
				stood := paneusertest.StandIn(t, account, helper.body)
				err := paneusertest.Ended(t, act.op, func() error { return act.act(t, paneUserOf(t, account, stood.Switch, "")) })
				paneusertest.NamesTheBound(t, err, act.op)
				stood.Gone(t)
			})
		}
	}
}
