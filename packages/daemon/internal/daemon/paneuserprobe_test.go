package daemon

import (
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
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// probeSwitch is a paneuser.Switch that answers what a row planted: who the helper turned out to
// be, and which of the paths it is asked about that user reads. It runs nothing, so a row says
// what a sudo rule, a kernel and a set of modes would have said without any of the three.
type probeSwitch struct {
	self     paneuser.SelfTestAnswer
	selfErr  error
	readable map[string]bool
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
				read.Why = "permission denied"
			}
			if err := say(read); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("the probe sent the op %q", op)
}

// A boot under `runtime.tmux.pane_user` asks that user, through the switch, who it is and which
// of the daemon's own files it reads, and refuses the deployment on every answer that would give
// a pane more than it may have (decision D17). `legion config check` makes the same reads, so an
// operator meets each of these before a daemon is started.
//
// The rows are the whole of what the probe refuses: a sudo rule that does not work or that names
// the wrong user, a kernel that hides the pane user's processes from the daemon, a pane
// environment sudo dropped a name from, each key of the daemon's own that the pane user can read,
// and an overlay a pane names and that user cannot. Three rows are deployments that pass: one
// overlay several roles name, which is asked about once; the pane seed, which is every pane's by
// design; and a host where none of the keys is readable, which is what the operator is asked for.
func TestTheDaemonRefusesThePaneUserItsOwnKeys(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The account stands for the operator's pane user: not root, not this process's own.
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	// The daemon's own environment, as boot read it. LEDGER_ENDPOINT is the operator's own
	// variable, which every pane carries and sudo must not drop.
	environ := []string{"PATH=/usr/bin:/bin", "LEDGER_ENDPOINT=https://ledger.example"}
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

	for _, tc := range []struct {
		name     string
		cfg      config.Config
		environ  map[string]string
		readable []string
		self     func(*paneuser.SelfTestAnswer)
		selfErr  error
		readProc func(string) ([]byte, error)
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
		{name: "sudo dropped a name of the pane environment",
			self: func(a *paneuser.SelfTestAnswer) {
				a.Names = slices.DeleteFunc(slices.Clone(arrived), func(name string) bool { return name == "LEDGER_ENDPOINT" })
			},
			says: []string{"sudo dropped LEDGER_ENDPOINT", "SETENV"}, absent: []string{"https://ledger.example"}},
		{name: "the kernel refuses the daemon the helper's own /proc entry",
			readProc: func(string) ([]byte, error) { return nil, fs.ErrPermission },
			says:     []string{"hides that user's processes from the daemon", "hidepid=0"}},
		{name: "the /proc mount hides it outright",
			readProc: func(path string) ([]byte, error) {
				if path == "/proc/self/mountinfo" {
					return []byte("23 28 0:21 / /proc rw,relatime shared:12 - proc proc rw,hidepid=2\n"), nil
				}
				return nil, fs.ErrNotExist
			},
			says: []string{"/proc is mounted hidepid=2"}},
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
			probe := paneUserProbe{
				host:    probeSwitch{self: self, selfErr: tc.selfErr, readable: readable},
				account: account, cfg: tc.cfg, paneEnv: paneEnv, lookup: lookup(tc.environ), readProc: readProc,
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
				o.paneUser = paneUserOf(t, tc.paneUser, &paneUserSwitch{})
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
// is refused by that rule before the helper starts.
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
	dir := t.TempDir()
	// The way down to the files the rows below name: a test's temporary tree belongs to the test
	// user alone, and the pane user is another user.
	for at, root := dir, os.TempDir(); strings.HasPrefix(at, root) && at != root; at = filepath.Dir(at) {
		if err := os.Chmod(at, 0o711); err != nil {
			t.Fatalf("open %s to the pane user: %v", at, err)
		}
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
	probe := paneUserProbe{host: host, account: account, cfg: cfg, paneEnv: paneEnv, lookup: lookup(nil), readProc: os.ReadFile}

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
}
