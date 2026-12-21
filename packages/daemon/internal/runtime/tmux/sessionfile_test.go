package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// writeSession writes a session file at path, its parents made, last modified at.
func writeSession(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// podSession is a session file as a pod records it: under the worker image's home and profile
// (HOME=/home/legion, OMP_PROFILE=legion), in the folder named for the pod's working directory.
const podSession = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-acme-widgets-legion-43--/2026-10-20T10-00-00-000Z_ses-abc.jsonl"

// A resume continues the recorded session where it is: the recorded path itself when it is there,
// else the same session in another working directory's folder of the same sessions directory — a
// session recorded in a pod keeps the folder named for the pod's working directory when it is
// carried onto the host — found by the recorded file name, or, for Oh My Pi's
// `<timestamp>_<session id>.jsonl`, by the session id under any timestamp. Of several, the one
// written last; a directory of the right name is no session.
func TestSessionFileOfFindsTheRecordedSessionWhereItWasCarried(t *testing.T) {
	t.Parallel()
	sessions := filepath.Join(t.TempDir(), "sessions")
	recorded := filepath.Join(sessions, "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	old := time.Now().Add(-time.Hour)

	t.Run("at its recorded path", func(t *testing.T) {
		here := filepath.Join(t.TempDir(), "--work--", "2026-10-20T10-00-00-000Z_ses-here.jsonl")
		writeSession(t, here, old)
		if got, _, _, err := sessionFileOf(here, false, nil); err != nil || got != here {
			t.Fatalf("sessionFileOf = %q, %v; want the recorded %s", got, err, here)
		}
	})

	carried := filepath.Join(sessions, "--pod-work--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	writeSession(t, carried, old)
	if got, _, _, err := sessionFileOf(recorded, false, nil); err != nil || got != carried {
		t.Fatalf("sessionFileOf with the session in another folder = %q, %v; want %s", got, err, carried)
	}

	renamed := filepath.Join(sessions, "--state-work--", "2026-10-21T09-00-00-000Z_ses-abc.jsonl")
	writeSession(t, renamed, time.Now())
	if got, _, _, err := sessionFileOf(recorded, false, nil); err != nil || got != renamed {
		t.Fatalf("sessionFileOf with two copies = %q, %v; want the one written last, %s", got, err, renamed)
	}

	if err := os.MkdirAll(filepath.Join(sessions, "--newer--", "2026-10-22T00-00-00-000Z_ses-abc.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(sessions, "--pod-work--", "2026-10-20T10-00-00-000Z_ses-abcd.jsonl")
	writeSession(t, other, time.Now().Add(time.Hour))
	if got, _, _, err := sessionFileOf(recorded, false, nil); err != nil || got != renamed {
		t.Fatalf("sessionFileOf beside a directory of the name and another session's file = %q, %v; want %s", got, err, renamed)
	}
}

// A session a pod recorded names the image's home, which is not this host's: once its recorded
// sessions directory holds nothing, the pane's own sessions directory is searched, by the recorded
// file name in the pod's folder or another, and by the session id under any timestamp.
func TestSessionFileOfFindsAPodsSessionInThePanesSessionsDirectory(t *testing.T) {
	t.Parallel()
	for name, carried := range map[string]string{
		"in the pod's folder, by its name":       filepath.Join("--legion-workspaces-acme-widgets-legion-43--", filepath.Base(podSession)),
		"in the pane's folder, by its name":      filepath.Join("--state-workspaces-acme-widgets-legion-43--", filepath.Base(podSession)),
		"under another timestamp, by session id": filepath.Join("--state-workspaces-acme-widgets-legion-43--", "2026-10-21T09-00-00-000Z_ses-abc.jsonl"),
	} {
		t.Run(name, func(t *testing.T) {
			pane := filepath.Join(t.TempDir(), "home", ".omp", "agent", "sessions")
			writeSession(t, filepath.Join(pane, carried), time.Now())
			got, searched, _, err := sessionFileOf(podSession, false, paneDirs(pane))
			if err != nil || got != filepath.Join(pane, carried) {
				t.Fatalf("sessionFileOf = %q, %v; want %s", got, err, filepath.Join(pane, carried))
			}
			if want := []string{filepath.Dir(filepath.Dir(podSession)), pane}; !slices.Equal(searchedPaths(searched), want) {
				t.Errorf("searched %v, want %v", searchedPaths(searched), want)
			}
		})
	}
}

// The recorded path's own sessions directory comes first: a copy there wins over a newer one in the
// pane's sessions directory, and the pane's is searched only when the first holds none.
func TestSessionFileOfSearchesTheRecordedSessionsDirectoryBeforeThePanes(t *testing.T) {
	t.Parallel()
	sessions := filepath.Join(t.TempDir(), "sessions")
	recorded := filepath.Join(sessions, "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	pane := filepath.Join(t.TempDir(), "pane-sessions")
	first := filepath.Join(sessions, "--pod-work--", filepath.Base(recorded))
	writeSession(t, first, time.Now().Add(-time.Hour))
	writeSession(t, filepath.Join(pane, "--pane-work--", filepath.Base(recorded)), time.Now())
	if got, _, _, err := sessionFileOf(recorded, false, paneDirs(pane)); err != nil || got != first {
		t.Fatalf("sessionFileOf = %q, %v; want %s, in the recorded path's sessions directory", got, err, first)
	}
}

// A Claude Code session, `<session id>.jsonl`, holds no `_`: it is found by its name alone, in the
// recorded projects directory or the pane's own.
func TestSessionFileOfFindsAClaudeSessionByItsName(t *testing.T) {
	t.Parallel()
	projects := filepath.Join(t.TempDir(), "projects")
	recorded := filepath.Join(projects, "-legion-workspace", "5f0c2a.jsonl")
	carried := filepath.Join(projects, "-pod-work", "5f0c2a.jsonl")
	writeSession(t, carried, time.Now())
	if got, _, _, err := sessionFileOf(recorded, false, nil); err != nil || got != carried {
		t.Fatalf("sessionFileOf = %q, %v; want %s", got, err, carried)
	}
	pane := filepath.Join(t.TempDir(), "claude", "projects")
	elsewhere := filepath.Join(pane, "-state-work", "7a1b3c.jsonl")
	writeSession(t, elsewhere, time.Now())
	if got, _, _, err := sessionFileOf(filepath.Join("/elsewhere/projects/-pod-work", "7a1b3c.jsonl"), false, paneDirs(pane)); err != nil || got != elsewhere {
		t.Fatalf("sessionFileOf in the pane's projects directory = %q, %v; want %s", got, err, elsewhere)
	}
}

// A session found nowhere is no file and no error, with every sessions directory searched, each
// once; the pane's sessions directory here does not exist, and holds none.
func TestSessionFileOfFindingNothingNamesEverySessionsDirectorySearched(t *testing.T) {
	t.Parallel()
	sessions := filepath.Join(t.TempDir(), "sessions")
	recorded := filepath.Join(sessions, "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	writeSession(t, filepath.Join(sessions, "--pod-work--", "2026-10-20T10-00-00-000Z_ses-xyz.jsonl"), time.Now())
	pane := filepath.Join(t.TempDir(), "pane-sessions")
	got, searched, _, err := sessionFileOf(recorded, false, paneDirs(pane))
	if err != nil || got != "" || !slices.Equal(searchedPaths(searched), []string{sessions, pane}) {
		t.Fatalf("sessionFileOf = %q, %v, %v; want nothing found in %s and %s", got, searchedPaths(searched), err, sessions, pane)
	}
	if want := "of " + sessions + " or of the pane's sessions directory " + pane; searchedIn(searched) != want {
		t.Errorf("searchedIn = %q, want %q", searchedIn(searched), want)
	}
	if _, searched, _, _ := sessionFileOf(recorded, false, paneDirs(sessions)); !slices.Equal(searchedPaths(searched), []string{sessions}) || searchedIn(searched) != "of "+sessions {
		t.Errorf("the recorded sessions directory as the pane's is searched %v, want once", searchedPaths(searched))
	}
}

// Every directory and name is matched as written: a pane sessions directory whose name holds
// glob characters is searched as it is, and finds the session, a sibling directory that name would
// match as a pattern is not searched, and a recorded name whose session id holds `*`, or a Claude
// Code name `*.jsonl`, matches no other session's file.
func TestSessionFileOfMatchesTheSessionsDirectoryAndTheNameAsWritten(t *testing.T) {
	t.Parallel()
	sessions := filepath.Join(t.TempDir(), "sessions")
	recorded := filepath.Join(sessions, "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	writeSession(t, filepath.Join(sessions, "--pod-work--", "2026-10-20T10-00-00-000Z_ses-xyz.jsonl"), time.Now())
	pane := filepath.Join(t.TempDir(), "pane-sessions")

	starred := filepath.Join(t.TempDir(), "pane*[sessions")
	inStarred := filepath.Join(starred, "--pane-work--", filepath.Base(recorded))
	writeSession(t, inStarred, time.Now())
	if got, _, _, err := sessionFileOf(recorded, false, paneDirs(starred)); err != nil || got != inStarred {
		t.Fatalf("sessionFileOf in the pane sessions directory %s = %q, %v; want %s", starred, got, err, inStarred)
	}
	beside := t.TempDir()
	patterned := filepath.Join(beside, "pane*sessions")
	writeSession(t, filepath.Join(beside, "paneXsessions", "--pane-work--", filepath.Base(recorded)), time.Now())
	if got, searched, _, err := sessionFileOf(recorded, false, paneDirs(patterned)); err != nil || got != "" || !slices.Equal(searchedPaths(searched), []string{sessions, patterned}) {
		t.Fatalf("sessionFileOf in the pane sessions directory %s, beside paneXsessions, which holds the session = %q, %v, %v; want nothing found in %s and %s",
			patterned, got, searchedPaths(searched), err, sessions, patterned)
	}

	writeSession(t, filepath.Join(pane, "--pane-work--", "2026-10-20T10-00-00-000Z_ses-xyz.jsonl"), time.Now())
	writeSession(t, filepath.Join(pane, "--pane-work--", "ses-xyz.jsonl"), time.Now())
	for _, name := range []string{"2026-10-20T10-00-00-000Z_ses*.jsonl", "*.jsonl"} {
		if got, _, _, err := sessionFileOf(filepath.Join(sessions, "--legion-workspace--", name), false, paneDirs(pane)); err != nil || got != "" {
			t.Errorf("sessionFileOf of the recorded name %s, beside the files of session ses-xyz = %q, %v; want nothing", name, got, err)
		}
	}
}

// A searched sessions directory that cannot be read may hold the session: the search that cannot
// read it is a failure to look, an error and no file, never the session found nowhere, which the
// claim's machine would answer by forgetting the session.
func TestSessionFileOfThatCannotReadASessionsDirectoryIsAnError(t *testing.T) {
	t.Parallel()
	recorded := filepath.Join(t.TempDir(), "sessions", "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	pane := filepath.Join(t.TempDir(), "pane-sessions")
	writeSession(t, filepath.Join(pane, "--pane-work--", filepath.Base(recorded)), time.Now())
	unreadable(t, pane)
	if got, _, _, err := sessionFileOf(recorded, false, paneDirs(pane)); err == nil || got != "" {
		t.Fatalf("sessionFileOf with the pane's sessions directory unreadable = %q, %v; want no file and an error", got, err)
	}
}

// A folder of a sessions directory that cannot be read, and a matching file that cannot be checked
// — in a folder that can be listed but not entered — are skipped, and the skipped list names each:
// the search runs as the user Oh My Pi runs as, so what that user cannot read holds no session Oh
// My Pi could resume. With the session in another, readable folder, it is found; with the session
// nowhere else, the search answers no file and no error, the session found nowhere, which the
// claim's machine meets with a fresh agent charged nothing. A recorded file gone from directly
// under a temporary directory, as the real tmux rig's under /tmp, sends the search to the folders
// of that directory's parent, and one of them, as /tmp/snap-private-tmp, may be another user's. An
// entry of the sessions directory that is no folder holds no session: a file, one it may not read
// among them, is skipped by its type and never opened, and a symlink to a file or to nothing is
// skipped because it reads as no folder (not a directory, or not there). Neither is a failure to
// read, so the list names none of them. The recorded path itself goes the same way where this
// user may not even stat it: it is skipped, named in the list, and the search goes on.
func TestSessionFileOfSkipsAFolderOrFileItCannotRead(t *testing.T) {
	t.Parallel()
	recorded := filepath.Join(t.TempDir(), "sessions", "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	for name, shut := range map[string]func(t *testing.T, folder string) (unread string){
		"a folder it cannot read": func(t *testing.T, folder string) string {
			unreadable(t, folder)
			return folder
		},
		"a matching file in a folder it can list but not enter": func(t *testing.T, folder string) string {
			if err := os.Chmod(folder, 0o400); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(folder, 0o700); err != nil {
					t.Error(err)
				}
			})
			return filepath.Join(folder, filepath.Base(recorded))
		},
	} {
		for where, elsewhere := range map[string]bool{"the session in another folder": true, "the session nowhere else": false} {
			t.Run(name+", "+where, func(t *testing.T) {
				pane := filepath.Join(t.TempDir(), "pane-sessions")
				folder := filepath.Join(pane, "--pane-work--")
				writeSession(t, filepath.Join(folder, filepath.Base(recorded)), time.Now())
				want := ""
				if elsewhere {
					want = filepath.Join(pane, "--pod-work--", filepath.Base(recorded))
					writeSession(t, want, time.Now().Add(-time.Hour))
				}
				unread := shut(t, folder)
				got, _, skipped, err := sessionFileOf(recorded, false, paneDirs(pane))
				if err != nil || got != want {
					t.Fatalf("sessionFileOf beside %s = %q, %v; want %q and no error", unread, got, err, want)
				}
				if !slices.Equal(skipped, []string{denied(unread)}) {
					t.Errorf("skipped %q, want %q", skipped, []string{denied(unread)})
				}
			})
		}
	}

	t.Run("a recorded file gone from a temporary directory, beside a folder it cannot read", func(t *testing.T) {
		tmp := t.TempDir()
		recorded := filepath.Join(tmp, "lg1234567", "no-such-session.jsonl")
		private := filepath.Join(tmp, "snap-private-tmp")
		for _, dir := range []string{filepath.Dir(recorded), private} {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		unreadable(t, private)
		got, searched, skipped, err := sessionFileOf(recorded, false, nil)
		if err != nil || got != "" || !slices.Equal(searchedPaths(searched), []string{tmp}) {
			t.Fatalf("sessionFileOf of %s = %q, %v, %v; want nothing found in %s and no error", recorded, got, searchedPaths(searched), err, tmp)
		}
		if !slices.Equal(skipped, []string{denied(private)}) {
			t.Errorf("skipped %q, want %q", skipped, []string{denied(private)})
		}
	})

	t.Run("an entry that is no folder", func(t *testing.T) {
		pane := filepath.Join(t.TempDir(), "pane-sessions")
		carried := filepath.Join(pane, "--pane-work--", filepath.Base(recorded))
		writeSession(t, carried, time.Now())
		file := filepath.Join(pane, "--a-file--")
		writeSession(t, file, time.Now())
		if err := os.Symlink(file, filepath.Join(pane, "--a-link-to-a-file--")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(pane, "gone"), filepath.Join(pane, "--a-link-to-nothing--")); err != nil {
			t.Fatal(err)
		}
		if got, _, skipped, err := sessionFileOf(recorded, false, paneDirs(pane)); err != nil || got != carried || len(skipped) != 0 {
			t.Fatalf("sessionFileOf beside a file, a symlink to it and one to nothing = %q, skipped %q, %v; want %s, nothing skipped", got, skipped, err, carried)
		}
	})

	t.Run("a file it may not read among the folders", func(t *testing.T) {
		pane := filepath.Join(t.TempDir(), "pane-sessions")
		carried := filepath.Join(pane, "--pane-work--", filepath.Base(recorded))
		writeSession(t, carried, time.Now())
		stray := filepath.Join(pane, "--a-stray-file--")
		writeSession(t, stray, time.Now())
		unreadable(t, stray)
		if got, _, skipped, err := sessionFileOf(recorded, false, paneDirs(pane)); err != nil || got != carried || len(skipped) != 0 {
			t.Fatalf("sessionFileOf beside a file it may not read = %q, skipped %q, %v; want %s, nothing skipped", got, skipped, err, carried)
		}
	})

	t.Run("the recorded path itself, in a folder it may not enter", func(t *testing.T) {
		// A recorded path this user may not even stat holds no session this user's Oh My Pi
		// could resume, so it is skipped as a folder it cannot read is and the search goes on
		// through the folders: a file neither the daemon nor the pane user reads would
		// otherwise fail every launch of the claim.
		shut := filepath.Join(t.TempDir(), "sessions", "--legion-workspace--")
		if err := os.MkdirAll(shut, 0o700); err != nil {
			t.Fatal(err)
		}
		gone := filepath.Join(shut, filepath.Base(recorded))
		pane := filepath.Join(t.TempDir(), "pane-sessions")
		carried := filepath.Join(pane, "--pane-work--", filepath.Base(recorded))
		writeSession(t, carried, time.Now())
		if err := os.Chmod(shut, 0o400); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(shut, 0o700); err != nil {
				t.Error(err)
			}
		})

		got, _, skipped, err := sessionFileOf(gone, false, paneDirs(pane))

		if err != nil || got != carried {
			t.Fatalf("sessionFileOf of the recorded %s, which it may not stat = %q, %v; want %s and no error", gone, got, err, carried)
		}
		if !slices.Equal(skipped, []string{denied(gone)}) {
			t.Errorf("skipped %q, want %q", skipped, []string{denied(gone)})
		}
	})
}

// denied is how a search's skipped list names path, a folder it may not read or a file it may not
// check: permission denied.
func denied(path string) string {
	return path + ": " + syscall.EACCES.Error()
}

// unreadable takes every permission off path, a directory or a file, until the test's cleanup
// gives them back, so the test's temporary directory can still be removed. A test that runs as
// root opens path all the same, and so would prove nothing: it fails rather than pass on that.
func unreadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0o700); err != nil {
			t.Error(err)
		}
	})
	if f, err := os.Open(path); err == nil {
		f.Close()
		t.Fatalf("%s opens at mode 000, so this row would prove nothing (is the test running as root?)", path)
	}
}

// Under a pane user a resume resolves every sessions directory it reads before it reads any of
// them (resumeDirsOf), since the carry, which runs before that user's search, reads them: so a
// sessions directory it cannot resolve fails the resume, whether the claim recorded a file that
// is there or the session's id alone, and no carry and no search reach that user's helper. With
// no pane user it fails a resume by the id alone, whose search reads every directory; a recorded
// file that is there resumes with none resolved
// (TestAResumeWithNoPaneUserOfARecordedFileThatIsThereNeedsNoSessionsDirectory). Each failure
// names why and wraps no runtime.ErrSessionFileMissing, since what that directory holds is not
// known, and no pane opens.
func TestAResumeWhoseSessionsDirectoryCannotBeResolvedIsNoMissingSession(t *testing.T) {
	t.Parallel()
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	unresolved := func(o *Options) {
		o.Launchers = map[runtime.Backend]Launcher{runtime.BackendOmp: unresolvedSessions{NewOmpLauncher(nil, "omp")}}
	}
	refused := func(t *testing.T, f *fakeServerRuntime, err error) {
		t.Helper()
		if err == nil || errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), errNoHome.Error()) {
			t.Errorf("Resume whose sessions directory cannot be resolved = %v; want its error, %q, and no runtime.ErrSessionFileMissing", err, errNoHome)
		}
		if opened(f.argvs) {
			t.Error("a resume whose sessions directory cannot be resolved opened a pane")
		}
	}

	for by, resume := range map[string]func(t *testing.T, p *paneUserRuntime) error{
		"a recorded file that is there": func(t *testing.T, p *paneUserRuntime) error {
			file := filepath.Join(p.paneSessions(), resumeFolder, name)
			writeSession(t, file, time.Now())
			return p.resumeRecorded(t, file, resumeSessionID)
		},
		"its id alone": func(t *testing.T, p *paneUserRuntime) error { return p.resume(t, "", resumeSessionID) },
	} {
		t.Run("under a pane user, "+by, func(t *testing.T) {
			host := &paneUserSessions{}
			p := newPaneUserRuntimeWith(t, host, nil, func(o *Options, _ paneuser.Account) { unresolved(o) })

			refused(t, p.fakeServerRuntime, resume(t, p))

			if len(host.ops) != 0 {
				t.Errorf("the launch sent the pane user's helper the ops %q, want none: the directories are resolved before the carry and the search", host.ops)
			}
		})
	}

	t.Run("with no pane user, its id alone", func(t *testing.T) {
		f := newFakeServerRuntimeWith(t, staticCredential, nil, unresolved)
		spec := f.spec(t, claim.RoleTester)
		spec.ResumeSession = resumeSessionID

		_, err := f.Resume(context.Background(), nil, spec)

		refused(t, f, err)
	})
}

