package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// probeSwitch is a paneuser.Switch that answers what a row planted: who the helper turned out to
// be, which of the paths it is asked about that user reads, and why it could not read the rest
// ("permission denied" where the row planted none). It runs nothing, so a row says what a sudo
// rule, a kernel and a set of modes would have said without any of the three.
type probeSwitch struct {
	self     paneuser.SelfTestAnswer
	selfErr  error
	readable map[string]bool
	why      string
}

var _ paneuser.Switch = probeSwitch{}

func (s probeSwitch) Host(_ context.Context, op string, request any, answer func(line []byte) error) error {
	say := func(v any) error {
		line, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return answer(line)
	}
	switch op {
	case paneuser.OpSelfTest:
		if s.selfErr != nil {
			return s.selfErr
		}
		return say(s.self)
	case paneuser.OpCanRead:
		asked, ok := request.(paneuser.CanReadRequest)
		if !ok {
			return fmt.Errorf("the can-read op was sent a %T", request)
		}
		for _, path := range asked.Paths {
			read := paneuser.CanReadAnswer{Path: path, Readable: s.readable[path]}
			if !read.Readable {
				read.Why = cmp.Or(s.why, "permission denied")
			}
			if err := say(read); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("the probe sent the op %q", op)
}

// probedHelper is the pane user's helper as the rows of a probe a pane ends stand it in: each
// self-test goes to the switch the row points it at (answerWith) — a stand-in helper this process
// runs, which a pane kills or stops or sudo refuses (paneusertest.StandIn), or one that answers
// (probeSwitch) — each can-read goes to canRead where set (answerCanReadWith), else to
// probeSwitch{}, which answers that the pane user reads none of the files it is asked about, and
// the gate op, which each launch runs once the probe has passed, passes.
type probedHelper struct {
	mu        sync.Mutex
	selfTest  paneuser.Switch
	canRead   paneuser.Switch
	selfTests int
}

var _ paneuser.Switch = (*probedHelper)(nil)

func (h *probedHelper) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	switch op {
	case paneuser.OpSelfTest:
		h.mu.Lock()
		h.selfTests++
		selfTest := h.selfTest
		h.mu.Unlock()
		return selfTest.Host(ctx, op, request, answer)
	case paneuser.OpCanRead:
		h.mu.Lock()
		canRead := h.canRead
		h.mu.Unlock()
		if canRead == nil {
			canRead = probeSwitch{}
		}
		return canRead.Host(ctx, op, request, answer)
	case paneuser.OpGate:
		line, err := json.Marshal(paneuser.ActLine{Kind: paneuser.LineDone})
		if err != nil {
			return err
		}
		return answer(line)
	}
	return fmt.Errorf("the probe's stand-in helper was sent the op %q", op)
}

// answerWith sends each self-test from now on to selfTest.
func (h *probedHelper) answerWith(selfTest paneuser.Switch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.selfTest = selfTest
}

// answerCanReadWith sends each can-read from now on to canRead.
func (h *probedHelper) answerCanReadWith(canRead paneuser.Switch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.canRead = canRead
}

// sent is how many self-tests the daemon has sent.
func (h *probedHelper) sent() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.selfTests
}

// probedStandInPaneUser is standInPaneUser whose pane user is read as readPaneUser reads it: the
// boot's probe runs through host over the pane user's own environment (probedPaneUser), so a row
// reads what the boot and `legion config check` make of the probe's answer or of its end.
func probedStandInPaneUser(cfg config.Config, account paneuser.Account, host paneuser.Switch) (config.Config, *paneUserHost) {
	cfg, panes := standInPaneUser(cfg, account, host)
	panes.deployment = func(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo string) (paneUserRead, error) {
		pane, err := paneuser.NewDeployment(account, host, sudo)
		if err != nil {
			return paneUserRead{}, err
		}
		return probedPaneUser(pane, newPaneUserProbe(host, account, cfg, tmux.PaneUserEnvironment(environ, account), lookup))
	}
	return cfg, panes
}

// probedLaunchGate is the gate each launch of a boot under a pane user runs, as prepare builds it
// for cfg, over helper, which the boot's probe runs through first; and the self-test answer of a
// helper that is that pane user, with every name of the pane environment the boot read arriving.
func probedLaunchGate(t *testing.T, cfg config.Config, account paneuser.Account, helper paneuser.Switch) (func(context.Context) error, paneuser.SelfTestAnswer) {
	t.Helper()
	f := newFakeOmp(t, "yes")
	getenv := func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return f.path
		}
		return os.Getenv(name)
	}
	cfg, panes := probedStandInPaneUser(cfg, account, helper)
	o := bootEnviron(cfg, overrides{getenv: getenv})
	o.paneUser = panes
	p, err := prepare(cfg, quietLogger(), o)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if p.launchGate == nil {
		t.Fatal("a boot under a pane user built no gate for its launches")
	}
	names := slices.Sorted(maps.Keys(tmux.PaneUserEnvironment(o.environment(), account)))
	return p.launchGate, paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: names}
}

