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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const claudeMessage = `{"type":"user","message":{"role":"user","content":"Say done."}}` + "\n"

func writeSession(t *testing.T, path string, at time.Time) {
	t.Helper()
	writeTranscript(t, path, "{}\n", at)
}

func writeTranscript(t *testing.T, path, lines string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

const podSession = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-acme-widgets-legion-43--/2026-10-20T10-00-00-000Z_ses-abc.jsonl"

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

func denied(path string) string {
	return path + ": " + syscall.EACCES.Error()
}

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

func TestAResumeWhoseSessionsDirectoryCannotBeResolvedIsNoMissingSession(t *testing.T) {
	t.Parallel()
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	unresolved := func(o *Options) {
		o.Launchers = map[runtime.Backend]Launcher{runtime.BackendOmp: unresolvedSessions{NewOmpLauncher(nil, "omp", "omp")}}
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

var errNoHome = errors.New("no home to resolve under")

type unresolvedSessions struct{ Launcher }

func (u unresolvedSessions) agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error) {
	return u.Launcher.(agentRunner).agentRun(spec, host, run)
}

func (unresolvedSessions) SessionsDir(runtime.SpawnSpec, Host, map[string]string, string) (string, error) {
	return "", errNoHome
}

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

	t.Run("Codex outside the pane user's home", func(t *testing.T) {
		state, home := t.TempDir(), t.TempDir()
		alias := filepath.Join(t.TempDir(), "state-link")
		if err := os.Symlink(state, alias); err != nil {
			t.Fatal(err)
		}
		r := Runtime{
			stateDir: alias,
			pane:     &paneuser.Deployment{},
			paneEnv:  map[string]string{"HOME": home, "XDG_DATA_HOME": filepath.Join(home, "data")},
		}
		dirs := r.PaneDataDirs(implementer, runtime.BackendCodex)
		want := filepath.Join(state, "codex", string(implementer))
		if !slices.Equal(dirs, []string{want}) {
			t.Fatalf("Codex data directories = %q, want the canonical claim root %q alone", dirs, want)
		}
		if !runtime.UnderPaneData(filepath.Join(want, "1", "sessions", "rollout.jsonl"), dirs) {
			t.Fatal("registration would refuse the Codex transcript under its own claim")
		}
		for _, foreign := range []string{filepath.Join(state, "codex", string(tester), "rollout.jsonl"), filepath.Join(home, "rollout.jsonl")} {
			if runtime.UnderPaneData(foreign, dirs) {
				t.Errorf("registration would accept a Codex transcript outside its claim: %s", foreign)
			}
		}
	})

	t.Run("with no pane user", func(t *testing.T) {
		f := newFakeServerRuntime(t, staticCredential, nil)
		if dirs := f.PaneDataDirs(implementer, runtime.BackendOmp); dirs != nil {
			t.Errorf("the data directories of a deployment whose panes run as the daemon's own user = %q, want none", dirs)
		}
	})
}

func paneDirs(dir string) []paneuser.SearchedDir {
	return []paneuser.SearchedDir{{Dir: dir, What: thePanesOwnSessions}}
}

func searchedPaths(searched []paneuser.SearchedDir) []string {
	paths := make([]string, len(searched))
	for i, dir := range searched {
		paths[i] = dir.Dir
	}
	return paths
}
