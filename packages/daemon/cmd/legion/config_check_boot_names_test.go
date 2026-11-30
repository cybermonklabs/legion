package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bootNameRow is one name the boot refuses in `provider_keys`, in `runtime.tmux.pane_env` or in
// `runtime.kubernetes.pod.env`, and the refusal boot prints for it. extra is the legion.yaml text
// the row adds, environ the daemon environment it runs under, and says the refusal `legion config
// check` must print after its own `legion config check: ` prefix. A kubernetes row carries a
// Kubernetes file instead of a tmux one. passes is a row that is no refusal at all.
type bootNameRow struct {
	name       string
	extra      string
	environ    map[string]string
	kubernetes bool
	says       string
	passes     bool
}

// providerKeyPath is where a row's `provider_keys` entry stands in its extra before the row knows
// its own directory, and providerKeyFile the file it is replaced by: a real file, so a row's
// refusal is the name's and never a missing path's.
const (
	providerKeyPath = "<the provider key's file>"
	providerKeyFile = "provider-key"
)

// providerKey is a `provider_keys` block naming one variable, read from a file of the row's own.
func providerKey(name string) string {
	return "provider_keys:\n  " + name + ": file:" + providerKeyPath + "\n"
}

// paneEnv is a `runtime.tmux` block whose pane_env sets the one name and value given.
func paneEnv(name, value string) string {
	return "runtime:\n  tmux:\n    pane_env:\n      " + name + ": " + value + "\n"
}

// plantedUserinfo is the word the URL row writes where a password stands in the configuration;
// no refusal may print it. plantedPaneEnvURL is that row's value, a URL carrying it.
const plantedUserinfo = "hunter2-pane-env"

var plantedPaneEnvURL = "postgres://acme:" + plantedUserinfo + "@db.internal.example/widgets"

// bootNameRows is one row for each name the tmux boot refuses, by the class that refuses it
// (dispatch://INFRA-3930 D7, the one rule `legion config check` and boot both run), and one for
// the `pod.env` name the Kubernetes boot refuses. The texts are the boot's own: a name the
// configuration's own read refuses is printed by that read, and every other one by the rule in
// runtime/tmux, whose words are readProviderKeyNames's and checkPaneEnv's.
//
// `PATH` and the `XDG_*` names are in no row: the runtime composes neither any more, so pane_env
// may set them (R1 points 2 and 4).
func bootNameRows() []bootNameRow {
	return []bootNameRow{
		{
			name:    "a provider key the daemon's own environment carries",
			extra:   providerKey("LEDGER_ENDPOINT"),
			environ: map[string]string{"LEDGER_ENDPOINT": "https://ledger.example"},
			says:    "tmux runtime: provider key LEDGER_ENDPOINT is a variable every pane already carries\n",
		},
		{
			name:  "a provider key the runtime sets on every pane",
			extra: providerKey("LEGION_STATE_DIR"),
			says:  "tmux runtime: provider key LEGION_STATE_DIR is a variable every pane already carries\n",
		},
		{
			name:  "a provider key whose pointer every pane carries",
			extra: providerKey("DISPATCH_TOKEN"),
			says:  "tmux runtime: provider key DISPATCH_TOKEN would not reach OMP: every pane carries DISPATCH_TOKEN_FILE\n",
		},
		{
			name:  "a provider key that places the sessions a resume reads",
			extra: providerKey("OMP_SESSION_STORAGE"),
			says:  "provider_keys names OMP_SESSION_STORAGE: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself\n",
		},
		{
			name:  "a pane variable of a provider key's own name",
			extra: providerKey("LEDGER_REGION") + paneEnv("LEDGER_REGION", "eu"),
			says:  "tmux runtime: pane variable LEDGER_REGION would keep provider key LEDGER_REGION from OMP: the shim refuses a key its environment already carries, and skips one whose pointer it carries\n",
		},
		{
			name:  "a pane variable of a provider key's own name, set empty",
			extra: providerKey("LEDGER_REGION") + paneEnv("LEDGER_REGION", `""`),
			says:  "tmux runtime: pane variable LEDGER_REGION would keep provider key LEDGER_REGION from OMP: the shim refuses a key its environment already carries, and skips one whose pointer it carries\n",
		},
		{
			name:  "a pane variable that is a provider key's pointer",
			extra: providerKey("LEDGER_REGION") + paneEnv("LEDGER_REGION_FILE", "/etc/legion-ledger/region"),
			says:  "tmux runtime: pane variable LEDGER_REGION_FILE would keep provider key LEDGER_REGION from OMP: the shim refuses a key its environment already carries, and skips one whose pointer it carries\n",
		},
		{
			name:  "a pane variable the runtime sets on a tree pane",
			extra: paneEnv("LEGION_ISSUE", "DEMO-1"),
			says:  "tmux runtime: pane variable LEGION_ISSUE is one the runtime sets on every pane itself\n",
		},
		{
			name:  "a pane variable the runtime sets on the controller's pane",
			extra: paneEnv("LEGION_CONTROLLER", "1"),
			says:  "tmux runtime: pane variable LEGION_CONTROLLER is one the runtime sets on every pane itself\n",
		},
		{
			name:  "the pane variable that holds a pane off the operator's person sign-in",
			extra: paneEnv("PERSON_SIGNIN_TRADE", "on"),
			says:  "tmux runtime: pane variable PERSON_SIGNIN_TRADE is one the runtime sets on every pane itself\n",
		},
		{
			name:  "a pane variable of the git identity each launch sets",
			extra: paneEnv("GIT_AUTHOR_NAME", "someone"),
			says:  "tmux runtime: pane variable GIT_AUTHOR_NAME is part of the git identity each launch sets for its role\n",
		},
		{
			name:  "a credential-shaped pane variable",
			extra: paneEnv("LEDGER_TOKEN", "hunter2"),
			says:  "runtime.tmux.pane_env entry 1 names a credential-shaped variable: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line\n",
		},
		{
			name:  "a pane variable that holds a resumed pane to its session",
			extra: paneEnv("OMP_SESSION_EXCLUSIVE", "0"),
			says:  "runtime.tmux.pane_env entry 1: the runtime sets it on every resumed Oh My Pi pane itself, after the operator's variables\n",
		},
		{
			name:  "a pane variable that places the sessions a resume reads",
			extra: paneEnv("PI_CODING_AGENT_DIR", "/srv/agent"),
			says:  "runtime.tmux.pane_env entry 1: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself\n",
		},
		{
			name:  "a pane variable pointing at a launch secret",
			extra: paneEnv("ENVOY_TOKEN_FILE", "/etc/legion/envoy"),
			says:  "runtime.tmux.pane_env entry 1: it points at the launch secret ENVOY_TOKEN, which the runtime hands every launch as a file of the launch's own\n",
		},
		{
			name:  "a pane variable whose value is a URL carrying a password",
			extra: paneEnv("WIDGETS_URL", plantedPaneEnvURL),
			says:  "runtime.tmux.pane_env entry 1: its value is a URL carrying a password: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line\n",
		},
		{
			name:  "a pane variable whose name is no environment variable's",
			extra: paneEnv(`"1X"`, "y"),
			says:  "runtime.tmux.pane_env entry 1: its key ",
		},
		{
			name:       "the agent directory in an operator's pod",
			extra:      "    pod:\n      env:\n        PI_CODING_AGENT_DIR: /srv/agent\n",
			kubernetes: true,
			says:       "runtime.kubernetes.pod.env sets PI_CODING_AGENT_DIR, which ",
		},
		{
			name:    "a credential-shaped name in the daemon's own environment",
			extra:   providerKey("LEDGER_TOKEN"),
			environ: map[string]string{"LEDGER_TOKEN": "hunter2"},
			passes:  true,
		},
	}
}

