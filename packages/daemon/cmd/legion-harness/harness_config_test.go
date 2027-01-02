package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
)

func TestHarnessConfigReadsTheRecordAndOutputDirs(t *testing.T) {
	t.Parallel()
	cfgFile := writeFile(t, "dirs.yaml", "harness:\n  record_dir: /configured-records\n  output_dir: /configured-output\n  executor:\n    tool_user: configured-user\n")
	old := writeFile(t, "old-dirs.yaml", "harness:\n  executor:\n    dir: /old-records\n")
	for _, cmd := range []func(io.Writer, io.Writer) *cobra.Command{newHarnessRunCommand, newHarnessExecutorCommand} {
		for _, flags := range [][]string{nil, {"--record-dir", "/flag-records", "--output-dir", "/flag-output", "--tool-user", "flag-user"}} {
			c := cmd(io.Discard, io.Discard)
			args := append([]string{"--config", cfgFile}, flags...)
			if err := c.ParseFlags(args); err != nil {
				t.Fatal(err)
			}
			if err := c.PreRunE(c, nil); err != nil {
				t.Fatal(err)
			}
			wantRecord, wantOutput, wantUser := "/configured-records", "/configured-output", "configured-user"
			if len(flags) != 0 {
				wantRecord, wantOutput, wantUser = "/flag-records", "/flag-output", "flag-user"
			}
			for flag, want := range map[string]string{"record-dir": wantRecord, "output-dir": wantOutput, "tool-user": wantUser} {
				if got, err := c.Flags().GetString(flag); err != nil || got != want {
					t.Errorf("%s --%s = %q, %v; want %q", c.Name(), flag, got, err, want)
				}
			}
		}
		code, _, stderr := harnessRun(t, cmd(io.Discard, io.Discard).Name(), "--config", old)
		if code != 1 || !strings.Contains(stderr, "field dir not found") {
			t.Errorf("harness.executor.dir: exit %d, stderr %q; want unknown key", code, stderr)
		}
	}
}

// Control: without the capability check the executor serves instead of rejecting nobody.
func TestHarnessToolUserChecksAtStart(t *testing.T) {
	t.Parallel()
	r := newHarnessDirsRig(t)
	const missingUser = "legion-test-no-such-tool-user-a15b"
	for _, command := range []struct {
		name, listen string
		flags        []string
	}{
		{"run", "--listen", r.runFlags},
		{"executor", "--executor-listen", []string{"--executor-id", "tool-user-check", "--executor-token-file", r.tokenFile}},
	} {
		t.Run(command.name, func(t *testing.T) {
			for _, tc := range []struct{ name, user, reason string }{
				{"unknown user", missingUser, "unknown user"},
				{"cannot switch Unix user", "nobody", "CAP_SETUID"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.user == "nobody" && os.Geteuid() == 0 {
						t.Skip("root can switch Unix users")
					}
					ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
					defer cancel()
					args := []string{command.name, command.listen, "127.0.0.1:0", "--postgres-dsn-file", r.dsnFile,
						"--toolwrap", r.toolwrap, "--tool-user", tc.user}
					cmd := exec.CommandContext(ctx, harnessExecutable(t), append(args, command.flags...)...)
					cmd.Env = append(os.Environ(), testMainEnv+"=1", "XDG_CACHE_HOME="+r.cache)
					out, err := cmd.CombinedOutput()
					text := string(out)
					if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(text, "--tool-user") ||
						!strings.Contains(text, tc.user) || !strings.Contains(text, tc.reason) {
						t.Fatalf("harness %s: %v, %s; want exit 1 naming --tool-user %s and %s", command.name, err, out, tc.user, tc.reason)
					}
				})
			}
		})
	}
}

func TestHarnessExecutorCallTimeoutConfig(t *testing.T) {
	t.Parallel()
	cfg := writeFile(t, "timeout.yaml", "harness:\n  driver:\n    executor_call_timeout: 125ms\n")
	for _, newCommand := range []func(io.Writer, io.Writer) *cobra.Command{newHarnessRunCommand, newHarnessDriverCommand} {
		for _, tc := range []struct {
			args []string
			want time.Duration
		}{
			{nil, 10 * time.Second},
			{[]string{"--config", cfg}, 125 * time.Millisecond},
			{[]string{"--config", cfg, "--executor-call-timeout", "250ms"}, 250 * time.Millisecond},
		} {
			cmd := newCommand(io.Discard, io.Discard)
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			if err := cmd.PreRunE(cmd, nil); err != nil {
				t.Fatal(err)
			}
			if got, err := cmd.Flags().GetDuration("executor-call-timeout"); err != nil || got != tc.want {
				t.Errorf("%s %v: executor-call-timeout = %v, %v; want %v", cmd.Name(), tc.args, got, err, tc.want)
			}
		}
	}
}

