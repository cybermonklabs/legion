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

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

func TestAResumeUnderASessionDatabaseIsHeldToTheSessionTable(t *testing.T) {
	testdb.RequireUnderBazel(t)
	_, dsnFile := testdb.DSNFile(t, "legion_tmux_sessions_test")
	ctx := context.Background()
	stateDir := t.TempDir()
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rt, err := New(Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=" + bin},
		Executable: func() (string, error) { return "/opt/legion", nil }, SessionDSNFile: dsnFile,
		TmuxPath: filepath.Join(bin, "tmux"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	rt.run = func(context.Context, []string) (result, error) { ran++; return result{}, errors.New("tmux ran") }
	prompt := filepath.Join(t.TempDir(), "tester.md")
	if err := os.WriteFile(prompt, []byte("tester"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	spec.Prompt.RolePromptPaths = []string{prompt}
	sessions := filepath.Join(stateDir, "home", ".omp", "agent", "sessions")
	held, lacked := filepath.Join(sessions, "held.jsonl"), filepath.Join(sessions, "lacked.jsonl")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lacked, []byte(`{"type":"session","version":3,"id":"lacked"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusal := func(file string) string {
		return "Refusing to start LEGION-43 fresh while respawning: recorded OMP session is not in the session table: " + file
	}
	resume := func(file string) error {
		resumed := spec
		resumed.ResumeSessionFile = file
		_, err := rt.Resume(ctx, nil, resumed)
		return err
	}

	if err := resume(held); err == nil || err.Error() != refusal(held) {
		t.Errorf("Resume before any Oh My Pi made the table = %v, want %q", err, refusal(held))
	}
	conn, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := ompsessions.Import(ctx, conn, held, []byte(`{"type":"session","version":3,"id":"held"}`+"\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := resume(lacked); err == nil || err.Error() != refusal(lacked) {
		t.Errorf("Resume of a session the table lacks, its file present = %v, want %q", err, refusal(lacked))
	}
	if ran != 0 {
		t.Errorf("a refused resume ran tmux %d times", ran)
	}
	if entries, _ := os.ReadDir(filepath.Join(stateDir, "secrets")); len(entries) != 0 {
		t.Errorf("a refused resume wrote %d secret files", len(entries))
	}

	if err := resume(held); ran == 0 {
		t.Errorf("a resume of a session the table holds never reached tmux: %v", err)
	}
}

func TestAResumeByIDUnderASessionDatabaseReadsTheSessionTable(t *testing.T) {
	testdb.RequireUnderBazel(t)
	dsn, dsnFile := testdb.DSNFile(t, "legion_tmux_sessions_by_id_test")
	ctx := context.Background()
	var logs strings.Builder
	f := newFakeServerRuntimeWith(t, staticCredential, slog.New(slog.NewTextHandler(&logs, nil)), func(o *Options) {
		o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
		o.SessionDSNFile = dsnFile
	})
	spec := f.spec(t, claim.RoleTester)
	spec.ResumeSession = resumeSessionID
	sessions := paneSessions(f)
	written := time.Date(2026, 11, 19, 22, 12, 27, 829_000_000, time.UTC)
	onHost := filepath.Join(sessions, resumeFolder, "2026-11-20T00-12-27-829Z_"+resumeSessionID+".jsonl")
	writeSession(t, onHost, written.Add(2*time.Hour))

	_, err := f.Resume(ctx, nil, spec)
	want := "resume " + string(spec.Claim) + ": the recorded session file is missing: the session table holds no row of OMP session " + resumeSessionID
	if !errors.Is(err, runtime.ErrSessionFileMissing) || err.Error() != want {
		t.Errorf("Resume by the id before any Oh My Pi made the table = %v, want runtime.ErrSessionFileMissing: %q", err, want)
	}
	if opened(f.argvs) {
		t.Error("a resume by the id that the table holds no row of opened a pane")
	}

	conn, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	older := filepath.Join(sessions, resumeFolder, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl")
	newest := filepath.Join(sessions, "--state-workspaces-acme-widgets-legion-43--", "2026-11-19T23-12-27-829Z_"+resumeSessionID+".jsonl")
	for path, at := range map[string]time.Time{older: written, newest: written.Add(time.Hour)} {
		if _, err := ompsessions.Import(ctx, conn, path, []byte(`{"type":"session","version":3,"id":"`+resumeSessionID+`"}`+"\n"), at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Resume(ctx, nil, spec); err != nil {
		t.Fatalf("Resume by the id of a session the table holds: %v", err)
	}
	if command := openedCommand(f); !strings.Contains(command, "--resume="+newest) || strings.Contains(command, onHost) {
		t.Errorf("the pane's command = %q, want it to resume the table's newest row %s", command, newest)
	}
	resumed := logLines(logs.String(), "tmux runtime: resuming a OMP session the claim recorded no file of, from the session table's row found by its id")
	if len(resumed) != 1 || !strings.Contains(resumed[0], "sessionFile="+newest) {
		t.Errorf("the resume logged %q, want one line naming the row found by its id, %s; log: %s", resumed, newest, logs.String())
	}

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "CREATE TABLE public.omp_session_files_ids (path TEXT PRIMARY KEY, session_id TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	resume := func(t *testing.T, name func(*runtime.SpawnSpec)) (command, logged string) {
		t.Helper()
		var logs strings.Builder
		f := newFakeServerRuntimeWith(t, staticCredential, slog.New(slog.NewTextHandler(&logs, nil)), func(o *Options) {
			o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
			o.SessionDSNFile = dsnFile
		})
		spec := f.spec(t, claim.RoleTester)
		name(&spec)
		if _, err := f.Resume(ctx, nil, spec); err != nil {
			t.Fatal(err)
		}
		return openedCommand(f), logs.String()
	}
	byID := func(spec *runtime.SpawnSpec) { spec.ResumeSession = resumeSessionID }

	t.Run("a session that only its name leads to is resumed with a warning", func(t *testing.T) {
		command, logged := resume(t, byID)
		if !strings.Contains(command, "--resume="+newest) {
			t.Errorf("the pane's command = %q, want it to resume %s", command, newest)
		}
		warned := logLines(logged, "tmux runtime: the id table leads to no file of the session, which was found by its name")
		if len(warned) != 1 || !strings.Contains(warned[0], "level=WARN") || !strings.Contains(warned[0], "session="+resumeSessionID+" sessionFile="+newest) {
			t.Errorf("the resume logged %q, want one warning that names the session and %s; log: %s", warned, newest, logged)
		}
	})

	t.Run("the shim is told the session's id whatever its file is named", func(t *testing.T) {
		current := filepath.Join(sessions, resumeFolder, "current.jsonl")
		if _, err := ompsessions.Import(ctx, conn, current, []byte(`{"type":"session","version":3,"id":"`+resumeSessionID+`"}`+"\n"), written.Add(3*time.Hour)); err != nil {
			t.Fatal(err)
		}
		recorded := func(id string) func(*runtime.SpawnSpec) {
			return func(spec *runtime.SpawnSpec) { spec.ResumeSessionFile, spec.ResumeSessionID = current, id }
		}
		for _, tc := range []struct {
			launch string
			name   func(*runtime.SpawnSpec)
			told   bool
		}{
			{"by its id", byID, true},
			{"by its recorded file and id", recorded(resumeSessionID), true},
			{"control: by its recorded file alone", recorded(""), false},
		} {
			command, _ := resume(t, tc.name)
			if !strings.Contains(command, "--resume="+current) || strings.Contains(command, " --resumed-session "+resumeSessionID+" ") != tc.told {
				t.Errorf("%s: the pane's command = %q, want it to resume %s and to tell the shim its id: %t", tc.launch, command, current, tc.told)
			}
		}
	})

	t.Run("a session table that cannot be asked", func(t *testing.T) {
		unanswered := filepath.Join(t.TempDir(), "OMP_SESSION_SQL_DSN")
		if err := os.WriteFile(unanswered, []byte("postgres://legion@127.0.0.1:1/legion?connect_timeout=5\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
			o.SessionDSNFile = unanswered
		})
		spec := f.spec(t, claim.RoleTester)
		spec.ResumeSession = resumeSessionID
		_, err := f.Resume(ctx, nil, spec)
		want := "spawn " + string(spec.Claim) + ": resume session " + resumeSessionID + ": "
		if err == nil || !strings.HasPrefix(err.Error(), want) || errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Errorf("Resume by the id against a table that does not answer = %v, want a launch failure beginning %q, not runtime.ErrSessionFileMissing", err, want)
		}
		if opened(f.argvs) {
			t.Error("a resume by the id whose table cannot be asked opened a pane")
		}
	})
}

func TestAResumeWhoseSessionDatabaseDoesNotAnswerFails(t *testing.T) {
	stateDir := t.TempDir()
	dsnFile := filepath.Join(t.TempDir(), "OMP_SESSION_SQL_DSN")
	if err := os.WriteFile(dsnFile, []byte("postgres://legion@127.0.0.1:1/legion?connect_timeout=5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rt, err := New(Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=" + bin},
		Executable: func() (string, error) { return "/opt/legion", nil }, SessionDSNFile: dsnFile,
		TmuxPath: filepath.Join(bin, "tmux"),
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.run = func(context.Context, []string) (result, error) { return result{}, errors.New("tmux ran") }
	prompt := filepath.Join(t.TempDir(), "tester.md")
	if err := os.WriteFile(prompt, []byte("tester"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	spec.Prompt.RolePromptPaths = []string{prompt}
	spec.ResumeSessionFile = filepath.Join(stateDir, "session.jsonl")

	_, err = rt.Resume(context.Background(), nil, spec)
	want := "spawn legion-omp-legion-43-tester: resume session " + spec.ResumeSessionFile + ": "
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("Resume against a database that does not answer = %v, want an error beginning %q", err, want)
	}
}
