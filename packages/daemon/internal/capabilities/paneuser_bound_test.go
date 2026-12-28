package capabilities_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser/paneusertest"
)

//nolint:paralleltest // each row gives the run a bound of its own (paneusertest.Bound).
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

type answeringSwitch struct{ line string }

func (s answeringSwitch) Host(_ context.Context, op string, _ any, answer func(line []byte) error) error {
	if op != paneuser.OpRun {
		return fmt.Errorf("this stand-in helper makes the %s op alone, and was sent %s", paneuser.OpRun, op)
	}
	return answer([]byte(s.line))
}

func TestARunAsThePaneUserCarriesABoundedPartOfWhatItsHelperAnswered(t *testing.T) {
	const mark = "pane-chose:"
	words, err := json.Marshal(paneuser.RunAnswer{Exit: -1, Error: mark + strings.Repeat("Q", 1<<20)})
	if err != nil {
		t.Fatal(err)
	}
	exit := `{"exit":` + strings.Repeat("7", 1<<20) + `}`
	decoded := json.Unmarshal([]byte(exit), &paneuser.RunAnswer{})
	if decoded == nil {
		t.Fatal("an exit of a megabyte of digits decoded as a run's answer, want the decode's refusal")
	}
	for _, row := range []struct {
		name, line, mark, fill string
		wrote                  int
	}{
		{"the helper's words for a run that never finished", string(words), mark, "Q", len(mark) + 1<<20},
		{"an exit of a megabyte of digits", exit, "cannot unmarshal number", "7", len(decoded.Error())},
	} {
		t.Run(row.name, func(t *testing.T) {
			pane, err := paneuser.NewDeployment(paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}, answeringSwitch{line: row.line}, "")
			if err != nil {
				t.Fatal(err)
			}
			img := capabilities.Image{Launch: "omp", Env: []string{"PATH=/usr/bin:/bin"}, WorkDir: t.TempDir(), PaneUser: pane}

			_, err = capabilities.ReadModelFallback(context.Background(), img)

			if err == nil {
				t.Fatal("the read answered no error, want the run's failure carrying what the helper answered")
			}
			paneusertest.CutToTheBound(t, err.Error(), row.mark, row.fill, row.wrote)
		})
	}
}