func TestHarnessMaxModelStepsConfig(t *testing.T) {
	t.Parallel()
	valid := writeFile(t, "steps.yaml", "harness:\n  max_model_steps: 2000\n")
	zero := writeFile(t, "zero.yaml", "harness:\n  max_model_steps: 0\n")
	fraction := writeFile(t, "fraction.yaml", "harness:\n  max_model_steps: 1.5\n")
	null := writeFile(t, "null.yaml", "harness:\n  max_model_steps: null\n")
	for _, newCommand := range []func(io.Writer, io.Writer) *cobra.Command{newHarnessRunCommand, newHarnessDriverCommand} {
		for _, tc := range []struct {
			args []string
			want int
		}{
			{nil, 5000},
			{[]string{"--config", valid}, 2000},
			{[]string{"--config", valid, "--max-model-steps", "1200"}, 1200},
			{[]string{"--config", zero}, 0},
			{[]string{"--max-model-steps", "0"}, 0},
			{[]string{"--max-model-steps", "-1"}, 0},
			{[]string{"--config", fraction}, 0},
			{[]string{"--config", null}, 0},
		} {
			cmd := newCommand(io.Discard, io.Discard)
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			err := cmd.PreRunE(cmd, nil)
			if tc.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "--max-model-steps must be positive") {
					t.Fatalf("%s %v: got %v; want rejection of a non-positive step limit", cmd.Name(), tc.args, err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := cmd.Flags().GetInt("max-model-steps"); err != nil || got != tc.want {
				t.Fatalf("%s %v: step limit %d, %v; want %d", cmd.Name(), tc.args, got, err, tc.want)
			}
		}
	}
}

func TestHarnessMaxActiveDescendantsConfig(t *testing.T) {
	t.Parallel()
	valid := writeFile(t, "descendants.yaml", "harness:\n  max_active_descendants: 2\n")
	rows := []struct {
		args []string
		want int
	}{
		{nil, 32},
		{[]string{"--config", valid}, 2},
		{[]string{"--config", valid, "--max-active-descendants", "3"}, 3},
	}
	for _, invalid := range []string{"0", "-1", "1.5", "null", "unbounded", `"2"`} {
		file := writeFile(t, "descendants-invalid.yaml", "harness:\n  max_active_descendants: "+invalid+"\n")
		rows = append(rows, struct {
			args []string
			want int
		}{[]string{"--config", file}, 0},
			struct {
				args []string
				want int
			}{[]string{"--max-active-descendants", invalid}, 0})
	}
	for _, newCommand := range []func(io.Writer, io.Writer) *cobra.Command{newHarnessRunCommand, newHarnessDriverCommand} {
		for _, tc := range rows {
			cmd := newCommand(io.Discard, io.Discard)
			err := cmd.ParseFlags(tc.args)
			if err == nil {
				err = cmd.PreRunE(cmd, nil)
			}
			if tc.want == 0 {
				if err == nil {
					t.Fatalf("%s %v accepted an invalid descendant limit", cmd.Name(), tc.args)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s %v: %v", cmd.Name(), tc.args, err)
			}
			if got, err := cmd.Flags().GetInt("max-active-descendants"); err != nil || got != tc.want {
				t.Fatalf("%s %v: descendant limit %d, %v; want %d", cmd.Name(), tc.args, got, err, tc.want)
			}
		}
	}
}

func TestHarnessToolUserRefusesRoot(t *testing.T) {
	// Not parallel: the test temporarily replaces the account, group and capability checks for the process.
	const alias, control = "legion-test-root-alias", "legion-test-uid-control"
	const capabilities = "the test's capability check ran"
	accounts := map[string]string{alias: "0", control: "21003"}
	lookup, groups, check := lookupHarnessToolUser, lookupHarnessToolGroups, checkToolUserCapabilities
	lookupHarnessToolUser = func(name string) (*user.User, error) {
		if uid, ok := accounts[name]; ok {
			return &user.User{Username: name, Uid: uid, Gid: "21003"}, nil
		}
		return lookup(name)
	}
	lookupHarnessToolGroups = func(u *user.User) ([]string, error) {
		if _, ok := accounts[u.Username]; ok {
			return []string{"21003", "21004"}, nil
		}
		return groups(u)
	}
	checkToolUserCapabilities = func() error { return errors.New(capabilities) }
	t.Cleanup(func() {
		lookupHarnessToolUser, lookupHarnessToolGroups, checkToolUserCapabilities = lookup, groups, check
	})
	next := map[string]struct{ check, stderr string }{
		"run":      {"the capability check", capabilities},
		"executor": {"the capability check", capabilities},
		"driver":   {"the DSN file check", "--postgres-dsn-file names no file"},
	}
	for _, command := range []string{"run", "driver", "executor"} {
		t.Run(command, func(t *testing.T) {
			after := next[command]
			for _, name := range []string{"root", alias, control} {
				t.Run(name, func(t *testing.T) {
					code, _, stderr := harnessRun(t, command, "--tool-user", name)
					refused := code == 1 && strings.Contains(stderr, "--tool-user") &&
						strings.Contains(stderr, `"`+name+`"`) && strings.Contains(stderr, "uid 0 is not allowed")
					reached := code == 1 && strings.Contains(stderr, after.stderr)
					switch {
					case name == control && !reached:
						t.Fatalf("a non-root tool user did not pass the identity check and reach %s: %s --tool-user %s exited %d: %s", after.check, command, name, code, stderr)
					case name != control && reached:
						t.Fatalf("a uid-0 tool user passed the identity check and reached %s: %s --tool-user %s exited %d: %s", after.check, command, name, code, stderr)
					case name != control && !refused:
						t.Fatalf("a uid-0 tool user was not refused for its uid: %s --tool-user %s exited %d: %s", command, name, code, stderr)
					}
				})
			}
		})
	}
}

// An account whose primary group or a supplementary group is root's would give its tools every
// root-owned file that is group-readable, so each command that takes --tool-user refuses it before
// checking capabilities. Control: a non-root account with no root group (the third alias) passes
// the identity check and reaches the next one, so the refusal is not of every alias.
func TestHarnessToolUserRefusesRootGroup(t *testing.T) {
	// Not parallel: the test temporarily replaces the account and group lookups for the process.
	accounts := map[string]struct {
		gid    string
		groups []string
		want   string
	}{
		"legion-test-root-gid":   {"0", []string{"0"}, "gid 0 is not allowed"},
		"legion-test-root-group": {"21003", []string{"21003", "0"}, "group 0 is not allowed"},
		"legion-test-no-root":    {"21003", []string{"21003", "21004"}, ""},
	}
	lookup, groups := lookupHarnessToolUser, lookupHarnessToolGroups
	lookupHarnessToolUser = func(name string) (*user.User, error) {
		if a, ok := accounts[name]; ok {
			return &user.User{Username: name, Uid: "21003", Gid: a.gid}, nil
		}
		return lookup(name)
	}
	lookupHarnessToolGroups = func(u *user.User) ([]string, error) {
		if a, ok := accounts[u.Username]; ok {
			return a.groups, nil
		}
		return groups(u)
	}
	t.Cleanup(func() { lookupHarnessToolUser, lookupHarnessToolGroups = lookup, groups })
	for _, command := range []string{"run", "driver", "executor"} {
		t.Run(command, func(t *testing.T) {
			for name, a := range accounts {
				t.Run(name, func(t *testing.T) {
					code, _, stderr := harnessRun(t, command, "--tool-user", name)
					refused := strings.Contains(stderr, "--tool-user") && strings.Contains(stderr, `"`+name+`"`) &&
						strings.Contains(stderr, "is not allowed")
					switch {
					case a.want == "" && refused:
						t.Fatalf("a tool user with no root group was refused: %s --tool-user %s exited %d: %s", command, name, code, stderr)
					case a.want != "" && (code != 1 || !refused || !strings.Contains(stderr, a.want)):
						t.Fatalf("a root-group tool user was accepted: %s --tool-user %s exited %d: %s", command, name, code, stderr)
					}
				})
			}
		})
	}
}

// The commands read the DSN file from --config unless a flag names another one.
// Control: if loading the configuration overwrites explicit flags, the second run names the
// file's DSN path instead of the flag's.
func TestAHarnessFlagWinsOverTheConfigFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fromFile, fromFlag := dir+"/dsn-from-config", dir+"/dsn-from-flag"
	token := writeFile(t, "token", "secret\n")
	cfg := writeFile(t, "harness.yaml", "harness:\n  postgres_dsn_file: "+fromFile+"\n  executor:\n    id: ex1\n    token_file: "+token+"\n    listen: 127.0.0.1:0\n")
	commands := map[string][]string{
		"migrate":  {},
		"driver":   {},
		"executor": {},
		"gateway":  {"--stdio", "--stdio-actor", "person:a@example.com"},
		"run":      {"--stdio", "--stdio-actor", "person:a@example.com"},
	}
	for command, extra := range commands {
		code, _, stderr := harnessRun(t, append([]string{command, "--config", cfg}, extra...)...)
		if code != 1 || !strings.Contains(stderr, fromFile) {
			t.Errorf("legion-harness %s --config = %d, stderr %q; want the DSN file of the config, %s, read", command, code, stderr, fromFile)
		}
		code, _, stderr = harnessRun(t, append([]string{command, "--config", cfg, "--postgres-dsn-file", fromFlag}, extra...)...)
		if code != 1 || !strings.Contains(stderr, fromFlag) || strings.Contains(stderr, fromFile) {
			t.Errorf("legion-harness %s --config --postgres-dsn-file = %d, stderr %q; want the flag's DSN file, %s, read", command, code, stderr, fromFlag)
		}
	}
	code, _, stderr := harnessRun(t, "migrate", "--config", writeFile(t, "bad.yaml", "harness:\n  postgres_dns_file: x\n"))
	if code != 1 || !strings.Contains(stderr, "postgres_dns_file") {
		t.Errorf("legion-harness migrate with a misspelled key = %d, stderr %q; want the key refused", code, stderr)
	}
}

func TestHarnessConfigActors(t *testing.T) {
	t.Parallel()
	missing := t.TempDir() + "/missing-dsn"
	token := writeFile(t, "token", "secret\n")
	const stdio = "  stdio_actor: person:a@example.com\n"
	callers := "  gateway:\n    listen: 127.0.0.1:0\n    callers:\n      - actor: person:a@example.com\n        token_file: " + token + "\n"
	invalidCaller := callers + "      - actor: invalid\n        token_file: " + token + "\n"
	const invalidOperator = stdio + "  operators: [a@example.com, Invalid@example.com]\n"
	cases := []struct {
		name   string
		config string
		flags  []string
		stderr string
	}{
		{"stdio actor from YAML", stdio, []string{"--stdio"}, missing},
		{"stdio actor flag replaces YAML", "  stdio_actor: invalid\n", []string{"--stdio", "--stdio-actor", "person:a@example.com"}, missing},
		{"callers from YAML", callers, nil, missing},
		{"service name is separate from the YAML token path", strings.Replace(callers, "person:a@example.com", "service:api=e2e", 1), nil, missing},
		{"every caller in YAML is used", invalidCaller, nil, `--caller "invalid"`},
		{"caller flag replaces YAML list", invalidCaller, []string{"--caller", "service:api=" + token}, missing},
		{"every operator in YAML is used", invalidOperator, []string{"--stdio"}, `--operator "Invalid@example.com"`},
		{"operator flag replaces YAML list", invalidOperator, []string{"--stdio", "--operator", "op@example.com"}, missing},
		{"removed gateway token key", callers + "    token_file: " + token + "\n", []string{"--caller", "service:api=" + token}, "field token_file not found"},
	}
	for _, command := range []string{"run", "gateway"} {
		for _, tc := range cases {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				cfg := writeFile(t, "harness.yaml", "harness:\n  postgres_dsn_file: "+missing+"\n"+tc.config)
				code, stdout, stderr := harnessRun(t, append([]string{command, "--config", cfg}, tc.flags...)...)
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.stderr) {
					t.Errorf("exit %d, stdout %q, stderr %q; want exit 1, empty stdout and stderr containing %q", code, stdout, stderr, tc.stderr)
				}
			})
		}
	}
}

