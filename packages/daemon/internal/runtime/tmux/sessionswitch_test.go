package tmux

// Under a pane user the sessions of a pane belong to that user, so the search a resume makes for
// the session it continues runs as that user, through the switch (R4, decisions D15 and D16 of
// the plan of dispatch://INFRA-3930), and a session that user's search did not find and this
// daemon can read — one recorded before the deployment named a pane user — is carried into that
// user's own sessions directory and resumed from the copy.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// paneUserSessions is the pane user's helper as these rows write it: it records every op the
// daemon sent and the request it sent with it, and answers each from the row's own function. A
// search or a carry the daemon made in its own process instead would reach none of this, which
// is what the rows read.
type paneUserSessions struct {
	// find answers the find-session op. A row that names none searches as the helper does, in
	// this process and over the directories the request names (FindSession): this pod has one
	// user, so that is the same search the helper would make. A row whose session only the
	// daemon may read answers for the pane user itself.
	find func(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer
	// carry answers the carry-session op, writing the copy where the request names it as the
	// helper would (CarrySession). A row that names none carries nothing, and a carry sent to
	// it fails that row: the bytes themselves travel on a pipe no switch of a test holds, and
	// the round trip against the real helper reads them (cmd/legion's
	// TestTheRealSwitchRoundTripsEachOpWithTheHost).
	carry    func(wanted paneuser.CarrySessionRequest) paneuser.ActLine
	ops      []string
	searches []paneuser.FindSessionRequest
	carries  []paneuser.CarrySessionRequest
}

var _ paneuser.Switch = (*paneUserSessions)(nil)

func (s *paneUserSessions) Host(_ context.Context, op string, request any, answer func(line []byte) error) error {
	s.ops = append(s.ops, op)
	switch op {
	case paneuser.OpFindSession:
		wanted, ok := request.(paneuser.FindSessionRequest)
		if !ok {
			return fmt.Errorf("the find-session op was sent a %T", request)
		}
		s.searches = append(s.searches, wanted)
		search := s.find
		if search == nil {
			search = FindSession
		}
		return answered(answer, search(wanted))
	case paneuser.OpCarrySession:
		wanted, ok := request.(paneuser.CarrySessionRequest)
		if !ok {
			return fmt.Errorf("the carry-session op was sent a %T", request)
		}
		s.carries = append(s.carries, wanted)
		if s.carry == nil {
			return errors.New("this row's helper was sent a carry-session op, and it carries nothing")
		}
		return answered(answer, s.carry(wanted))
	}
	return fmt.Errorf("this row's helper was sent the op %q", op)
}

// answered hands v over as the one answer line of an op, as the real switch hands over what the
// helper wrote.
func answered(answer func(line []byte) error, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return answer(line)
}

// nothingFound is a pane user's search that found nothing, which is what a row whose session
// stands where only this daemon reads it answers: the directories it searched are the ones the
// launch named.
func nothingFound(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
	return paneuser.FindSessionAnswer{Searched: wanted.Dirs}
}

// paneUserRuntime is a runtime of a deployment that names a pane user, with the switch its
// searches and carries go through: the pane user's home, and so its panes' sessions directory,
// is the account's own, and this daemon's own home is another directory, where a pane kept its
// sessions while the deployment named no pane user.
type paneUserRuntime struct {
	*fakeServerRuntime
	account paneuser.Account
	host    *paneUserSessions
}

func newPaneUserRuntime(t *testing.T, host *paneUserSessions, log *slog.Logger) *paneUserRuntime {
	t.Helper()
	account := thisAccount(t)
	account.Home = t.TempDir()
	f := newFakeServerRuntimeWith(t, staticCredential, log, func(o *Options) {
		o.Environ = append(slices.Clone(o.Environ), "HOME="+filepath.Join(o.StateDir, "daemon-home"))
		o.PaneUser, o.PaneSwitch = account, host
	})
	return &paneUserRuntime{fakeServerRuntime: f, account: account, host: host}
}

// paneSessions is where the pane's own Oh My Pi keeps its sessions, under the pane user's home,
// and daemonSessions where this daemon's own user's Oh My Pi keeps them, which is where a pane
// of this release kept them while the deployment named no pane user.
func (p *paneUserRuntime) paneSessions() string {
	return filepath.Join(p.account.Home, ".omp", "agent", "sessions")
}

func (p *paneUserRuntime) daemonSessions() string {
	return filepath.Join(p.stateDir, "daemon-home", ".omp", "agent", "sessions")
}

// resume starts the claim's recorded session again, from the file or the id the row names.
func (p *paneUserRuntime) resume(t *testing.T, file, id string) error {
	t.Helper()
	spec := p.spec(t, claim.RoleTester)
	spec.ResumeSessionFile, spec.ResumeSession = file, id
	_, err := p.Resume(context.Background(), nil, spec)
	return err
}

// warningLog is a logger a row reads the launch's warnings from.
func warningLog(logs *strings.Builder) *slog.Logger {
	return slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// A launch under a pane user searches for the session it resumes through the switch, whether the
// claim recorded the session's file or its id alone: the request names what it searches for and
// every sessions directory it searches, and what the helper answers — the file, the directories
// it looked in and what it passed over — is what the launch resumes, refuses and warns of. The
// daemon makes no search of its own: a file this process would find, which the helper says it
// did not, is a session found nowhere.
func TestAResumeUnderAPaneUserSearchesThroughTheSwitch(t *testing.T) {
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"

	t.Run("a recorded session the pane user's search finds", func(t *testing.T) {
		host := &paneUserSessions{}
		p := newPaneUserRuntime(t, host, nil)
		carried := filepath.Join(p.paneSessions(), "--pod-work--", name)
		writeSession(t, carried, time.Now())
		recorded := filepath.Join(t.TempDir(), "sessions", resumeFolder, name)

		if err := p.resume(t, recorded, ""); err != nil {
			t.Fatalf("Resume of the session recorded at %s = %v; want it resumed from %s", recorded, err, carried)
		}

		if !slices.Equal(host.ops, []string{paneuser.OpFindSession}) {
			t.Errorf("the launch sent the ops %q, want the one search", host.ops)
		}
		asked := host.searches[0]
		if asked.Recorded != recorded || asked.ID != "" {
			t.Errorf("the search asked for %+v, want the recorded path %s and no id", asked, recorded)
		}
		if paths := searchedPaths(asked.Dirs); !slices.Equal(paths, []string{p.paneSessions()}) {
			t.Errorf("the search was given the directories %q, want the pane's own %s", paths, p.paneSessions())
		}
		if command := openedCommand(p.fakeServerRuntime); !strings.Contains(command, "--resume="+carried) {
			t.Errorf("the pane's command = %q, want it to resume %s", command, carried)
		}
	})

	t.Run("a session named by its id alone", func(t *testing.T) {
		host := &paneUserSessions{}
		p := newPaneUserRuntime(t, host, nil)
		file := filepath.Join(p.paneSessions(), resumeFolder, name)
		writeSession(t, file, time.Now())

		if err := p.resume(t, "", resumeSessionID); err != nil {
			t.Fatalf("Resume of session %s = %v; want it resumed from %s", resumeSessionID, err, file)
		}

		if !slices.Equal(host.ops, []string{paneuser.OpFindSession}) {
			t.Errorf("the launch sent the ops %q, want the one search", host.ops)
		}
		if asked := host.searches[0]; asked.ID != resumeSessionID || asked.Recorded != "" {
			t.Errorf("the search asked for %+v, want the id %s and no recorded path", asked, resumeSessionID)
		}
		if command := openedCommand(p.fakeServerRuntime); !strings.Contains(command, "--resume="+file) {
			t.Errorf("the pane's command = %q, want it to resume %s", command, file)
		}
	})

	t.Run("the daemon makes no search of its own", func(t *testing.T) {
		// The helper answers that it found nothing, in a directory of its own naming, while the
		// file stands where a search in this process would find it: a resume that answered it
		// would be one this daemon made itself.
		theirs := "/home/legion-pane/.omp/agent/sessions"
		host := &paneUserSessions{find: func(paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			return paneuser.FindSessionAnswer{Searched: []paneuser.SearchedDir{{Dir: theirs, What: thePanesOwnSessions}}}
		}}
		p := newPaneUserRuntime(t, host, nil)
		writeSession(t, filepath.Join(p.paneSessions(), "--pod-work--", name), time.Now())
		// A recorded path that is not there, so there is nothing for the launch to carry over.
		recorded := filepath.Join(t.TempDir(), "sessions", resumeFolder, name)

		err := p.resume(t, recorded, "")

		if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), thePanesOwnSessions+" "+theirs) {
			t.Errorf("Resume = %v, want runtime.ErrSessionFileMissing naming %s %s", err, thePanesOwnSessions, theirs)
		}
		if opened(p.argvs) {
			t.Error("a resume of a session the pane user's search found nowhere opened a pane")
		}
	})

	t.Run("what the helper skipped, and a search that could not look", func(t *testing.T) {
		shut := "/home/legion-pane/.omp/agent/sessions/--pod-work--"
		var logs strings.Builder
		host := &paneUserSessions{find: func(paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			return paneuser.FindSessionAnswer{Skipped: []string{denied(shut)}, Error: "read " + shut + ": permission denied"}
		}}
		p := newPaneUserRuntime(t, host, warningLog(&logs))

		err := p.resume(t, "", resumeSessionID)

		if err == nil || errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("Resume whose search could not look = %v; want the search's own error and no runtime.ErrSessionFileMissing", err)
		}
		warned := logLines(logs.String(), "tmux runtime: the session search skipped what it could not read")
		if len(warned) != 1 || !strings.Contains(warned[0], denied(shut)) {
			t.Errorf("the launch warned %q, want one line naming %q; log: %s", warned, denied(shut), logs.String())
		}
		if opened(p.argvs) {
			t.Error("a resume whose search could not look opened a pane")
		}
	})
}

