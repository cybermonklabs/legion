package config

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The mapping form of the tmux runtime, `runtime: {tmux: {...}}`, settles what every pane is told
// beyond the runtime's own: its plain variables as written, and its Oh My Pi overlays each resolved
// against the file's directory, in file order, each once. A `_FILE` pointer is a plain variable: it
// names a file, never holds a secret.
func TestTheTmuxBlockSettlesPaneVariablesAndOverlays(t *testing.T) {
	path := writeConfigFile(t, minimalFile+`runtime:
  tmux:
    pane_env:
      ELAN_HOME: /opt/elan
      DISPATCH_PUBLIC_URL: https://dispatch.example
      LEDGER_DSN_FILE: /etc/legion-ledger/dsn
    pi_config_files: [overlay.yml, /etc/legion-operator/project.yml, overlay.yml]
`)
	cfg, err := LoadForValidation(path, noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.Runtime.Name != "tmux" || cfg.Runtime.Kubernetes != nil {
		t.Fatalf("Runtime = %+v, want tmux with no kubernetes block", cfg.Runtime)
	}
	want := &Tmux{
		PaneEnv:       map[string]string{"ELAN_HOME": "/opt/elan", "DISPATCH_PUBLIC_URL": "https://dispatch.example", "LEDGER_DSN_FILE": "/etc/legion-ledger/dsn"},
		PiConfigFiles: []string{filepath.Join(filepath.Dir(path), "overlay.yml"), "/etc/legion-operator/project.yml"},
	}
	if !reflect.DeepEqual(cfg.Runtime.Tmux, want) {
		t.Fatalf("Runtime.Tmux = %+v, want %+v", cfg.Runtime.Tmux, want)
	}
}

// The scalar `runtime: tmux` and a file naming no runtime settle no block; an empty block is the
// tmux runtime with nothing added.
func TestTheTmuxRuntimeWithoutABlockAddsNothing(t *testing.T) {
	for name, body := range map[string]string{
		"no runtime key":  minimalFile,
		"the tmux scalar": minimalFile + "runtime: tmux\n",
	} {
		cfg, err := LoadForValidation(writeConfigFile(t, body), noEnv)
		if err != nil {
			t.Fatalf("%s: LoadForValidation: %v", name, err)
		}
		if cfg.Runtime.Name != "tmux" || cfg.Runtime.Tmux != nil {
			t.Errorf("%s: Runtime = %+v, want tmux with no block", name, cfg.Runtime)
		}
	}
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"runtime: {tmux: }\n"), noEnv)
	if err != nil {
		t.Fatalf("an empty tmux block: LoadForValidation: %v", err)
	}
	if cfg.Runtime.Name != "tmux" || cfg.Runtime.Tmux == nil || len(cfg.Runtime.Tmux.PaneEnv) != 0 || len(cfg.Runtime.Tmux.PiConfigFiles) != 0 {
		t.Errorf("an empty tmux block: Runtime = %+v, want tmux with an empty block", cfg.Runtime)
	}
}

// `runtime.tmux.take_over: kubernetes` is the operator's choice to take over the claims a daemon
// running the project under kubernetes left in its store; without the key the block takes over
// nothing.
func TestTheTmuxBlockTakesOverKubernetesOnlyWhenTheKeySaysSo(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"runtime: {tmux: {take_over: kubernetes}}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.Runtime.Tmux == nil || cfg.Runtime.Tmux.TakeOver != TakeOverKubernetes {
		t.Fatalf("Runtime.Tmux = %+v, want take_over kubernetes", cfg.Runtime.Tmux)
	}
	cfg, err = LoadForValidation(writeConfigFile(t, minimalFile+"runtime: {tmux: {pane_env: {ELAN_HOME: /opt/elan}}}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.Runtime.Tmux == nil || cfg.Runtime.Tmux.TakeOver != "" {
		t.Fatalf("Runtime.Tmux = %+v, want no take_over", cfg.Runtime.Tmux)
	}
}

