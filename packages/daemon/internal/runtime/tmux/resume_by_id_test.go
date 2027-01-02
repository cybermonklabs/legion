package tmux

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudelaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	resumeSessionID = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	resumeFolder    = "--legion-workspaces-cybermonklabs-legion-infra-4108--"
)

func homed(t *testing.T) *fakeServerRuntime {
	t.Helper()
	return homedLogging(t, nil)
}

func homedLogging(t *testing.T, log *slog.Logger) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, staticCredential, log, func(o *Options) {
		o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
	})
}

func openedCommand(f *fakeServerRuntime) string {
	for _, argv := range f.argvs {
		if verb(argv) == "new-window" {
			return argv[len(argv)-1]
		}
	}
	return ""
}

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

func legacySessions(f *fakeServerRuntime) string {
	return filepath.Join(f.stateDir, "home", ".local", "share", "omp", "sessions")
}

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

func TestATasksPaneTellsTheShimItsProcessScopeAndItsResumedSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		task, resumes bool
	}{
		{"a task that resumes its session", true, true},
		{"control: a task in a fresh session", true, false},
		{"control: a resume outside a task", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := homed(t)
			spec := f.spec(t, claim.RoleTester)
			spec.TaskScope = tc.task
			launch := f.Spawn
			if tc.resumes {
				spec.ResumeSessionID = resumeSessionID
				spec.ResumeSessionFile = filepath.Join(paneSessions(f), resumeFolder, "current.jsonl")
				writeSession(t, spec.ResumeSessionFile, time.Now())
				launch = func(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
					return f.Resume(ctx, nil, spec)
				}
			}
			if _, err := launch(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			shim, _, _ := strings.Cut(openedCommand(f), " -- ")
			for flag, want := range map[string]bool{
				" --task-process-scope ":                      tc.task,
				" --resumed-session " + resumeSessionID + " ": tc.resumes,
			} {
				if strings.Contains(shim, flag) != want {
					t.Errorf("the pane's shim is started with %q; want%sin it: %t", shim, flag, want)
				}
			}
		})
	}
}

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

func claudeHomed(t *testing.T) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
		o.Launchers[runtime.BackendClaude] = NewClaudeLauncher(testClaude)
	})
}

func claudeByID(t *testing.T, f *fakeServerRuntime) (runtime.SpawnSpec, string) {
	t.Helper()
	spec := f.spec(t, claim.RoleTester)
	spec.Backend, spec.ResumeSession = runtime.BackendClaude, resumeSessionID
	located, err := workspace.Location(f.stateDir, spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(located.Dir)
	if err != nil {
		t.Fatal(err)
	}
	return spec, claudelaunch.TranscriptPath(ClaudeConfigDir(f.stateDir, spec.Claim), real, resumeSessionID)
}

func TestAClaudeCodeResumeByIDAloneFindsTheTranscriptOfItsWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("the transcript of the workspace", func(t *testing.T) {
		t.Parallel()
		f := claudeHomed(t)
		spec, transcript := claudeByID(t, f)
		writeTranscript(t, transcript, claudeMessage, time.Now())
		if _, err := f.Resume(ctx, nil, spec); err != nil {
			t.Fatalf("Resume of Claude Code session %s by its id, with its transcript at %s = %v", resumeSessionID, transcript, err)
		}
		if command := openedCommand(f); !strings.Contains(command, " --resume "+resumeSessionID+" ") || strings.Contains(command, "--session-id") {
			t.Errorf("the pane's command = %q, want --resume %s and no --session-id", command, resumeSessionID)
		}
	})
	t.Run("no transcript of the session", func(t *testing.T) {
		t.Parallel()
		f := claudeHomed(t)
		spec, transcript := claudeByID(t, f)
		writeSession(t, filepath.Join(filepath.Dir(transcript), resumeSessionID[:30]+"28aa01.jsonl"), time.Now())
		_, err := f.Resume(ctx, nil, spec)
		if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), resumeSessionID) || !strings.Contains(err.Error(), transcript) {
			t.Errorf("Resume of Claude Code session %s with no transcript = %v, want runtime.ErrSessionFileMissing naming the id and %s", resumeSessionID, err, transcript)
		}
		if opened(f.argvs) {
			t.Error("a resume of a Claude Code session found nowhere opened a pane")
		}
	})
	t.Run("a folder the search cannot read", func(t *testing.T) {
		t.Parallel()
		f := claudeHomed(t)
		spec, transcript := claudeByID(t, f)
		writeTranscript(t, transcript, claudeMessage, time.Now())
		unreadable(t, filepath.Dir(transcript))
		_, err := f.Resume(ctx, nil, spec)
		if err == nil || errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Errorf("Resume of Claude Code session %s whose folder %s cannot be read = %v, want an error that is not runtime.ErrSessionFileMissing", resumeSessionID, filepath.Dir(transcript), err)
		}
		if opened(f.argvs) {
			t.Error("a resume whose folder cannot be read opened a pane")
		}
	})
	for name, lines := range map[string]string{
		"an empty transcript":                    "",
		"a transcript without a conversation":    `{"type":"queue-operation","operation":"enqueue"}` + "\n",
		"a transcript that ends in its one line": claudeMessage[:30],
	} {
		for form, recorded := range map[string]bool{"by its id": false, "by its recorded file": true} {
			t.Run(name+", "+form, func(t *testing.T) {
				t.Parallel()
				f := claudeHomed(t)
				spec, transcript := claudeByID(t, f)
				writeTranscript(t, transcript, lines, time.Now())
				if recorded {
					spec.ResumeSession, spec.ResumeSessionFile, spec.ResumeSessionID = "", transcript, resumeSessionID
				}
				_, err := f.Resume(ctx, nil, spec)
				if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.Contains(err.Error(), transcript) {
					t.Errorf("Resume of Claude Code session %s with %s = %v, want runtime.ErrSessionFileMissing naming %s", resumeSessionID, name, err, transcript)
				}
				if opened(f.argvs) {
					t.Error("a resume of a transcript that Claude Code does not resume opened a pane")
				}
			})
		}
	}
	t.Run("a transcript of a message that joined a turn, by its recorded file", func(t *testing.T) {
		t.Parallel()
		f := claudeHomed(t)
		spec, transcript := claudeByID(t, f)
		writeTranscript(t, transcript, `{"type":"attachment","attachment":{"type":"queued_command","prompt":"a message"}}`+"\n", time.Now())
		spec.ResumeSession, spec.ResumeSessionFile, spec.ResumeSessionID = "", transcript, resumeSessionID
		if _, err := f.Resume(ctx, nil, spec); err != nil {
			t.Errorf("Resume of Claude Code session %s whose transcript %s holds one queued message = %v", resumeSessionID, transcript, err)
		}
	})
	t.Run("a transcript that cannot be read", func(t *testing.T) {
		t.Parallel()
		f := claudeHomed(t)
		spec, transcript := claudeByID(t, f)
		writeTranscript(t, transcript, claudeMessage, time.Now())
		unreadable(t, transcript)
		_, err := f.Resume(ctx, nil, spec)
		if err == nil || errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Errorf("Resume of Claude Code session %s whose transcript cannot be read = %v, want an error that is not runtime.ErrSessionFileMissing", resumeSessionID, err)
		}
		if opened(f.argvs) {
			t.Error("a resume whose transcript cannot be read opened a pane")
		}
	})
}
