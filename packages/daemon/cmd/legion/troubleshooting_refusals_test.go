package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
)

// troubleshootingExtract is the copy of the troubleshooting page's refusal table committed beside
// this package: the heading of docs/site/src/content/docs/legion/troubleshooting.md's section on a
// daemon that will not start, and the table under it, in the page's own bytes. The rows are read
// from the copy, not the page itself.
const troubleshootingExtract = "troubleshooting_refusals_extract.txt"

// daemonWillNotStart is the heading of the refusal table every row below is taken from.
const daemonWillNotStart = "## The daemon will not start"

// refusalFixtures is every row of that table a fixture drives: the row's refusal text, as the
// `It says` cell writes it, and a fixture that makes `legion config check` — the loader
// (config.LoadForValidation) and the boot gate (daemon.CheckStart) behind it — print a message
// the row matches. A row whose wording the code no longer produces fails here, printing the row
// and the message, which is the whole point of the table: an operator reads the row and greps the
// daemon's output for it.
var refusalFixtures = map[string]func(t *testing.T) string{
	"runtime.kubernetes.image must be pinned by digest (@sha256:…)": func(t *testing.T) string {
		return refusalFile{kubernetes: true, drop: []string{"image:"},
			pod: "    image: ghcr.io/cybermonklabs/legion-worker:latest\n"}.refuse(t)
	},
	"bind 127.0.0.1 is not an address a pod can reach, …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, drop: []string{"bind:"}, top: "bind: 127.0.0.1\n"}.refuse(t)
	},
	"bind 127.0.0.1 is loopback, where no pod reaches the worker stream, whatever advertise_host names; …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, drop: []string{"bind:"},
			top: "bind: 127.0.0.1\nadvertise_host: legion.internal.example\n"}.refuse(t)
	},
	"advertise_host must be an IP address or a DNS name, …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, top: "advertise_host: http://legion.internal.example\n"}.refuse(t)
	},
	// The Kelvin sign, which no ASCII name holds: a URL's host that holds it is refused without
	// being printed, as a value written whole as the host (bind) is.
	"<key> must be an IP address or an ASCII DNS name; it holds a character that is not ASCII": func(t *testing.T) string {
		return refusalFile{kubernetes: true, drop: []string{"daemon_url:"}, top: "daemon_url: http://legion\u212a.internal.example:13370\n"}.refuse(t)
	},
	"<key> is required when runtime is kubernetes: …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, drop: []string{"nats_urls:"}}.refuse(t)
	},
	"worker_stop_timeout_seconds must be at least 9 when runtime is kubernetes: …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, top: "worker_stop_timeout_seconds: 5\n"}.refuse(t)
	},
	"projects must configure <PROJECT>, the daemon's own project": func(t *testing.T) string {
		// The daemon's own project is refused only beside the dispatch_url a workflow boot reads.
		return refusalFile{kubernetes: true, drop: []string{"project:"}, top: "project: ABSENT\n"}.refuse(t)
	},
	"postgres_dsn is required (or set LEGION_POSTGRES_DSN)": func(t *testing.T) string {
		return refusalFile{drop: []string{"postgres_dsn:"}}.refuse(t)
	},
	"<LEGION_LEAK_CHECK_REPOSITORY or leak_check.repository> is set and the manifest sha256 is not: …": func(t *testing.T) string {
		// A daemon whose environment names the leak check's repository and not its manifest
		// digest, as a deployment that set one of its two variables starts it.
		t.Setenv("LEGION_LEAK_CHECK_REPOSITORY", "example-org/deployment")
		t.Setenv("LEGION_LEAK_CHECK_MANIFEST_SHA256", "")
		return refusalFile{}.refuse(t)
	},
	"connect to Postgres at …: default_query_exec_mode=<mode> is refused: the store's text rule needs the type of each parameter, which pgx learns from the server only in cache_statement, cache_describe and describe_exec": func(t *testing.T) string {
		// The store's refusal, made from the DSN alone (pg.PoolConfig, which daemon.CheckStart
		// runs as store.Open does): it names the DSN's address and never its password. The same
		// DSN in a mode in which pgx learns each parameter's type passes the check.
		dsn := "postgres_dsn: postgres://legion:dsn-not-a-secret@127.0.0.1:1/legion?default_query_exec_mode="
		accepted := refusalFile{drop: []string{"postgres_dsn:"}, top: dsn + "describe_exec\n"}.write(t)
		var out, errb bytes.Buffer
		if code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", accepted}, &out, &errb); code != 0 {
			t.Fatalf("legion config check of a DSN in describe_exec = %d, stderr %q; want 0: only exec and simple_protocol are refused", code, errb.String())
		}
		says := refusalFile{drop: []string{"postgres_dsn:"}, top: dsn + "exec\n"}.refuse(t)
		if strings.Contains(says, "dsn-not-a-secret") {
			t.Fatalf("the refusal %q names the DSN's password", says)
		}
		return says
	},
	"unknown key <key>": func(t *testing.T) string {
		return refusalFile{top: "worker_backend: {}\n"}.refuse(t)
	},
	"omp_invocation is not used when runtime is kubernetes: …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, top: "omp_invocation: omp\n"}.refuse(t)
	},
	"worker_backends.architect is claude (Claude Code), which runs only planner, implementer, tester, reviewer, merger and each role of the deployment: …": func(t *testing.T) string {
		return refusalFile{top: "worker_backends: {architect: claude}\n"}.refuse(t)
	},
	"worker_backends runs a role on claude, and boot is missing …": func(t *testing.T) string {
		// The boot gate's refusal, so the daemon's environment must name none of the three.
		for _, variable := range []string{"LEGION_CLAUDE_PATH", "LEGION_BUN_PATH", "LEGION_CLAUDE_PLUGIN_DIR"} {
			t.Setenv(variable, "")
			if err := os.Unsetenv(variable); err != nil {
				t.Fatal(err)
			}
		}
		return refusalFile{top: "worker_backends: {implementer: claude}\n"}.refuse(t)
	},
	"role_config_files.<role> entry <file> is under no runtime.kubernetes.pod.volume_mounts mount_path: …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, top: "role_config_files: {tester: [/etc/legion-fallback/fallback.yml]}\n"}.refuse(t)
	},
	// A fixture names a path under the test's temporary directory as a YAML double-quoted string:
	// in a flow collection, a plain scalar ends or turns into an indicator at a '?', ',' or ']' the
	// directory may hold.
	"role_config_files.<role> names <file>, which the <role>'s Oh My Pi could not read: …": func(t *testing.T) string {
		missing := filepath.Join(t.TempDir(), "missing.yml")
		return refusalFile{top: "role_config_files: {implementer: [" + strconv.Quote(missing) + "]}\n"}.refuse(t)
	},
	"role_config_files.<role> …": func(t *testing.T) string {
		return refusalFile{top: "role_config_files: {implementer: []}\n"}.refuse(t)
	},
	// The one rule `legion config check` and the tmux boot both run over the names an operator
	// gave (tmux.CheckOperatorNames): a provider key named for a variable every pane carries, and
	// a pane variable the runtime sets itself.
	"tmux runtime: provider key <NAME> is a variable every pane already carries": func(t *testing.T) string {
		// The file the key reads is a real one, so the refusal is the name's and not a path's.
		key := filepath.Join(t.TempDir(), "provider-key")
		if err := os.WriteFile(key, []byte("ledger-key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return refusalFile{top: "provider_keys:\n  LEGION_STATE_DIR: file:" + key + "\n"}.refuse(t)
	},
	"tmux runtime: pane variable <NAME> is one the runtime sets on every pane itself": func(t *testing.T) string {
		return refusalFile{top: "runtime:\n  tmux:\n    pane_env:\n      LEGION_ISSUE: DEMO-1\n"}.refuse(t)
	},
	// The launcher directory first, on the pane environment's own PATH: the daemon's own leads
	// with it here (refusalFile.write), so the refusal is the one `pane_env` asked for.
	"the daemon's own PATH leads with <entry>, not the daemon's launcher directory <dir>: …": func(t *testing.T) string {
		return refusalFile{top: "runtime:\n  tmux:\n    pane_env:\n      PATH: /usr/bin:/bin\n"}.refuse(t)
	},
	// The tmux boot resolves, which `legion config check` resolves too (daemon's resolveTmux):
	// a relative LEGION_TMUX_PATH is refused whatever tmux this host has.
	`LEGION_TMUX_PATH is not an absolute executable path: "<path>"`: func(t *testing.T) string {
		t.Setenv("LEGION_TMUX_PATH", "tmux")
		return refusalFile{}.refuse(t)
	},
	// A pane user this host has no account for. The rows the probe makes, and the group row, need
	// a second Unix account and the operator's sudo rule (refusalsNoFixtureDrives).
	`runtime.tmux.pane_user: this host has no user "<name>": make the account and its own group first (docs/deployment.md)`: func(t *testing.T) string {
		return refusalFile{top: "runtime:\n  tmux:\n    pane_user: legion-pane-no-such-account\n"}.refuse(t)
	},
	"runtime.kubernetes.pod.env sets <NAME>, which …": func(t *testing.T) string {
		return refusalFile{kubernetes: true, pod: "    pod:\n      env:\n        PI_CODING_AGENT_DIR: /srv/agent\n"}.refuse(t)
	},
	"worker_stall_backstop_hours.<role> (<bound>) is below the whole stall ladder the <role>'s own plugin runs (<longest call> + <grace> + 2 × <step> = <ladder>, where the first number is …): …": func(t *testing.T) string {
		return refusalFile{top: "worker_stall_backstop_hours: {implementer: 4}\n"}.refuse(t)
	},
	`projects.<KEY>.memory.mode must be off, on, or random (got "…")`: func(t *testing.T) string {
		return refusalFile{project: "    memory: {mode: sometimes, config_files: [/etc/legion-operator/memory.yml]}\n"}.refuse(t)
	},
	"projects.<KEY>.memory is <mode> and names no config_files: …": func(t *testing.T) string {
		return refusalFile{project: "    memory: {mode: on}\n"}.refuse(t)
	},
	"projects.<KEY>.memory names config_files, and worker_backends.<role> is claude, which reads no PI_CONFIG_FILES: …": func(t *testing.T) string {
		return refusalFile{top: "worker_backends: {implementer: claude}\n",
			project: "    memory: {mode: on, config_files: [/etc/legion-operator/memory.yml]}\n"}.refuse(t)
	},
	"projects.<KEY>.memory.config_files entry <file> is under no runtime.kubernetes.pod.volume_mounts mount_path: …": func(t *testing.T) string {
		return refusalFile{kubernetes: true,
			project: "    memory: {mode: on, config_files: [/etc/legion-operator/memory.yml]}\n"}.refuse(t)
	},
	"projects.<KEY>.memory.config_files names <file>, which a memory-group role's Oh My Pi could not read: …": func(t *testing.T) string {
		missing := filepath.Join(t.TempDir(), "missing.yml")
		return refusalFile{project: "    memory: {mode: on, config_files: [" + strconv.Quote(missing) + "]}\n"}.refuse(t)
	},
	"projects.<KEY>.memory.config_files …": func(t *testing.T) string {
		return refusalFile{project: "    memory: {mode: on, config_files: [/etc/legion-operator/memory.yml, /etc/legion-operator/memory.yml]}\n"}.refuse(t)
	},
	// The instructions name a path of a path's shape (lower-case letters, digits, ".", "_", "-" and
	// "/"), which the refusal prints; a test's own directory holds capitals, which it does not.
	"memory instructions file <path> could not be read: …": func(t *testing.T) string {
		overlay := filepath.Join(t.TempDir(), "memory.yml")
		if err := os.WriteFile(overlay, []byte("retry:\n  modelFallback: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return refusalFile{project: "    memory: {mode: on, config_files: [" + strconv.Quote(overlay) + "], instructions: /nonexistent-legion/missing.md}\n"}.refuse(t)
	},
	// The declared experiments. `experiments` is read on the project as the `memory` block is, so
	// each of these is one project key and the kubernetes base only where a pod mount is in view.
	"projects.<KEY>.memory and projects.<KEY>.experiments.memory are one experiment written twice: the memory block is the experiment named memory, so write the block or the key, not both": func(t *testing.T) string {
		return refusalFile{project: "    memory: {}\n    experiments: {memory: {variants: [{name: memory}, {name: none}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.memory names the variants …: its variants must be exactly memory and none, since a draw of it is served to every pod as the issue state's memoryGroup, whose wire enum is those two words, and a third makes the whole body fail to parse": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {memory: {variants: [{name: long}, {name: short}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.memory is unit issue: its unit must be tree, since a draw of it is served to every pod as the issue state's memoryGroup, memoryDrawMode and memoryDrawnAt, which are the draw of the issue's tree, one answer for every issue of it": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {memory: {unit: issue, variants: [{name: memory}, {name: none}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.memory names plan: the memory experiment never sets how an issue is done, since a draw of it is the tree's memory group, so take plan out of its variants and set it on an experiment of its own": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {memory: {mode: random, variants: [{name: memory, plan: owner}, {name: none, plan: default}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments must be a mapping of an experiment's name to its block": func(t *testing.T) string {
		return refusalFile{project: "    experiments: [plan-length]\n"}.refuse(t)
	},
	`projects.<KEY>.experiments key "…" must match ^[a-z0-9-]{1,32}$: an experiment's name is recorded with every draw it makes`: func(t *testing.T) string {
		// A name of the key grammar, with a "_" the experiment pattern refuses: a name outside the
		// grammar is named by its line instead (the `unknown key` row).
		return refusalFile{project: "    experiments: {plan_length: {variants: [{name: long}, {name: control}]}}\n"}.refuse(t)
	},
	`projects.<KEY>.experiments.<NAME>.mode must be off, on, random, or hash (got "…")`: func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {mode: sometimes, variants: [{name: long}, {name: control}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>: mode hash requires unit: issue": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {mode: hash, variants: [{name: long}, {name: control}]}}\n"}.refuse(t)
	},
	`projects.<KEY>.experiments.<NAME>.unit must be tree or issue (got "…")`: func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {unit: pod, variants: [{name: long}, {name: control}]}}\n"}.refuse(t)
	},
	// A word of no key's shape, named by its key and line alone (the capital is no key's).
	"… at line <n> has no key's shape (…): it must be …": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {mode: Sometimes, variants: [{name: long}, {name: control}]}}\n"}.refuse(t)
	},
	`projects.<KEY>.experiments.<NAME>.roles names "…", which is not a Legion issue role (…)`: func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {roles: [controller], variants: [{name: long}, {name: control}]}}\n"}.refuse(t)
	},
	// An entry of no role grammar's word, named by its list and place alone (the capital is no
	// role's): a project's default_steps, which no other row of the table reaches.
	"… entry <n> is outside the role grammar: …": func(t *testing.T) string {
		return refusalFile{project: "    default_steps: [implementer, Reviewer]\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>.variants is required: an experiment draws among the variants its block lists": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {mode: random}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME> is on and names no on_variant: …": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {mode: on, variants: [{name: long}, {name: control}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>.variants.<ARM>.weight must be a whole number above zero (got <n>): …": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {variants: [{name: long, weight: 0}, {name: control}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>.variants.<ARM> names config_files, and worker_backends.<role> is claude, which reads no PI_CONFIG_FILES: …": func(t *testing.T) string {
		return refusalFile{top: "worker_backends: {implementer: claude}\n",
			project: "    experiments: {plan-length: {mode: random, variants: [{name: long, config_files: [/etc/legion-operator/plan.yml]}, {name: control}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>.variants.<ARM>.config_files entry <file> is under no runtime.kubernetes.pod.volume_mounts mount_path: …": func(t *testing.T) string {
		return refusalFile{kubernetes: true,
			project: "    experiments: {plan-length: {mode: random, variants: [{name: long, config_files: [/etc/legion-operator/plan.yml]}, {name: control}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>.variants.<ARM>.config_files …": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {plan-length: {variants: [{name: long, config_files: [/etc/legion-operator/plan.yml, /etc/legion-operator/plan.yml]}, {name: control}]}}\n"}.refuse(t)
	},
	"instructions file <path> of experiment <experiment> variant <variant> could not be read: …": func(t *testing.T) string {
		overlay := filepath.Join(t.TempDir(), "plan.yml")
		if err := os.WriteFile(overlay, []byte("retry:\n  modelFallback: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return refusalFile{project: "    experiments: {plan-length: {mode: random, variants: [{name: long, config_files: [" +
			strconv.Quote(overlay) + "], instructions: /nonexistent-legion/missing.md}, {name: control}]}}\n"}.refuse(t)
	},
	// An experiment that sets how each issue is done: each arm's `plan`.
	`projects.<KEY>.experiments.<NAME>.variants.<ARM>.plan must be owner or default (got "…")`: func(t *testing.T) string {
		return refusalFile{project: "    experiments: {planning: {mode: random, unit: issue, variants: [{name: a, plan: alone}, {name: b, plan: default}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>.variants.<ARM>.plan is owner-alone: the owner doing the whole issue itself in one step. This release of Legion does not carry it out yet.": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {planning: {mode: random, unit: issue, variants: [{name: a, plan: owner}, {name: b, plan: owner-alone}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME>.variants.<ARM> names no plan: each variant of an experiment that sets plan names how its issues are done": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {planning: {mode: random, unit: issue, variants: [{name: a, plan: owner}, {name: b}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME> sets plan and is unit <unit>: an experiment that sets how an issue is done draws for each issue, so write unit: issue": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {planning: {mode: random, unit: tree, variants: [{name: a, plan: owner}, {name: b, plan: default}]}}\n"}.refuse(t)
	},
	"projects.<KEY>.experiments.<NAME> and projects.<KEY>.experiments.<NAME> both set plan: one experiment sets how an issue is done": func(t *testing.T) string {
		return refusalFile{project: "    experiments: {planning: {mode: random, unit: issue, variants: [{name: a, plan: owner}, {name: b, plan: default}]}," +
			" steps: {mode: random, unit: issue, variants: [{name: c, plan: owner}, {name: d, plan: default}]}}\n"}.refuse(t)
	},
	`projects.<KEY>.commit_issue_trailer_repos[<n>] must be "owner/name" (got "…")`: func(t *testing.T) string {
		return refusalFile{project: "    commit_issue_trailer_repos: [acme]\n"}.refuse(t)
	},
	"projects.<KEY>.commit_issue_trailer_repos[<n>] (<owner>/<name>) and projects.<KEY>.commit_issue_trailer_repos[<m>] (<owner>/<name>) name one repository: repository_renames makes … one repository, so the list names it twice; name it once": func(t *testing.T) string {
		return refusalFile{top: "repository_renames: [{from: acme/widgets, to: acme/gadgets}]\n",
			project: "    commit_issue_trailer_repos: [acme/widgets, acme/gadgets]\n"}.refuse(t)
	},
}

// refusalsNoFixtureDrives is every row of that table no fixture can drive, and why: a refusal no
// read of the configuration makes, which is all `legion config check` runs, and a refusal of a
// read it does make that needs a host this test does not have. Each names the test that does
// drive it.
var refusalsNoFixtureDrives = map[string]string{
	"state lock <path> is held by <PROJECT> (pid <n>)": "`legion start` acquires the state lock after configuration is read; " +
		"`legion config check` takes no lock. TestASecondDaemonOnOneStateDirectoryIsRefused exercises the refusal",
	"control path <path> is not a socket": "`legion start` creates the control endpoint after configuration is read; " +
		"`legion config check` opens no socket. TestAControlPathThatIsNotASocketIsNotRemoved exercises the refusal",
	"control socket path <path> exceeds <n> bytes": "`legion start` checks the control socket path after configuration is read; " +
		"`legion config check` opens no socket. TestAControlSocketPathOverTheLimitIsRefusedBeforeTheStore exercises the refusal",
	"write daemon identity at <path>: …": "`legion start` writes the identity after configuration is read; " +
		"`legion config check` writes no identity. TestIdentitySyncFailureDoesNotPublishTheSidecar exercises an identity write failure",
	"project <PROJECT> is held by another live daemon on this database: <boot>, pid <pid>, host <host>, server session <server pid> since <time>": "`legion start` prints it " +
		"once its boot opened the store and another live daemon holds the project on that database: `legion config check` opens no store",
	`capability <name> is open: <detail>; to record a decision, add to legion.yaml: capabilities.decided.<name>: "<reason>"`: "the row marks it a report rather than a refusal: " +
		"the check prints it after the Config OK line and exits 0, so no fixture makes it the message a refusal carries",
	"runtime.tmux.pane_user is <name>, and this daemon could not run …": "the probe runs `legion worker-shim host self-test` as a second Unix user through the operator's sudo rule, " +
		"which no CI host and no issue pod has: internal/daemon's TestTheDaemonRefusesThePaneUserItsOwnKeys drives each of these refusals with a fake switch, and " +
		"TestRealBootProbeThroughTheSudoRule runs the real one where LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION name a second account, its rule's sudo and the legion that rule admits",
	"runtime.tmux.pane_user is <name>, and that user can read <setting> (<path>), which is a key of this daemon's own: every pane would read it. …": "the same probe, " +
		"one row per key of the daemon's: internal/daemon's TestTheDaemonRefusesThePaneUserItsOwnKeys drives each key, and config's TestDaemonKeyFilesNamesEachKeyTheDaemonRead " +
		"holds the list of keys to what the daemon read",
	"runtime.tmux.pane_user is <name> (uid <n>), and the <what> <path> belongs to uid <n>: …": "`legion config check` makes it under a pane user alone, after the same probe through the operator's sudo rule, " +
		"which no CI host and no issue pod has: internal/daemon's TestConfigCheckRefusesWhatAnEarlierDaemonLeftUnderAPaneUser drives the check's read of it with a stand-in for that user, " +
		"and TestABootRefusesAWorkspaceTheDaemonOwnsUnderAPaneUser drives the boot's",
}

// Every row of the troubleshooting page's refusal table (the table under `## The daemon will not
// start`, as troubleshootingExtract copies it) is held to a message the daemon can produce. A row
// is matched this one way: the row's refusal text is a pattern in which `…` and every `<…>`
// placeholder stand for one or more characters of any kind and every other character stands for
// itself, and the pattern must match the fixture's message whole, from its first character to its
// last — so a row that quotes wording the code no longer produces fails, and a row cannot pass by
// being a prefix of something else. A row whose cell quotes two texts joined by "or" is satisfied
// by either; the bare key names such a cell also quotes (`daemon_url`, `advertise_host`) hold no
// space and are no texts. A row in neither table fails naming the row, as does a table row naming
// no row of the copy.
//
//nolint:paralleltest // it sets environment variables of the whole process (refusalFixtures).
func TestTheTroubleshootingTableHoldsEveryRefusalToAMessageTheLoaderProduces(t *testing.T) {
	rows := troubleshootingRows(t)
	named := make(map[string]bool, len(rows))
	compared := 0
	for _, row := range rows {
		texts := refusalTexts(row)
		if len(texts) == 0 {
			t.Errorf("the row %q quotes no refusal text: every row names what the daemon says", row)
			continue
		}
		name := texts[0]
		named[name] = true
		if reason, undrivable := refusalsNoFixtureDrives[name]; undrivable {
			if _, both := refusalFixtures[name]; both {
				t.Errorf("the row %q is in both tables: it is driven by a fixture, or it is not", name)
			}
			if reason == "" {
				t.Errorf("the row %q names no reason no fixture drives it", name)
			}
			continue
		}
		fixture, driven := refusalFixtures[name]
		if !driven {
			t.Errorf("the row %q is in neither table: add it to refusalFixtures with a fixture that makes the daemon print it, or to refusalsNoFixtureDrives with the reason no fixture can", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			says := fixture(t)
			for _, text := range texts {
				if refusalPattern(t, text).MatchString(says) {
					return
				}
			}
			t.Errorf("the row says\n\t%s\nand its fixture's refusal is\n\t%s", strings.Join(texts, "\nor\t"), says)
		})
		compared++
	}
	for _, table := range []struct {
		name string
		rows []string
	}{
		{"refusalFixtures", slices.Sorted(maps.Keys(refusalFixtures))},
		{"refusalsNoFixtureDrives", slices.Sorted(maps.Keys(refusalsNoFixtureDrives))},
	} {
		for _, name := range table.rows {
			if !named[name] {
				t.Errorf("%s names %q, which is no row of the table: a row that moved is renamed here too, a row that went is deleted here", table.name, name)
			}
		}
	}
	t.Logf("rows compared: %d of the table's %d", compared, len(rows))
	if compared == 0 {
		t.Fatal("no row was compared: a table that holds nothing proves nothing")
	}
}

// refusalWildcard is what a row's text leaves open: `…` and a `<…>` placeholder. A Go format
// verb is no wildcard of this page: a row quotes what the daemon prints, and the daemon prints
// the pattern or the value the verb stood for, never the verb.
var refusalWildcard = regexp.MustCompile(`…|<[^<>]*>`)

// codeSpan is one `…` span of a row's cell.
var codeSpan = regexp.MustCompile("`([^`]+)`")

// refusalPattern is one row's text as the expression a refusal must match whole.
func refusalPattern(t *testing.T, text string) *regexp.Regexp {
	t.Helper()
	var expression strings.Builder
	expression.WriteString(`\A`)
	last := 0
	for _, at := range refusalWildcard.FindAllStringIndex(text, -1) {
		expression.WriteString(regexp.QuoteMeta(text[last:at[0]]))
		expression.WriteString(`(?s:.+)`)
		last = at[1]
	}
	expression.WriteString(regexp.QuoteMeta(text[last:]))
	expression.WriteString(`\z`)
	pattern, err := regexp.Compile(expression.String())
	if err != nil {
		t.Fatalf("the row %q is no pattern: %v", text, err)
	}
	return pattern
}

// refusalTexts is the code spans of a row's `It says` cell that are refusal texts: a refusal holds
// a space, where the bare keys a cell also quotes do not. The first is the row's name in the two
// tables above, the rest the alternatives the cell joins with "or".
func refusalTexts(cell string) []string {
	var texts []string
	for _, span := range codeSpan.FindAllStringSubmatch(cell, -1) {
		if strings.Contains(span[1], " ") {
			texts = append(texts, span[1])
		}
	}
	return texts
}

// troubleshootingRows is the `It says` cell of every row of the table under `## The daemon will
// not start`, in the page's order, read out of troubleshootingExtract in this package's directory.
func troubleshootingRows(t *testing.T) []string {
	t.Helper()
	body, err := os.ReadFile(troubleshootingExtract)
	if err != nil {
		t.Fatalf("read %s: %v", troubleshootingExtract, err)
	}
	// The header is the run of `#` lines the copy opens with; what stands under it is the page's
	// own bytes, the heading's line first.
	page := string(body)
	for strings.HasPrefix(page, "#") {
		_, page, _ = strings.Cut(page, "\n")
	}
	at := strings.Index(page, daemonWillNotStart+"\n")
	if at < 0 {
		t.Fatalf("%s has no %q heading", troubleshootingExtract, daemonWillNotStart)
	}
	var rows []string
	for _, line := range strings.Split(page[at+len(daemonWillNotStart):], "\n") {
		if strings.HasPrefix(line, "## ") {
			break
		}
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) != 4 || strings.TrimSpace(cells[0]) != "" || strings.TrimSpace(cells[3]) != "" {
			t.Fatalf("the row %q is no two-cell row; a cell holding a `|` needs another reader here", line)
		}
		says := strings.TrimSpace(cells[1])
		if says == "It says" || strings.Trim(says, "- ") == "" {
			continue
		}
		rows = append(rows, says)
	}
	if len(rows) == 0 {
		t.Fatalf("%s holds no row under %q", troubleshootingExtract, daemonWillNotStart)
	}
	return rows
}

// refusalFile is the legion.yaml one fixture writes: a file `legion config check` passes,
// minus every base line drop names and plus the fixture's own keys, so a fixture's refusal is the
// one thing it asks for. Its Postgres is unreachable and its App keys are never run, as every
// `legion config check` fixture's are: the base is the one main_test.go's own passing fixtures are built
// from (tmuxCheckKeys, legiontest.KubernetesCheckKeys, legiontest.KubernetesCheckRuntime, legiontest.CheckConfigKubeconfig), so a
// key a passing file needs is written once for both.
type refusalFile struct {
	kubernetes bool
	drop       []string
	top        string
	pod        string
	project    string
}

// refuse runs the real `legion config check` over the file and answers the one refusal it
// printed, without the `legion config check: ` the command prefixes it with.
func (f refusalFile) refuse(t *testing.T) string {
	t.Helper()
	config := f.write(t)
	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	const prefix = "legion config check: "
	says := errb.String()
	if code != 1 || out.Len() != 0 || !strings.HasPrefix(says, prefix) || !strings.HasSuffix(says, "\n") {
		t.Fatalf("legion config check = %d, stdout %q, stderr %q; want 1, nothing, and one refusal", code, out.String(), says)
	}
	return strings.TrimSuffix(strings.TrimPrefix(says, prefix), "\n")
}

// write writes the file and the files it names, and answers its path.
func (f refusalFile) write(t *testing.T) string {
	t.Helper()
	legiontest.LegionState(t)
	omp, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_OMP_PATH", omp)
	t.Setenv("LEGION_GH_PATH", omp)
	dir := t.TempDir()
	leadPathWithLauncherDir(t, filepath.Join(dir, "state"))
	beside := map[string]string{"operator-token": "operator\n"}
	base := tmuxCheckKeys
	if f.kubernetes {
		base = legiontest.KubernetesCheckKeys
		beside["envoy-token"] = "envoy\n"
		beside["dispatch-token"] = "dispatch\n"
		beside["kubeconfig"] = legiontest.CheckConfigKubeconfig
	}
	var body strings.Builder
	fmt.Fprintf(&body, "state_dir: %s\n", filepath.Join(dir, "state"))
	kept := func(block string) {
		for _, line := range strings.Split(strings.TrimSuffix(block, "\n"), "\n") {
			if slices.ContainsFunc(f.drop, func(prefix string) bool { return strings.HasPrefix(strings.TrimSpace(line), prefix) }) {
				continue
			}
			body.WriteString(line + "\n")
		}
	}
	kept(base)
	body.WriteString(f.top)
	body.WriteString("projects:\n  DEMO:")
	if f.project == "" {
		body.WriteString(" {}\n")
	} else {
		body.WriteString("\n" + f.project)
	}
	if f.kubernetes {
		kept(legiontest.KubernetesCheckRuntime)
		body.WriteString(f.pod)
	}
	config := filepath.Join(dir, "legion.yaml")
	beside[config] = body.String()
	for name, contents := range beside {
		if !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return config
}
