package capabilities_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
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

// answeringSwitch is the pane user's helper as a switch of the test's own that answers every run
// op with the one line it holds, as the helper writes it: the pane user owns the helper, so what it
// answers is that user's to write, as long as it likes.
type answeringSwitch struct{ line string }

func (s answeringSwitch) Host(_ context.Context, op string, _ any, answer func(line []byte) error) error {
	if op != paneuser.OpRun {
		return fmt.Errorf("this stand-in helper makes the %s op alone, and was sent %s", paneuser.OpRun, op)
	}
	return answer([]byte(s.line))
}

// A run as the pane user carries what that user's helper answered into the run's error, which a
// capability read's or a role overlay check's refusal quotes and the boot logs, so the error
// carries at most paneuser.LineKept bytes of it and names the bytes cut: the helper's own words
// for a run that never finished, and the decode's error of an answer whose exit is a number of a
// megabyte, which quotes that number whole. The read is the boot gate's model-fallback read, as
// the daemon makes it under a pane user.
func TestARunAsThePaneUserCarriesABoundedPartOfWhatItsHelperAnswered(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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