// A take_over naming anything but kubernetes is refused at load, naming the key and the value; so
// is a pane variable that places the session a resume reads, one the runtime sets on a Claude Code
// pane or on a resumed Oh My Pi pane, a launch secret's pointer, the table of every role's identity
// each launch sets, and a value that is a URL carrying a password — each named by the entry's
// position with why, never with its name or its value: a credential made only of letters, digits
// and underscores passes the name rule, as the made-up one of the last row does.
func TestTheTmuxBlockRefusesWhatTheRuntimeOwnsOrWhatHoldsAPassword(t *testing.T) {
	const password = "hunter2-load"
	const credentialName = "madeUp_pane_credential_0123456789"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"take_over naming another runtime", "runtime: {tmux: {take_over: tmux}}\n",
			`runtime.tmux.take_over is "tmux": the one runtime whose claims the tmux runtime takes over is kubernetes`},
		{"take_over not a string", "runtime: {tmux: {take_over: [kubernetes]}}\n", "runtime.tmux.take_over must be a string"},
		{"Oh My Pi's session store", "runtime: {tmux: {pane_env: {OMP_SESSION_STORAGE: sql}}}\n",
			"runtime.tmux.pane_env entry 1: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"Oh My Pi's session database", "runtime: {tmux: {pane_env: {OMP_SESSION_SQL_DSN_FILE: /etc/acme/dsn}}}\n",
			"runtime.tmux.pane_env entry 1: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"Oh My Pi's agent directory", "runtime: {tmux: {pane_env: {PI_CODING_AGENT_DIR: /srv/agent}}}\n",
			"runtime.tmux.pane_env entry 1: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"Claude Code's directory", "runtime: {tmux: {pane_env: {CLAUDE_CONFIG_DIR: /srv/claude}}}\n",
			"runtime.tmux.pane_env entry 1: the runtime sets it on every Claude Code pane itself, after the operator's variables"},
		{"what holds a resumed Oh My Pi to its session", "runtime: {tmux: {pane_env: {OMP_SESSION_EXCLUSIVE: \"0\"}}}\n",
			"runtime.tmux.pane_env entry 1: the runtime sets it on every resumed Oh My Pi pane itself, after the operator's variables"},
		{"the Envoy bearer's pointer", "runtime: {tmux: {pane_env: {ENVOY_TOKEN_FILE: /etc/acme/envoy}}}\n",
			"runtime.tmux.pane_env entry 1: it points at the launch secret ENVOY_TOKEN, which the runtime hands every launch as a file of the launch's own"},
		{"the identities of the issue's roles", "runtime: {tmux: {pane_env: {LEGION_ROLE_IDENTITIES: '{\"implementer\":{\"name\":\"x\",\"email\":\"x@example.invalid\"}}'}}}\n",
			"runtime.tmux.pane_env entry 1: every launch sets it (the identities of the issue's roles, which the push step reads)"},
		{"the launch's role catalog", "runtime: {tmux: {pane_env: {LEGION_ROLE_PROFILE: legacy}}}\n",
			"runtime.tmux.pane_env entry 1: every launch sets it (the role catalog the agent runs)"},
		{"the type of a role's step", "runtime: {tmux: {pane_env: {LEGION_ROLE_TYPE: testing}}}\n",
			"runtime.tmux.pane_env entry 1: the launch of a role of the deployment or of a plan sets it (the type of its step, which picks its skills)"},
		{"a URL with a password", "runtime: {tmux: {pane_env: {WIDGETS_DATABASE_URL: \"postgres://acme:" + password + "@db.internal.example/widgets\"}}}\n",
			"runtime.tmux.pane_env entry 1: its value is a URL carrying a password: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line"},
		{"a URL with a password under a token-shaped name", "runtime: {tmux: {pane_env: {ELAN_HOME: /opt/elan, " + credentialName + ": \"postgres://acme:" + password + "@db.internal.example/widgets\"}}}\n",
			"runtime.tmux.pane_env entry 2: its value is a URL carrying a password: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), password) {
				t.Errorf("the refusal %q holds the value's password", err)
			}
			for i := 0; i+10 <= len(credentialName); i++ {
				if strings.Contains(err.Error(), credentialName[i:i+10]) {
					t.Errorf("the refusal %q holds %q of the token-shaped name", err, credentialName[i:i+10])
				}
			}
		})
	}
}