// probeWarning is what the boot's one line of a probe that ended before it answered begins with.
const probeWarning = "legion daemon: the boot probe of the pane user ended before it answered"

// A boot under `runtime.tmux.pane_user` asks that user, through the switch, who it is and which
// of the daemon's own files it reads, and refuses the deployment on every answer that would give
// a pane more than it may have. `legion config check` makes the same reads, so an operator meets
// each of these before a daemon is started.
//
// The rows are the whole of what the probe refuses: a sudo rule that does not work or that names
// the wrong user, a kernel that hides the pane user's processes from the daemon, a pane
// environment sudo dropped a name from, each key of the daemon's own that the pane user can read,
// and an overlay a pane names and that user cannot. The rows that pass are deployments too: one
// overlay several roles name, which is asked about once; the pane seed, which is every pane's by
// design; a host where none of the keys is readable, which is what the operator is asked for; and
// a /proc mounted with `hidepid` whose `gid=` is a group of the daemon's, which is the other
// remedy the refusal of a hiding /proc names.
//
// A pane runs as the pane user, so it can end or stop the probe's helper before it answers. The
// rows after the table read the probe's own helper through a stand-in this process runs: sudo
// refusing the rule, which exits 1 with sudo's words before any process of the pane user's runs,
// refuses the boot and the check, naming the rule; a helper a pane killed, and one it stopped,
// which the probe's bound ends, are one warning at the boot and in the check, and the boot goes
// on. Each launch then runs the probe again before its pane starts, and is refused with the
// probe's reason — its end, or the fault it answers — until a run answers with no fault, after
// which no launch runs it again.
func TestTheDaemonRefusesThePaneUserItsOwnKeys(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The account stands for the operator's pane user: not root, not this process's own.
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	// The daemon's own environment, as boot read it. LEDGER_ENDPOINT and PYTHONPATH are the
	// operator's own variables, which every pane carries and sudo must not drop; sudo's built-in
	// env_delete list holds PYTHONPATH.
	environ := []string{"PATH=/usr/bin:/bin", "LEDGER_ENDPOINT=https://ledger.example", "PYTHONPATH=/opt/ledger/python"}
	paneEnv := tmux.PaneUserEnvironment(environ, account)

	write := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	daemonSeed, daemonSeedVariable := write("daemon.nk"), write("daemon-variable.nk")
	serviceToken, serviceTokenVariable := write("service.jwt"), write("service-variable.jwt")
	operator, passfile, pgpassfile, clientKey, pgsslkey := write("operator-token"), write("dsn-pgpass"), write("variable-pgpass"), write("dsn.key"), write("variable.key")
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	ownPgpass := filepath.Join(home, ".pgpass")
	if err := os.WriteFile(ownPgpass, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, paneSeed := write("overlay.json"), write("pane.nk")
	ownEnviron := fmt.Sprintf("/proc/%d/environ", os.Getpid())
	dsn := func(query string) string { return "postgres://legion@db.internal.example:5432/legion?" + query }

	// The three configuration files of the rows that read one: the database URL in the file, an
	// App's key in the file, and neither, which makes the file no key of the daemon's at all.
	const appsWithKeys = "github_apps:\n  implement:\n    app_id: \"1\"\n    private_key: implement-app-key\n  review:\n    app_id: \"2\"\n    private_key: review-app-key\n"
	const appsWithCommands = "github_apps:\n  implement:\n    app_id: \"1\"\n    private_key_command: /opt/legion/implement-key\n  review:\n    app_id: \"2\"\n    private_key_command: /opt/legion/review-key\n"
	yaml := func(body string, environ map[string]string) (config.Config, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "legion.yaml")
		header := "project: DEMO\nstate_dir: /var/lib/legion\nprojects:\n  DEMO: {}\ngates:\n  design: root-issues\nnats_urls: [nats://127.0.0.1:4222]\n"
		if err := os.WriteFile(path, []byte(header+body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadForValidation(path, func(name string) string { return environ[name] })
		if err != nil {
			t.Fatalf("load the configuration: %v", err)
		}
		return cfg, path
	}
	fromTheEnvironment := map[string]string{"LEGION_POSTGRES_DSN": dsn("sslmode=disable")}
	withDSN, withDSNPath := yaml("postgres_dsn: "+dsn("sslmode=disable")+"\n"+appsWithCommands, nil)
	withAppKey, withAppKeyPath := yaml(appsWithKeys, fromTheEnvironment)
	noKeyOfItsOwn, noKeyOfItsOwnPath := yaml(appsWithCommands, fromTheEnvironment)

	// The helper the rows start from: the pane user, this process's pid, which the daemon reads
	// /proc/<pid>/stat of, and every name of the pane environment with one of sudo's own beside
	// them.
	arrived := append(slices.Sorted(maps.Keys(paneEnv)), "SUDO_USER")
	good := paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: arrived}
	// hidingProc is a /proc whose mount options are options and where the helper's pid is gone, as
	// it is once the helper has exited, so the daemon judges the mount's options alone.
	hidingProc := func(options string) func(string) ([]byte, error) {
		return func(path string) ([]byte, error) {
			if path == "/proc/self/mountinfo" {
				return []byte("22 1 0:5 / / rw shared:1 - ext4 /dev/root rw\n23 28 0:21 / /proc rw,relatime shared:12 - proc proc " + options + "\n"), nil
			}
			return nil, fs.ErrNotExist
		}
	}
	// The daemon's own groups as the rows' kernel counts them: its gid, 1000, and one
	// supplementary group.
	theDaemonsGroups := []int{1000, 1007}

	for _, tc := range []struct {
		name     string
		cfg      config.Config
		environ  map[string]string
		readable []string
		self     func(*paneuser.SelfTestAnswer)
		selfErr  error
		readProc func(string) ([]byte, error)
		groups   []int
		says     []string
		absent   []string
	}{
		{name: "the sudo rule does not work", selfErr: errors.New("exit status 1: sudo: a password is required"),
			says: []string{"could not run `legion worker-shim host` as that user", "sudo: a password is required", "docs/deployment.md"}},
		{name: "the helper ran as root", self: func(a *paneuser.SelfTestAnswer) { a.UID = 0 },
			says: []string{"ran as root (uid 0)", "docs/deployment.md"}},
		{name: "the helper ran as the daemon's own user", self: func(a *paneuser.SelfTestAnswer) { a.UID = os.Getuid() },
			says: []string{"ran as this daemon's own user"}},
		{name: "the helper ran as a third user", self: func(a *paneuser.SelfTestAnswer) { a.UID = account.UID + 7 },
			says: []string{fmt.Sprintf("ran as uid %d", account.UID+7)}},
		// The name is the operator's own and no env_delete of the operator's names it, as with a
		// name sudo's built-in list drops: the refusal names the two remedies that let it through.
		{name: "sudo dropped a name of the pane environment",
			self: func(a *paneuser.SelfTestAnswer) {
				a.Names = slices.DeleteFunc(slices.Clone(arrived), func(name string) bool { return name == "LEDGER_ENDPOINT" })
			},
			says: []string{"sudo dropped LEDGER_ENDPOINT", "`Defaults:<daemon user> env_delete -= \"LEDGER_ENDPOINT\"`",
				"take them out of the daemon's own environment"},
			absent: []string{"https://ledger.example", "SETENV", "no env_delete"}},
		{name: "sudo dropped two names, as its built-in env_delete list drops PYTHONPATH",
			self: func(a *paneuser.SelfTestAnswer) {
				a.Names = slices.DeleteFunc(slices.Clone(arrived), func(name string) bool { return name == "LEDGER_ENDPOINT" || name == "PYTHONPATH" })
			},
			says: []string{"sudo dropped LEDGER_ENDPOINT, PYTHONPATH", "`Defaults:<daemon user> env_delete -= \"LEDGER_ENDPOINT PYTHONPATH\"`",
				"take them out of the daemon's own environment"},
			absent: []string{"https://ledger.example", "/opt/ledger/python"}},
		{name: "the kernel refuses the daemon the helper's own /proc entry",
			readProc: func(string) ([]byte, error) { return nil, fs.ErrPermission },
			says:     []string{"hides that user's processes from the daemon", "hidepid=0", "a `gid=` naming a group the daemon's own user is in"}},
		{name: "the /proc mount hides it outright",
			readProc: hidingProc("rw,hidepid=2"),
			says:     []string{"/proc is mounted hidepid=2 and no gid=", "hidepid=0", "a `gid=` naming a group the daemon's own user is in"}},
		// What the refusal tells the operator to do passes: the mount's `gid=` names the daemon's
		// own gid, or one of its supplementary groups, and the kernel shows that group every
		// process.
		{name: "the /proc mount shows every process to the daemon's own group",
			readProc: hidingProc("rw,gid=1000,hidepid=invisible")},
		{name: "the /proc mount shows every process to a supplementary group of the daemon's",
			readProc: hidingProc("rw,gid=1007,hidepid=noaccess")},
		{name: "the /proc mount names no gid=, and the daemon is in group 0, the kernel's default",
			readProc: hidingProc("rw,hidepid=invisible"), groups: []int{0}},
		{name: "the /proc mount shows every process to a group the daemon is not in",
			readProc: hidingProc("rw,gid=1001,hidepid=invisible"),
			says: []string{"/proc is mounted hidepid=invisible,gid=1001, a group this daemon is not a member of",
				"hidepid=0", "a `gid=` naming a group the daemon's own user is in"}},
		{name: "hidepid=ptraceable hides it from the daemon whatever its groups",
			readProc: hidingProc("rw,gid=1000,hidepid=ptraceable"),
			says:     []string{"/proc is mounted hidepid=ptraceable", "Mount /proc with hidepid=0", "whatever groups it is in"},
			absent:   []string{"a `gid=` naming"}},
		{name: "the configuration file holds the database URL", cfg: withDSN, readable: []string{withDSNPath},
			says: []string{"the configuration file", withDSNPath, "chmod o-rwx,g-rwx"}},
		{name: "the configuration file holds an App's private key", cfg: withAppKey, readable: []string{withAppKeyPath},
			says: []string{"the configuration file", withAppKeyPath}},
		{name: "the database URL comes from the environment, so the file is no key",
			cfg: noKeyOfItsOwn, readable: []string{noKeyOfItsOwnPath}},
		{name: "the daemon's own NATS seed file", cfg: config.Config{NatsDaemonNkeySeedFile: daemonSeed}, readable: []string{daemonSeed},
			says: []string{"nats_daemon_nkey_seed_file", daemonSeed}},
		{name: "the daemon's own NATS seed file named by the variable",
			environ: map[string]string{"NATS_DAEMON_NKEY_SEED_FILE": daemonSeedVariable}, readable: []string{daemonSeedVariable},
			says: []string{"NATS_DAEMON_NKEY_SEED_FILE", daemonSeedVariable}},
		{name: "the daemon's own NATS service token", cfg: config.Config{NatsDaemonServiceTokenFile: serviceToken}, readable: []string{serviceToken},
			says: []string{"nats_daemon_service_token_file", serviceToken}},
		{name: "the daemon's own NATS service token named by the variable",
			environ: map[string]string{"NATS_DAEMON_SERVICE_TOKEN_FILE": serviceTokenVariable}, readable: []string{serviceTokenVariable},
			says: []string{"NATS_DAEMON_SERVICE_TOKEN_FILE", serviceTokenVariable}},
		{name: "the operator bearer", cfg: config.Config{OperatorTokenFile: operator}, readable: []string{operator},
			says: []string{"operator_token_file", operator}},
		{name: "the database password file the URL names", cfg: config.Config{PostgresDSN: dsn("passfile=" + passfile)}, readable: []string{passfile},
			says: []string{"postgres_dsn's passfile", passfile}},
		{name: "the database password file the variable names", cfg: config.Config{PostgresDSN: dsn("sslmode=disable")},
			environ: map[string]string{"PGPASSFILE": pgpassfile}, readable: []string{pgpassfile},
			says: []string{"PGPASSFILE", pgpassfile}},
		{name: "the daemon user's own pgpass", cfg: config.Config{PostgresDSN: dsn("sslmode=disable")},
			environ: map[string]string{"HOME": home}, readable: []string{ownPgpass},
			says: []string{"the daemon user's ~/.pgpass", ownPgpass}},
		{name: "the client key the URL names", cfg: config.Config{PostgresDSN: dsn("sslkey=" + clientKey)}, readable: []string{clientKey},
			says: []string{"postgres_dsn's sslkey", clientKey}},
		{name: "the client key the variable names", cfg: config.Config{PostgresDSN: dsn("sslmode=verify-full")},
			environ: map[string]string{"PGSSLKEY": pgsslkey}, readable: []string{pgsslkey},
			says: []string{"PGSSLKEY", pgsslkey}},
		{name: "the daemon's own environment through /proc", readable: []string{ownEnviron},
			says: []string{"this daemon's own environment", ownEnviron}},
		{name: "an overlay a pane names and the pane user cannot read",
			cfg:  config.Config{RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {overlay}}},
			says: []string{"role_config_files.tester names " + overlay, "permission denied"}},
		// The deployment docs/kubernetes.md and the running-legion guide write, where three roles
		// name one overlay: the probe asks about that file once, so the answers it reads are as
		// many as the paths it asked about, and the boot passes.
		{name: "one overlay three roles name, which the pane user reads",
			cfg: config.Config{RoleConfigFiles: map[claim.Role][]string{
				claim.RoleImplementer: {overlay}, claim.RoleTester: {overlay}, claim.RoleMerger: {overlay}}},
			readable: []string{overlay}},
		{name: "the pane seed, which every pane holds by design",
			cfg: config.Config{NatsNkeySeedFile: paneSeed}, readable: []string{paneSeed}},
		{name: "a host where the pane user reads none of the daemon's keys",
			cfg: config.Config{
				NatsDaemonNkeySeedFile: daemonSeed, NatsDaemonServiceTokenFile: serviceToken, OperatorTokenFile: operator,
				PostgresDSN: dsn("passfile=" + passfile), RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {overlay}}},
			environ: map[string]string{"HOME": home, "PGSSLKEY": pgsslkey}, readable: []string{overlay}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			self := good
			if tc.self != nil {
				tc.self(&self)
			}
			readable := map[string]bool{}
			for _, path := range tc.readable {
				readable[path] = true
			}
			readProc := tc.readProc
			if readProc == nil {
				readProc = os.ReadFile
			}
			groups := tc.groups
			if groups == nil {
				groups = theDaemonsGroups
			}
			probe := paneUserProbe{
				host:    probeSwitch{self: self, selfErr: tc.selfErr, readable: readable},
				account: account, cfg: tc.cfg, paneEnv: paneEnv, lookup: lookup(tc.environ), readProc: readProc,
				groups: func() []int { return groups },
			}

			err := probe.run(context.Background())

			if len(tc.says) == 0 {
				if err != nil {
					t.Fatalf("the probe refused the boot: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("the probe refused nothing, want a refusal naming %q", tc.says)
			}
			for _, want := range tc.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the probe = %q, want it to name %q", err, want)
				}
			}
			for _, never := range tc.absent {
				if strings.Contains(err.Error(), never) {
					t.Errorf("the probe = %q, want nothing of %q", err, never)
				}
			}
		})
	}

	for _, tc := range []struct {
		name string
		// helper is the stand-in helper's script for the self-test, and bound the probe's own
		// bound (slow_command_timeout_seconds) where the row needs a short one.
		helper  string
		bound   time.Duration
		refuses []string
		warns   []string
	}{
		{name: "sudo refuses the rule", helper: "echo 'sudo: a password is required' >&2\nexit 1\n",
			refuses: []string{"could not run `legion worker-shim host` as that user", "exit status 1: sudo: a password is required", paneUserSudoRule}},
		{name: "a pane killed the helper before it answered", helper: "kill -KILL $$\n",
			warns: []string{"the self-test of `legion worker-shim host` as that user ended before it answered", "signal: killed", "each launch under that user runs the probe again"}},
		{name: "a pane stopped the helper", helper: paneusertest.Stops(), bound: paneusertest.RowBound,
			warns: []string{"the self-test helper had not finished when its bound of " + paneusertest.RowBound.String() + " passed", "each launch under that user runs the probe again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			if tc.bound != 0 {
				cfg.SlowCommandTimeout = tc.bound
			}
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
			helper := &probedHelper{}
			helper.answerWith(paneusertest.StandIn(t, account, tc.helper).Switch)
			cfg, panes := probedStandInPaneUser(cfg, account, helper)
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			var logged syncBuffer

			_, booted := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o)
			_, warnings, checked := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes)

			if len(tc.refuses) > 0 {
				for what, err := range map[string]error{"the boot": booted, "legion config check": checked} {
					if err == nil {
						t.Errorf("%s refused nothing, want a refusal naming %q", what, tc.refuses)
						continue
					}
					for _, want := range tc.refuses {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("%s = %q, want it to name %q", what, err, want)
						}
					}
				}
				return
			}
			if booted != nil || checked != nil {
				t.Fatalf("the boot answered %v and legion config check %v, want both to go on past a probe that ended before it answered", booted, checked)
			}
			lines := loggedLines(t, logged.String(), probeWarning)
			if len(lines) != 1 {
				t.Fatalf("the boot logged the probe's end in %d lines, want one; the log reads:\n%s", len(lines), logged.String())
			}
			said, _ := lines[0]["msg"].(string)
			if lines[0]["level"] != slog.LevelWarn.String() {
				t.Errorf("the boot's line of the probe's end is %v, want a warning", lines[0])
			}
			printed := slices.DeleteFunc(slices.Clone(warnings), func(warning string) bool { return !strings.HasPrefix(warning, probeWarning) })
			if len(printed) != 1 {
				t.Fatalf("legion config check printed %d warnings of the probe's end (%q), want one", len(printed), warnings)
			}
			for _, want := range tc.warns {
				if !strings.Contains(said, want) {
					t.Errorf("the boot's warning %q does not name %q", said, want)
				}
				if !strings.Contains(printed[0], want) {
					t.Errorf("legion config check's warning %q does not name %q", printed[0], want)
				}
			}
		})
	}

	t.Run("each launch runs the probe again until a run answers with no fault", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		cfg := testConfig(t)
		account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
		helper := &probedHelper{}
		helper.answerWith(paneusertest.StandIn(t, account, "kill -KILL $$\n").Switch)
		launch, answered := probedLaunchGate(t, cfg, account, helper)

		err := launch(ctx)
		if err == nil || !strings.Contains(err.Error(), "ended before it answered") || !strings.Contains(err.Error(), "signal: killed") {
			t.Fatalf("a launch while a pane still kills the probe's helper = %v, want it refused with the probe's end", err)
		}
		helper.answerWith(probeSwitch{self: answered})
		if err := launch(ctx); err != nil {
			t.Fatalf("a launch whose probe answers with no fault = %v, want it to start", err)
		}
		sent := helper.sent()
		if err := launch(ctx); err != nil {
			t.Fatalf("a launch after a probe answered with no fault = %v, want it to start", err)
		}
		if again := helper.sent(); again != sent {
			t.Errorf("a launch after a probe answered with no fault sent %d more self-tests, want none: what a probe proved stands", again-sent)
		}
	})

	t.Run("a launch whose probe answers a fault is refused naming it", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		cfg := testConfig(t)
		account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
		helper := &probedHelper{}
		helper.answerWith(paneusertest.StandIn(t, account, "kill -KILL $$\n").Switch)
		launch, answered := probedLaunchGate(t, cfg, account, helper)
		answered.UID = 0
		helper.answerWith(probeSwitch{self: answered})

		for range 2 {
			if err := launch(ctx); err == nil || !strings.Contains(err.Error(), "ran as root (uid 0)") || !strings.Contains(err.Error(), paneUserSudoRule) {
				t.Fatalf("a launch whose probe answers that the helper ran as root = %v, want it refused naming that fault", err)
			}
		}
	})

	// A fault the helper answered refuses the boot, `legion config check` and each launch even
	// when a pane stops the helper after it wrote its line: how the helper ended then reads as
	// unanswered, which takes back nothing the helper already answered.
	marshal := func(t *testing.T, v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, cfg config.Config, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper
		says  []string
	}{
		{
			name: "self-test answers a fault and then a pane stops the helper",
			setup: func(t *testing.T, _ config.Config, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
				clean.UID = 0
				h := &probedHelper{}
				h.answerWith(paneusertest.StandIn(t, account, paneusertest.Stops(marshal(t, clean))).Switch)
				return h
			},
			says: []string{"ran as root (uid 0)", paneUserSudoRule},
		},
		{
			name: "can-read answers a readable key and then a pane stops the helper",
			setup: func(t *testing.T, _ config.Config, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
				fault := paneuser.CanReadAnswer{Path: ownEnviron, Readable: true}
				h := &probedHelper{}
				h.answerWith(probeSwitch{self: clean})
				h.answerCanReadWith(paneusertest.StandIn(t, account, paneusertest.Stops(marshal(t, fault))).Switch)
				return h
			},
			says: []string{"this daemon's own environment", ownEnviron, "chmod o-rwx,g-rwx"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cleanFor := func(cfg config.Config, account paneuser.Account) paneuser.SelfTestAnswer {
				names := slices.Sorted(maps.Keys(tmux.PaneUserEnvironment(tmuxBootEnviron(cfg.StateDir), account)))
				return paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: names}
			}
			checkRefusal := func(t *testing.T, what string, err error) {
				t.Helper()
				if err == nil {
					t.Fatalf("%s refused nothing, want a refusal naming %q", what, tc.says)
				}
				for _, want := range tc.says {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s = %q, want it to name %q", what, err, want)
					}
				}
				if strings.Contains(err.Error(), "ended before it answered") {
					t.Errorf("%s = %q, want the answered fault and not an unanswered probe", what, err)
				}
			}
			t.Run("boot", func(t *testing.T) {
				t.Parallel()
				cfg := testConfig(t)
				cfg.SlowCommandTimeout = paneusertest.RowBound
				account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
				helper := tc.setup(t, cfg, account, cleanFor(cfg, account))
				cfg, panes := probedStandInPaneUser(cfg, account, helper)
				o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
				o.paneUser = panes
				_, err := prepare(cfg, quietLogger(), o)
				checkRefusal(t, "the boot", err)
			})
			t.Run("config check", func(t *testing.T) {
				t.Parallel()
				cfg := testConfig(t)
				cfg.SlowCommandTimeout = paneusertest.RowBound
				account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
				helper := tc.setup(t, cfg, account, cleanFor(cfg, account))
				cfg, panes := probedStandInPaneUser(cfg, account, helper)
				_, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes)
				checkRefusal(t, "legion config check", err)
			})
			t.Run("launch", func(t *testing.T) {
				t.Parallel()
				cfg := testConfig(t)
				cfg.SlowCommandTimeout = paneusertest.RowBound
				account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
				bootHelper := &probedHelper{}
				bootHelper.answerWith(paneusertest.StandIn(t, account, "kill -KILL $$\n").Switch)
				launch, answered := probedLaunchGate(t, cfg, account, bootHelper)
				faulty := tc.setup(t, cfg, account, answered)
				bootHelper.answerWith(faulty.selfTest)
				bootHelper.answerCanReadWith(faulty.canRead)
				checkRefusal(t, "the launch", launch(context.Background()))
			})
		})
	}

	t.Run("a fault-free self-test answer whose helper a pane then stopped still warns and probes again at each launch", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		cfg.SlowCommandTimeout = paneusertest.RowBound
		f := newFakeOmp(t, "yes")
		getenv := func(name string) string {
			if name == "LEGION_OMP_PATH" {
				return f.path
			}
			return os.Getenv(name)
		}
		account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
		names := slices.Sorted(maps.Keys(tmux.PaneUserEnvironment(tmuxBootEnviron(cfg.StateDir), account)))
		clean := paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: names}
		helper := &probedHelper{}
		helper.answerWith(paneusertest.StandIn(t, account, paneusertest.Stops(marshal(t, clean))).Switch)
		cfg, panes := probedStandInPaneUser(cfg, account, helper)
		o := bootEnviron(cfg, overrides{getenv: getenv, paneUser: panes})
		var logged syncBuffer

		p, booted := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o)
		if booted != nil {
			t.Fatalf("the boot answered %v, want it to warn and go on where a fault-free self-test helper was stopped", booted)
		}
		lines := loggedLines(t, logged.String(), probeWarning)
		if len(lines) != 1 {
			t.Fatalf("the boot logged the probe's end in %d lines, want one; the log reads:\n%s", len(lines), logged.String())
		}
		if err := p.launchGate(context.Background()); err == nil || !strings.Contains(err.Error(), "ended before it finished") {
			t.Fatalf("a launch while the helper stops after its fault-free answer = %v, want it refused until a run finishes cleanly", err)
		}
		helper.answerWith(probeSwitch{self: clean})
		if err := p.launchGate(context.Background()); err != nil {
			t.Fatalf("a launch once a run answers cleanly and finishes = %v, want it to start", err)
		}
	})
}