// `legion config check` refuses every name the boot refuses, under either runtime, in the boot's
// own words: the one rule the tmux runtime and the daemon's boot share (CheckOperatorNames), each
// class of it a row, and the one name the Kubernetes boot refuses in an operator's pod. A check
// that passed a name boot refuses would send an operator to a daemon that will not start, which
// is what the check exists to prevent, and one that refused in other words would not match the
// troubleshooting page an operator greps. The last row is the other half of the rule: a
// credential-shaped name in the daemon's own environment reaches no pane (PaneEnvironment drops
// it), so a provider key of that name is no collision and is not refused.
func TestConfigCheckRefusesWhatTheBootRefuses(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legionState, and each
	// row's own daemon environment).
	legionState(t)
	for _, tc := range bootNameRows() {
		t.Run(tc.name, func(t *testing.T) {
			var config string
			if tc.kubernetes {
				config = kubernetesCheckConfig(t, tc.extra)
			} else {
				config, _ = workflowConfig(t, 13370, tc.extra)
			}
			dir := filepath.Dir(config)
			key := filepath.Join(dir, providerKeyFile)
			if err := os.WriteFile(key, []byte("ledger-key\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(tc.extra, providerKeyPath) {
				rewrite(t, config, providerKeyPath, key)
			}
			for name, value := range tc.environ {
				t.Setenv(name, value)
			}

			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			if strings.Contains(errb.String(), plantedUserinfo) {
				t.Fatalf("stderr %q holds the value's password", errb.String())
			}
			if tc.passes {
				if code != 0 || strings.Contains(errb.String(), "LEDGER_TOKEN") {
					t.Fatalf("exit code = %d, stderr %q; want 0 and no refusal naming LEDGER_TOKEN", code, errb.String())
				}
				return
			}
			if want := "legion config check: " + tc.says; code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), want) {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
			}
		})
	}
}
