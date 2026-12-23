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

// bootNameRows is one row for each class of name the tmux boot refuses in `provider_keys` or in
// `runtime.tmux.pane_env` (the one rule `legion config check` and boot both run), and one for the
// `pod.env` name the Kubernetes boot refuses: a credential-shaped name, a value holding a URL with
// a password, a name that is no environment variable's, a name the daemon's own environment
// carries, a collision with the operator's own provider key, a gh name the daemon sets, a name
// that places a resumed session, a launch secret's pointer, a name the runtime sets on every pane,
// the git identity a launch sets and a name every launch sets. Which names each list of the
// runtime holds is the runtime's to test.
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
		{
			name:  "a provider key of a gh name the daemon sets on every pane and pod",
			extra: providerKey("GH_TOKEN"),
			says: "provider_keys names GH_TOKEN, which the daemon sets on every pane and pod (the role's GitHub App tokens are the gh files under LEGION_GH_OWNERS_DIR," +
				" GH_CONFIG_DIR its issue's owner's and LEGION_GH_PATH the real gh `legion gh` runs; GH_TOKEN, GITHUB_TOKEN and GH_HOST are emptied so nothing outranks them)," +
				" so a provider key may not use that name\n",
		},
		{
			name:  "a provider key of a name that places the session a resume reads",
			extra: providerKey("PI_CODING_AGENT_DIR"),
			says:  "provider_keys names PI_CODING_AGENT_DIR: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself\n",
		},
		{
			name:  "a provider key of a launch secret's pointer",
			extra: providerKey("NATS_NKEY_SEED_FILE"),
			says:  "provider_keys names NATS_NKEY_SEED_FILE: it points at the launch secret NATS_NKEY_SEED, which the runtime hands every launch as a file of the launch's own\n",
		},
		{
			name:  "a provider key of a variable the runtime sets on every pane",
			extra: providerKey("LEGION_TREE"),
			says:  "tmux runtime: provider key LEGION_TREE is a variable every pane already carries\n",
		},
		{
			name:  "a pane variable the runtime sets on every pane",
			extra: paneEnv("LEGION_TREE", "x"),
			says:  "tmux runtime: pane variable LEGION_TREE is one the runtime sets on every pane itself\n",
		},
		{
			name:  "a pane variable of the git identity each launch sets",
			extra: paneEnv("GIT_AUTHOR_NAME", "x"),
			says:  "tmux runtime: pane variable GIT_AUTHOR_NAME is part of the git identity each launch sets for its role\n",
		},
		{
			name:  "a pane variable every launch sets",
			extra: paneEnv("LEGION_ROLE_IDENTITIES", "x"),
			says:  "runtime.tmux.pane_env entry 1: every launch sets it (the identities of the issue's roles, which the push step reads)\n",
		},
	}
	return rows
}

// credentialShapedPaneVariable is the loader's refusal of a pane variable whose name is shaped
// like a credential's, which it reads before every other rule of a `pane_env` entry.
const credentialShapedPaneVariable = "runtime.tmux.pane_env entry 1 names a credential-shaped variable: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line\n"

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
