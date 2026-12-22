package tmux

// Under a pane user the sessions of a pane belong to that user, so the search a resume makes for
// the session it continues runs as that user, through the switch, and a session that user's
// search did not find and this daemon can read — one recorded before the deployment named a pane
// user — is carried into that user's own sessions directory and resumed from the copy.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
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
	// afterFind is what the find-session op answers once its line is handed over: nil, as a
	// helper that answered and exited does, or the failure of the run itself after the helper
	// answered, as a helper a pane killed once it had written its line.
	afterFind error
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
		if err := answered(answer, search(wanted)); err != nil {
			return err
		}
		return s.afterFind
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
	return newPaneUserRuntimeWith(t, host, log, nil)
}

// newPaneUserRuntimeWith is newPaneUserRuntime over the options change makes, when not nil, which
// it is given the pane user's account to make.
func newPaneUserRuntimeWith(t *testing.T, host *paneUserSessions, log *slog.Logger, change func(o *Options, account paneuser.Account)) *paneUserRuntime {
	t.Helper()
	account := thisAccount(t)
	account.Home = t.TempDir()
	f := newFakeServerRuntimeWith(t, staticCredential, log, func(o *Options) {
		o.Environ = append(slices.Clone(o.Environ), "HOME="+filepath.Join(o.StateDir, "daemon-home"))
		o.PaneUser = paneUserOf(t, account, host, "")
		if change != nil {
			change(o, account)
		}
	})
	return &paneUserRuntime{fakeServerRuntime: f, account: account, host: host}
}

// paneSessions is where the pane's own Oh My Pi keeps its sessions, under the pane user's home,
// and daemonSessions where this daemon's own user's Oh My Pi keeps them, which is where a pane
// kept them while the deployment named no pane user and the runtime set no XDG_DATA_HOME.
func (p *paneUserRuntime) paneSessions() string {
	return filepath.Join(p.account.Home, ".omp", "agent", "sessions")
}

func (p *paneUserRuntime) daemonSessions() string {
	return filepath.Join(p.stateDir, "daemon-home", ".omp", "agent", "sessions")
}

// theDaemonsOwnSessions are the two sessions directories this daemon's own panes kept their Oh
// My Pi sessions in (sessionsOfTheDaemonsOwnPanes): this daemon's own user's, and the one under
// `<state_dir>/home/.local/share/omp`, where they kept them while the runtime set XDG_DATA_HOME.
func (p *paneUserRuntime) theDaemonsOwnSessions() []string {
	return []string{p.daemonSessions(), filepath.Join(p.stateDir, "home", ".local", "share", "omp", "sessions")}
}

// searchesItsOwnDirectories has this row's pane user make the real search (FindSession) while
// both of this daemon's own sessions directories are unreadable, as they are to a second Unix
// user on a host with two: the runtime made `<state_dir>/home` and below 0700, and the daemon
// user's own home is that user's. A search handed either of them fails with permission denied,
// which is a failure to look and fails the launch, so a row that passes with this search is one
// whose search was given the pane's own directories alone. The daemon's own reads before and
// after the search see the directories as the daemon does.
func (p *paneUserRuntime) searchesItsOwnDirectories(t *testing.T) {
	t.Helper()
	p.host.find = func(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
		for _, daemons := range p.theDaemonsOwnSessions() {
			if err := os.MkdirAll(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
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
		}
		return FindSession(wanted)
	}
}

// shutToTheDaemon has dir, a sessions directory of the pane user's own, read by that user's
// search alone: it stands at mode 000, which is what a directory the pane user made 0700 is to
// the daemon on a host with two users, except while the row's pane user searches (FindSession).
func (p *paneUserRuntime) shutToTheDaemon(t *testing.T, dir string) {
	t.Helper()
	unreadable(t, dir)
	p.host.find = func(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Chmod(dir, 0); err != nil {
				t.Error(err)
			}
		}()
		return FindSession(wanted)
	}
}

// resume starts the claim's recorded session again, from the file or the id the row names.
func (p *paneUserRuntime) resume(t *testing.T, file, id string) error {
	t.Helper()
	spec := p.spec(t, claim.RoleTester)
	spec.ResumeSessionFile, spec.ResumeSession = file, id
	_, err := p.Resume(context.Background(), nil, spec)
	return err
}