// canReadAnswering is a paneuser.Switch whose can-read answers the lines answers makes of the
// paths it was asked about, in order: a helper of the pane user's, whose lines are its own.
type canReadAnswering func(asked []string) []paneuser.CanReadAnswer

func (a canReadAnswering) Host(_ context.Context, op string, request any, answer func(line []byte) error) error {
	asked, ok := request.(paneuser.CanReadRequest)
	if op != paneuser.OpCanRead || !ok {
		return fmt.Errorf("the can-read stand-in was sent the op %q with a %T", op, request)
	}
	for _, said := range a(asked.Paths) {
		line, err := json.Marshal(said)
		if err != nil {
			return err
		}
		if err := answer(line); err != nil {
			return err
		}
	}
	return nil
}

// The can-read op answers one line for each path the probe asked about, and the probe reads
// nothing else: a line for a path it did not ask about, or a second line for one it did, is
// refused as a line that does not decode is, naming the path, and the boot with it. Each row's
// lines would pass the probe without that refusal: a line of another path in place of the
// daemon's key leaves as many answers as paths asked, and the key read as one the pane user cannot
// read; and a second line for the key that says it cannot be read hides the first, which says it
// can.
func TestTheProbeRefusesACanReadLineOfAPathItDidNotAskAboutOrOfOneTwice(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key, overlay := filepath.Join(dir, "operator-token"), filepath.Join(dir, "overlay.json")
	for _, path := range []string{key, overlay} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{OperatorTokenFile: key, RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {overlay}}}
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	const unasked = "/etc/legion-pane-chose-this"
	for _, tc := range []struct {
		name    string
		answers canReadAnswering
		says    string
	}{
		{name: "a line of a path it did not ask about, in place of the key's", says: unasked + ", which it was not asked about",
			answers: func(asked []string) []paneuser.CanReadAnswer {
				var said []paneuser.CanReadAnswer
				for _, path := range asked {
					if path == key {
						path = unasked
					}
					said = append(said, paneuser.CanReadAnswer{Path: path, Readable: path == overlay})
				}
				return said
			}},
		{name: "a second line of the key, which says it cannot be read", says: key + " a second time",
			answers: func(asked []string) []paneuser.CanReadAnswer {
				var said []paneuser.CanReadAnswer
				for _, path := range asked {
					said = append(said, paneuser.CanReadAnswer{Path: path, Readable: path == overlay || path == key})
					if path == key {
						said = append(said, paneuser.CanReadAnswer{Path: key, Why: "permission denied"})
					}
				}
				return said
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := newPaneUserProbe(tc.answers, account, cfg, nil, lookup(nil))

			err := probe.keys(context.Background())

			var unanswered *unansweredProbe
			if err == nil || errors.As(err, &unanswered) || !strings.Contains(err.Error(), tc.says) || !strings.Contains(err.Error(), paneUserSudoRule) {
				t.Fatalf("the probe whose can-read answered %s = %v, want the boot refused, naming %q", tc.name, err, tc.says)
			}
		})
	}
}

