package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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
		Environ:    []string{"PATH=" + bin},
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
	held, lacked := filepath.Join(sessions, "2026-11-19T22-12-27-829Z_"+resumeSessionID+".jsonl"), filepath.Join(sessions, "2026-11-19T22-12-27-829Z_01a1f5de-4835-7667-b005-e99e3e17edd4.jsonl")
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
	if _, err := ompsessions.Import(ctx, conn, held, []byte(`{"type":"session","version":3,"id":"`+resumeSessionID+`"}`+"\n"), time.Now()); err != nil {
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

func TestAResumeUnderASessionDatabaseNamesTheRecordedConversation(t *testing.T) {
	testdb.RequireUnderBazel(t)
	_, dsnFile := testdb.DSNFile(t, "legion_tmux_sessions_by_id_test")
	ctx := context.Background()
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
		o.SessionDSNFile = dsnFile
	})
	conn, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	current := filepath.Join(paneSessions(f), resumeFolder, "current.jsonl")
	if _, err := ompsessions.Import(ctx, conn, current, []byte(`{"type":"session","version":3,"id":"`+resumeSessionID+`"}`+"\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	spec := f.spec(t, claim.RoleTester)
	spec.ResumeSessionFile = current
	if _, err := f.Resume(ctx, nil, spec); err == nil || !strings.Contains(err.Error(), "names no conversation") || opened(f.argvs) {
		t.Errorf("Resume of a file whose name tells no conversation, and whose ID nobody recorded = %v, want a refusal and no pane", err)
	}
	spec.ResumeSessionID = resumeSessionID
	if _, err := f.Resume(ctx, nil, spec); err != nil {
		t.Fatalf("Resume of the recorded session %s: %v", current, err)
	}
	if got := resumedConversation(f); got != resumeSessionID {
		t.Errorf("the launcher is ordered to resume the conversation %q, want the recorded %s whatever its file is named", got, resumeSessionID)
	}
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
		Environ:    []string{"PATH=" + bin},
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
