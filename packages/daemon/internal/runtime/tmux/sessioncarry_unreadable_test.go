package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

func TestAResumeUnderAPaneUserCarriesASessionInADirectoryThePaneUserCannotRead(t *testing.T) {
	t.Parallel()
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	written := time.Date(2026, 11, 19, 22, 12, 27, 0, time.UTC)
	for where, directory := range map[string]func(p *paneUserRuntime) string{
		"the sessions directory under the state directory's home": func(p *paneUserRuntime) string {
			return filepath.Join(p.stateDir, "home", ".local", "share", "omp", "sessions")
		},
		"this daemon's own user's sessions directory": (*paneUserRuntime).daemonSessions,
	} {
		for _, by := range []string{"file", "id"} {
			t.Run(where+", recorded by its "+by, func(t *testing.T) {
				var daemons string
				host := &paneUserSessions{
					find: func(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
						if err := os.Chmod(daemons, 0); err != nil {
							t.Fatal(err)
						}
						defer func() {
							if err := os.Chmod(daemons, 0o700); err != nil {
								t.Error(err)
							}
						}()
						if _, err := os.ReadDir(daemons); err == nil {
							t.Fatalf("%s reads at mode 000, so this row would prove nothing (is the test running as root?)", daemons)
						}
						return FindSession(wanted)
					},
					carry: func(wanted paneuser.CarrySessionRequest) paneuser.ActLine {
						path := filepath.Join(wanted.Dir, wanted.Name)
						writeSession(t, path, wanted.Modified)
						return paneuser.ActLine{Kind: paneuser.LineDone, Path: path}
					},
				}
				p := newPaneUserRuntime(t, host, nil)
				daemons = directory(p)
				mine := filepath.Join(daemons, resumeFolder, name)
				writeSession(t, mine, written)

				var err error
				if by == "file" {
					err = p.resumeRecorded(t, mine, resumeSessionID)
				} else {
					err = p.resume(t, "", resumeSessionID)
				}

				if err != nil {
					t.Fatalf("Resume of the session %s, which this daemon's own panes kept, = %v; want it carried and resumed", mine, err)
				}
				if !slices.Contains(host.ops, paneuser.OpCarrySession) {
					t.Errorf("the launch sent the ops %q, want the search and then the carry of %s", host.ops, mine)
				}
				copied := filepath.Join(p.paneSessions(), resumeFolder, name)
				if command := openedCommand(p.fakeServerRuntime); !strings.Contains(command, "--resume="+copied) {
					t.Errorf("the pane's command = %q, want it to resume the copy %s", command, copied)
				}
			})
		}
	}
}
