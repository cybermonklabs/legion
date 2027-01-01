package tmux

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
)

func writeLaunchPrompt(t *testing.T, spec runtime.SpawnSpec, host Host) string {
	t.Helper()
	prompt, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	promptFile, err := runtime.WriteSystemPrompt(host.StateDir, string(spec.Claim), prompt, paneuser.Modes{})
	if err != nil {
		t.Fatal(err)
	}
	return promptFile
}

func TestInnerCommand(t *testing.T) {
	t.Parallel()
	const promptFile = "/state/secrets/legion-omp-legion-42-architect-system-prompt.md"
	if got, want := innerCommand(nil, "/opt/oh-my-pi/18.0.3/omp", runtime.SpawnSpec{}, "", promptFile),
		"/opt/oh-my-pi/18.0.3/omp --model @default --mode rpc --append-system-prompt "+promptFile; got != want {
		t.Errorf("fresh: got %q, want %q", got, want)
	}
	const session = "01940a6e-7c1f-7d43-9b55-0d4c0e2b6f31"
	if got, want := innerCommand(nil, "/opt/oh-my-pi/18.0.3/omp", runtime.SpawnSpec{}, session, promptFile),
		"/opt/oh-my-pi/18.0.3/omp --model @default --session-id "+session+" --mode rpc --append-system-prompt "+promptFile; got != want {
		t.Errorf("fresh under a chosen session: got %q, want %q", got, want)
	}
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleArchitect} {
		resuming := runtime.SpawnSpec{Role: role, ResumeSessionFile: "/state/trees/x/.omp/s 1.jsonl"}
		if got, want := innerCommand([]string{"env", "K=v", "--"}, "/opt/oh-my-pi/18.0.3/omp", resuming, session, "/state dir/secrets/p-system-prompt.md"),
			"env 'K=v' -- /opt/oh-my-pi/18.0.3/omp --model @default --resume='/state/trees/x/.omp/s 1.jsonl' --resume-in-cwd --mode rpc --append-system-prompt '/state dir/secrets/p-system-prompt.md'"; got != want {
			t.Errorf("resumed %s: got %q, want %q", role, got, want)
		}
	}
}

func TestALaunchNamesTheModelOfItsRole(t *testing.T) {
	t.Parallel()
	const promptFile = "/state/secrets/legion-omp-legion-42-checker-system-prompt.md"
	got := innerCommand(nil, "/opt/omp", runtime.SpawnSpec{Model: "checker-model"}, "", promptFile)
	if !strings.Contains(got, " --model checker-model --mode rpc") || strings.Contains(got, "@default") {
		t.Errorf("innerCommand with the model checker-model = %q, want it to hold %q and no @default", got, " --model checker-model --mode rpc")
	}
	if quoted := innerCommand(nil, "/opt/omp", runtime.SpawnSpec{Model: "a b;c"}, "", promptFile); !strings.Contains(quoted, " --model 'a b;c'") {
		t.Errorf("innerCommand with the model a b;c = %q, want it to hold %q", quoted, " --model 'a b;c'")
	}
}

func TestShimShellCommand(t *testing.T) {
	t.Parallel()
	got := shimShellCommand(shimCommand{
		tmux:           "/usr/bin/tmux",
		socket:         "legion-omp",
		path:           "/state dir/bin:/usr/bin",
		workspace:      "/state/workspaces/LEGION-42",
		legion:         "/opt/legion/legion",
		streamAddress:  "unix:///state/worker-stream.sock",
		bootTokenFile:  "/state/secrets/legion-omp-LEGION-42-architect",
		providerEnvDir: "/state dir/secrets/provider-env",
		resumedSession: "an id",
		taskScope:      true,
		inner:          "omp --mode rpc",
	})
	want := "/usr/bin/tmux set-option -w -t \"$TMUX_PANE\" @legion_owner legion-omp && export PATH='/state dir/bin:/usr/bin' && exec /opt/legion/legion worker-shim" +
		" --path '/state dir/bin:/usr/bin' --dir /state/workspaces/LEGION-42" +
		" --connect unix:///state/worker-stream.sock --boot-token-file /state/secrets/legion-omp-LEGION-42-architect" +
		" --provider-env-dir '/state dir/secrets/provider-env' --resumed-session 'an id' --task-process-scope --freeze-writers -- omp --mode rpc"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	bare := shimCommand{tmux: "/usr/bin/tmux", socket: "legion-omp", workspace: "/w", legion: "/l", streamAddress: "unix:///s", bootTokenFile: "/t", inner: "omp"}
	if got := shimShellCommand(bare); got != "/usr/bin/tmux set-option -w -t \"$TMUX_PANE\" @legion_owner legion-omp && exec /l worker-shim --dir /w --connect unix:///s --boot-token-file /t --freeze-writers -- omp" {
		t.Errorf("no PATH, no provider keys: got %q", got)
	}
	for _, tc := range []struct {
		name    string
		paneEnv func(launcher string) map[string]string
		environ func(launcher string) []string
		path    func(f *fakeServerRuntime, launcher string) string
	}{
		{
			name: "pane_env's PATH",
			paneEnv: func(launcher string) map[string]string {
				return map[string]string{"PATH": launcher + ":/opt/toolchain/bin:/usr/bin"}
			},
			path: func(_ *fakeServerRuntime, launcher string) string { return launcher + ":/opt/toolchain/bin:/usr/bin" },
		},
		{
			name: "the daemon's own",
			path: func(f *fakeServerRuntime, launcher string) string { return launcher + ":" + f.paneEnv["PATH"] },
		},
		{
			name: "pane_env's PATH that names the launcher directory again, which leads once",
			paneEnv: func(launcher string) map[string]string {
				return map[string]string{"PATH": launcher + ":/opt/toolchain/bin:" + launcher + ":/usr/bin"}
			},
			path: func(_ *fakeServerRuntime, launcher string) string { return launcher + ":/opt/toolchain/bin:/usr/bin" },
		},
		{
			name: "the daemon's own PATH led by the launcher directory, which leads once",
			environ: func(launcher string) []string {
				return []string{"PATH=" + launcher + ":/opt/go/bin:/usr/bin"}
			},
			path: func(_ *fakeServerRuntime, launcher string) string { return launcher + ":/opt/go/bin:/usr/bin" },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			launcher := workerbin.LauncherDir(stateDir)
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
				o.StateDir = stateDir
				if tc.paneEnv != nil {
					o.PaneEnv = tc.paneEnv(launcher)
				}
				if tc.environ != nil {
					o.Environ = tc.environ(launcher)
				}
			})
			spec := f.spec(t, claim.RoleTester)
			if _, err := f.Spawn(context.Background(), spec); err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			command, path := f.paneCommand(t), tc.path(f, launcher)
			for _, want := range []string{"export PATH=" + shellprefix.Word(path) + " && ", " --path " + shellprefix.Word(path) + " "} {
				if !strings.Contains(command, want) {
					t.Errorf("the pane's command = %q, want %q in it", command, want)
				}
			}
			for _, pair := range f.pairs(t) {
				if strings.HasPrefix(pair, "PATH=") {
					t.Errorf("PATH rode a -e pair: %q", pair)
				}
			}
		})
	}
}
