package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The secrets broker's airlock proxy URL carries the grant `agent-secrets` opened for the daemon,
// as its password, and every process of the host can read a tmux client's argv while it runs. A
// daemon started inside `agent-secrets NAME -- legion start` holds that URL in HTTPS_PROXY and
// https_proxy, and each such start opens a grant of its own, so the private server an earlier
// daemon forked holds another. Neither the scrub of that server's tables nor a launch puts the
// URL on tmux's command line, and the server's global table, which every pane inherits, holds
// neither name: the pane's agent is given the proxy as a file (config.MaterializeProviderKeys,
// read by the shim's --provider-env-dir). The rig records every argv the runtime hands tmux, and
// a scrub and a launch hand it some.
func TestRealTmuxPutsTheAirlockProxyOnNoTmuxArgv(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const grant = "airlock-grant-7d1e"
	proxy := func(grant string) string { return "http://agent-secrets:" + grant + "@127.0.0.1:47123" }
	environ := slices.DeleteFunc(slices.Clone(r.environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(name, "HTTPS_PROXY") || strings.EqualFold(name, "HTTP_PROXY")
	})
	under := func(grant string) func(*Options) {
		return func(o *Options) {
			o.Environ = append(slices.Clone(environ), "HTTPS_PROXY="+proxy(grant), "https_proxy="+proxy(grant))
		}
	}
	if _, err := r.newRuntime(under("earlier-grant-0c4a")).ensureSession(ctx); err != nil {
		t.Fatalf("make the private session under an earlier daemon's grant: %v", err)
	}
	rt := r.newRuntime(under(grant))
	if _, err := rt.ScrubServerEnvironment(ctx); err != nil {
		t.Fatalf("ScrubServerEnvironment: %v", err)
	}
	if _, err := rt.Spawn(ctx, r.spec("LEGION-8", "LEGION-8", claim.RoleArchitect)); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	argvs := r.recorded()
	if !slices.ContainsFunc(argvs, func(argv []string) bool { return slices.Contains(argv, "new-window") }) {
		t.Fatalf("UNKNOWN: the rig recorded no launch among %d tmux argvs, so it read no launch's command line", len(argvs))
	}
	for _, argv := range argvs {
		if slices.ContainsFunc(argv, func(word string) bool { return strings.Contains(word, grant) }) {
			t.Errorf("a tmux argv carries the airlock proxy's grant: %s", strings.ReplaceAll(strings.Join(argv, " "), grant, "<grant>"))
		}
	}
	globals := environmentOf(t, rt, globalTable)
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		if _, held := globals[name]; held {
			t.Errorf("the server's global table holds %s, which every pane would inherit", name)
		}
	}
}

