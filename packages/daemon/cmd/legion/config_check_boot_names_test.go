package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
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

// providerKeyPath is where a row names the real file of its own directory before it knows that
// directory, and providerKeyFile the file it is replaced by, in the row's `extra`, in a value of
// its `environ` and in what it `says`: a `provider_keys` entry reads it, so a row's refusal is
// the name's and never a missing path's, and the LEGION_TMUX_PATH row names it as the file that
// is no executable (mode 0600).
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

// bootNameRows is one row for each name the tmux boot refuses in `provider_keys` or in
// `runtime.tmux.pane_env` (the one rule `legion config check` and boot both run), and one for
// the `pod.env` name the Kubernetes boot refuses. The rows of a finite list are made from the
// list itself (listedNameRows), so a name added to one gains its rows here rather than going
// unchecked; the rows written out below are the classes that are a shape rather than a list — a
// credential-shaped name, a value holding a URL with a password, a name that is no environment
// variable's, a name the daemon's own environment carries, and a collision with the operator's
// own provider key.
//
// The texts are the boot's own: a name the configuration's own read refuses is printed by that
// read, in the loader's words, and every other one by the rule in runtime/tmux.
//
// `PATH` and the `XDG_*` names are in no row: the runtime composes neither any more, so pane_env
// may set them.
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

// credentialShapedPaneVariable is the loader's refusal of a pane variable whose name is shaped
// like a credential's, which it reads before every other rule of a `pane_env` entry: GH_TOKEN and
// GITHUB_TOKEN, two of the gh names the runtime empties, are such names, so their rows say this.
const credentialShapedPaneVariable = "runtime.tmux.pane_env entry 1 names a credential-shaped variable: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line\n"

// paneEnvTheOperatorMaySet are the three names of the runtime's own lists that `pane_env` takes all
// the same, so listedNameRows writes no pane variable row for them: the spend attributes, which
// the operator begins and the runtime finishes rather than overwrites (tmux's composed,
// panePairs), the shared leak check, which an operator may point a pane at another copy of
// (tmux's TestAnOperatorsCheckAndASpecsOutrankTheResolvedOne), and the Claude Code MCP idle
// timeout, whose largest value a Claude Code launch keeps (tmux's claudeIdlePairs). Another such
// name fails these rows, which is the point: a name the runtime sets and the operator may still
// write is a decision, not an omission.
var paneEnvTheOperatorMaySet = []string{runtime.SpendAttributesVariable, leakguard.CheckVar, claudelaunch.IdleTimeoutVariable}

// listedNameRows is one row per name of each finite list the boot refuses, in `provider_keys` and
// in `pane_env` where the boot refuses it there: the names the tmux runtime gives a pane a value
// of its own from its own sets (tmux.VariablesTheRuntimeSets: the runtime's own, the
// controller's, the composed one, the git identity each launch sets, the shared leak check, the
// Claude Code names and the one that holds a resumed Oh My Pi to its session), the gh names it
// sets to the empty value (tmux.EmptiedGHVariables), and every name runtime.PaneVariableRefusal
// refuses by list: the names that place the session a resume reads, the Claude Code names, the
// one that holds a resumed Oh My Pi to its session, the table of the issue's role identities,
// the launch's role catalog, the git base URL, and each launch secret's pointer.
// None of these lists holds PATH, which a launch composes, or the
// HOME, USER and LOGNAME the runtime sets under a pane user. A name is given its rows once, by the
// first list that holds it.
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

// paneEnvValue is the value every generated pane variable row writes: a plain word, so what the
// row proves is the name's refusal and never a value's.
const paneEnvValue = "x"

// providerKeyRefusal is what `legion config check` prints for a `provider_keys` entry of one of
// the listed names, by the layer that refuses it: the loader for the six gh variables the
// daemon sets on every pane and pod (config.PaneGitHubNames), for the session REST budget it sets
// on every pane and pod from github_session_rest_budget (ghconfig.SessionRESTBudgetVariable) and
// for every name runtime.PaneVariableRefusal refuses, each in the loader's own words, and the one
// rule of the tmux runtime for the rest, which a pane carries because the runtime sets them.
func providerKeyRefusal(name string) string {
	switch why := runtime.PaneVariableRefusal(name, ""); {
	case name == ghconfig.SessionRESTBudgetVariable:
		return "provider_keys names " + name + ", which the daemon sets on every pane and pod from github_session_rest_budget, so a provider key may not use that name\n"
	case slices.Contains(config.PaneGitHubNames, name):
		return "provider_keys names " + name + ", which the daemon sets on every pane and pod (the role's GitHub App tokens are the gh files under LEGION_GH_OWNERS_DIR," +
			" GH_CONFIG_DIR its issue's owner's and LEGION_GH_PATH the real gh `legion gh` runs; GH_TOKEN, GITHUB_TOKEN and GH_HOST are emptied so nothing outranks them)," +
			" so a provider key may not use that name\n"
	case why != "":
		return "provider_keys names " + name + ": " + why + "\n"
	}
	return "tmux runtime: provider key " + name + " is a variable every pane already carries\n"
}

// paneVariableRefusal is what `legion config check` prints for a `runtime.tmux.pane_env` entry of
// that name, or "" for a name the operator may set there (paneEnvTheOperatorMaySet). The loader
// reads the session REST budget, a credential-shaped name and then runtime.PaneVariableRefusal,
// each in its own words, before the tmux runtime's rule reads the git identity every launch sets
// and the names the runtime sets on a pane itself.
func paneVariableRefusal(name string) string {
	_, identity := (runtime.GitIdentity{}).Env()[name]
	switch why := runtime.PaneVariableRefusal(name, paneEnvValue); {
	case name == ghconfig.SessionRESTBudgetVariable:
		return "runtime.tmux.pane_env entry 1: the daemon sets it from github_session_rest_budget on every pane itself\n"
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
