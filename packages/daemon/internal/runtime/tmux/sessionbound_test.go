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

//nolint:paralleltest // each row gives its op a bound of its own (paneusertest.Bound).
func TestTheSessionSearchAndCarryEndAtTheirBound(t *testing.T) {
	acts := []struct {
		name  string
		op    string
		first []string
		act   func(t *testing.T, pane *paneuser.Deployment) error
	}{
		{"the search for the session a launch resumes", paneuser.OpFindSession, nil, func(t *testing.T, pane *paneuser.Deployment) error {
			r := &Runtime{pane: pane}
			_, _, _, err := r.searchForSession(context.Background(), paneuser.FindSessionRequest{
				Recorded: "/recorded/sessions/folder/2026-12-03T00-00-00-000Z_0b7f6a1e.jsonl", Dirs: []paneuser.SearchedDir{{Dir: t.TempDir()}},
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
