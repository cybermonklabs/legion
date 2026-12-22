package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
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
		code, _, stderr := legionRun(t, "harness", cmd(io.Discard, io.Discard).Name(), "--config", old)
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
					args := []string{"harness", command.name, command.listen, "127.0.0.1:0", "--postgres-dsn-file", r.dsnFile,
						"--toolwrap", r.toolwrap, "--tool-user", tc.user}
					cmd := exec.CommandContext(ctx, legionCopy(t), append(args, command.flags...)...)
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

func TestDriverToolUserChecksAtStart(t *testing.T) {
	t.Parallel()
	cfg := writeFile(t, "driver.yaml", "harness:\n  driver:\n    tool_user: nobody\n")
	const missing = "legion-test-no-such-driver-tool-user"
	missingCfg := writeFile(t, "missing-driver.yaml", "harness:\n  driver:\n    tool_user: "+missing+"\n")
	for _, tc := range []struct {
		name, setting, want string
		flags               []string
	}{
		{"config", "harness.driver.tool_user", "CAP_SETUID", []string{"--config", cfg}},
		{"unknown user from config", "harness.driver.tool_user", missing, []string{"--config", missingCfg}},
		{"flag", "--tool-user", "CAP_SETUID", []string{"--tool-user", "nobody"}},
		{"flag overrides config", "--tool-user", missing, []string{"--config", cfg, "--tool-user", missing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.want == "CAP_SETUID" && requireToolUserCapabilities() == nil {
				t.Skip("UNKNOWN: this process can switch Unix users")
			}
			args := append([]string{"harness", "driver", "--postgres-dsn-file", t.TempDir() + "/never-opened"}, tc.flags...)
			code, _, stderr := legionRun(t, args...)
			if strings.Contains(stderr, "never-opened") {
				t.Fatalf("driver opened the log before the tool-user check: %s", stderr)
			}
			if code != 1 {
				t.Fatalf("driver exit = %d, want 1: %s", code, stderr)
			}
			if !strings.Contains(stderr, tc.setting) {
				t.Fatalf("driver startup did not name %s: %s", tc.setting, stderr)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("driver startup did not name %s: %s", tc.want, stderr)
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

func TestHarnessToolUserRefusesRoot(t *testing.T) {
	// Not parallel: the test temporarily replaces lookupHarnessToolUser for the process.
	const alias = "legion-test-root-alias"
	lookup := lookupHarnessToolUser
	lookupHarnessToolUser = func(name string) (*user.User, error) {
		if name == alias {
			return &user.User{Username: alias, Uid: "0", Gid: "0"}, nil
		}
		return lookup(name)
	}
	t.Cleanup(func() { lookupHarnessToolUser = lookup })
	for _, command := range []string{"run", "driver", "executor"} {
		t.Run(command, func(t *testing.T) {
			for _, name := range []string{"root", alias} {
				t.Run(name, func(t *testing.T) {
					code, _, stderr := legionRun(t, "harness", command, "--tool-user", name)
					if code != 1 || !strings.Contains(stderr, "--tool-user") ||
						!strings.Contains(stderr, `"`+name+`"`) || !strings.Contains(stderr, "uid 0") {
						t.Fatalf("a uid-0 tool user was accepted: %s --tool-user %s exited %d: %s", command, name, code, stderr)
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
		code, _, stderr := legionRun(t, append([]string{"harness", command, "--config", cfg}, extra...)...)
		if code != 1 || !strings.Contains(stderr, fromFile) {
			t.Errorf("harness %s --config = %d, stderr %q; want the DSN file of the config, %s, read", command, code, stderr, fromFile)
		}
		code, _, stderr = legionRun(t, append([]string{"harness", command, "--config", cfg, "--postgres-dsn-file", fromFlag}, extra...)...)
		if code != 1 || !strings.Contains(stderr, fromFlag) || strings.Contains(stderr, fromFile) {
			t.Errorf("harness %s --config --postgres-dsn-file = %d, stderr %q; want the flag's DSN file, %s, read", command, code, stderr, fromFlag)
		}
	}
	code, _, stderr := legionRun(t, "harness", "migrate", "--config", writeFile(t, "bad.yaml", "harness:\n  postgres_dns_file: x\n"))
	if code != 1 || !strings.Contains(stderr, "postgres_dns_file") {
		t.Errorf("harness migrate with a misspelled key = %d, stderr %q; want the key refused", code, stderr)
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
				code, stdout, stderr := legionRun(t, append([]string{"harness", command, "--config", cfg}, tc.flags...)...)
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
				args := append([]string{"harness", command, "--config", cfg}, tc.flags...)
				code, stdout, stderr := legionRun(t, args...)
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.flag+` "service:unrecorded"`) {
					t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the marker in %s", code, stdout, stderr, tc.flag)
				}
			})
		}
	}
}
