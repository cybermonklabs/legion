//go:build e2e

// The single-node proof of a tmux pane's own Dispatch identity (INFRA-3570): under the tmux runtime
// with dispatch_token_broker, the managing architect's pane runs `dispatch issue-update --status
// todo` on a triage child of its Legion root, and Dispatch accepts the write as that pane's own
// proven session, which is what Dispatch's child status gate (authorizeChildStatus) asks of an
// architect. Before this change a tmux pane held only the shared bearer (DISPATCH_TOKEN_FILE),
// which proves no session, so Dispatch refused the same write 403 STATUS_WRITE_NOT_PERMITTED and a
// single-node deployment could release no child. scripts/e2e/dispatch-broker.sh runs it.
//
// What is real: the broker and Dispatch of dispatch_broker_live_test.go's rig, with Dispatch's
// parent-status rule on P (DISPATCH_PARENT_STATUS_RULE_PROJECTS); the tmux runtime as boot builds
// it (tmuxOptions, tmux.New), on a tmux server of the test's own, under the box's machine identity,
// a DaemonExchangeAccount subject token, which the rig's broker lists in BROKER_PANE_REGISTRARS;
// the environment that runtime gives each pane; and the `dispatch` command under bun. What stands
// in: the pane's `legion worker-shim`, a script that runs the pane's Oh My Pi command with no
// daemon stream, and Oh My Pi itself, a script that records the session it was started under and
// the environment it runs in, waits for the test, and then runs the write as an Oh My Pi session's
// shell runs `dispatch`, with the DISPATCH_HOST and DISPATCH_SESSION_ID the pi-envoy plugin sets
// there.
//
// Three writes of the same move, each while the child is in triage:
//   - another pane's key: pane A's environment with pane B's key directory trades nothing at the
//     broker, so no write reaches Dispatch and the child stays triage;
//   - the shared bearer: pane A's environment with DISPATCH_TOKEN_FILE in place of the broker
//     variables, as every tmux pane was before, is refused 403 STATUS_WRITE_NOT_PERMITTED;
//   - pane A itself: its write is accepted, the child is todo, and the token that carried the write
//     proves pane A's session.
//
// At main c9f4d550, before this change, the last write is refused 403 STATUS_WRITE_NOT_PERMITTED:
// the pane holds the shared bearer, and no key of its own.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

// tmuxPaneProject is the project token of the proof's tmux runtime: its server's socket
// (legion-<token>) and every claim token's project.
const tmuxPaneProject = "tmuxpane"

// tmuxPaneProof is where a pane's Oh My Pi stand-in writes, under the pane's workspace.
const tmuxPaneProof = "pane-proof"

// tmuxPaneNoConns is a worker stream that knows no agent connection: no pane of the proof runs a
// shim that dials one.
type tmuxPaneNoConns struct{}

func (tmuxPaneNoConns) Conn(claim.Token) (runtime.Conn, bool) { return nil, false }

// tmuxPane is one pane the proof's runtime opened: its claim and the directory its Oh My Pi
// stand-in writes in.
type tmuxPane struct {
	t     *testing.T
	token claim.Token
	dir   string
}