// The daemon's own tmux clients, and the private server one of them forks, run as the daemon's
// own Unix user, so they carry that user's HOME, USER and LOGNAME and never the pane user's: tmux
// runs the bootstrap window's command under its default-shell, which it takes from the SHELL of
// the client that starts the server, and such a shell reads startup files under HOME — files the
// pane user writes. The bootstrap window is given its command as argv words (`/bin/sh -c
// 'sleep 3600'`), so no user shell runs it at all.
//
// The row stands a shell of its own in for the operator's: it records the HOME it ran under and
// then execs /bin/sh, so a bootstrap window that ran it leaves the file behind.
func TestRealTmuxTheBootstrapWindowRunsAsTheDaemonsOwnUser(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	account := thisAccount(t)
	ran := filepath.Join(r.dir, "operator-shell-ran")
	shellStandin := filepath.Join(r.dir, "operator-shell")
	if err := execfile.Write(shellStandin, []byte("#!/bin/sh\nprintf '%s' \"$HOME\" > "+ran+"\nexec /bin/sh \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(r.dir, "daemon-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	daemonsOwn := map[string]string{"HOME": home, "USER": "legion-daemon", "LOGNAME": "legion-daemon"}
	environ := slices.DeleteFunc(slices.Clone(r.environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		_, own := daemonsOwn[name]
		return own || name == "SHELL"
	})
	environ = append(environ, "SHELL="+shellStandin)
	for name, value := range daemonsOwn {
		environ = append(environ, name+"="+value)
	}
	rt := r.newRuntime(func(o *Options) {
		o.Environ, o.PaneUser = environ, paneUserOf(t, account, &recordingSwitch{}, "")
	})
	if account.Home == home {
		t.Fatalf("the pane user's home is the daemon's own %s, so this row proves nothing", home)
	}

	if _, err := rt.ensureSession(ctx); err != nil {
		t.Fatalf("make the private session: %v", err)
	}

	pid, err := strconv.Atoi(r.mustTmux("list-panes", "-t", rt.Socket()+":"+bootstrapWindow, "-F", "#{pane_pid}"))
	if err != nil {
		t.Fatalf("read the bootstrap window's pane pid: %v", err)
	}
	env := paneProcessEnviron(t, pid, "sh", "sleep")
	for name, want := range daemonsOwn {
		if got := env[name]; got != want {
			t.Errorf("the bootstrap window ran with %s=%q, want the daemon's own %q", name, got, want)
		}
	}
	if got, err := os.ReadFile(ran); err == nil {
		t.Errorf("the bootstrap window ran the operator's shell, which read HOME=%q; want the explicit /bin/sh of the window's argv", got)
	}
}

// A server forked by a daemon whose environment lacked one of tmux's `update-environment` names
// records `unset NAME;` in the session it makes: a marker that carries no value and keeps every
// pane the session opens from inheriting what the global table holds. The scrub clears each
// marker of a name the pane environment carries, so a pane of a daemon that holds the name is
// told the daemon's own value.
func TestRealTmuxScrubClearsTheSessionsUnsetMarkers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const display = ":9"
	without := slices.DeleteFunc(slices.Clone(r.environ), func(entry string) bool {
		return strings.HasPrefix(entry, "DISPLAY=")
	})
	// The daemon that forked the server carried no DISPLAY, so the session it made holds the
	// marker: tmux copies each `update-environment` name from the client that creates a session,
	// and marks the ones that client does not carry.
	older := r.newRuntime(func(o *Options) { o.Environ = without })
	if _, err := older.ensureSession(ctx); err != nil {
		t.Fatalf("make the private session: %v", err)
	}
	session := older.Socket()
	if dump := r.mustTmux("show-environment", "-s", "-t", session); !strings.Contains(dump, "unset DISPLAY;") {
		t.Fatalf("the session table is %q, want it to mark DISPLAY unset", dump)
	}

	rt := r.newRuntime(func(o *Options) { o.Environ = append(slices.Clone(without), "DISPLAY="+display) })
	if _, err := rt.ScrubServerEnvironment(ctx); err != nil {
		t.Fatalf("ScrubServerEnvironment: %v", err)
	}

	pid, err := strconv.Atoi(r.mustTmux("new-window", "-d", "-P", "-F", "#{pane_pid}", "-t", session, "sleep 300"))
	if err != nil {
		t.Fatalf("open a window on the scrubbed server: %v", err)
	}
	if got := paneProcessEnviron(t, pid, "sh", "sleep")["DISPLAY"]; got != display {
		t.Errorf("a window opened after the scrub holds DISPLAY=%q, want the daemon's own %q", got, display)
	}
}

// A daemon Bazel starts holds the exported bash function Bazel's test setup gives every test
// (bazelRlocation), and so does every pane it opens. tmux 3.4 and 3.5a print the function's `$SUB`
// differently (valueEscape), and the scrub reads it back at the daemon's own value from either.
// The row carries the function itself rather than counting on the runner's environment to: the
// server is forked under an environment whose function an earlier daemon changed, so the scrub
// sets it and checks the table it reads back; then a daemon that holds one more name scrubs the
// same server again, setting that name and checking the function it leaves alone. A window opened
// afterwards, whose command tmux runs with no shell between, holds the function byte for byte.
func TestRealTmuxScrubKeepsAnExportedBashFunctionAtTheDaemonsValue(t *testing.T) {
	t.Parallel()
	const name = "BASH_FUNC_rlocation%%"
	r := newRig(t)
	ctx := testwait.Context(t)
	base := slices.DeleteFunc(slices.Clone(r.environ), func(entry string) bool {
		return strings.HasPrefix(entry, name+"=") || strings.HasPrefix(entry, "ERRANDS_LEDGER=")
	})
	earlier := strings.Replace(bazelRlocation, "$SUB", "$EARLIER_SUB", 1)
	forked := r.newRuntime(func(o *Options) { o.Environ = append(slices.Clone(base), name+"="+earlier) })
	if _, err := forked.ensureSession(ctx); err != nil {
		t.Fatalf("make the private session: %v", err)
	}
	session := forked.Socket()

	rt := r.newRuntime(func(o *Options) { o.Environ = append(slices.Clone(base), name+"="+bazelRlocation) })
	if _, err := rt.ScrubServerEnvironment(ctx); err != nil {
		t.Fatalf("ScrubServerEnvironment over a server holding an earlier function: %v", err)
	}
	if got := environmentOf(t, rt, globalTable)[name]; got != bazelRlocation {
		t.Errorf("the global table holds %s = %q after the scrub, want the daemon's own %q", name, got, bazelRlocation)
	}

	more := r.newRuntime(func(o *Options) {
		o.Environ = append(slices.Clone(base), name+"="+bazelRlocation, "ERRANDS_LEDGER=/opt/errands/ledger")
	})
	removed, err := more.ScrubServerEnvironment(ctx)
	if err != nil {
		t.Fatalf("ScrubServerEnvironment over a server holding the daemon's function: %v", err)
	}
	if slices.Contains(removed, name) {
		t.Errorf("the scrub removed %s, which the pane environment carries (removed %q)", name, removed)
	}
	globals := environmentOf(t, more, globalTable)
	if got := globals[name]; got != bazelRlocation {
		t.Errorf("the global table holds %s = %q after the second scrub, want the daemon's own %q", name, got, bazelRlocation)
	}
	if got := globals["ERRANDS_LEDGER"]; got != "/opt/errands/ledger" {
		t.Errorf("the global table holds ERRANDS_LEDGER = %q after the second scrub, want the daemon's own /opt/errands/ledger", got)
	}

	pid, err := strconv.Atoi(r.mustTmux("new-window", "-d", "-P", "-F", "#{pane_pid}", "-t", session, "sleep", "300"))
	if err != nil {
		t.Fatalf("open a window on the scrubbed server: %v", err)
	}
	if got := paneProcessEnviron(t, pid, "sleep")[name]; got != bazelRlocation {
		t.Errorf("a window opened after the scrub holds %s = %q, want the daemon's own %q", name, got, bazelRlocation)
	}
}

// paneProcessEnviron is the environment of the pane process pid once it runs its own command,
// whose argv[0] is one of commands: tmux reports a pane's pid at the fork, and until that child
// execs it is a copy of the server, carrying the environment the client that started the server
// carried (the launch waits the same wait, awaitPaneCommand).
func paneProcessEnviron(t *testing.T, pid int, commands ...string) map[string]string {
	t.Helper()
	testwait.Until(t, "pane process "+strconv.Itoa(pid)+" to run its own command", paced(costlyPace, func() (int, bool) {
		argv := procCmdline(pid)
		return pid, len(argv) > 0 && slices.Contains(commands, filepath.Base(argv[0]))
	}))
	return procEnviron(t, pid)
}
