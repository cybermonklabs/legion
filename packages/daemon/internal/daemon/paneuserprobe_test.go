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
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPaneUserProbeUsesTheLauncherLegion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	legion := filepath.Join(dir, "legion")
	sudo := filepath.Join(dir, "sudo")
	if err := execfile.Write(sudo, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.argv\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "operator-token")
	if err := os.WriteFile(token, []byte("operator fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Project: "PANE", StateDir: testtmp.Dir(t, ""), OperatorTokenFile: token,
		PostgresDSN: "postgres://127.0.0.1/fixture", Runtime: config.Runtime{Name: "tmux"},
	}
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: dir}
	cfg, host := standInPaneUser(cfg, account, &paneUserSwitch{})
	host.sudo = func(func(string) (string, bool), string, string) (string, error) { return sudo, nil }
	host.deployment = readPaneUser
	o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	o.paneUser, o.paneLegion = host, legion

	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"config check", func(t *testing.T) {
			_, _, _ = checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *host, legion)
		}},
		{"boot", func(*testing.T) { _, _ = prepare(cfg, quietLogger(), o) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := os.Remove(sudo + ".argv"); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			row.run(t)
			got, err := os.ReadFile(sudo + ".argv")
			if err != nil {
				t.Fatalf("read the pane-user probe's sudo arguments: %v", err)
			}
			want := []string{"-n", "-E", "-H", "-u", account.Name, "--", legion, "worker-shim", "host", "self-test"}
			if args := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"); !slices.Equal(args, want) {
				t.Fatalf("pane-user probe sudo arguments = %q, want %q", args, want)
			}
		})
	}
}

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
// the gate op, which each launch runs once the probe has passed, passes. Capability reads go to
// run where set, which executes the request as the helper does (theHelpersWork).
type probedHelper struct {
	mu        sync.Mutex
	selfTest  paneuser.Switch
	canRead   paneuser.Switch
	run       paneuser.Switch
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
	case paneuser.OpRun:
		if h.run != nil {
			return h.run.Host(ctx, op, request, answer)
		}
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
// boot's probe runs through host over the environment that user's helpers run under
// (paneUserHelperEnvironment, `runtime.tmux.pane_env` included) and probedPaneUser reads it, so a
// row reads what the boot and `legion config check` make of the probe's answer or of its end.
// Each of adjust that is not nil changes the probe before it runs, as a row that stands in for
// this host's /proc does.
func probedStandInPaneUser(cfg config.Config, account paneuser.Account, host paneuser.Switch, adjust ...func(*paneUserProbe)) (config.Config, *paneUserHost) {
	cfg, panes := standInPaneUser(cfg, account, host)
	panes.deployment = func(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo, _ string) (paneUserRead, error) {
		pane, err := paneuser.NewDeployment(account, host, sudo)
		if err != nil {
			return paneUserRead{}, err
		}
		paneEnv, err := paneUserHelperEnvironment(cfg, environ, account)
		if err != nil {
			return paneUserRead{}, err
		}
		probe := newPaneUserProbe(host, account, cfg, paneEnv, lookup)
		for _, change := range adjust {
			if change != nil {
				change(&probe)
			}
		}
		return probedPaneUser(pane, probe)
	}
	return cfg, panes
}

// probedLaunchGate is the gate each launch of a boot under a pane user runs, as prepare builds it
// for cfg, over helper, which the boot's probe runs through first (probedStandInPaneUser); and the
// self-test answer of a helper that is that pane user, with every name of the pane environment
// the boot read arriving.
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
	paneEnv, err := paneUserHelperEnvironment(cfg, o.environment(), account)
	if err != nil {
		t.Fatal(err)
	}
	names := slices.Sorted(maps.Keys(paneEnv))
	return p.launchGate, paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: names}
}

// probeWarning is what the boot's one line of a probe that ended before it answered or finished,
// or that could not read its self-test helper's /proc entry, begins with.
const probeWarning = "legion daemon: the boot probe of the pane user ended before it answered or finished"