// file waits up to two minutes for the stand-in to write name, and answers what it holds.
func (p tmuxPane) file(name string) string {
	p.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		data, err := os.ReadFile(filepath.Join(p.dir, name))
		if err == nil {
			return string(data)
		}
		if !errors.Is(err, os.ErrNotExist) {
			p.t.Fatalf("read the pane %s's %s: %v", p.token, name, err)
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("the pane %s wrote no %s within two minutes; it wrote: %v", p.token, name, tmuxPaneListing(p.dir))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// environment is the environment the pane's Oh My Pi runs in, as the stand-in recorded it.
func (p tmuxPane) environment() []string {
	p.t.Helper()
	var env []string
	for _, entry := range strings.Split(p.file("env"), "\x00") {
		if entry != "" {
			env = append(env, entry)
		}
	}
	return env
}

// tmuxPaneListing names the files of dir, or why they could not be read.
func tmuxPaneListing(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{err.Error()}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// tmuxPaneVar is the value of name in env, and whether env names it.
func tmuxPaneVar(env []string, name string) (string, bool) {
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

// tmuxPaneEnv is env with every variable drop names removed and then set's added, in place of any
// of the same name: the environment a `dispatch` run of the test is given.
func tmuxPaneEnv(env []string, drop func(name string) bool, set ...string) []string {
	var out []string
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		replaced := slices.ContainsFunc(set, func(pair string) bool { return strings.HasPrefix(pair, name+"=") })
		if !replaced && !drop(name) {
			out = append(out, entry)
		}
	}
	return append(out, set...)
}

// tmuxPaneQuote is s as one single-quoted shell word.
func tmuxPaneQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// tmuxPaneScripts writes the two stand-ins into dir and answers the shim's path and Oh My Pi's.
// The shim runs the command after its `--` in the directory its --dir names, as the worker shim
// does, with no stream. Oh My Pi records its arguments, its environment and its session (the
// --session-id it was started with, or one of its own where none was given, as at main), waits
// for the test to write the issue key into `go`, runs `dispatch issue-update --issue <key>
// --status todo` with DISPATCH_HOST=omp and DISPATCH_SESSION_ID=<session>, records its output and
// exit status, and then waits to be killed.
func tmuxPaneScripts(t *testing.T, dir, bun, dispatchCLI string) (string, string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "legion")
	shimText := `#!/bin/sh
dir=
while [ "$#" -gt 0 ]; do
  case $1 in
    --dir) dir=$2; shift 2 ;;
    --) shift; break ;;
    *) shift ;;
  esac
done
cd "$dir" || exit 1
exec "$@"
`
	omp := filepath.Join(dir, "omp")
	ompText := `#!/bin/sh
session=
previous=
for argument in "$@"; do
  if [ "$previous" = --session-id ]; then session=$argument; fi
  previous=$argument
done
out=$PWD/` + tmuxPaneProof + `
mkdir -p "$out"
printf '%s\n' "$@" > "$out/argv"
env -0 > "$out/env.tmp" && mv "$out/env.tmp" "$out/env"
if [ -z "$session" ]; then session=tmux-pane-$$; fi
printf '%s' "$session" > "$out/session.tmp" && mv "$out/session.tmp" "$out/session"
while [ ! -s "$out/go" ]; do sleep 0.1; done
issue=$(cat "$out/go")
DISPATCH_HOST=omp DISPATCH_SESSION_ID=$session ` + tmuxPaneQuote(bun) + ` ` + tmuxPaneQuote(dispatchCLI) + ` issue-update --issue "$issue" --status todo > "$out/stdout" 2> "$out/stderr"
printf '%s' "$?" > "$out/exit.tmp" && mv "$out/exit.tmp" "$out/exit"
exec sleep 3600
`
	for path, text := range map[string]string{shim: shimText, omp: ompText} {
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return shim, omp
}

// The managing architect's tmux pane under dispatch_token_broker sets a triage child of its Legion
// root to todo as its own proven session, where the shared bearer and another pane's key are each
// refused (this file's head says how).
func TestATmuxArchitectPaneSetsItsTriageChildToTodoAsItsOwnSession(t *testing.T) {
	t.Parallel()
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatalf("the proof opens its panes on a tmux server of its own: %v", err)
	}
	if tmuxPath, err = filepath.Abs(tmuxPath); err != nil {
		t.Fatal(err)
	}
	r := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := context.Background()

	// Dispatch refuses to start with a key no project has in DISPATCH_PARENT_STATUS_RULE_PROJECTS,
	// so the rule is set on P once the rig's setup has made P.
	r.dispatch.stop()
	r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+rigP)
	r.dispatch.start()

	root := r.createIssue(rigP, "The tmux pane proof's Legion root", "")
	r.call(http.MethodPatch, "/api/v1/issues/"+root, true, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
	var child struct {
		Key    string `json:"key"`
		Status string `json:"status"`
	}
	r.call(http.MethodPost, "/api/v1/issues", false, map[string]any{
		"project": rigP, "title": "The child the architect releases", "parent": root, "actor": rigSetupActor,
	}, http.StatusCreated, &child)
	if child.Status != "triage" {
		r.call(http.MethodPatch, "/api/v1/issues/"+child.Key, true, map[string]any{"status": "triage"}, http.StatusOK, nil)
	}
	other := r.createIssue(rigP, "The tmux pane proof's second pane's issue", "")
	childStatus := func() string {
		t.Helper()
		return scratchIssueOf(t, r.dispatch.base, child.Key).Status
	}
	if got := childStatus(); got != "triage" {
		t.Fatalf("the child %s is %s before the writes, want triage", child.Key, got)
	}

	// The box: its machine identity, a DaemonExchangeAccount subject token, which the daemon's
	// own Dispatch client trades as well; the state directory; the shared bearer's file, which
	// every pane was told before; and a tmux server of the proof's own, whose socket directory is
	// short enough for a socket path.
	subject, _ := r.daemonSubject()
	stateDir := filepath.Join(r.dir, "state")
	home := filepath.Join(r.dir, "pane-home")
	for _, dir := range []string{stateDir, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	shared, err := runtime.WriteDispatchTokenFile(stateDir, r.dispatch.token, paneuser.Modes{})
	if err != nil {
		t.Fatal(err)
	}
	tmuxDir, err := os.MkdirTemp("", "tp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		kill := exec.Command(tmuxPath, "-L", "legion-"+tmuxPaneProject, "kill-server")
		kill.Env = []string{"TMUX_TMPDIR=" + tmuxDir, "PATH=" + os.Getenv("PATH")}
		_ = kill.Run()
		_ = os.RemoveAll(tmuxDir)
	})
	shim, omp := tmuxPaneScripts(t, filepath.Join(r.dir, "stand-ins"), r.bun, filepath.Join(r.root, "packages", "envoy-client", "bin", "dispatch.ts"))
	environ := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMUX_TMPDIR=" + tmuxDir, "TERM=xterm-256color",
		cipherclient.BrokerURLVar + "=" + r.broker.URL,
		cipherclient.IdentityVar + "=" + cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar + "=" + subject,
	}
	cfg := config.Config{
		StateDir: stateDir, DaemonURL: "http://127.0.0.1:9", EnvoyURL: "http://127.0.0.1:9", DispatchURL: r.url,
		DispatchTokenBroker: true, WorkerStopTimeout: 5 * time.Second, ProbeInterval: time.Minute,
	}
	launchers := map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, omp)}
	opts := tmuxOptions(cfg, tmuxPaneProject, launchers, "", shared, tmuxReads{environ: environ, tmuxPath: tmuxPath}, quietLogger())
	opts.StreamAddress = "unix://" + filepath.Join(r.dir, "no-stream.sock")
	opts.Conns = tmuxPaneNoConns{}
	opts.Executable = func() (string, error) { return shim, nil }
	rt, err := tmux.New(opts)
	if err != nil {
		t.Fatalf("build the tmux runtime as boot builds it: %v", err)
	}
	prompt := filepath.Join(r.dir, "architect.md")
	if err := os.WriteFile(prompt, []byte("You are the stand-in architect.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spawn := func(issue string) tmuxPane {
		t.Helper()
		token, err := claim.NewToken(tmuxPaneProject, issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.Spawn(ctx, runtime.SpawnSpec{
			Claim: token, Project: tmuxPaneProject, Tree: issue, Issue: issue, Role: claim.RoleArchitect,
			Generation: 1, BootToken: "boot-" + strings.ToLower(issue),
			Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
		}); err != nil {
			t.Fatalf("open the architect pane of %s: %v", issue, err)
		}
		workspace, err := tmux.WorkspaceDir(stateDir, ghrepo.Repository{}, issue)
		if err != nil {
			t.Fatal(err)
		}
		return tmuxPane{t: t, token: token, dir: filepath.Join(workspace, tmuxPaneProof)}
	}
	paneA, paneB := spawn(root), spawn(other)
	envA, envB := paneA.environment(), paneB.environment()
	sessionA := paneA.file("session")
	t.Logf("pane A %s runs session %s with %v; pane B %s", paneA.token, sessionA, dispatchNames(envA), paneB.token)

	// What the pane is told: the broker and a key of its own, never the shared bearer or the
	// box's machine token.
	for name, want := range map[string]string{
		"DISPATCH_TOKEN_BROKER": "1", cipherclient.IdentityVar: "pane", cipherclient.BrokerURLVar: r.broker.URL, "DISPATCH_URL": r.url,
	} {
		if got, _ := tmuxPaneVar(envA, name); got != want {
			t.Errorf("pane A is told %s=%q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN", cipherclient.MachineTokenFileVar} {
		if got, ok := tmuxPaneVar(envA, name); ok {
			t.Errorf("pane A is told %s=%s, want no shared bearer and no machine token", name, got)
		}
	}

	// The project's daemon publishes the root's architect: pane A's session.
	client, _ := r.daemonClient(subject)
	if err := client.PutRoleHolders(ctx, root, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: sessionA, Claim: string(paneA.token)}}); err != nil {
		t.Fatalf("publish pane A's session %s as the architect of %s: %v", sessionA, root, err)
	}
	host := []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + sessionA, "HOME=" + home}
	caller := &rigRole{home: home}
	brokerVariable := func(name string) bool {
		return name == "DISPATCH_TOKEN_BROKER" || strings.HasPrefix(name, "AGENT_SECRETS_")
	}
	none := func(string) bool { return false }
	writes := func(records []proxyRecord) []proxyRecord {
		var out []proxyRecord
		for _, record := range records {
			if record.Method != http.MethodGet && strings.Contains(record.Route, child.Key) {
				out = append(out, record)
			}
		}
		return out
	}

	// 1. Another pane's key: pane A's session proved with pane B's key is no registration the
	// broker holds, so it trades nothing, and no write reaches Dispatch.
	keyA, okA := tmuxPaneVar(envA, cipherclient.KeyDirVar)
	keyB, okB := tmuxPaneVar(envB, cipherclient.KeyDirVar)
	if !okA || !okB || keyA == keyB {
		t.Errorf("pane A's key directory %q (told: %v) and pane B's %q (told: %v) are not two of their own", keyA, okA, keyB, okB)
	} else {
		var run rigRun
		records := r.during(func() {
			run = r.command(caller, tmuxPaneEnv(envA, none, append(host, cipherclient.KeyDirVar+"="+keyB)...), "issue-update", "--issue", child.Key, "--status", "todo")
		})
		t.Logf("pane A's session with pane B's key: %s; writes to %s: %+v", run.outcome(), child.Key, writes(records))
		if run.code == 0 || len(writes(records)) != 0 {
			t.Errorf("pane A's session proved with pane B's key: %s, writes %+v; want the broker's refusal and no write", run.outcome(), writes(records))
		}
	}
	if got := childStatus(); got != "triage" {
		t.Fatalf("the child is %s after the write with another pane's key, want triage", got)
	}

	// 2. The shared bearer, as every tmux pane held it before: Dispatch refuses the move.
	var sharedRun rigRun
	sharedRecords := r.during(func() {
		sharedRun = r.command(caller, tmuxPaneEnv(envA, brokerVariable, append(host, "DISPATCH_TOKEN_FILE="+shared)...), "issue-update", "--issue", child.Key, "--status", "todo")
	})
	t.Logf("the shared bearer: %s; writes to %s: %+v", sharedRun.outcome(), child.Key, writes(sharedRecords))
	refused := slices.ContainsFunc(writes(sharedRecords), func(record proxyRecord) bool {
		return record.Scheme == "Bearer" && record.Status == http.StatusForbidden && record.Code == "STATUS_WRITE_NOT_PERMITTED"
	})
	if sharedRun.code == 0 || !refused {
		t.Errorf("the shared bearer's move: %s, writes %+v; want 403 STATUS_WRITE_NOT_PERMITTED", sharedRun.outcome(), writes(sharedRecords))
	}
	if got := childStatus(); got != "triage" {
		t.Fatalf("the child is %s after the shared bearer's write, want triage", got)
	}

	// 3. Pane A itself runs the move, as its own session.
	var stdout, stderr, exit string
	paneRecords := r.during(func() {
		if err := os.WriteFile(filepath.Join(paneA.dir, "go"), []byte(child.Key), 0o600); err != nil {
			t.Fatal(err)
		}
		exit = paneA.file("exit")
		stdout, stderr = paneA.file("stdout"), paneA.file("stderr")
	})
	t.Logf("pane A's own move: exit %s; stdout %q; stderr %q; writes to %s: %+v", exit, stdout, stderr, child.Key, writes(paneRecords))
	if exit != "0" {
		t.Errorf("pane A's `dispatch issue-update --issue %s --status todo` exited %s: %s %s", child.Key, exit, strings.TrimSpace(stdout), strings.TrimSpace(stderr))
	}
	if got := childStatus(); got != "todo" {
		t.Errorf("the child is %s after pane A's move, want todo", got)
	}
	var proven []string
	for _, record := range writes(paneRecords) {
		if record.Status != http.StatusOK || record.Token == "" {
			continue
		}
		token := r.introspect(record.Token)
		proven = append(proven, fmt.Sprintf("%s %s %s session %q", record.Method, record.Route, record.Scheme, token.Session))
		if record.Scheme != "DPoP" || token.Session != sessionA {
			t.Errorf("pane A's move reached Dispatch as %s with a token of session %q, want DPoP and pane A's session %s", record.Scheme, token.Session, sessionA)
		}
	}
	if len(proven) == 0 {
		t.Errorf("no write of pane A's move was answered 200: %+v", writes(paneRecords))
	}
	t.Logf("pane A's accepted writes: %v", proven)
}
