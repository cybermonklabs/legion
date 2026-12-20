package tmux

// A claim can record the session its agent registered and no file of it (dispatch://INFRA-4108).
// Under tmux its launch resumes the session by its id, from the file the daemon's own host finds
// for it in the pane's sessions directory; a fresh agent names no session, and no pane resolves an
// id on its own.

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// resumeSessionID is the id of the session a pod's PI_SESSION_FILE named, captured in the
// planner's pod on 2026-11-19, and resumeFolder the folder Oh My Pi kept it in, named for that
// pod's working directory.
const (
	resumeSessionID = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	resumeFolder    = "--legion-workspaces-cybermonklabs-legion-infra-4108--"
)

// homed is a fake server runtime whose panes' HOME is under its state directory, so the pane's Oh
// My Pi sessions directory (Launcher.SessionsDir) is paneSessions(f).
func homed(t *testing.T) *fakeServerRuntime {
	t.Helper()
	return homedLogging(t, nil)
}

// homedLogging is homed with the runtime logging to log.
func homedLogging(t *testing.T, log *slog.Logger) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, staticCredential, log, func(o *Options) {
		o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
	})
}

// openedCommand is the command of the pane the fake server opened, "" for none.
func openedCommand(f *fakeServerRuntime) string {
	for _, argv := range f.argvs {
		if verb(argv) == "new-window" {
			return argv[len(argv)-1]
		}
	}
	return ""
}

// A claim that records its session and no file of it is resumed from a folder of the pane's own
// sessions directory (Launcher.SessionsDir), where Oh My Pi keeps the sessions of every working
// directory: the newest regular file `*_<id>.jsonl` one folder down, which the pane's command
// resumes as it resumes a recorded file, logged as the file found by its id. A directory of that
// name, a session whose id shares the first 30 characters, a subagent's file and a file two
// folders down are none of it. With no such file the Resume answers runtime.ErrSessionFileMissing,
// naming the id and the directory, and opens no pane.
func TestAResumeOfASessionNamedByItsIDAloneFindsItsFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	written := time.Date(2026, 11, 19, 22, 12, 27, 829_000_000, time.UTC)
	byID := func(t *testing.T, f *fakeServerRuntime) runtime.SpawnSpec {
		t.Helper()
		spec := f.spec(t, claim.RoleTester)
		spec.ResumeSession = resumeSessionID
		return spec
	}
	missing := func(t *testing.T, f *fakeServerRuntime) {
		t.Helper()
		_, err := f.Resume(ctx, nil, byID(t, f))
		if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), resumeSessionID) || !strings.Contains(err.Error(), paneSessions(f)) {
			t.Errorf("Resume of session %s = %v, want runtime.ErrSessionFileMissing naming the id and %s", resumeSessionID, err, paneSessions(f))
		}
		if opened(f.argvs) {
			t.Error("a resume of a session found nowhere opened a pane")
		}
	}

	t.Run("the newest of its files one folder down", func(t *testing.T) {
		var logs strings.Builder
		f := homedLogging(t, slog.New(slog.NewTextHandler(&logs, nil)))
		sessions := paneSessions(f)
		older := filepath.Join(sessions, resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl")
		newest := filepath.Join(sessions, "--state-workspaces-acme-widgets-legion-43--", "2026-11-19T23-12-27-829Z_"+resumeSessionID+".jsonl")
		writeSession(t, older, written)
		writeSession(t, newest, written.Add(time.Hour))
		// Each written after the newest, and none of them the session's file one folder down.
		later := written.Add(2 * time.Hour)
		writeSession(t, filepath.Join(sessions, resumeFolder, "2026-11-20T00-12-27-829Z_"+resumeSessionID[:30]+"28aa01.jsonl"), later)
		writeSession(t, filepath.Join(strings.TrimSuffix(older, ".jsonl"), "0-scout.jsonl"), later)
		writeSession(t, filepath.Join(sessions, resumeFolder, "nested", "2026-11-20T00-12-27-829Z_"+resumeSessionID+".jsonl"), later)
		directory := filepath.Join(sessions, "--newer--", "2026-11-20T00-12-27-829Z_"+resumeSessionID+".jsonl")
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(directory, later, later); err != nil {
			t.Fatal(err)
		}

		if _, err := f.Resume(ctx, nil, byID(t, f)); err != nil {
			t.Fatalf("Resume of session %s by its id: %v", resumeSessionID, err)
		}
		if command := openedCommand(f); !strings.Contains(command, "--resume="+newest) || strings.Contains(command, "--resume="+resumeSessionID) {
			t.Errorf("the pane's command = %q, want it to resume %s", command, newest)
		}
		resumed := logLines(logs.String(), "tmux runtime: resuming a OMP session the claim recorded no file of, from the file found by its id")
		if len(resumed) != 1 || !strings.Contains(resumed[0], "sessionFile="+newest) {
			t.Errorf("the resume logged %q, want one line naming the file found by its id, %s; log: %s", resumed, newest, logs.String())
		}
	})

	t.Run("a file two folders down", func(t *testing.T) {
		f := homed(t)
		writeSession(t, filepath.Join(paneSessions(f), resumeFolder, "nested", "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl"), written)
		missing(t, f)
	})

	t.Run("no file of the session", func(t *testing.T) {
		f := homed(t)
		writeSession(t, filepath.Join(paneSessions(f), resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID[:30]+"28aa01.jsonl"), written)
		missing(t, f)
	})
}