// A boot under `runtime.tmux.pane_user` asks that user, through the switch, who it is and which
// of the daemon's own files it reads, and refuses the deployment on every answer that would give
// a pane more than it may have. `legion config check` makes the same reads, so an operator meets
// each of these before a daemon is started.
//
// The rows are the whole of what the probe refuses: a sudo rule that does not work or that names
// the wrong user, an answer that is no answer (no line, two lines, a can-read line that does not
// decode, and fewer can-read lines than files asked about), a /proc mounted with a `hidepid` that
// hides the pane user's processes from the daemon, a pane environment sudo dropped a name from,
// each key of the daemon's own that the pane user can read, and an overlay a pane names and that
// user cannot. The rows that pass are deployments too: one overlay several roles name, which is
// asked about once; the pane seed, which is every pane's by design; a host where none of the keys
// is readable, which is what the operator is asked for; and a /proc mounted with `hidepid` whose
// `gid=` is a group of the daemon's, which is the other remedy the refusal of a hiding /proc
// names.
//
// The self-test's helper holds after its answer until the daemon replies, and the daemon reads
// that helper's own /proc/<pid>/stat while it does, as supervision reads every pane's. A read
// that fails is one a pane can cause by ending its helper, and a host whose /proc/self/mountinfo
// shows no hidepid option and that hides one user's processes from another all the same (a Linux
// security module) causes too: the rows whose read the kernel refuses, or answers no such process
// or no such file, are a probe with no answer, which warns. Each refusal the mount makes holds
// whatever that read would answer and whatever the helper does, since run judges the daemon's
// own mount, which no pane can change, before any helper runs.
//
// A pane runs as the pane user, so it can end or stop the probe's helper before it answers. The
// rows after the table read the probe's own helper through a stand-in this process runs: sudo
// refusing the rule, which exits 1 with sudo's words before any process of the pane user's runs,
// refuses the boot and the check, naming the rule; a helper a pane killed, and one it stopped,
// which the probe's bound ends, are one warning at the boot and in the check, and the boot goes
// on, but on a /proc mounted to hide the pane user's processes a helper a pane killed before it
// answered refuses the boot and the check all the same, naming the mount; a helper that answers
// its own pid and waits for the reply proves the probe, and one a pane kills between its answer
// and the reply warns. Each launch then runs the probe again before its pane starts, and is
// refused with the probe's reason — its end, a read that failed, or the fault it answers — until
// a run answers with no fault, finishes and reads its helper's /proc entry, after which no launch
// runs it again.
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
	// A PostgreSQL service file whose service legion names a password file of its own.
	servicePass, serviceFile := write("service-pgpass"), filepath.Join(dir, "pg_service.conf")
	if err := os.WriteFile(serviceFile, []byte("[legion]\nhost=db.internal.example\npassfile="+servicePass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	google := write("google.json")
	googleHome := filepath.Join(dir, "google-home")
	googleDefault := filepath.Join(googleHome, ".config", "gcloud", "application_default_credentials.json")
	if err := os.MkdirAll(filepath.Dir(googleDefault), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(googleDefault, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	alerts := config.Config{DispatchURL: "https://dispatch.example.test"}
	const alertTopic = "projects/scratch-project/topics/alerts"
	googleSubject := write("google-subject-token")
	external := fmt.Sprintf(`{"type":"external_account","audience":"//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/test/providers/test","subject_token_type":"urn:ietf:params:oauth:token-type:jwt","token_url":"https://sts.googleapis.com/v1/token","credential_source":{"file":%q}}`, googleSubject)
	adc := func(name, body string) string {
		t.Helper()
		path := write(name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	externalADC := adc("external.json", external)
	impersonatedADC := adc("impersonated.json", `{"type":"impersonated_service_account","service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/test@example.invalid:generateAccessToken","source_credentials":`+external+`}`)
	unusedSourceADC := adc("authorized-user.json", fmt.Sprintf(`{"type":"authorized_user","credential_source":{"file":%q},"source_credentials":%s}`, googleSubject, external))
	awsADC := adc("aws.json", strings.Replace(external, `"credential_source":{`, `"credential_source":{"environment_id":"aws1",`, 1))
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
	implementAppToken, reviewAppToken := write("implement-app-account"), write("review-app-account")
	appOperations := fmt.Sprintf(`github_apps:
  implement:
    app_id: "1"
    token_command: exit 1
    app_operations_url: https://cipher.example.test
    app_operations_token_file: %q
  review:
    app_id: "2"
    token_command: exit 1
    app_operations_url: https://cipher.example.test
    app_operations_token_file: %q
`, implementAppToken, reviewAppToken)
	withAppOperations, _ := yaml(appOperations, fromTheEnvironment)

	// The helper the rows start from: the pane user, this process's pid, which the daemon reads
	// /proc/<pid>/stat of while the helper holds after its answer, and every name of the pane
	// environment with one of sudo's own beside them.
	arrived := append(slices.Sorted(maps.Keys(paneEnv)), "SUDO_USER")
	good := paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: arrived}
	// plantedProc is a /proc whose mount options are options, as /proc/self/mountinfo shows them,
	// and whose every other file stat reads: where stat is nil, the helper's own /proc/<pid>/stat,
	// which the daemon reads while the helper still holds after its answer, is the line of a
	// process that runs.
	plantedProc := func(options string, stat func(string) ([]byte, error)) func(string) ([]byte, error) {
		return func(path string) ([]byte, error) {
			switch {
			case path == "/proc/self/mountinfo":
				return []byte("22 1 0:5 / / rw shared:1 - ext4 /dev/root rw\n23 28 0:21 / /proc rw,relatime shared:12 - proc proc " + options + "\n"), nil
			case stat != nil:
				return stat(path)
			}
			return fmt.Appendf(nil, "%d (legion) S 1 %d %d 0 -1\n", good.PID, good.PID, good.PID), nil
		}
	}
	// statFails is a read of the helper's own /proc/<pid>/stat that fails with err.
	statFails := func(err error) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return nil, err }
	}
	// The daemon's own groups as the rows' kernel counts them: its gid, 1000, and one
	// supplementary group.
	theDaemonsGroups := []int{1000, 1007}
	// readFailed is what a probe whose read of the helper's own stat failed says: the read and its
	// pid, that a pane can cause it, the host with no hidepid that causes it too, and what
	// supervision would make of each pane on such a host.
	readFailed := []string{
		fmt.Sprintf("could not read /proc/%d/stat, the entry of that helper's own pid, while the helper ran", good.PID),
		"A pane can make that read fail by ending the helper", "with no `hidepid` option, such as a Linux security module",
		"Supervision reads /proc/<pid>/stat of every pane it watches: on such a host it would read a pane whose entry the daemon cannot see as gone",
		"would fail every check of a pane whose read is refused",
	}
	// The refusals the mount makes, whatever the read of the helper's stat would answer.
	hidesOutright := []string{"/proc is mounted hidepid=2 and no gid=", "hidepid=0", "a `gid=` naming a group the daemon's own user is in",
		"would read a pane whose entry the daemon cannot see as gone", "would fail every check of a pane whose read is refused"}
	outsideItsGroup := []string{"/proc is mounted hidepid=invisible,gid=1001, a group this daemon is not a member of",
		"hidepid=0", "a `gid=` naming a group the daemon's own user is in"}
	ptraceable := []string{"/proc is mounted hidepid=ptraceable", "Mount /proc with hidepid=0", "whatever groups it is in"}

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
		// warns is what a probe with no answer names, which refuses no boot: the boot warns
		// and each launch runs the probe again (unansweredProbe).
		warns []string
		// host is the helper of a row whose lines no probeSwitch writes, in place of one.
		host paneuser.Switch
	}{
		{name: "the sudo rule does not work", selfErr: errors.New("exit status 1: sudo: a password is required"),
			says: []string{"could not run `legion worker-shim host` as that user", "sudo: a password is required", "docs/deployment.md"}},
		// What a helper that ran and exited 0 wrote is its answer, which no pane writes but one
		// that may trace it: no line, two lines, a can-read line that does not decode, or fewer
		// can-read lines than files asked about.
		{name: "the self-test answered no line", host: sayingSwitch{},
			says: []string{"the self-test of `legion worker-shim host` answered no line, want one", paneUserSudoRule}},
		{name: "the self-test answered two lines", host: sayingSwitch{lines: []string{mustJSON(t, good), mustJSON(t, good)}},
			says: []string{"the self-test of `legion worker-shim host` answered more than one line, want one", paneUserSudoRule}},
		{name: "the can-read answered a line that does not decode",
			host: &probedHelper{selfTest: probeSwitch{self: good}, canRead: sayingSwitch{lines: []string{"no answer of the pane user's"}}},
			says: []string{"could not ask that user which of its files it reads: read what the pane user legion-pane answered of a file it was asked about", paneUserSudoRule}},
		{name: "the can-read answered for none of the files it was asked about",
			host: &probedHelper{selfTest: probeSwitch{self: good}, canRead: sayingSwitch{}},
			says: []string{"`legion worker-shim host can-read` answered for 0 of the", paneUserSudoRule}},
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
		// A /proc whose mountinfo shows no hidepid option and whose read of the helper's own entry
		// the kernel refuses: the host a Linux security module hides one user's processes on. A
		// pane can make the same read fail by ending its helper, so the probe warns rather than
		// refuse the boot.
		{name: "the kernel refuses the daemon the helper's own /proc entry, on a /proc with no hidepid",
			readProc: plantedProc("rw,relatime", statFails(fs.ErrPermission)), warns: append([]string{"permission denied"}, readFailed...)},
		// The read of a helper a pane ended just before it, which the kernel answers as no such
		// process while that process exits, and as no such file once it has gone.
		{name: "the helper's own /proc entry answers no such process",
			readProc: plantedProc("rw,relatime", statFails(syscall.ESRCH)), warns: append([]string{"no such process"}, readFailed...)},
		{name: "the helper's own /proc entry is not there, on a /proc with no hidepid",
			readProc: plantedProc("rw,relatime", statFails(fs.ErrNotExist)), warns: append([]string{"file does not exist"}, readFailed...)},
		// Each refusal the mount makes is the daemon's own mount, which no pane changes and which
		// run judges before any helper runs. Each row's read of the helper's own entry fails too,
		// which alone would warn, so a probe that read it before the mount would warn here rather
		// than refuse.
		{name: "the /proc mount hides it outright",
			readProc: plantedProc("rw,hidepid=2", statFails(syscall.ESRCH)), says: hidesOutright},
		// What the refusal tells the operator to do passes: the mount's `gid=` names the daemon's
		// own gid, or one of its supplementary groups, and the kernel shows that group every
		// process, the helper's among them.
		{name: "the /proc mount shows every process to the daemon's own group",
			readProc: plantedProc("rw,gid=1000,hidepid=invisible", nil)},
		{name: "the /proc mount shows every process to a supplementary group of the daemon's",
			readProc: plantedProc("rw,gid=1007,hidepid=noaccess", nil)},
		{name: "the /proc mount names no gid=, and the daemon is in group 0, the kernel's default",
			readProc: plantedProc("rw,hidepid=invisible", nil), groups: []int{0}},
		{name: "the /proc mount shows every process to a group the daemon is not in",
			readProc: plantedProc("rw,gid=1001,hidepid=invisible", statFails(syscall.ESRCH)), says: outsideItsGroup},
		{name: "hidepid=ptraceable hides it from the daemon whatever its groups",
			readProc: plantedProc("rw,gid=1000,hidepid=ptraceable", statFails(syscall.ESRCH)), says: ptraceable, absent: []string{"a `gid=` naming"}},
		{name: "the configuration file holds the database URL", cfg: withDSN, readable: []string{withDSNPath},
			says: []string{"the configuration file", withDSNPath, "chmod o-rwx,g-rwx"}},
		{name: "the configuration file holds an App's private key", cfg: withAppKey, readable: []string{withAppKeyPath},
			says: []string{"the configuration file", withAppKeyPath}},
		{name: "the implement App operations token file", cfg: withAppOperations, readable: []string{implementAppToken},
			says: []string{"github_apps.implement.app_operations_token_file", implementAppToken}},
		{name: "the review App operations token file", cfg: withAppOperations, readable: []string{reviewAppToken},
			says: []string{"github_apps.review.app_operations_token_file", reviewAppToken}},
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
		{name: "the Google credentials file the alert route selects",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": googleHome},
			readable: []string{google}, says: []string{"GOOGLE_APPLICATION_CREDENTIALS", google}},
		{name: "the well-known Google credentials file the alert route selects",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "HOME": googleHome},
			readable: []string{googleDefault}, says: []string{"the daemon user's Google application default credentials", googleDefault}},
		{name: "a Google credentials variable leaves the readable default unused",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": googleHome},
			readable: []string{googleDefault}},
		{name: "with no alert topic a readable Google credentials file is unused",
			cfg: alerts, environ: map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": googleHome},
			readable: []string{google, googleDefault}},
		{name: "with no workflow a readable Google credentials file is unused",
			environ:  map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": google, "HOME": googleHome},
			readable: []string{google, googleDefault}},
		{name: "metadata authentication selects no credential file",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "HOME": filepath.Join(dir, "no-google-home")}},
		{name: "the selected external-account subject-token file is readable",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": externalADC},
			readable: []string{googleSubject}, says: []string{"the Google external account's credential_source.file", googleSubject}},
		{name: "the impersonated account's selected external subject-token file is readable",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": impersonatedADC},
			readable: []string{googleSubject}, says: []string{"the Google external account's credential_source.file", googleSubject}},
		{name: "an authorized user leaves a readable unrelated source file unused",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": unusedSourceADC},
			readable: []string{googleSubject}},
		{name: "the AWS provider leaves a readable credential_source.file unused",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": awsADC},
			readable: []string{googleSubject}},
		{name: "an unselected ADC leaves a readable subject-token file unused",
			cfg: alerts, environ: map[string]string{alertline.TopicVariable: alertTopic, "GOOGLE_APPLICATION_CREDENTIALS": google},
			readable: []string{googleSubject}},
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
		{name: "the file of the PostgreSQL service the URL selects", cfg: config.Config{PostgresDSN: dsn("service=legion")},
			environ: map[string]string{"PGSERVICEFILE": serviceFile}, readable: []string{serviceFile},
			says: []string{"PGSERVICEFILE", serviceFile}},
		{name: "the database password file the selected service names", cfg: config.Config{PostgresDSN: dsn("service=legion")},
			environ: map[string]string{"PGSERVICEFILE": serviceFile, "PGPASSFILE": pgpassfile}, readable: []string{servicePass},
			says: []string{"the PostgreSQL service's passfile", servicePass}},
		{name: "the daemon's own environment through /proc", readable: []string{ownEnviron},
			says: []string{"this daemon's own environment", ownEnviron}},
		{name: "an overlay a pane names and the pane user cannot read",
			cfg:  config.Config{RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {overlay}}},
			says: []string{"role_config_files.tester names " + overlay, "permission denied"}},
		// The deployment docs/kubernetes/operator-configuration.md and the running-legion guide write, where three roles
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
				readProc = plantedProc("rw,relatime", nil)
			}
			groups := tc.groups
			if groups == nil {
				groups = theDaemonsGroups
			}
			host := tc.host
			if host == nil {
				host = probeSwitch{self: self, selfErr: tc.selfErr, readable: readable}
			}
			probe := paneUserProbe{
				host:    host,
				account: account, cfg: tc.cfg, paneEnv: paneEnv, lookup: lookup(tc.environ), readProc: readProc,
				groups: func() []int { return groups },
			}

			err := probe.run(context.Background())

			var unanswered *unansweredProbe
			switch {
			case len(tc.warns) > 0:
				if !errors.As(err, &unanswered) {
					t.Fatalf("the probe = %v, want a probe with no answer, which refuses no boot, naming %q", err, tc.warns)
				}
				for _, want := range tc.warns {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the probe = %q, want it to name %q", err, want)
					}
				}
				return
			case len(tc.says) == 0:
				if err != nil {
					t.Fatalf("the probe refused the boot: %v", err)
				}
				return
			case err == nil:
				t.Fatalf("the probe refused nothing, want a refusal naming %q", tc.says)
			case errors.As(err, &unanswered):
				t.Fatalf("the probe = %q, a probe with no answer, which refuses no boot; want a refusal naming %q", err, tc.says)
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

	// heldProbe is the probe over a stand-in self-test helper whose script is script and whose
	// can-read answers that the pane user reads none of the files it is asked about (probedHelper),
	// on this host's own /proc, which the daemon reads that helper's /proc/<pid>/stat from, and a
	// mount with no hidepid.
	heldProbe := func(t *testing.T, script string) paneUserProbe {
		t.Helper()
		helper := &probedHelper{}
		helper.answerWith(paneusertest.StandIn(t, account, script).Switch)
		return paneUserProbe{
			host: helper, account: account, paneEnv: paneEnv, lookup: lookup(nil),
			readProc: plantedProc("rw,relatime", os.ReadFile),
			groups:   func() []int { return theDaemonsGroups },
		}
	}

	// The daemon reads the helper's /proc/<pid>/stat while that helper holds after its answer, so a
	// stand-in that answers its own pid and exits only once the daemon's reply comes proves the
	// probe. Its output stays open until then, so a daemon that sent no reply would wait for the
	// probe's bound, and one that read the stat only once the op had returned, when the switch has
	// reaped the helper, would read a pid that is gone, which warns. A read after the helper exited
	// and before the op returned would not: with no sudo the helper is the switch's own child,
	// which /proc shows until the switch reaps it.
	t.Run("a helper that answers its own pid and waits for the reply proves the probe", func(t *testing.T) {
		t.Parallel()
		if err := heldProbe(t, paneusertest.AnswersItsOwnPID(good, "read -r _ || exit 3\n")).run(context.Background()); err != nil {
			t.Fatalf("the probe of a helper that held for the daemon's reply = %v, want it proven", err)
		}
	})

	// A pane can kill the helper after its answer with no fault and before the daemon's reply: a
	// run that did not finish, which proves nothing and warns.
	t.Run("a helper that answers with no fault and is killed before the reply warns", func(t *testing.T) {
		t.Parallel()
		err := heldProbe(t, paneusertest.AnswersItsOwnPID(good, "kill -KILL $$\n")).run(context.Background())
		var unanswered *unansweredProbe
		if !errors.As(err, &unanswered) || !strings.Contains(err.Error(), "answered with no fault and then ended before it finished") || !strings.Contains(err.Error(), "signal: killed") {
			t.Fatalf("the probe of a helper killed between its fault-free answer and the reply = %v, want a probe with no answer naming that end", err)
		}
	})

	// mounted stands in for this host's /proc, mounted with options, and for the daemon's groups.
	mounted := func(options string) func(*paneUserProbe) {
		return func(p *paneUserProbe) {
			p.readProc = plantedProc(options, nil)
			p.groups = func() []int { return theDaemonsGroups }
		}
	}
	for _, tc := range []struct {
		name string
		// helper is the stand-in helper's script for the self-test, bound the probe's own bound
		// (slow_command_timeout_seconds) where the row needs a short one, and proc stands in for
		// this host's /proc where the row names one (mounted).
		helper  string
		bound   time.Duration
		proc    func(*paneUserProbe)
		refuses []string
		warns   []string
	}{
		{name: "sudo refuses the rule", helper: "echo 'sudo: a password is required' >&2\nexit 1\n",
			refuses: []string{"could not run `legion worker-shim host` as that user", "exit status 1: sudo: a password is required", paneUserSudoRule}},
		{name: "a pane killed the helper before it answered", helper: "kill -KILL $$\n",
			warns: []string{"the self-test of `legion worker-shim host` as that user ended before it answered", "signal: killed", "each launch under that user runs the probe again"}},
		// The mount is the daemon's own, which run judges before any helper runs: each of the
		// three that hide the pane user's processes refuses the boot and the check, naming it,
		// though a pane kills the helper before it answers.
		{name: "a pane killed the helper before it answered, on a /proc mounted hidepid=2 and no gid=", helper: "kill -KILL $$\n",
			proc: mounted("rw,hidepid=2"), refuses: hidesOutright},
		{name: "a pane killed the helper before it answered, on a /proc mounted hidepid outside the daemon's gid= group", helper: "kill -KILL $$\n",
			proc: mounted("rw,gid=1001,hidepid=invisible"), refuses: outsideItsGroup},
		{name: "a pane killed the helper before it answered, on a /proc mounted hidepid=ptraceable", helper: "kill -KILL $$\n",
			proc: mounted("rw,gid=1000,hidepid=ptraceable"), refuses: ptraceable},
		{name: "a pane stopped the helper", helper: paneusertest.Stops(), bound: paneusertest.RowBound,
			warns: []string{"the self-test helper had not finished when its bound of " + paneusertest.RowBound.String() + " passed", "each launch under that user runs the probe again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The boot and `legion config check` each run the probe through the row's helper, over a
			// state directory of their own, and neither reads what the other does, so they run at
			// once: a row whose helper a pane stopped waits out the probe's bound once rather than
			// twice.
			cfg := testConfig(t)
			if tc.bound != 0 {
				cfg.SlowCommandTimeout = tc.bound
			}
			checkCfg := cfg
			checkCfg.StateDir = shortTempDir(t)
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
			helper := &probedHelper{}
			helper.answerWith(paneusertest.StandInStopping(t, account, tc.helper).Switch)
			cfg, panes := probedStandInPaneUser(cfg, account, helper, tc.proc)
			checkCfg, checkPanes := probedStandInPaneUser(checkCfg, account, helper, tc.proc)
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			var logged syncBuffer

			checking := make(chan struct{})
			var warnings []string
			var checked error
			checkEnviron, getenv := tmuxCheckEnviron(checkCfg.StateDir, nil), checkGetenv(t)
			go func() {
				defer close(checking)
				_, warnings, checked = checkStartWith(checkCfg, checkEnviron, getenv, *checkPanes, "")
			}()
			_, booted := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o)
			testwait.Receive(t, "legion config check to answer", checking)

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
					var unanswered *unansweredProbe
					if errors.As(err, &unanswered) {
						t.Errorf("%s = %q, want the refusal and not an unanswered probe", what, err)
					}
				}
				if lines := loggedLines(t, logged.String(), probeWarning); len(lines) != 0 {
					t.Errorf("the boot logged the probe's end as a warning, want its refusal alone; the log reads:\n%s", logged.String())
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

	// launchAfterAKill is the gate each launch runs of a boot under a pane user with cfg
	// (probedLaunchGate), where a pane killed the probe's self-test helper before it answered, so
	// that each launch runs the probe again: the gate, the helper each run of the probe goes to,
	// which a row points at the answer it reads next, the pane user, and the self-test answer with
	// no fault of that user's helper.
	launchAfterAKill := func(t *testing.T, cfg config.Config) (func(context.Context) error, *probedHelper, paneuser.Account, paneuser.SelfTestAnswer) {
		t.Helper()
		account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
		helper := &probedHelper{run: &theHelpersWork{t: t}}
		helper.answerWith(paneusertest.StandIn(t, account, "kill -KILL $$\n").Switch)
		launch, answered := probedLaunchGate(t, cfg, account, helper)
		return launch, helper, account, answered
	}

	t.Run("each launch runs the probe again until a run answers with no fault and finishes", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		launch, helper, _, answered := launchAfterAKill(t, testConfig(t))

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
		launch, helper, _, answered := launchAfterAKill(t, testConfig(t))
		answered.UID = 0
		helper.answerWith(probeSwitch{self: answered})

		for range 2 {
			if err := launch(ctx); err == nil || !strings.Contains(err.Error(), "ran as root (uid 0)") || !strings.Contains(err.Error(), paneUserSudoRule) {
				t.Fatalf("a launch whose probe answers that the helper ran as root = %v, want it refused naming that fault", err)
			}
		}
	})

	// A launch's run of the probe whose read of the helper's /proc entry fails is refused, naming
	// that read, as each launch is until a run reads it: a pane can make the read fail, and so can
	// a host that hides that user's processes with no hidepid option, on which no pane should
	// start. The pid the helper answers here is one no process has (pid_max is at most 2^22).
	t.Run("a launch is refused while the read of its probe's helper fails, and starts once a read succeeds", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		launch, helper, _, answered := launchAfterAKill(t, testConfig(t))
		gone := answered
		gone.PID = 1 << 30
		helper.answerWith(probeSwitch{self: gone})

		for range 2 {
			err := launch(ctx)
			if err == nil || !strings.Contains(err.Error(), "no run of the boot probe of the pane user") ||
				!strings.Contains(err.Error(), fmt.Sprintf("could not read /proc/%d/stat", gone.PID)) || !strings.Contains(err.Error(), "Linux security module") {
				t.Fatalf("a launch whose probe's helper's /proc entry cannot be read = %v, want it refused naming that read", err)
			}
		}
		helper.answerWith(probeSwitch{self: answered})
		if err := launch(ctx); err != nil {
			t.Fatalf("a launch whose probe reads its helper's /proc entry = %v, want it to start", err)
		}
	})

	// cleanFor is the self-test answer with no fault of account's helper under cfg.
	cleanFor := func(t *testing.T, cfg config.Config, account paneuser.Account) paneuser.SelfTestAnswer {
		t.Helper()
		paneEnv, err := paneUserHelperEnvironment(cfg, tmuxBootEnviron(cfg.StateDir), account)
		if err != nil {
			t.Fatal(err)
		}
		names := slices.Sorted(maps.Keys(paneEnv))
		return paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: names}
	}

	// selfTestStops is a self-test helper that answers the clean answer with fault made in it,
	// and then stops.
	selfTestStops := func(fault func(*paneuser.SelfTestAnswer)) func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
		return func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
			fault(&clean)
			h := &probedHelper{}
			h.answerWith(paneusertest.StandInStopping(t, account, paneusertest.Stops(mustJSON(t, clean))).Switch)
			return h
		}
	}
	// canReadStops is a can-read helper that answers fault alone and then stops, beside a
	// self-test that answers clean.
	canReadStops := func(fault paneuser.CanReadAnswer) func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
		return func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
			h := &probedHelper{}
			h.answerWith(probeSwitch{self: clean})
			h.answerCanReadWith(paneusertest.StandInStopping(t, account, paneusertest.Stops(mustJSON(t, fault))).Switch)
			return h
		}
	}
	// A fault the helper answered refuses the boot, `legion config check` and each launch even
	// when a pane stops the helper after it wrote its line: how the helper ended then reads as
	// unanswered, which takes back nothing the helper already answered. The rows are every fault
	// either op answers: each wrong uid and a dropped name, of the self-test, and a readable key and
	// an unreadable overlay, of the can-read.
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper
		// overlay is whether the row's deployment names the overlay can-read answers of.
		overlay bool
		says    []string
	}{
		{name: "self-test answers root and then a pane stops the helper",
			setup: selfTestStops(func(a *paneuser.SelfTestAnswer) { a.UID = 0 }),
			says:  []string{"ran as root (uid 0)", paneUserSudoRule}},
		{name: "self-test answers the daemon's own uid and then a pane stops the helper",
			setup: selfTestStops(func(a *paneuser.SelfTestAnswer) { a.UID = os.Getuid() }),
			says:  []string{fmt.Sprintf("ran as this daemon's own user (uid %d)", os.Getuid()), paneUserSudoRule}},
		{name: "self-test answers a third uid and then a pane stops the helper",
			setup: selfTestStops(func(a *paneuser.SelfTestAnswer) { a.UID += 7 }),
			says:  []string{fmt.Sprintf("ran as uid %d", os.Getuid()+8), paneUserSudoRule}},
		{name: "self-test answers a dropped name and then a pane stops the helper",
			setup: selfTestStops(func(a *paneuser.SelfTestAnswer) {
				a.Names = slices.DeleteFunc(slices.Clone(a.Names), func(name string) bool { return name == "HOME" })
			}),
			says: []string{"sudo dropped HOME", "`Defaults:<daemon user> env_delete -= \"HOME\"`"}},
		{name: "can-read answers a readable key and then a pane stops the helper",
			setup: canReadStops(paneuser.CanReadAnswer{Path: ownEnviron, Readable: true}),
			says:  []string{"this daemon's own environment", ownEnviron, "chmod o-rwx,g-rwx"}},
		{name: "can-read answers an unreadable overlay and then a pane stops the helper",
			setup: canReadStops(paneuser.CanReadAnswer{Path: overlay, Why: "permission denied"}), overlay: true,
			says: []string{"role_config_files.tester names " + overlay, "could not read (permission denied)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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
				var unanswered *unansweredProbe
				if errors.As(err, &unanswered) {
					t.Errorf("%s = %q, want the answered fault and not an unanswered probe", what, err)
				}
			}
			// deployment is a configuration of the row's own, with the probe's bound short and
			// the row's overlay named, and its pane user.
			deployment := func(t *testing.T) (config.Config, paneuser.Account) {
				cfg := testConfig(t)
				cfg.SlowCommandTimeout = paneusertest.RowBound
				if tc.overlay {
					cfg.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {overlay}}
				}
				return cfg, paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
			}
			t.Run("boot", func(t *testing.T) {
				t.Parallel()
				cfg, account := deployment(t)
				helper := tc.setup(t, account, cleanFor(t, cfg, account))
				cfg, panes := probedStandInPaneUser(cfg, account, helper)
				o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
				o.paneUser = panes
				_, err := prepare(cfg, quietLogger(), o)
				checkRefusal(t, "the boot", err)
			})
			t.Run("config check", func(t *testing.T) {
				t.Parallel()
				cfg, account := deployment(t)
				helper := tc.setup(t, account, cleanFor(t, cfg, account))
				cfg, panes := probedStandInPaneUser(cfg, account, helper)
				_, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes, "")
				checkRefusal(t, "legion config check", err)
			})
			t.Run("launch", func(t *testing.T) {
				t.Parallel()
				cfg, _ := deployment(t)
				launch, bootHelper, account, answered := launchAfterAKill(t, cfg)
				faulty := tc.setup(t, account, answered)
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
		clean := cleanFor(t, cfg, account)
		helper := &probedHelper{run: &theHelpersWork{t: t}}
		helper.answerWith(paneusertest.StandInStopping(t, account, paneusertest.Stops(mustJSON(t, clean))).Switch)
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
// A name the operator's `runtime.tmux.pane_env` gives that the dynamic linker drops from the
// environment of every set-user-ID program, sudo's own, never reaches the helper, whatever the
// rule says: the probe over the environment readPaneUser builds the switch over
// (paneUserHelperEnvironment) refuses the boot, naming TMPDIR and not its value.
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

	withTMPDIR := cfg
	withTMPDIR.Runtime = config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneEnv: map[string]string{"TMPDIR": dir}}}
	linkerDrops, err := paneUserHelperEnvironment(withTMPDIR, environ, account)
	if err != nil {
		t.Fatalf("the helper environment with a pane_env TMPDIR: %v", err)
	}
	if linkerDrops["TMPDIR"] != dir {
		t.Fatalf("the helper environment holds TMPDIR=%q, want the pane_env value %q", linkerDrops["TMPDIR"], dir)
	}
	linkerHost, err := paneuser.NewSwitch(account, environPairs(linkerDrops), sudo, legion)
	if err != nil {
		t.Fatalf("the switch of the pane user %s with a pane_env TMPDIR: %v", account.Name, err)
	}
	err = newPaneUserProbe(linkerHost, account, withTMPDIR, linkerDrops, lookup(nil)).run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "sudo dropped TMPDIR") || strings.Contains(err.Error(), dir) {
		t.Fatalf("the probe through the sudo rule with a pane_env TMPDIR = %v, want a refusal naming TMPDIR and not its value", err)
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

// The helpers the daemon runs as the pane user, and the boot's probe of them, read the environment
// a pane of that user gets, the operator's `runtime.tmux.pane_env` included: a pane gets pane_env
// on tmux's command line before its own `sudo -E`, so a helper told the daemon's own PATH would
// find another tool than a pane finds, and a probe that held sudo to the inherited names alone
// would pass a pane_env name that sudo or the dynamic linker drops. The row's pane_env overrides
// one of the daemon's own variables, adds one that sudo's built-in env_delete list drops
// (PYTHONPATH) and one the dynamic linker drops (TMPDIR), and gives a PATH of its own, which leads
// with the launcher directory as boot holds it to.
//
// The helper is a script this process runs through a switch with no sudo, built over the
// environment readPaneUser builds the switch over (paneUserHelperEnvironment): it records the
// request the daemon wrote and two values it was handed, so the row reads the PATH a request tells
// the helper and what the helper received. The probe then refuses each self-test answer that lacks
// a pane_env name, naming the name and none of the values, and passes the answer that carries
// every name. The control reads the inherited environment alone, which holds neither of the two.
func TestThePaneUserProbeChecksPaneEnvVariablesSudoDrops(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := testConfig(t)
	panePath := strings.Join([]string{workerbin.LauncherDir(cfg.StateDir), "/opt/pane-tools/bin", os.Getenv("PATH")}, string(filepath.ListSeparator))
	values := map[string]string{
		"PATH": panePath, "PYTHONPATH": "/opt/pane-tools/python", "TMPDIR": "/var/tmp/legion-pane",
		"LEDGER_ENDPOINT": "https://pane-ledger.example",
	}
	cfg.Runtime.Tmux = &config.Tmux{PaneEnv: values}
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
	environ := tmuxBootEnviron(cfg.StateDir, "LEDGER_ENDPOINT=https://daemon-ledger.example")

	inherited := tmux.PaneUserEnvironment(environ, account)
	for _, name := range []string{"PYTHONPATH", "TMPDIR"} {
		if _, held := inherited[name]; held {
			t.Fatalf("the inherited pane environment holds %s, so this row would read nothing of pane_env", name)
		}
	}
	paneEnv, err := paneUserHelperEnvironment(cfg, environ, account)
	if err != nil {
		t.Fatalf("the pane user's helper environment: %v", err)
	}
	for name, want := range values {
		if paneEnv[name] != want {
			t.Errorf("the helper environment holds %s=%q, want the pane_env value %q", name, paneEnv[name], want)
		}
	}

	request, handed, helper := filepath.Join(dir, "request"), filepath.Join(dir, "handed"), filepath.Join(dir, "legion")
	script := "#!/bin/sh\nIFS= read -r line\nprintf '%s\\n' \"$line\" >" + shellQuote(request) + "\n" +
		"printf '%s\\n%s\\n' \"$PYTHONPATH\" \"$LEDGER_ENDPOINT\" >" + shellQuote(handed) + "\n" +
		"printf '%s\\n' " + shellQuote(mustJSON(t, paneuser.RunAnswer{})) + "\n"
	if err := execfile.Write(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	host, err := paneuser.NewSwitch(account, environPairs(paneEnv), "", helper)
	if err != nil {
		t.Fatalf("the switch over the helper environment: %v", err)
	}
	if _, err := paneuser.HostOne[paneuser.RunAnswer](t.Context(), host, paneuser.OpRun, paneuser.RunRequest{Argv: []string{"true"}, Dir: dir}); err != nil {
		t.Fatalf("a run through the switch over the helper environment: %v", err)
	}
	line, err := os.ReadFile(request)
	if err != nil {
		t.Fatalf("the helper recorded no request: %v", err)
	}
	var sent paneuser.Request
	if err := json.Unmarshal(line, &sent); err != nil {
		t.Fatalf("the request the helper recorded, %q: %v", line, err)
	}
	if sent.Path != panePath {
		t.Errorf("the request tells the helper PATH=%q, want the pane_env PATH %q", sent.Path, panePath)
	}
	if got, err := os.ReadFile(handed); err != nil || string(got) != values["PYTHONPATH"]+"\n"+values["LEDGER_ENDPOINT"]+"\n" {
		t.Errorf("the helper was handed %q (%v), want the pane_env PYTHONPATH and LEDGER_ENDPOINT", got, err)
	}

	arrived := slices.Sorted(maps.Keys(paneEnv))
	probeOf := func(names []string) paneUserProbe {
		self := paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: names}
		probe := newPaneUserProbe(probeSwitch{self: self}, account, cfg, paneEnv, lookup(nil))
		// A /proc with no hidepid, whatever this host mounts, and this process's own stat, which
		// the self-test's answer names.
		probe.readProc = func(path string) ([]byte, error) {
			if path == "/proc/self/mountinfo" {
				return []byte("23 28 0:21 / /proc rw,relatime shared:12 - proc proc rw,relatime\n"), nil
			}
			return os.ReadFile(path)
		}
		return probe
	}
	if err := probeOf(arrived).run(t.Context()); err != nil {
		t.Fatalf("the probe of a helper that received every name = %v, want it proven", err)
	}
	for _, dropped := range []string{"PYTHONPATH", "TMPDIR"} {
		err := probeOf(slices.DeleteFunc(slices.Clone(arrived), func(name string) bool { return name == dropped })).run(t.Context())
		var unanswered *unansweredProbe
		if err == nil || errors.As(err, &unanswered) {
			t.Fatalf("the probe of a helper that did not receive the pane_env %s = %v, want a refusal", dropped, err)
		}
		for _, want := range []string{"sudo dropped " + dropped, "env_delete -= \"" + dropped + "\"", "runtime.tmux.pane_env"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the probe = %q, want it to name %q", err, want)
			}
		}
		for _, value := range values {
			if strings.Contains(err.Error(), value) {
				t.Errorf("the probe = %q, want none of pane_env's values, %q among them", err, value)
			}
		}
		if strings.Contains(err.Error(), "https://daemon-ledger.example") {
			t.Errorf("the probe = %q, want none of the daemon's own values", err)
		}
	}
}