// errNoHome is why unresolvedSessions resolves no sessions directory.
var errNoHome = errors.New("no home to resolve under")

// unresolvedSessions is an Oh My Pi launch whose sessions directory cannot be resolved.
type unresolvedSessions struct{ Launcher }

func (unresolvedSessions) SessionsDir(runtime.SpawnSpec, Host, map[string]string, string) (string, error) {
	return "", errNoHome
}

// The directories a pane keeps its own data in, which a registration of its claim may name its
// session file under (PaneDataDirs, supervise's checkSessionNames) and which tell the launch a
// file recorded before the deployment named a pane user from one of the pane's own (launch): the
// pane user's home, the XDG_DATA_HOME the pane is given where the operator sets one, and, for a
// Claude Code claim, that claim's own Claude Code directory. A deployment that names no pane
// user names none of them, and nothing is refused by where a file stands.
func TestThePanesOwnDataDirectories(t *testing.T) {
	t.Parallel()
	const claude = runtime.Backend("claude")
	implementer, tester := claim.Token("legion-legion-LEGION-209-implementer"), claim.Token("legion-legion-LEGION-209-tester")

	t.Run("under a pane user", func(t *testing.T) {
		host := &paneUserSessions{}
		p := newPaneUserRuntime(t, host, nil)
		if dirs := p.PaneDataDirs(implementer, runtime.BackendOmp); !slices.Equal(dirs, []string{p.account.Home}) {
			t.Errorf("an Oh My Pi claim's data directories = %q, want the pane user's home %s alone", dirs, p.account.Home)
		}
		want := []string{p.account.Home, ClaudeConfigDir(p.stateDir, implementer)}
		if dirs := p.PaneDataDirs(implementer, claude); !slices.Equal(dirs, want) {
			t.Errorf("a Claude Code claim's data directories = %q, want %q", dirs, want)
		}
		if dirs := p.PaneDataDirs(implementer, claude); slices.Contains(dirs, ClaudeConfigDir(p.stateDir, tester)) {
			t.Errorf("%s's data directories = %q, want none of %s's", implementer, dirs, tester)
		}
	})

	t.Run("with the XDG data home the operator gives the pane", func(t *testing.T) {
		data := filepath.Join(t.TempDir(), "pane-data")
		account := thisAccount(t)
		account.Home = t.TempDir()
		f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.PaneUser, o.PaneEnv = paneUserOf(t, account, &recordingSwitch{}, ""), map[string]string{"XDG_DATA_HOME": data}
		})
		if dirs := f.PaneDataDirs(implementer, runtime.BackendOmp); !slices.Equal(dirs, []string{account.Home, data}) {
			t.Errorf("the pane's data directories = %q, want %s and %s", dirs, account.Home, data)
		}
	})

	t.Run("with no pane user", func(t *testing.T) {
		f := newFakeServerRuntime(t, staticCredential, nil)
		if dirs := f.PaneDataDirs(implementer, runtime.BackendOmp); dirs != nil {
			t.Errorf("the data directories of a deployment whose panes run as the daemon's own user = %q, want none", dirs)
		}
	})
}

// paneDirs is the one sessions directory a launch searches where the pane's own is the only one
// (resumeDirs.searched): the daemons whose panes never kept sessions anywhere else search it
// alone.
func paneDirs(dir string) []paneuser.SearchedDir {
	return []paneuser.SearchedDir{{Dir: dir, What: thePanesOwnSessions}}
}

// searchedPaths is the path of each sessions directory a search looked in, in the order searched.
func searchedPaths(searched []paneuser.SearchedDir) []string {
	paths := make([]string, len(searched))
	for i, dir := range searched {
		paths[i] = dir.Dir
	}
	return paths
}