// The lookup by the id matches the sessions directory and the id as written (sessionFileByID): a
// sessions directory whose path holds glob characters is searched as it is, and finds the session
// by its id, and an id holding `*` finds no other session's file.
func TestTheLookupByIDMatchesTheSessionsDirectoryAndTheIDAsWritten(t *testing.T) {
	t.Parallel()
	sessions := filepath.Join(t.TempDir(), "home*[legion?", ".omp", "agent", "sessions")
	file := filepath.Join(sessions, resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl")
	writeSession(t, file, time.Now())
	if got, _, err := sessionFileByID(paneDirs(sessions), resumeSessionID); err != nil || got != file {
		t.Errorf("sessionFileByID in %s of session %s = %q, %v; want %s", sessions, resumeSessionID, got, err, file)
	}
	for _, id := range []string{resumeSessionID[:9] + "*", "*"} {
		if got, _, err := sessionFileByID(paneDirs(sessions), id); err != nil || got != "" {
			t.Errorf("sessionFileByID of the id %s, beside the file of session %s = %q, %v; want nothing", id, resumeSessionID, got, err)
		}
	}
}

// legacySessions is the Oh My Pi sessions directory under `<state_dir>/home/.local/share/omp`
// (legacySessionsDir): the one a pane whose XDG_DATA_HOME is `<state_dir>/home/.local/share`
// keeps its sessions in, as a homed runtime's panes did while the runtime set that variable
// itself. A launch searches it only once it holds a session: with no `omp` directory under that
// data home, Oh My Pi roots the profile at the config root instead, which is the pane's own
// directory.
func legacySessions(f *fakeServerRuntime) string {
	return filepath.Join(f.stateDir, "home", ".local", "share", "omp", "sessions")
}

// A claim that records only a session id resumes a session this daemon's panes left in the
// sessions directory under `<state_dir>/home/.local/share/omp`, which a launch searches after the
// pane's own: the pane resumes the file where it is, and the launch warns once, naming that
// directory. The pane's own directory comes first, so a copy there is resumed though the
// directory under `<state_dir>/home` holds a newer one, and nothing is warned of it. A session in
// neither directory is runtime.ErrSessionFileMissing naming both, and opens no pane.
func TestAResumeByIDFindsASessionInTheDirectoryPanesUsedBefore(t *testing.T) {
	t.Parallel()
	const warning = "tmux runtime: the session is in the sessions directory under <state_dir>/home/.local/share/omp; resuming it there"
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	resume := func(t *testing.T, f *fakeServerRuntime) error {
		t.Helper()
		spec := f.spec(t, claim.RoleTester)
		spec.ResumeSession = resumeSessionID
		_, err := f.Resume(context.Background(), nil, spec)
		return err
	}
	warned := func(t *testing.T, logs string) []string {
		t.Helper()
		return logLines(logs, warning)
	}

	t.Run("the session the panes left there", func(t *testing.T) {
		var logs strings.Builder
		f := homedLogging(t, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
		older := filepath.Join(legacySessions(f), resumeFolder, name)
		writeSession(t, older, time.Now())

		if err := resume(t, f); err != nil {
			t.Fatalf("Resume of session %s = %v, want it resumed from %s", resumeSessionID, err, older)
		}
		if command := openedCommand(f); !strings.Contains(command, "--resume="+older) {
			t.Errorf("the pane's command = %q, want it to resume %s", command, older)
		}
		if lines := warned(t, logs.String()); len(lines) != 1 || !strings.Contains(lines[0], legacySessions(f)) {
			t.Errorf("the launch warned %q, want one line naming %s; log: %s", lines, legacySessions(f), logs.String())
		}
	})

	t.Run("the pane's own directory first", func(t *testing.T) {
		var logs strings.Builder
		f := homedLogging(t, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
		writeSession(t, filepath.Join(legacySessions(f), resumeFolder, name), time.Now())
		own := filepath.Join(paneSessions(f), resumeFolder, name)
		writeSession(t, own, time.Now().Add(-time.Hour))

		if err := resume(t, f); err != nil {
			t.Fatalf("Resume of session %s = %v, want it resumed from %s", resumeSessionID, err, own)
		}
		if command := openedCommand(f); !strings.Contains(command, "--resume="+own) {
			t.Errorf("the pane's command = %q, want it to resume %s", command, own)
		}
		if lines := warned(t, logs.String()); len(lines) != 0 {
			t.Errorf("the launch warned %q of a session in the pane's own directory, want no such line", lines)
		}
	})

	t.Run("a session in neither", func(t *testing.T) {
		f := homed(t)
		// Another session's file, so the directory under <state_dir>/home is there to be searched
		// and named.
		writeSession(t, filepath.Join(legacySessions(f), resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID[:30]+"28aa01.jsonl"), time.Now())

		err := resume(t, f)

		if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), paneSessions(f)) || !strings.Contains(err.Error(), legacySessions(f)) {
			t.Errorf("Resume of session %s = %v, want runtime.ErrSessionFileMissing naming %s and %s", resumeSessionID, err, paneSessions(f), legacySessions(f))
		}
		if opened(f.argvs) {
			t.Error("a resume of a session found nowhere opened a pane")
		}
	})
}

// A pane sessions directory the daemon cannot read may hold the session, so a resume by the id
// whose search cannot read it is a failure to look, not the session found nowhere: its error wraps
// no runtime.ErrSessionFileMissing, which the claim's machine would answer by forgetting the
// session, and it opens no pane. The machine charges it as a launch failure and tries again.
func TestAResumeByIDThatCannotReadThePanesSessionsDirectoryIsNoMissingSession(t *testing.T) {
	t.Parallel()
	f := homed(t)
	sessions := paneSessions(f)
	writeSession(t, filepath.Join(sessions, resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl"), time.Now())
	unreadable(t, sessions)
	spec := f.spec(t, claim.RoleTester)
	spec.ResumeSession = resumeSessionID

	_, err := f.Resume(context.Background(), nil, spec)

	if err == nil || errors.Is(err, runtime.ErrSessionFileMissing) {
		t.Errorf("Resume of session %s whose sessions directory %s cannot be read = %v; want an error that is not runtime.ErrSessionFileMissing", resumeSessionID, sessions, err)
	}
	if opened(f.argvs) {
		t.Error("a resume whose sessions directory cannot be read opened a pane")
	}
}

// A folder of the pane's sessions directory that the search cannot read holds no session Oh My Pi
// could resume, since the search runs as the user Oh My Pi runs as, so the search skips it and
// the launch goes on as it would without the folder, whether it names the session by its id or by
// a recorded file that is gone: it resumes the session's file from another, readable folder, or,
// with the session nowhere else, answers runtime.ErrSessionFileMissing and opens no pane. Either
// way it logs one warning naming the claim and the folder it skipped, with why.
func TestAResumeWhoseSearchSkipsAFolderItCannotReadNamesItInAWarning(t *testing.T) {
	t.Parallel()
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	for by, set := range map[string]func(t *testing.T, spec *runtime.SpawnSpec){
		"by its id": func(_ *testing.T, spec *runtime.SpawnSpec) { spec.ResumeSession = resumeSessionID },
		"by a recorded file that is gone": func(t *testing.T, spec *runtime.SpawnSpec) {
			spec.ResumeSessionFile = filepath.Join(t.TempDir(), "sessions", resumeFolder, name)
		},
	} {
		for where, elsewhere := range map[string]bool{"the session in another folder": true, "the session nowhere else": false} {
			t.Run(by+", "+where, func(t *testing.T) {
				var logs strings.Builder
				f := homedLogging(t, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
				shut := filepath.Join(paneSessions(f), resumeFolder)
				writeSession(t, filepath.Join(shut, name), time.Now())
				readable := filepath.Join(paneSessions(f), "--state-workspaces-acme-widgets-legion-43--", name)
				if elsewhere {
					writeSession(t, readable, time.Now().Add(-time.Hour))
				}
				unreadable(t, shut)
				spec := f.spec(t, claim.RoleTester)
				set(t, &spec)

				_, err := f.Resume(context.Background(), nil, spec)

				if elsewhere {
					if err != nil {
						t.Fatalf("Resume beside the unreadable %s = %v, want it to resume %s", shut, err, readable)
					}
					if command := openedCommand(f); !strings.Contains(command, "--resume="+readable) {
						t.Errorf("the pane's command = %q, want it to resume %s", command, readable)
					}
				} else {
					if !errors.Is(err, runtime.ErrSessionFileMissing) {
						t.Errorf("Resume with the session only in the unreadable %s = %v, want runtime.ErrSessionFileMissing", shut, err)
					}
					if opened(f.argvs) {
						t.Error("a resume of a session found nowhere opened a pane")
					}
				}
				warned := logLines(logs.String(), "tmux runtime: the session search skipped what it could not read")
				if len(warned) != 1 || !strings.Contains(warned[0], "claim="+string(spec.Claim)) || !strings.Contains(warned[0], denied(shut)) {
					t.Errorf("the launch warned %q, want one line naming claim %s and %q; log: %s", warned, spec.Claim, denied(shut), logs.String())
				}
			})
		}
	}
}

// A fresh agent names no session: a Spawn naming one by its id, or asking the agent's own command
// to resolve one, is refused as one naming a session file is, and opens no pane.
func TestTmuxSpawnRefusesAResumeSession(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*runtime.SpawnSpec){
		"naming a session by its id":                 func(s *runtime.SpawnSpec) { s.ResumeSession = resumeSessionID },
		"asking the agent to resolve a session's id": func(s *runtime.SpawnSpec) { s.ResumeByAgent = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := homed(t)
			spec := f.spec(t, claim.RoleTester)
			change(&spec)
			if _, err := f.Spawn(context.Background(), spec); err == nil {
				t.Errorf("a Spawn %s was not refused", name)
			}
			if opened(f.argvs) {
				t.Errorf("a Spawn %s opened a pane", name)
			}
		})
	}
}

// The tmux runtime looks a session up by its id on the daemon's own host, so it never answers
// runtime.ErrSessionLookupUnavailable and no pane's agent resolves an id itself: a Resume asking
// for that (ResumeByAgent) is refused, whether it names the session by its id or by its file, and
// opens no pane, though the session's file is there to resume.
func TestTmuxResumeRefusesAResumeByAgent(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(spec *runtime.SpawnSpec, file string){
		"naming the session by its id": func(s *runtime.SpawnSpec, _ string) { s.ResumeSession = resumeSessionID },
		"naming the session's file":    func(s *runtime.SpawnSpec, file string) { s.ResumeSessionFile = file },
	} {
		t.Run(name, func(t *testing.T) {
			f := homed(t)
			file := filepath.Join(paneSessions(f), resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl")
			writeSession(t, file, time.Now())
			spec := f.spec(t, claim.RoleTester)
			spec.ResumeByAgent = true
			change(&spec, file)
			_, err := f.Resume(context.Background(), nil, spec)
			if err == nil || errors.Is(err, runtime.ErrSessionLookupUnavailable) {
				t.Errorf("a Resume %s by the agent's own lookup = %v, want it refused, and not as a lookup the runtime could not make", name, err)
			}
			if opened(f.argvs) {
				t.Errorf("a Resume %s by the agent's own lookup opened a pane", name)
			}
		})
	}
}