// A boot says, once, what the agents it launches hold of the daemon's own credentials: with no
// pane user every pane is the daemon's own Unix user and reads every key it reads, and where the
// daemon's own NATS credential is the pane seed, every agent holds that identity whether or not
// the panes have a user of their own. `legion config check` logs neither: both are facts about a
// boot rather than refusals of a configuration.
func TestABootWithNoPaneUserLogsThatPanesShareTheDaemonsKeys(t *testing.T) {
	t.Parallel()
	const panesAreTheDaemon = "every pane runs as this daemon's own Unix user"
	const natsIsThePaneSeed = "connects to NATS with the pane seed"
	// The account stands for the operator's pane user; its group is this process's own, since a
	// process may give a file away only to a group it is itself in.
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}

	for _, tc := range []struct {
		name     string
		paneUser paneuser.Account
		paneSeed bool
		says     []string
		silent   []string
	}{
		{name: "no pane user", says: []string{panesAreTheDaemon}, silent: []string{natsIsThePaneSeed}},
		{name: "a pane user", paneUser: account, silent: []string{panesAreTheDaemon, natsIsThePaneSeed}},
		{name: "the pane seed is the daemon's own NATS credential", paneSeed: true,
			says: []string{panesAreTheDaemon, natsIsThePaneSeed}},
		{name: "the pane seed under a pane user", paneUser: account, paneSeed: true,
			says: []string{natsIsThePaneSeed}, silent: []string{panesAreTheDaemon}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			if tc.paneSeed {
				cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
			}
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			if tc.paneUser != (paneuser.Account{}) {
				cfg, o.paneUser = standInPaneUser(cfg, tc.paneUser, &paneUserSwitch{})
			}
			var logged syncBuffer
			if _, err := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o); err != nil {
				t.Fatalf("prepare: %v", err)
			}

			for _, want := range tc.says {
				if got := strings.Count(logged.String(), want); got != 1 {
					t.Errorf("the boot logged %q %d times, want once; the log holds:\n%s", want, got, logged.String())
				}
			}
			for _, never := range tc.silent {
				if strings.Contains(logged.String(), never) {
					t.Errorf("the boot logged %q; the log holds:\n%s", never, logged.String())
				}
			}
		})
	}
}