// resumeRecorded starts again the session a claim recorded both the file and the id of, which is
// the shape supervise's start gives a resume of a recorded file (SpawnSpec.ResumeSessionFile with
// ResumeSessionID, set together from the claim's own record).
func (p *paneUserRuntime) resumeRecorded(t *testing.T, file, id string) error {
	t.Helper()
	spec := p.spec(t, claim.RoleTester)
	spec.ResumeSessionFile, spec.ResumeSessionID = file, id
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
	t.Parallel()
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

	// A run that failed after its helper wrote its line is the run's failure alone: what the line
	// said it skipped is no answer of the helper's, so the launch names none of it.
	t.Run("a search whose run failed after its helper answered", func(t *testing.T) {
		shut := "/home/legion-pane/.omp/agent/sessions/--pod-work--"
		var logs strings.Builder
		killed := errors.New("find-session as the pane user legion-pane: signal: killed")
		host := &paneUserSessions{find: func(paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			return paneuser.FindSessionAnswer{Skipped: []string{denied(shut)}, Error: "read " + shut + ": permission denied"}
		}, afterFind: killed}
		p := newPaneUserRuntime(t, host, warningLog(&logs))

		err := p.resume(t, "", resumeSessionID)

		if !errors.Is(err, killed) {
			t.Errorf("Resume whose search's run failed after its helper answered = %v, want that failure", err)
		}
		if warned := logLines(logs.String(), "tmux runtime: the session search skipped what it could not read"); len(warned) != 0 {
			t.Errorf("the launch warned %q of what a search whose run failed skipped, want no such line; log: %s", warned, logs.String())
		}
		if opened(p.argvs) {
			t.Error("a resume whose search's run failed opened a pane")
		}
	})

	// A Claude Code claim keeps its transcripts in its own Claude Code directory, which a launch
	// with no pane user left owner-only and the daemon's: the daemon gives the pane user's group
	// that directory, its projects, each folder and each transcript before the search reads them,
	// so the pane user's search finds the transcript and its Claude Code appends to it. What a
	// symlink there names, and a file of the daemon's with a second name there, stay as they were.
	t.Run("a Claude Code transcript a launch with no pane user left", func(t *testing.T) {
		host := &paneUserSessions{}
		p := newPaneUserRuntimeWith(t, host, nil, func(o *Options, _ paneuser.Account) {
			o.Launchers[runtime.BackendClaude] = NewClaudeLauncher(testClaude)
		})
		spec := p.spec(t, claim.RoleTester)
		spec.Backend = runtime.BackendClaude
		configDir := ClaudeConfigDir(p.stateDir, spec.Claim)
		projects := filepath.Join(configDir, "projects")
		folder := filepath.Join(projects, resumeFolder)
		transcript := filepath.Join(folder, resumeSessionID+".jsonl")
		writeSession(t, transcript, time.Now())
		elsewhere := t.TempDir()
		if err := os.Symlink(elsewhere, filepath.Join(projects, "elsewhere")); err != nil {
			t.Fatal(err)
		}
		key := filepath.Join(t.TempDir(), "a-key-of-the-daemons")
		if err := os.WriteFile(key, []byte("the daemon's own"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(key, filepath.Join(folder, "second-name.jsonl")); err != nil {
			t.Fatal(err)
		}
		for path, mode := range map[string]os.FileMode{configDir: 0o700, projects: 0o700, folder: 0o700, transcript: 0o600, elsewhere: 0o700} {
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
		shared := map[string]os.FileMode{
			configDir: os.ModeDir | os.ModeSetgid | 0o770, projects: os.ModeDir | os.ModeSetgid | 0o770,
			folder: os.ModeDir | os.ModeSetgid | 0o770, transcript: 0o660,
		}
		host.find = func(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			for path, want := range shared {
				switch info, err := os.Stat(path); {
				case err != nil:
					t.Errorf("stat %s when the pane user searches: %v", path, err)
				case info.Mode() != want:
					t.Errorf("%s stands at %v when the pane user searches, want %v", path, info.Mode(), want)
				}
			}
			return FindSession(wanted)
		}
		spec.ResumeSessionFile, spec.ResumeSessionID = transcript, resumeSessionID

		if _, err := p.Resume(context.Background(), nil, spec); err != nil {
			t.Fatalf("Resume of the Claude Code transcript %s = %v, want it resumed", transcript, err)
		}

		if !slices.Equal(host.ops, []string{paneuser.OpFindSession}) {
			t.Errorf("the launch sent the ops %q, want the one search", host.ops)
		}
		for path, want := range map[string]os.FileMode{elsewhere: os.ModeDir | 0o700, key: 0o600} {
			switch info, err := os.Stat(path); {
			case err != nil:
				t.Errorf("stat %s: %v", path, err)
			case info.Mode() != want:
				t.Errorf("%s stands at %v, want %v as it was: the daemon changes nothing through a symlink or a second name", path, info.Mode(), want)
			}
		}
	})
}

// A session this daemon's own panes left behind in a sessions directory of their own is carried
// into the folder of the pane user's own sessions directory it was recorded in, resumed from the
// copy, and warned of once, naming both paths: the file a claim recorded there before the
// deployment named a pane user, and, for a claim that records only a session id, the file a
// search by that id finds there, which the daemon makes as itself. The daemon carries before the
// pane user searches, so a carried session is resumed with no search at all: the directories
// this daemon's own panes kept their sessions in are this daemon's, which that user may not
// read, and a search handed one of them is a failure to look (searchesItsOwnDirectories, which
// every row here searches through).
//
// Every other recorded path is no session of this daemon's to hand over: the path a claim
// records is what its agent registered, and under a pane user that agent is the pane user, so a
// carry that opened what the claim names would hand that user whatever file a pane named
// (TestAResumeUnderAPaneUserCarriesNoKeyThePaneRegisteredAsItsSession). Such a launch opens the
// file at no point, sends no carry, and answers as it does for a session found nowhere, which
// starts a fresh agent: the pane user's search of its own directories, which follows the carry
// that carried nothing, finds none of this daemon's files.
//
// The directories this daemon's own panes kept their sessions in are made from the daemon's own
// environment, never from the operator's pane variables, and none of them is a directory the
// pane keeps its own data in. A sessions directory of the pane user's own is that user's to
// search: the daemon carries nothing from it, and a pane that made it unreadable to the daemon
// fails no launch of a claim that records only an id. A file with a second link is no session
// of this daemon's own panes, whatever directory holds it. And a session those panes kept under
// this daemon's own user's sessions directory is carried whatever the pane variables name.
func TestAResumeUnderAPaneUserCarriesASessionTheDaemonRecorded(t *testing.T) {
	t.Parallel()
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
	// carriedInto fails the row unless the launch carried the session at mine into the folder
	// of sessions, the pane's own sessions directory, it stood in, resumed the copy, and warned
	// once, naming both paths. The carry is the launch's one op: the daemon carries before the
	// pane user searches, and a session carried needs no search.
	carriedInto := func(t *testing.T, p *paneUserRuntime, logs *strings.Builder, mine, sessions string) {
		t.Helper()
		copied := filepath.Join(sessions, filepath.Base(filepath.Dir(mine)), filepath.Base(mine))
		if !slices.Equal(p.host.ops, []string{paneuser.OpCarrySession}) {
			t.Fatalf("the launch sent the ops %q, want the carry alone", p.host.ops)
		}
		if command := openedCommand(p.fakeServerRuntime); !strings.Contains(command, "--resume="+copied) {
			t.Errorf("the pane's command = %q, want it to resume the copy %s", command, copied)
		}
		lines := logLines(logs.String(), warning)
		if len(lines) != 1 || !strings.Contains(lines[0], mine) || !strings.Contains(lines[0], copied) {
			t.Errorf("the launch warned %q, want one line naming %s and %s; log: %s", lines, mine, copied, logs.String())
		}
	}
	// carriedAndResumed is carriedInto the sessions directory under the pane user's home, which
	// is the pane's own where no pane variable moves it.
	carriedAndResumed := func(t *testing.T, p *paneUserRuntime, logs *strings.Builder, mine string) {
		t.Helper()
		carriedInto(t, p, logs, mine, p.paneSessions())
	}
	// refusedWithNoCarry fails the row unless the launch left the recorded file alone: no carry
	// sent, no pane opened, and the session answered as one found nowhere, which starts a fresh
	// agent. The pane user's search of its own directories is the launch's one op.
	refusedWithNoCarry := func(t *testing.T, p *paneUserRuntime, err error) {
		t.Helper()
		if !errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Errorf("Resume = %v, want runtime.ErrSessionFileMissing", err)
		}
		if !slices.Equal(p.host.ops, []string{paneuser.OpFindSession}) {
			t.Errorf("the launch sent the ops %q and carried %+v, want the search alone: this is no session of this daemon's own panes", p.host.ops, p.host.carries)
		}
		if opened(p.argvs) {
			t.Error("a resume of what is no session of this daemon's own panes opened a pane")
		}
	}

	t.Run("a recorded session this daemon's own panes kept", func(t *testing.T) {
		var logs strings.Builder
		host := &paneUserSessions{carry: writesTheCopy(t)}
		p := newPaneUserRuntime(t, host, warningLog(&logs))
		p.searchesItsOwnDirectories(t)
		recorded := filepath.Join(p.daemonSessions(), resumeFolder, name)
		writeSession(t, recorded, written)

		if err := p.resumeRecorded(t, recorded, resumeSessionID); err != nil {
			t.Fatalf("Resume of the session recorded at %s = %v; want it carried and resumed", recorded, err)
		}

		carriedAndResumed(t, p, &logs, recorded)
		copied := filepath.Join(p.paneSessions(), resumeFolder, name)
		if asked := host.carries[0]; asked.Dir != filepath.Dir(copied) || asked.Name != name || !asked.Modified.Equal(written) {
			t.Errorf("the carry asked for %+v, want %s, %s and the file's own modification time %s", asked, filepath.Dir(copied), name, written)
		}
	})

	t.Run("a recorded session this daemon cannot read either", func(t *testing.T) {
		host := &paneUserSessions{carry: writesTheCopy(t)}
		p := newPaneUserRuntime(t, host, nil)
		p.searchesItsOwnDirectories(t)
		recorded := filepath.Join(p.daemonSessions(), resumeFolder, name)
		writeSession(t, recorded, written)
		unreadable(t, recorded)

		refusedWithNoCarry(t, p, p.resumeRecorded(t, recorded, resumeSessionID))
	})

	t.Run("a claim that records only a session id", func(t *testing.T) {
		// The pane user's search found nothing: the file this daemon's own panes left behind
		// stands under this daemon's home, which no pane searches, or in the sessions directory
		// under `<state_dir>/home/.local/share/omp`, which that user may not read.
		for where, directory := range map[string]func(p *paneUserRuntime) string{
			"this daemon's own user's sessions directory": (*paneUserRuntime).daemonSessions,
			"the sessions directory under the state directory's home": func(p *paneUserRuntime) string {
				return filepath.Join(p.stateDir, "home", ".local", "share", "omp", "sessions")
			},
		} {
			t.Run(where, func(t *testing.T) {
				var logs strings.Builder
				host := &paneUserSessions{carry: writesTheCopy(t)}
				p := newPaneUserRuntime(t, host, warningLog(&logs))
				p.searchesItsOwnDirectories(t)
				mine := filepath.Join(directory(p), resumeFolder, name)
				writeSession(t, mine, written)

				if err := p.resume(t, "", resumeSessionID); err != nil {
					t.Fatalf("Resume of session %s left in %s = %v; want it carried and resumed", resumeSessionID, directory(p), err)
				}

				carriedAndResumed(t, p, &logs, mine)
			})
		}
	})

	t.Run("a session id this host holds no file of", func(t *testing.T) {
		host := &paneUserSessions{}
		p := newPaneUserRuntime(t, host, nil)
		p.searchesItsOwnDirectories(t)
		// Another session's file in this daemon's own directory, so that directory is there and
		// read, and holds no file of this session.
		writeSession(t, filepath.Join(p.daemonSessions(), resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID[:30]+"28aa01.jsonl"), written)

		err := p.resume(t, "", resumeSessionID)

		if err == nil || !strings.Contains(err.Error(), p.paneSessions()) {
			t.Errorf("Resume of session %s = %v, want it to name %s", resumeSessionID, err, p.paneSessions())
		}
		refusedWithNoCarry(t, p, err)
	})

	// What the carry refuses before it opens anything (theDaemonsOwnPaneSession's rule): each row
	// is a file a carry held to no such rule would copy into the pane user's own sessions
	// directory. A file owned by another uid is the one check of the rule no row here reaches: this
	// pod runs as one user, which can give a file to no other, so only the live two-user proof
	// (scripts/e2e/pane-user-sudo.sh) reaches that one.
	for _, tc := range []struct {
		what string
		// records writes the row's file and answers the path the claim recorded and the session
		// id it recorded beside it.
		records func(t *testing.T, p *paneUserRuntime) (recorded, id string)
	}{
		{what: "a file under no sessions directory of this daemon's own panes", records: func(t *testing.T, p *paneUserRuntime) (string, string) {
			// A file of the daemon's own, named for the recorded session, in a directory no
			// pane of this daemon ever kept its sessions in.
			recorded := filepath.Join(t.TempDir(), "sessions", resumeFolder, name)
			writeSession(t, recorded, written)
			return recorded, resumeSessionID
		}},
		{what: "a file whose name holds another session's id", records: func(t *testing.T, p *paneUserRuntime) (string, string) {
			another := filepath.Join(p.daemonSessions(), resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID[:30]+"28aa01.jsonl")
			writeSession(t, another, written)
			return another, resumeSessionID
		}},
		{what: "a claim that recorded no session id", records: func(t *testing.T, p *paneUserRuntime) (string, string) {
			recorded := filepath.Join(p.daemonSessions(), resumeFolder, name)
			writeSession(t, recorded, written)
			return recorded, ""
		}},
		{what: "a symlink where the session file stands", records: func(t *testing.T, p *paneUserRuntime) (string, string) {
			elsewhere := filepath.Join(t.TempDir(), "legion.yaml")
			writeSession(t, elsewhere, written)
			recorded := filepath.Join(p.daemonSessions(), resumeFolder, name)
			if err := os.MkdirAll(filepath.Dir(recorded), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, recorded); err != nil {
				t.Fatal(err)
			}
			return recorded, resumeSessionID
		}},
		{what: "a symlink where the folder above the session file stands", records: func(t *testing.T, p *paneUserRuntime) (string, string) {
			return symlinkedFolder(t, p, name), resumeSessionID
		}},
		{what: "a second link to a file of the daemon's own, named for the session", records: func(t *testing.T, p *paneUserRuntime) (string, string) {
			return linkedKey(t, p, name), resumeSessionID
		}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			host := &paneUserSessions{carry: writesTheCopy(t)}
			p := newPaneUserRuntime(t, host, nil)
			p.searchesItsOwnDirectories(t)
			recorded, id := tc.records(t, p)

			refusedWithNoCarry(t, p, p.resumeRecorded(t, recorded, id))
		})
	}

	t.Run("a session the search by the id reaches through a symlinked folder", func(t *testing.T) {
		// The daemon's own search by the id follows a symlinked folder of its own sessions
		// directory (newestOneFolderDown), so what it answers is held to the carry's own open
		// as a recorded path is: a folder the search followed is one the carry refuses.
		host := &paneUserSessions{carry: writesTheCopy(t)}
		p := newPaneUserRuntime(t, host, nil)
		p.searchesItsOwnDirectories(t)
		symlinkedFolder(t, p, name)

		refusedWithNoCarry(t, p, p.resume(t, "", resumeSessionID))
	})

	t.Run("a second link to a file of the daemon's own that the search by the id finds", func(t *testing.T) {
		host := &paneUserSessions{carry: writesTheCopy(t)}
		p := newPaneUserRuntime(t, host, nil)
		p.searchesItsOwnDirectories(t)
		linkedKey(t, p, name)

		refusedWithNoCarry(t, p, p.resume(t, "", resumeSessionID))
	})

	t.Run("a file under the pane's own HOME that is not there, whose id this daemon's own sessions hold", func(t *testing.T) {
		// A claim whose recorded file stands under the pane's own data recorded it under the
		// pane user, so the search for it is that user's own and reads that user's directories
		// alone — whatever file of the same session this daemon's own directories hold. Nothing
		// is carried, and the claim starts a fresh agent.
		host := &paneUserSessions{carry: writesTheCopy(t)}
		p := newPaneUserRuntime(t, host, nil)
		p.searchesItsOwnDirectories(t)
		for _, daemons := range p.theDaemonsOwnSessions() {
			writeSession(t, filepath.Join(daemons, resumeFolder, name), written)
		}
		recorded := filepath.Join(p.paneSessions(), resumeFolder, name)

		refusedWithNoCarry(t, p, p.resumeRecorded(t, recorded, resumeSessionID))
	})

	t.Run("a recorded file of this daemon's that is gone, whose session its own directories still hold", func(t *testing.T) {
		// A claim recorded before the pane user whose recorded file is missing starts a fresh
		// agent: the carry opens nothing, and the daemon searches none of its own directories
		// by that claim's id, so the other file of the same session standing there is neither
		// found nor carried.
		host := &paneUserSessions{carry: writesTheCopy(t)}
		p := newPaneUserRuntime(t, host, nil)
		p.searchesItsOwnDirectories(t)
		for _, daemons := range p.theDaemonsOwnSessions() {
			writeSession(t, filepath.Join(daemons, resumeFolder, "2026-11-20T09-30-00-000Z_"+resumeSessionID+".jsonl"), written)
		}
		recorded := filepath.Join(p.daemonSessions(), resumeFolder, name)

		refusedWithNoCarry(t, p, p.resumeRecorded(t, recorded, resumeSessionID))
	})

	// paneDataWay is one way the directories this daemon reads as its own panes' could name a
	// directory of the pane user's own: options, over the runtime's options, and built, on the
	// runtime once built, put the pane's own Oh My Pi sessions directory (sessions) where a
	// daemon that read its pane variables, or kept a directory the pane writes, would read it
	// as one of its own. data is a data directory of the pane user's own.
	type paneDataWay struct {
		what     string
		options  func(o *Options, account paneuser.Account, data string)
		built    func(p *paneUserRuntime)
		sessions func(p *paneUserRuntime, data string) string
	}
	xdgInPaneEnv := paneDataWay{
		what: "pane_env names XDG_DATA_HOME, the pane user's own data directory",
		options: func(o *Options, _ paneuser.Account, data string) {
			o.PaneEnv = map[string]string{"XDG_DATA_HOME": data}
		},
		sessions: func(_ *paneUserRuntime, data string) string { return filepath.Join(data, "omp", "sessions") },
	}
	homeInPaneEnv := paneDataWay{
		// The boot refuses HOME as a pane variable under a pane user (theRuntimeSets), so the row
		// sets it on the built runtime: the daemon's own directories read no pane variable at
		// all, whichever the boot lets through.
		what:     "pane_env names HOME, the pane user's home",
		built:    func(p *paneUserRuntime) { p.operatorEnv = map[string]string{"HOME": p.account.Home} },
		sessions: func(p *paneUserRuntime, _ string) string { return p.paneSessions() },
	}
	ways := []paneDataWay{xdgInPaneEnv, homeInPaneEnv, {
		what: "the daemon's own HOME is the pane user's home",
		options: func(o *Options, account paneuser.Account, _ string) {
			o.Environ = append(slices.DeleteFunc(slices.Clone(o.Environ), func(entry string) bool { return strings.HasPrefix(entry, "HOME=") }), "HOME="+account.Home)
		},
		sessions: func(p *paneUserRuntime, _ string) string { return p.paneSessions() },
	}, {
		what: "the daemon's own XDG_DATA_HOME is the one pane_env gives the pane",
		options: func(o *Options, _ paneuser.Account, data string) {
			o.Environ = append(o.Environ, "XDG_DATA_HOME="+data)
			o.PaneEnv = map[string]string{"XDG_DATA_HOME": data}
		},
		sessions: func(_ *paneUserRuntime, data string) string { return filepath.Join(data, "omp", "sessions") },
	}}
	// paneDataRuntime is a pane-user runtime configured the way way says, over data.
	paneDataRuntime := func(t *testing.T, way paneDataWay, host *paneUserSessions, log *slog.Logger, data string) *paneUserRuntime {
		t.Helper()
		p := newPaneUserRuntimeWith(t, host, log, func(o *Options, account paneuser.Account) {
			if way.options != nil {
				way.options(o, account, data)
			}
		})
		if way.built != nil {
			way.built(p)
		}
		return p
	}

	t.Run("a sessions directory of the pane user's own", func(t *testing.T) {
		for _, way := range ways {
			for _, tc := range []struct {
				what string
				// held is whether the pane's sessions directory holds the session, and shut
				// whether the pane made it unreadable to the daemon.
				held, shut bool
			}{
				{what: "holding the session", held: true},
				{what: "holding the session, unreadable to the daemon", held: true, shut: true},
				{what: "holding no file of the session, unreadable to the daemon", shut: true},
			} {
				t.Run(way.what+", "+tc.what, func(t *testing.T) {
					host := &paneUserSessions{carry: writesTheCopy(t)}
					data := t.TempDir()
					p := paneDataRuntime(t, way, host, nil, data)
					sessions := way.sessions(p, data)
					theirs := filepath.Join(sessions, resumeFolder, name)
					if tc.held {
						writeSession(t, theirs, written)
					} else if err := os.MkdirAll(sessions, 0o700); err != nil {
						t.Fatal(err)
					}
					if tc.shut {
						p.shutToTheDaemon(t, sessions)
					}

					err := p.resume(t, "", resumeSessionID)

					if !slices.Equal(host.ops, []string{paneuser.OpFindSession}) {
						t.Errorf("the launch sent the ops %q and carried %+v, want the pane user's search alone: %s is that user's own", host.ops, host.carries, sessions)
					}
					if !tc.held {
						if !errors.Is(err, runtime.ErrSessionFileMissing) {
							t.Errorf("Resume of session %s, which no directory holds = %v, want runtime.ErrSessionFileMissing", resumeSessionID, err)
						}
						if opened(p.argvs) {
							t.Error("a resume of a session found nowhere opened a pane")
						}
						return
					}
					if err != nil {
						t.Fatalf("Resume of session %s, which the pane's own %s holds = %v; want it resumed from %s", resumeSessionID, sessions, err, theirs)
					}
					if command := openedCommand(p.fakeServerRuntime); !strings.Contains(command, "--resume="+theirs) {
						t.Errorf("the pane's command = %q, want it to resume %s", command, theirs)
					}
				})
			}
		}
	})

	t.Run("this daemon's own user's sessions directory, whatever pane_env names", func(t *testing.T) {
		for _, way := range []paneDataWay{xdgInPaneEnv, homeInPaneEnv} {
			for _, by := range []string{"file", "id"} {
				t.Run(way.what+", recorded by its "+by, func(t *testing.T) {
					var logs strings.Builder
					host := &paneUserSessions{carry: writesTheCopy(t)}
					data := t.TempDir()
					p := paneDataRuntime(t, way, host, warningLog(&logs), data)
					// The data root under `<state_dir>/home/.local/share` holds a profile, as it
					// does where this daemon's panes kept their sessions there while the runtime
					// set XDG_DATA_HOME itself, and so does the pane's data home: each sessions
					// directory is its own, and none stands in for another.
					for _, root := range []string{filepath.Join(p.stateDir, "home", ".local", "share", "omp"), filepath.Join(data, "omp")} {
						if err := os.MkdirAll(root, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					p.searchesItsOwnDirectories(t)
					mine := filepath.Join(p.daemonSessions(), resumeFolder, name)
					writeSession(t, mine, written)

					var err error
					if by == "file" {
						err = p.resumeRecorded(t, mine, resumeSessionID)
					} else {
						err = p.resume(t, "", resumeSessionID)
					}

					if err != nil {
						t.Fatalf("Resume of the session %s, which this daemon's own panes kept = %v; want it carried and resumed", mine, err)
					}
					carriedInto(t, p, &logs, mine, way.sessions(p, data))
				})
			}
		}
	})
}

// symlinkedFolder writes the session file name in a directory of its own and puts a symlink to
// that directory in this daemon's own sessions directory, where a folder of it would stand, and
// answers the path of the session through the symlink. The pane user writes neither directory,
// so no link of its own can stand there; one that did would have every check of the recorded
// path's folder pass and the file read be whatever the link names.
func symlinkedFolder(t *testing.T, p *paneUserRuntime, name string) string {
	t.Helper()
	elsewhere := t.TempDir()
	writeSession(t, filepath.Join(elsewhere, name), time.Date(2026, 11, 19, 22, 12, 27, 0, time.UTC))
	if err := os.MkdirAll(p.daemonSessions(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(p.daemonSessions(), resumeFolder)); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(p.daemonSessions(), resumeFolder, name)
}

// linkedKey writes a file of the daemon's own, its legion.yaml under its home, gives it a second
// name in this daemon's own sessions directory, where the file of the claim's session would
// stand, and answers that name. Every check of a carry but its count of links passes that name:
// it is a regular file the daemon owns, reached through no symlink, one folder below a directory
// of the daemon's own panes and named for the session.
func linkedKey(t *testing.T, p *paneUserRuntime, name string) string {
	t.Helper()
	key := filepath.Join(p.stateDir, "daemon-home", ".config", "legion", "legion.yaml")
	writeSession(t, key, time.Date(2026, 11, 19, 22, 12, 27, 0, time.UTC))
	linked := filepath.Join(p.daemonSessions(), resumeFolder, name)
	if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(key, linked); err != nil {
		t.Fatal(err)
	}
	return linked
}