func TestReservedActorRefused(t *testing.T) {
	t.Parallel()
	missing := t.TempDir() + "/missing-dsn"
	token := writeFile(t, "token", "secret\n")
	for _, tc := range []struct {
		source, config, flag string
		flags                []string
	}{
		{"stdio flag", "", "--stdio-actor", []string{"--stdio", "--stdio-actor", "service:unrecorded"}},
		{"listener flag", "", "--caller", []string{"--listen", "127.0.0.1:0", "--caller", "service:unrecorded=" + token}},
		{"stdio config", "  stdio_actor: service:unrecorded\n", "--stdio-actor", []string{"--stdio"}},
		{"listener config", "  gateway:\n    listen: 127.0.0.1:0\n    callers:\n      - actor: service:unrecorded\n        token_file: " + token + "\n", "--caller", nil},
		{"operators", "  stdio_actor: person:a@example.com\n  operators: ['service:unrecorded']\n", "--operator", []string{"--stdio"}},
	} {
		for _, command := range []string{"run", "gateway"} {
			t.Run(command+"/"+tc.source, func(t *testing.T) {
				cfg := writeFile(t, "harness.yaml", "harness:\n  postgres_dsn_file: "+missing+"\n"+tc.config)
				args := append([]string{command, "--config", cfg}, tc.flags...)
				code, stdout, stderr := harnessRun(t, args...)
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.flag+` "service:unrecorded"`) {
					t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the marker in %s", code, stdout, stderr, tc.flag)
				}
			})
		}
	}
}

