package codexacp

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type launchedFixture struct {
	*codexFixture
	env        []string
	registered string
	private    string

	registerLimit time.Duration
}

func newLaunchedFixture(t *testing.T, register string) *launchedFixture {
	t.Helper()
	f := &launchedFixture{codexFixture: newCodexFixture(t), private: t.TempDir()}
	tools := t.TempDir()
	f.registered = filepath.Join(tools, "registered")
	bun := filepath.Join(tools, "bun")
	if err := os.WriteFile(bun, []byte("#!/bin/sh\n"+strings.ReplaceAll(register, "$OUT", f.registered)), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"boot-token", "gateway-token"} {
		writeFixture(t, filepath.Join(tools, name), "fixture\n")
	}
	f.env = append(slices.Clone(f.cfg.Env),
		"PATH="+os.Getenv("PATH"), "TMPDIR="+f.private,
		"LEGION_ROLE=tester", "LEGION_ISSUE=WIDGETS-7", "LEGION_PROJECT=widgets",
		"LEGION_CODEX_THREAD_FILE="+f.cfg.ThreadFile, "LEGION_CODEX_MARKETPLACE="+f.marketplace,
		"LEGION_CODEX_BINARY="+f.cfg.Codex, "LEGION_CODEX_ACP_ADAPTER=/opt/legion/codex-acp/index.js", "LEGION_CODEX_BUN="+bun, "LEGION_CODEX_ROLE_ENTRY=/opt/legion/role.js",
		"LEGION_BOOT_TOKEN_FILE="+filepath.Join(tools, "boot-token"),
		"LEGION_CODEX_SHELL_GATEWAY_PATH="+filepath.Join(tools, "gateway-token"),
		"AGENT_SESSION_OMP_ID=another-program", "LEGION_CODEX_QUEUE_REMOTE=unix:///old", "LEGION_CODEX_CLAIM_FILE=/old/claim.json",
	)
	return f
}

func (f *launchedFixture) open(t *testing.T) (*Launch, error) {
	t.Helper()
	launch, err := open(t.Context(), f.env, f.cfg.Dir, f.start, cmp.Or(f.registerLimit, time.Minute))
	if launch != nil {
		t.Cleanup(func() { _ = launch.Close() })
	}
	return launch, err
}