// runtime.tmux settles the panes' session store: the scalar `runtime: tmux`, an empty or null
// block and session_store files all keep every session a file, settling exactly as the scalar
// always has; session_store postgres carries session_dsn_file, resolved against the file's
// directory when relative and kept when absolute.
func TestRuntimeTmuxSettlesTheSessionStore(t *testing.T) {
	for _, tc := range []struct {
		name, runtime, store string
		// dsnFile is the settled SessionDSNFile; a relative one is under the file's directory.
		dsnFile string
	}{
		{"no runtime", "", "files", ""},
		{"the scalar", "runtime: tmux\n", "files", ""},
		{"an empty block", "runtime: {tmux: {}}\n", "files", ""},
		{"a null block", "runtime: {tmux: null}\n", "files", ""},
		{"files named", "runtime: {tmux: {session_store: files}}\n", "files", ""},
		{"postgres, a relative file", "runtime: {tmux: {session_store: postgres, session_dsn_file: secrets/session-dsn}}\n",
			"postgres", "secrets/session-dsn"},
		{"postgres, an absolute file", "runtime:\n  tmux:\n    session_store: postgres\n    session_dsn_file: /var/run/legion/SESSION_DSN\n",
			"postgres", "/var/run/legion/SESSION_DSN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, minimalFile+tc.runtime)
			cfg, err := LoadForValidation(path, noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			want := tc.dsnFile
			if want != "" && !filepath.IsAbs(want) {
				want = filepath.Join(filepath.Dir(path), want)
			}
			if cfg.Runtime.Name != "tmux" || cfg.Runtime.Kubernetes != nil || cfg.Runtime.Tmux.SessionDSN() != want {
				t.Errorf("Runtime = %+v, want tmux with session_dsn_file %q", cfg.Runtime, want)
			}
			if cfg.Runtime.Tmux.SessionStore() != tc.store {
				t.Errorf("SessionStore() = %q, want %q", cfg.Runtime.Tmux.SessionStore(), tc.store)
			}
		})
	}
}

// Every shape runtime.tmux's session store may not take is refused naming the key: a store of
// another name, the URL file the files store does not use, postgres without its file or with a
// blank one, and an unknown key by its full dotted name.
func TestRuntimeTmuxRefusesEachMalformedSessionStoreByName(t *testing.T) {
	for _, tc := range []struct{ name, runtime, want string }{
		{"another store", "runtime: {tmux: {session_store: sqlite}}\n", "runtime.tmux.session_store must be 'files' or 'postgres'"},
		{"a store that is not a string", "runtime: {tmux: {session_store: [postgres]}}\n", "runtime.tmux.session_store must be a string"},
		{"files with a URL file", "runtime: {tmux: {session_store: files, session_dsn_file: session-dsn}}\n",
			"runtime.tmux.session_dsn_file is not used when runtime.tmux.session_store is files; remove it"},
		{"the default store with a URL file", "runtime: {tmux: {session_dsn_file: session-dsn}}\n",
			"runtime.tmux.session_dsn_file is not used when runtime.tmux.session_store is files; remove it"},
		{"postgres without a URL file", "runtime: {tmux: {session_store: postgres}}\n",
			"runtime.tmux.session_dsn_file is required with runtime.tmux.session_store postgres: the file holding the postgres:// URL of the database every pane's Oh My Pi keeps its sessions in"},
		{"postgres with a blank URL file", "runtime: {tmux: {session_store: postgres, session_dsn_file: \" \"}}\n",
			"runtime.tmux.session_dsn_file must not be empty"},
		{"an unknown key", "runtime: {tmux: {session_store: postgres, session_dsn_file: dsn, session_dsn_secret: SESSION_DSN}}\n",
			"unknown key runtime.tmux.session_dsn_secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+tc.runtime), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation = %v, want %q", err, tc.want)
			}
		})
	}
}