// A session the pane user's search did not find and this daemon can read is carried into the
// folder of that user's own sessions directory it was recorded in, resumed from the copy, and
// warned of once, naming both paths (D16): the file a claim recorded before the deployment named
// a pane user, and, for a claim that records only a session id, one this daemon's own panes left
// behind, which the daemon finds as itself. A recorded path this daemon cannot read either is
// nothing to carry, and the session is found nowhere.
func TestAResumeUnderAPaneUserCarriesASessionTheDaemonRecorded(t *testing.T) {
	const warning = "tmux runtime: the session stands where the pane user cannot read it; carried into the pane's own sessions directory and resumed there"
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	written := time.Date(2026, 11, 19, 22, 12, 27, 0, time.UTC)
	// writesTheCopy stands in for the helper's own write, which the round trip against the real
	// helper runs for real (CarrySession): it writes the copy where the request names it and
	// answers that path.
	writesTheCopy := func(t *testing.T) func(paneuser.CarrySessionRequest) paneuser.ActLine {
		return func(wanted paneuser.CarrySessionRequest) paneuser.ActLine {
			path := filepath.Join(wanted.Dir, wanted.Name)
			writeSession(t, path, wanted.Modified)
			return paneuser.ActLine{Kind: paneuser.LineDone, Path: path}
		}
	}

	t.Run("a recorded session this daemon reads", func(t *testing.T) {
		var logs strings.Builder
		host := &paneUserSessions{find: nothingFound, carry: writesTheCopy(t)}
		p := newPaneUserRuntime(t, host, warningLog(&logs))
		recorded := filepath.Join(t.TempDir(), "sessions", resumeFolder, name)
		writeSession(t, recorded, written)

		if err := p.resume(t, recorded, ""); err != nil {
			t.Fatalf("Resume of the session recorded at %s = %v; want it carried and resumed", recorded, err)
		}

		copied := filepath.Join(p.paneSessions(), resumeFolder, name)
		if !slices.Equal(host.ops, []string{paneuser.OpFindSession, paneuser.OpCarrySession}) {
			t.Fatalf("the launch sent the ops %q, want the search and then the carry", host.ops)
		}
		asked := host.carries[0]
		if asked.Dir != filepath.Dir(copied) || asked.Name != name || !asked.Modified.Equal(written) {
			t.Errorf("the carry asked for %+v, want %s, %s and the file's own modification time %s", asked, filepath.Dir(copied), name, written)
		}
		if command := openedCommand(p.fakeServerRuntime); !strings.Contains(command, "--resume="+copied) {
			t.Errorf("the pane's command = %q, want it to resume the copy %s", command, copied)
		}
		lines := logLines(logs.String(), warning)
		if len(lines) != 1 || !strings.Contains(lines[0], recorded) || !strings.Contains(lines[0], copied) {
			t.Errorf("the launch warned %q, want one line naming %s and %s; log: %s", lines, recorded, copied, logs.String())
		}
	})

	t.Run("a recorded session this daemon cannot read either", func(t *testing.T) {
		host := &paneUserSessions{find: nothingFound}
		p := newPaneUserRuntime(t, host, nil)
		recorded := filepath.Join(t.TempDir(), "sessions", resumeFolder, name)
		writeSession(t, recorded, written)
		unreadable(t, recorded)

		err := p.resume(t, recorded, "")

		if !errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Errorf("Resume of a session neither user reads = %v, want runtime.ErrSessionFileMissing", err)
		}
		if !slices.Equal(host.ops, []string{paneuser.OpFindSession}) {
			t.Errorf("the launch sent the ops %q, want the search alone: there is nothing to carry", host.ops)
		}
		if opened(p.argvs) {
			t.Error("a resume with nothing to carry opened a pane")
		}
	})

	t.Run("a claim that records only a session id", func(t *testing.T) {
		// The pane user's search found nothing: the file this daemon's own panes left behind
		// stands under this daemon's home, which no pane searches, or in the directory its
		// panes used before this release, which that user may not read.
		for where, directory := range map[string]func(p *paneUserRuntime) string{
			"this daemon's own user's sessions directory": (*paneUserRuntime).daemonSessions,
			"the directory its panes used before this release": func(p *paneUserRuntime) string {
				return filepath.Join(p.stateDir, "home", ".local", "share", "omp", "sessions")
			},
		} {
			t.Run(where, func(t *testing.T) {
				var logs strings.Builder
				host := &paneUserSessions{find: nothingFound, carry: writesTheCopy(t)}
				p := newPaneUserRuntime(t, host, warningLog(&logs))
				mine := filepath.Join(directory(p), resumeFolder, name)
				writeSession(t, mine, written)

				if err := p.resume(t, "", resumeSessionID); err != nil {
					t.Fatalf("Resume of session %s left in %s = %v; want it carried and resumed", resumeSessionID, directory(p), err)
				}

				copied := filepath.Join(p.paneSessions(), resumeFolder, name)
				if !slices.Equal(host.ops, []string{paneuser.OpFindSession, paneuser.OpCarrySession}) {
					t.Fatalf("the launch sent the ops %q, want the search and then the carry", host.ops)
				}
				if command := openedCommand(p.fakeServerRuntime); !strings.Contains(command, "--resume="+copied) {
					t.Errorf("the pane's command = %q, want it to resume the copy %s", command, copied)
				}
				lines := logLines(logs.String(), warning)
				if len(lines) != 1 || !strings.Contains(lines[0], mine) || !strings.Contains(lines[0], copied) {
					t.Errorf("the launch warned %q, want one line naming %s and %s; log: %s", lines, mine, copied, logs.String())
				}
			})
		}
	})

	t.Run("a session id this host holds no file of", func(t *testing.T) {
		host := &paneUserSessions{}
		p := newPaneUserRuntime(t, host, nil)
		// Another session's file in this daemon's own directory, so that directory is there and
		// read, and holds no file of this session.
		writeSession(t, filepath.Join(p.daemonSessions(), resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID[:30]+"28aa01.jsonl"), written)

		err := p.resume(t, "", resumeSessionID)

		if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), p.paneSessions()) {
			t.Errorf("Resume of session %s = %v, want runtime.ErrSessionFileMissing naming %s", resumeSessionID, err, p.paneSessions())
		}
		if !slices.Equal(host.ops, []string{paneuser.OpFindSession}) {
			t.Errorf("the launch sent the ops %q, want the search alone: there is nothing to carry", host.ops)
		}
		if opened(p.argvs) {
			t.Error("a resume of a session found nowhere opened a pane")
		}
	})
}
