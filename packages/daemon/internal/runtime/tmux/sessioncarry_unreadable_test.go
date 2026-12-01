package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// D16 under a real pane user: a session this daemon's own panes kept before the deployment named a
// pane user is carried into that user's sessions directory and resumed, whether the claim recorded
// its file or its id alone. The directories those panes kept their sessions in are the daemon's
// own, which the pane user cannot read: the runtime made `<state_dir>/home` and every directory
// below it 0700 (makePaneHome at main 5dd96109), and Oh My Pi's sessions directory under the
// daemon user's own home is that user's. The pane user's own search (FindSession, in the helper)
// reads the recorded file's own sessions directory, and the older directory among the launch's,
// and a directory it cannot read is a failure to look, not a session found nowhere: the launch
// fails, is charged, and fails again until the claim fails (launch_refused), so the carry that
// would follow a search that found nothing never runs. The tester saw this live on INFRA-3930 at
// 1fdc3a31 (builds Job infra-3930-pane-user-tester-xb9g6: "spawn ...: open <daemon
// home>/.omp/agent/sessions: permission denied", three times, then the claim failed).
//
// The rows' helper runs the real search, made while the daemon's directory is one this process
// cannot read, which is what the pane user sees on a host with two users; the daemon's own reads
// before and after it see the directory as the daemon does.
func TestAResumeUnderAPaneUserCarriesASessionInADirectoryThePaneUserCannotRead(t *testing.T) {
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	written := time.Date(2026, 11, 19, 22, 12, 27, 0, time.UTC)
	for where, directory := range map[string]func(p *paneUserRuntime) string{
		"the directory this daemon's panes used before this release": func(p *paneUserRuntime) string {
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
