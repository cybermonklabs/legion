package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

type bootNameRow struct {
	name       string
	extra      string
	environ    map[string]string
	kubernetes bool
	says       string
	passes     bool
}

const (
	providerKeyPath = "<the provider key's file>"
	providerKeyFile = "provider-key"
)

func providerKey(name string) string {
	return "provider_keys:\n  " + name + ": file:" + providerKeyPath + "\n"
}

func paneEnv(name, value string) string {
	return "runtime:\n  tmux:\n    pane_env:\n      " + name + ": " + value + "\n"
}

const plantedUserinfo = "hunter2-pane-env"

var plantedPaneEnvURL = "postgres://acme:" + plantedUserinfo + "@db.internal.example/widgets"

func bootNameRows() []bootNameRow {
	rows := []bootNameRow{
		{
			name:    "a provider key the daemon's own environment carries",
			extra:   providerKey("LEDGER_ENDPOINT"),
			environ: map[string]string{"LEDGER_ENDPOINT": "https://ledger.example"},
			says:    "tmux runtime: provider key LEDGER_ENDPOINT is a variable every pane already carries\n",
		},
		{
			name:  "a provider key whose pointer every pane carries",
			extra: providerKey("DISPATCH_TOKEN"),
			says:  "tmux runtime: provider key DISPATCH_TOKEN would not reach OMP: every pane carries DISPATCH_TOKEN_FILE\n",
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
			name:  "a credential-shaped pane variable",
			extra: paneEnv("LEDGER_TOKEN", "hunter2"),
			says:  credentialShapedPaneVariable,
		},
		{
			name:  "a pane variable whose value is a URL carrying a password",
			extra: paneEnv("WIDGETS_URL", plantedPaneEnvURL),
			says:  "runtime.tmux.pane_env entry 1: its value is a URL carrying a password: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line\n",
		},
		{
			name:    "a relative LEGION_TMUX_PATH",
			environ: map[string]string{"LEGION_TMUX_PATH": "tmux"},
			says:    "LEGION_TMUX_PATH is not an absolute executable path: \"tmux\"\n",
		},
		{
			name:    "a LEGION_TMUX_PATH naming a file that is not executable",
			environ: map[string]string{"LEGION_TMUX_PATH": providerKeyPath},
			says:    `LEGION_TMUX_PATH is not an absolute executable path: "` + providerKeyPath + "\"\n",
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
			says: "runtime.kubernetes.pod.env sets PI_CODING_AGENT_DIR, which moves the agent directory Oh My Pi keeps a file session under" +
				" (Legion's runtime sets none, and keeps every pod's sessions in the database runtime.kubernetes.session_store names)\n",
		},
		{
			name:    "a credential-shaped name in the daemon's own environment",
			extra:   providerKey("LEDGER_TOKEN"),
			environ: map[string]string{"LEDGER_TOKEN": "hunter2"},
			passes:  true,
		},
	}
	return append(rows, listedNameRows()...)
}

const credentialShapedPaneVariable = "runtime.tmux.pane_env entry 1 names a credential-shaped variable: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line\n"

var paneEnvTheOperatorMaySet = []string{runtime.SpendAttributesVariable, leakguard.CheckVar}

func listedNameRows() []bootNameRow {
	pointers := make([]string, 0, len(runtime.LaunchSecrets))
	for _, secret := range runtime.LaunchSecrets {
		pointers = append(pointers, secret+"_FILE")
	}
	names := slices.Concat(
		tmux.VariablesTheRuntimeSets, tmux.EmptiedGHVariables,
		runtime.SessionPlacingNames, []string{runtime.ClaudeConfigDirVariable}, runtime.ClaudeDisabledFeatures,
		[]string{runtime.SessionExclusiveVariable, runtime.RoleIdentitiesVariable, runtime.RoleProfileVariable, runtime.GitBaseURLVariable}, pointers,
	)
	var rows []bootNameRow
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		rows = append(rows, bootNameRow{
			name:  "a provider key named " + name,
			extra: providerKey(name),
			says:  providerKeyRefusal(name),
		})
		if says := paneVariableRefusal(name); says != "" {
			rows = append(rows, bootNameRow{
				name:  "a pane variable named " + name,
				extra: paneEnv(name, paneEnvValue),
				says:  says,
			})
		}
	}
	return rows
}

const paneEnvValue = "x"

func providerKeyRefusal(name string) string {
	switch why := runtime.PaneVariableRefusal(name, ""); {
	case slices.Contains(config.PaneGitHubNames, name):
		return "provider_keys names " + name + ", which the daemon sets on every pane and pod (the role's GitHub App tokens are the gh files under LEGION_GH_OWNERS_DIR," +
			" GH_CONFIG_DIR its issue's owner's and LEGION_GH_PATH the real gh `legion gh` runs; GH_TOKEN, GITHUB_TOKEN and GH_HOST are emptied so nothing outranks them)," +
			" so a provider key may not use that name\n"
	case why != "":
		return "provider_keys names " + name + ": " + why + "\n"
	}
	return "tmux runtime: provider key " + name + " is a variable every pane already carries\n"
}

func paneVariableRefusal(name string) string {
	_, identity := (runtime.GitIdentity{}).Env()[name]
	switch why := runtime.PaneVariableRefusal(name, paneEnvValue); {
	case runtime.HoldsSecretValue(name):
		return credentialShapedPaneVariable
	case why != "":
		return "runtime.tmux.pane_env entry 1: " + why + "\n"
	case identity:
		return "tmux runtime: pane variable " + name + " is part of the git identity each launch sets for its role\n"
	case slices.Contains(paneEnvTheOperatorMaySet, name):
		return ""
	}
	return "tmux runtime: pane variable " + name + " is one the runtime sets on every pane itself\n"
}

// `legion config check` refuses every name the boot refuses, under either runtime, in the boot's
// own words: the one rule the tmux runtime and the daemon's boot share (CheckOperatorNames), each
// class of it a row, and the one name the Kubernetes boot refuses in an operator's pod. A check
// that passed a name boot refuses would send an operator to a daemon that will not start, which
// is what the check exists to prevent, and one that refused in other words would not match the
// troubleshooting page an operator greps. Two rows are of another read boot and the check share:
// the tmux the daemon runs, which boot resolves from LEGION_TMUX_PATH where the daemon's own
// environment names one (daemon's resolveTmux), relative and non-executable each a row. The last
// row is the other half of the name rule: a credential-shaped name in the daemon's own
// environment reaches no pane (PaneEnvironment drops it), so a provider key of that name is no
// collision and is not refused.
func TestConfigCheckRefusesWhatTheBootRefuses(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legionState, and each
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
				t.Setenv(name, strings.ReplaceAll(value, providerKeyPath, key))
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
			if want := "legion config check: " + strings.ReplaceAll(tc.says, providerKeyPath, key); code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), want) {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1 and stderr starting %q", code, out.String(), errb.String(), want)
			}
		})
	}
}