// A credential reaches tools only through --tool-secret-env, which masks it in their output. The
// same name also given to --tool-env is refused, so its value cannot reach a tool unmasked by that
// route. Control: the name given to --tool-secret-env alone is accepted and stays out of ToolEnv.
func TestHarnessToolSecretEnvRefusesAToolEnvName(t *testing.T) {
	// Not parallel: t.Setenv sets the credential for the whole process.
	const name, value = "LEGION_TEST_TOOL_SECRET", "a-credential-value"
	t.Setenv(name, value)
	for _, newCommand := range []func(io.Writer, io.Writer) *cobra.Command{newHarnessRunCommand, newHarnessDriverCommand} {
		cmd := newCommand(io.Discard, io.Discard)
		if usage := cmd.Flags().Lookup("tool-env").Usage; !strings.Contains(usage, "not for credentials: use --tool-secret-env") {
			t.Errorf("%s --tool-env help %q does not send credentials to --tool-secret-env", cmd.Name(), usage)
		}
	}
	logger := slog.New(slog.DiscardHandler)
	flags := driverFlags{
		routeFlags:    routeFlags{agentsDir: t.TempDir(), models: &agentdef.ModelTable{}},
		toolEnv:       []string{"PATH=/usr/bin:/bin"},
		toolSecretEnv: []string{name},
	}
	cfg, err := flags.config(nil, nil, nil, logger)
	if err != nil || cfg.ToolSecrets[name] != value {
		t.Fatalf("--tool-secret-env %s alone: secrets %v, error %v; want the value registered", name, cfg.ToolSecrets, err)
	}
	if _, plain := cfg.ToolEnv[name]; plain {
		t.Fatalf("--tool-secret-env %s also put the value in the unmasked tool environment %v", name, cfg.ToolEnv)
	}
	flags.toolEnv = append(flags.toolEnv, name+"="+value)
	if _, err := flags.config(nil, nil, nil, logger); err == nil ||
		!strings.Contains(err.Error(), name+" is set by both --tool-env and --tool-secret-env") {
		t.Fatalf("%s given to both --tool-env and --tool-secret-env: got %v; want a refusal naming both flags", name, err)
	}
}