func (f *launchedFixture) leftovers(t *testing.T) []string {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(f.private, "*"))
	if err != nil {
		t.Fatal(err)
	}
	return left
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestOpenRegistersThePreparedThreadBeforeTheAdapterStarts(t *testing.T) {
	f := newLaunchedFixture(t, `cat "$LEGION_CODEX_THREAD_FILE" > "$OUT"; printf '%s\n' "$*" "$LEGION_CODEX_CLAIM_FILE" "$PWD" >> "$OUT"
printf registered > "$LEGION_CODEX_CLAIM_FILE"
`)
	launch, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	if launch.session != rootThread || launch.dir != f.cfg.Dir {
		t.Fatalf("the adapter would resume %q in %q", launch.session, launch.dir)
	}
	claim := shimwire.EnvValue(launch.env, "LEGION_CODEX_CLAIM_FILE")
	if info, err := os.Stat(filepath.Dir(claim)); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the claim's directory = %v, %v, want a private one", info, err)
	}
	seen, err := os.ReadFile(f.registered)
	if err != nil {
		t.Fatal(err)
	}
	marker, rest, _ := strings.Cut(string(seen), "\n")
	if !strings.Contains(marker, rootThread) {
		t.Errorf("the role registered before the thread was recorded: %q", marker)
	}
	command, rest, _ := strings.Cut(rest, "\n")
	if !strings.HasSuffix(command, " /opt/legion/role.js register") || rest != claim+"\n"+f.cfg.Dir+"\n" {
		t.Errorf("the role registered with %q, and with the claim file and directory %q", command, rest)
	}
	if got := f.params(t, "thread/name/set")["name"]; got != "Tester of WIDGETS-7" {
		t.Errorf("the thread is named %q", got)
	}
	if err := launch.Close(); err != nil {
		t.Fatal(err)
	}
	if left := f.leftovers(t); len(left) != 0 {
		t.Errorf("a closed launch leaves %q", left)
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestOpenHidesTheLaunchsPrivateFilesFromTheShellBeforeCodexStarts(t *testing.T) {
	f := newLaunchedFixture(t, "exit 0\n")
	launch, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{
		filepath.Dir(shimwire.EnvValue(launch.env, "LEGION_CODEX_CLAIM_FILE")),
		shimwire.EnvValue(f.env, "LEGION_BOOT_TOKEN_FILE"), shimwire.EnvValue(f.env, "LEGION_CODEX_SHELL_GATEWAY_PATH"),
	} {
		if !strings.Contains(f.configAtStart, `"`+hidden+`" = "deny"`) {
			t.Errorf("Codex started with a shell that can read %s:\n%s", hidden, f.configAtStart)
		}
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestOpenGivesTheAdapterNothingOfAnotherLaunch(t *testing.T) {
	f := newLaunchedFixture(t, "exit 0\n")
	launch, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AGENT_SESSION_OMP_ID", "LEGION_CODEX_QUEUE_REMOTE", "LEGION_CODEX_LAUNCH_LOCK_FD"} {
		if got := shimwire.EnvValue(launch.env, name); got != "" {
			t.Errorf("the adapter gets %s=%q", name, got)
		}
	}
	if got := shimwire.EnvValue(launch.env, "CODEX_PATH"); got != f.cfg.Codex {
		t.Errorf("the adapter runs %q, want %s", got, f.cfg.Codex)
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestARefusedRegistrationLeavesTheClaimFreeAndNoPrivateFile(t *testing.T) {
	f := newLaunchedFixture(t, `printf secret > "$LEGION_CODEX_CLAIM_FILE"; [ -e "$OUT" ] || { : > "$OUT"; exit 3; }
`)
	if _, err := f.open(t); err == nil || !strings.Contains(err.Error(), "register the Codex role") {
		t.Fatalf("a refused registration answered %v", err)
	}
	if left := f.leftovers(t); len(left) != 0 {
		t.Errorf("a refused registration leaves %q", left)
	}
	f.env = append(shimwire.WithoutEnv(f.env, "LEGION_CODEX_THREAD_FILE"), "LEGION_CODEX_THREAD_FILE="+filepath.Join(f.home, "thread-8.json"))
	launch, err := f.open(t)
	if err != nil {
		t.Fatalf("the next launch of the claim: %v", err)
	}
	if launch.session != rootThread {
		t.Errorf("the next launch resumes %q, want the thread that the refused one opened", launch.session)
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestARefusedPreparationLeavesTheClaimFreeAndNoPrivateFile(t *testing.T) {
	f := newLaunchedFixture(t, `: > "$OUT"
`)
	f.refuse = "plugin/install"
	if _, err := f.open(t); err == nil || !strings.Contains(err.Error(), "plugin/install") {
		t.Fatalf("a refused preparation answered %v", err)
	}
	if left := f.leftovers(t); len(left) != 0 {
		t.Errorf("a refused preparation leaves %q", left)
	}
	if _, err := os.Lstat(f.registered); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the role registered although its preparation failed: %v", err)
	}
	f.refuse = ""
	f.env = append(shimwire.WithoutEnv(f.env, "LEGION_CODEX_THREAD_FILE"), "LEGION_CODEX_THREAD_FILE="+filepath.Join(f.home, "thread-8.json"))
	launch, err := f.open(t)
	if err != nil {
		t.Fatalf("the next launch of the claim: %v", err)
	}
	if launch.session != rootThread {
		t.Errorf("the next launch resumes %q, want the thread that the refused one opened", launch.session)
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestOpenReadsWhichEndsTheModelWasGivenFromItsOwnFiles(t *testing.T) {
	f := newLaunchedFixture(t, "exit 0\n")
	launch, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := launch.turns(slog.New(slog.NewTextHandler(io.Discard, nil)), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	appendTo(t, f.cfg.ThreadFile+".given-commands", "exec-1\n")
	appendTo(t, f.openedPath, recorded(t, "rollout-0.171.0-child-given.jsonl"))
	wantGiven(t, turns.uptake, "/root/child_a", "/root/child_b", "exec-1")
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestOpenNeedsWhatTheLaunchPromises(t *testing.T) {
	for _, name := range []string{"LEGION_BOOT_TOKEN_FILE", "LEGION_CODEX_BUN", "LEGION_CODEX_ROLE_ENTRY", "LEGION_CODEX_MARKETPLACE", "LEGION_CODEX_ACP_ADAPTER"} {
		f := newLaunchedFixture(t, "exit 0\n")
		f.env = shimwire.WithoutEnv(f.env, name)
		if _, err := f.open(t); err == nil {
			t.Errorf("a launch without %s was opened", name)
		}
		if _, err := os.Lstat(f.cfg.ThreadFile); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a launch without %s left a thread marker: %v", name, err)
		}
		if left := f.leftovers(t); len(left) != 0 {
			t.Errorf("a launch without %s leaves %q", name, left)
		}
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestARegistrationThatNeverAnswersEndsTheLaunch(t *testing.T) {
	f := newLaunchedFixture(t, "trap '' TERM INT\nexec sleep 60\n")
	f.registerLimit = 200 * time.Millisecond
	opened := make(chan error, 1)
	go func() {
		_, err := f.open(t)
		opened <- err
	}()
	select {
	case err := <-opened:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a registration that never answers ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the launch waits for its registration without end, and holds the claim")
	}
	if left := f.leftovers(t); len(left) != 0 {
		t.Errorf("it leaves %q", left)
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestAnOpenedLaunchResumesAndRegistersWhereTheConversationWas(t *testing.T) {
	f := newLaunchedFixture(t, `printf %s "$PWD" > "$OUT"
`)
	first, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	f.lastDir = filepath.Join(filepath.Dir(f.home), "widgets")
	if err := os.Mkdir(f.lastDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.env = append(shimwire.WithoutEnv(f.env, "LEGION_CODEX_THREAD_FILE"),
		"LEGION_CODEX_THREAD_FILE="+filepath.Join(f.home, "thread-8.json"), "LEGION_CODEX_RESUME_MARKER="+f.cfg.ThreadFile,
		"LEGION_CODEX_RESUME_THREAD_ID="+rootThread, "LEGION_CODEX_RESUME_TRANSCRIPT="+f.openedPath)
	again, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := os.ReadFile(f.registered)
	if err != nil {
		t.Fatal(err)
	}
	if again.dir != f.lastDir || string(registered) != f.lastDir {
		t.Errorf("the conversation of %s reopens in %s, and its role registers in %s", f.lastDir, again.dir, registered)
	}
}