// `runtime.tmux.pane_env` may name PATH, which the runtime composes for no pane any more: the
// value is carried through as written, reaches a pane through the export in its own command
// (runtime/tmux's shimShellCommand) and rides no -e pair, and boot and `legion config check`
// hold it to the daemon's launcher directory first (tmux.CheckLauncherFirst).
func TestTheTmuxBlockTakesAPath(t *testing.T) {
	const path = "/var/lib/legion/bin:/opt/toolchain/bin:/usr/bin"
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"runtime:\n  tmux:\n    pane_env:\n      PATH: "+path+"\n      ELAN_HOME: /opt/elan\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	want := map[string]string{"PATH": path, "ELAN_HOME": "/opt/elan"}
	if !reflect.DeepEqual(cfg.Runtime.Tmux.PaneEnv, want) {
		t.Fatalf("runtime.tmux.pane_env = %+v, want %+v", cfg.Runtime.Tmux.PaneEnv, want)
	}
}

// `runtime.tmux.pane_user` is the Unix user every pane runs as, as written; a file that names
// none leaves every pane the daemon's own user. A name no host could have an account for is
// refused at load, naming the key and what was written, so an operator reads it before a boot
// that would answer that there is no such user; a value holding a token's run, which can be a
// credential pasted where the name goes, is named by its line instead and never printed.
func TestTheTmuxBlockReadsAPaneUser(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"runtime: {tmux: {pane_user: legion-pane}}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.Runtime.Tmux == nil || cfg.Runtime.Tmux.PaneUser != "legion-pane" {
		t.Fatalf("Runtime.Tmux = %+v, want the pane user legion-pane", cfg.Runtime.Tmux)
	}
	cfg, err = LoadForValidation(writeConfigFile(t, minimalFile+"runtime: {tmux: {pane_env: {ELAN_HOME: /opt/elan}}}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.Runtime.Tmux == nil || cfg.Runtime.Tmux.PaneUser != "" {
		t.Fatalf("Runtime.Tmux = %+v, want no pane user", cfg.Runtime.Tmux)
	}

	const shape = "which is no Unix user name: 1 to 32 characters of a-z, 0-9, `_` and `-`, beginning with a letter or `_`"
	token := "ghp_" + strings.Repeat("A1", 18)
	// The block is the line after minimalFile's last.
	atItsLine := "runtime.tmux.pane_user at line " + strconv.Itoa(strings.Count(minimalFile, "\n")+1)
	for _, tc := range []struct {
		name, written, want string
	}{
		{"a name holding a path separator", "legion/pane", `runtime.tmux.pane_user is "legion/pane", ` + shape},
		{"a name beginning with a digit", "0pane", `runtime.tmux.pane_user is "0pane", ` + shape},
		{"a name in capitals", "LegionPane", `runtime.tmux.pane_user is "LegionPane", ` + shape},
		{"a name of 33 characters", strings.Repeat("legion-", 4) + "panes", `runtime.tmux.pane_user is "` + strings.Repeat("legion-", 4) + `panes", ` + shape},
		{"an empty name", `""`, `runtime.tmux.pane_user is "", ` + shape},
		{"a name that is not a string", "[legion-pane]", "runtime.tmux.pane_user must be a string"},
		{"a token pasted where the name goes", token, atItsLine + " is no Unix user name: 1 to 32 characters of a-z, 0-9, `_` and `-`, beginning with a letter or `_`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+"runtime: {tmux: {pane_user: "+tc.written+"}}\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("the refusal %q prints the token written as the pane user", err)
			}
		})
	}
}