// The message-turn keys reach the gateway's and the driver's flags from one source. The relay and
// the role owner go together, each a service and never the same one, and a reply writer needs
// them, a Dispatch URL that Post sends to and a machine identity that trades for each session's
// token. Control: a valid configuration is accepted and names both actors.
func TestHarnessMessageTurnsConfig(t *testing.T) {
	t.Parallel()
	cfg := writeFile(t, "turns.yaml", "harness:\n  message_turns:\n    relay_actor: service:envoy\n    role_owner: service:legion-harness\n"+
		"    dispatch_url: https://dispatch.example\n")
	for _, newCommand := range []func(io.Writer, io.Writer) *cobra.Command{newHarnessRunCommand, newHarnessDriverCommand, newHarnessGatewayCommand} {
		cmd := newCommand(io.Discard, io.Discard)
		if err := cmd.ParseFlags([]string{"--config", cfg}); err != nil {
			t.Fatal(err)
		}
		if err := cmd.PreRunE(cmd, nil); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"relay-actor": "service:envoy", "role-owner": "service:legion-harness", "reply-dispatch-url": "https://dispatch.example"}
		if cmd.Name() == "gateway" {
			delete(want, "reply-dispatch-url")
			if cmd.Flags().Lookup("reply-dispatch-url") != nil {
				t.Errorf("the gateway takes --reply-dispatch-url, which only a driver uses")
			}
		}
		for flag, value := range want {
			if got, err := cmd.Flags().GetString(flag); err != nil || got != value {
				t.Errorf("%s --%s = %q, %v; want %q from harness.message_turns", cmd.Name(), flag, got, err, value)
			}
		}
	}
	trades := func(name string) string {
		return map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "kubernetes", "AGENT_SECRETS_URL": "https://broker.example"}[name]
	}
	tokenFile := func(name string) string {
		return map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "token-file"}[name]
	}
	for _, tc := range []struct {
		name   string
		flags  messageTurnFlags
		getenv func(string) string
		refuse string
		keyed  bool
	}{
		{"no flag", messageTurnFlags{}, trades, "", false},
		{"relay alone", messageTurnFlags{relayActor: "service:envoy"}, trades, "together", false},
		{"role owner alone", messageTurnFlags{roleOwner: "service:legion-harness"}, trades, "together", false},
		{"no relay", messageTurnFlags{roleOwner: "service:legion-harness", dispatchURL: "https://dispatch.example"}, trades, "together", false},
		{"no role owner", messageTurnFlags{relayActor: "service:envoy", dispatchURL: "https://dispatch.example"}, trades, "together", false},
		{"no reply writer", messageTurnFlags{relayActor: "service:envoy", roleOwner: "service:legion-harness"}, trades, "", false},
		{"the relay is the role owner", messageTurnFlags{relayActor: "service:envoy", roleOwner: "service:envoy"}, trades, "both name service:envoy", false},
		{"a person relays", messageTurnFlags{relayActor: "person:a@example.com", roleOwner: "service:legion-harness"}, trades, "must name a service", false},
		{"a reply writer without actors", messageTurnFlags{dispatchURL: "https://dispatch.example"}, trades, "needs --relay-actor", false},
		{"plain http to another host", messageTurnFlags{relayActor: "service:envoy", roleOwner: "service:legion-harness", dispatchURL: "http://dispatch.example"}, trades, "neither https", false},
		{"one session's token file", messageTurnFlags{relayActor: "service:envoy", roleOwner: "service:legion-harness", dispatchURL: "https://dispatch.example"}, tokenFile, "one session's token", false},
		{"valid", messageTurnFlags{relayActor: "service:envoy", roleOwner: "service:legion-harness", dispatchURL: "https://dispatch.example"}, trades, "", true},
	} {
		actors, err := tc.flags.actors()
		var turns driver.MessageTurns
		if err == nil {
			turns, err = tc.flags.messageTurns(actors, tc.getenv)
		}
		switch {
		case tc.refuse == "" && err != nil:
			t.Errorf("%s: refused %v; want the harness to start", tc.name, err)
		case tc.refuse != "" && (err == nil || !strings.Contains(err.Error(), tc.refuse)):
			t.Errorf("%s: got %v; want a refusal that says %q", tc.name, err, tc.refuse)
		case err == nil && turns.KeyedReplies() != tc.keyed:
			t.Errorf("%s: the driver's message turns %+v report keyed replies %t; want %t", tc.name, turns, turns.KeyedReplies(), tc.keyed)
		case err == nil && tc.keyed && (turns.Relay.String() != "service:envoy" || turns.RoleOwner.String() != "service:legion-harness"):
			t.Errorf("%s: the driver's message turns %+v; want the relay and the role owner", tc.name, turns)
		}
	}
}