// The boot probe through a real sudo rule and a real second Unix user: the daemon runs `legion
// worker-shim host` as that user, reads who it turned out to be, and asks it which of the
// daemon's own files it can read. It skips where the Job's three variables are not set — in CI
// and in the development pod, which has no sudo and no second account — and once any of them is
// set it never skips again: a switch that does not work is what this row is for.
//
// The legion it runs through sudo is LEGION_TEST_LEGION, the one binary the operator's rule
// admits (docs/deployment.md). A legion of this row's own, under its own temporary directory,
// is refused by that rule before the helper starts: sudo exits 1 with its own words before any
// process of the pane user's runs (sudo(8), "EXIT VALUE"), which the probe reads as sudo's
// refusal of the rule and never as a helper a pane ended (paneuser.Unanswered), so the boot is
// refused, naming the rule.
func TestRealBootProbeThroughTheSudoRule(t *testing.T) {
	t.Parallel()
	name, sudo, legion := os.Getenv("LEGION_TEST_PANE_USER"), os.Getenv("LEGION_TEST_SUDO"), os.Getenv("LEGION_TEST_LEGION")
	if name == "" && sudo == "" && legion == "" {
		t.Skip("LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION are not set: the boot probe needs a second Unix account, the operator's sudo rule and the legion that rule admits")
	}
	var missing []string
	for _, variable := range []struct{ name, value string }{
		{"LEGION_TEST_PANE_USER", name}, {"LEGION_TEST_SUDO", sudo}, {"LEGION_TEST_LEGION", legion},
	} {
		if variable.value == "" {
			missing = append(missing, variable.name)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("not set: %s. The boot probe needs all three of LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION", strings.Join(missing, ", "))
	}
	account, err := paneuser.Lookup(name)
	if err != nil {
		t.Fatalf("LEGION_TEST_PANE_USER names %s: %v", name, err)
	}
	// The way down to the files the rows below name: testtmp.Dir makes the directory the test
	// user's alone, and the pane user is another user. Nothing under it is a socket, so it asks
	// for no room.
	dir := testtmp.Dir(t, "")
	if err := os.Chmod(dir, 0o711); err != nil {
		t.Fatalf("open %s to the pane user: %v", dir, err)
	}
	environ := []string{"PATH=" + os.Getenv("PATH"), "LEDGER_ENDPOINT=https://ledger.example"}
	paneEnv := tmux.PaneUserEnvironment(environ, account)
	host, err := paneuser.NewSwitch(account, environPairs(paneEnv), sudo, legion)
	if err != nil {
		t.Fatalf("the switch of the pane user %s: %v", account.Name, err)
	}
	// One key of the daemon's own, owner-only as it must be, and one overlay a pane names, which
	// that user must read.
	key, overlay := filepath.Join(dir, "operator-token"), filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(key, []byte("an operator bearer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{OperatorTokenFile: key, RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {overlay}}}
	probe := newPaneUserProbe(host, account, cfg, paneEnv, lookup(nil))

	if err := probe.run(t.Context()); err != nil {
		t.Fatalf("the boot probe through the operator's sudo rule: %v", err)
	}

	// And the same probe over a key that user can read refuses the boot, naming it.
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := probe.run(t.Context()); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("the probe over a key the pane user reads = %v, want a refusal naming %s", err, key)
	}

	ownLegion := filepath.Join(dir, "legion")
	if err := execfile.Write(ownLegion, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	refused, err := paneuser.NewSwitch(account, environPairs(paneEnv), sudo, ownLegion)
	if err != nil {
		t.Fatalf("the switch over a legion the rule does not admit: %v", err)
	}
	probe.host = refused
	err = probe.run(t.Context())
	var unanswered *unansweredProbe
	if err == nil || errors.As(err, &unanswered) || !strings.Contains(err.Error(), paneUserSudoRule) {
		t.Fatalf("the probe through a legion the rule does not admit = %v, want sudo's refusal, naming the rule", err)
	}
}
