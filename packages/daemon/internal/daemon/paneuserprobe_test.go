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
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func (h *probedHelper) answerWith(selfTest paneuser.Switch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.selfTest = selfTest
}

func (h *probedHelper) answerCanReadWith(canRead paneuser.Switch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.canRead = canRead
}

func (h *probedHelper) sent() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.selfTests
}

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

const probeWarning = "legion daemon: the boot probe of the pane user ended before it answered or finished"

func TestTheDaemonRefusesThePaneUserItsOwnKeys(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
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
	const snsTopic = "arn:aws:sns:us-west-2:111122223333:alerts"
	const snsRole = "arn:aws:iam::111122223333:role/test-alerts"
	awsHome := filepath.Join(dir, "aws-home")
	awsCredentials := filepath.Join(awsHome, ".aws", "credentials")
	if err := os.MkdirAll(filepath.Dir(awsCredentials), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(awsCredentials, []byte("[default]\naws_access_key_id = fixture-access-key\naws_secret_access_key = fixture-secret-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	awsConfig := filepath.Join(awsHome, ".aws", "config")
	if err := os.WriteFile(awsConfig, []byte("[default]\nregion = us-west-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	awsOverride := write("alert-credentials.ini")
	awsWebToken := write("aws-web-token")
	awsStaleToken := write("aws-stale-token")
	awsProfile := write("alert-profile.ini")
	profile := fmt.Sprintf(`[default]
role_arn = %[1]s
web_identity_token_file = %[2]s

[profile publisher]
role_arn = %[1]s
source_profile = publisher-identity

[profile publisher-identity]
role_arn = %[1]s
web_identity_token_file = %[3]s
`, snsRole, awsStaleToken, awsWebToken)
	if err := os.WriteFile(awsProfile, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	awsProfileEnv := map[string]string{
		alertline.SNSTopicVariable: snsTopic, "HOME": awsHome, "AWS_CONFIG_FILE": awsProfile,
		"AWS_SHARED_CREDENTIALS_FILE": awsOverride, "AWS_PROFILE": "publisher",
	}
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

	arrived := append(slices.Sorted(maps.Keys(paneEnv)), "SUDO_USER")
	good := paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: arrived}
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
	statFails := func(err error) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return nil, err }
	}
	theDaemonsGroups := []int{1000, 1007}
	readFailed := []string{
		fmt.Sprintf("could not read /proc/%d/stat, the entry of that helper's own pid, while the helper ran", good.PID),
		"A pane can make that read fail by ending the helper", "with no `hidepid` option, such as a Linux security module",
		"Supervision reads /proc/<pid>/stat of every pane it watches: on such a host it would read a pane whose entry the daemon cannot see as gone",
		"would fail every check of a pane whose read is refused",
	}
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
		warns    []string
		host     paneuser.Switch
	}{
		{name: "the sudo rule does not work", selfErr: errors.New("exit status 1: sudo: a password is required"),
			says: []string{"could not run `legion worker-shim host` as that user", "sudo: a password is required", "docs/deployment.md"}},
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
		{name: "the kernel refuses the daemon the helper's own /proc entry, on a /proc with no hidepid",
			readProc: plantedProc("rw,relatime", statFails(fs.ErrPermission)), warns: append([]string{"permission denied"}, readFailed...)},
		{name: "the helper's own /proc entry answers no such process",
			readProc: plantedProc("rw,relatime", statFails(syscall.ESRCH)), warns: append([]string{"no such process"}, readFailed...)},
		{name: "the helper's own /proc entry is not there, on a /proc with no hidepid",
			readProc: plantedProc("rw,relatime", statFails(fs.ErrNotExist)), warns: append([]string{"file does not exist"}, readFailed...)},
		{name: "the /proc mount hides it outright",
			readProc: plantedProc("rw,hidepid=2", statFails(syscall.ESRCH)), says: hidesOutright},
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
		{name: "the pane user can read the selected SNS credentials",
			cfg: alerts, environ: map[string]string{alertline.SNSTopicVariable: snsTopic, "HOME": awsHome},
			readable: []string{awsCredentials}, says: []string{awsCredentials}},
		{name: "the pane user can read the default SNS profile file",
			cfg: alerts, environ: map[string]string{alertline.SNSTopicVariable: snsTopic, "HOME": awsHome},
			readable: []string{awsConfig}, says: []string{awsConfig}},
		{name: "a credentials override leaves the readable SNS default unused",
			cfg: alerts, environ: map[string]string{alertline.SNSTopicVariable: snsTopic, "HOME": awsHome, "AWS_SHARED_CREDENTIALS_FILE": awsOverride},
			readable: []string{awsCredentials}},
		{name: "the pane user can read the SNS credentials override",
			cfg: alerts, environ: map[string]string{alertline.SNSTopicVariable: snsTopic, "HOME": awsHome, "AWS_SHARED_CREDENTIALS_FILE": awsOverride},
			readable: []string{awsOverride}, says: []string{awsOverride}},
		{name: "the pane user can read the SNS web identity token",
			cfg: alerts, environ: map[string]string{alertline.SNSTopicVariable: snsTopic, "HOME": awsHome, "AWS_ROLE_ARN": snsRole, "AWS_WEB_IDENTITY_TOKEN_FILE": awsWebToken},
			readable: []string{awsWebToken}, says: []string{awsWebToken}},
		{name: "the pane user can read the token of a directly selected SNS profile",
			cfg: alerts, environ: map[string]string{alertline.SNSTopicVariable: snsTopic, "HOME": awsHome, "AWS_CONFIG_FILE": awsProfile, "AWS_PROFILE": "publisher-identity"},
			readable: []string{awsWebToken}, says: []string{awsWebToken}},
		{name: "the pane user can read the token selected by the SNS profile",
			cfg: alerts, environ: awsProfileEnv, readable: []string{awsWebToken},
			says:   []string{"the AWS profile's web_identity_token_file", awsWebToken, "which is a key of this daemon's own"},
			absent: []string{awsStaleToken}},
		{name: "the pane user can read only the inactive SNS profile token",
			cfg: alerts, environ: awsProfileEnv, readable: []string{awsStaleToken}},
		{name: "SNS static keys leave a readable stale web identity token unused",
			cfg: alerts, environ: map[string]string{alertline.SNSTopicVariable: snsTopic, "HOME": awsHome, "AWS_ROLE_ARN": snsRole,
				"AWS_ACCESS_KEY_ID": "fixture-access-key", "AWS_SECRET_ACCESS_KEY": "fixture-secret-key", "AWS_WEB_IDENTITY_TOKEN_FILE": awsStaleToken},
			readable: []string{awsStaleToken}},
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

	t.Run("a helper that answers its own pid and waits for the reply proves the probe", func(t *testing.T) {
		t.Parallel()
		if err := heldProbe(t, paneusertest.AnswersItsOwnPID(good, "read -r _ || exit 3\n")).run(context.Background()); err != nil {
			t.Fatalf("the probe of a helper that held for the daemon's reply = %v, want it proven", err)
		}
	})

	t.Run("a helper that answers with no fault and is killed before the reply warns", func(t *testing.T) {
		t.Parallel()
		err := heldProbe(t, paneusertest.AnswersItsOwnPID(good, "kill -KILL $$\n")).run(context.Background())
		var unanswered *unansweredProbe
		if !errors.As(err, &unanswered) || !strings.Contains(err.Error(), "answered with no fault and then ended before it finished") || !strings.Contains(err.Error(), "signal: killed") {
			t.Fatalf("the probe of a helper killed between its fault-free answer and the reply = %v, want a probe with no answer naming that end", err)
		}
	})

	mounted := func(options string) func(*paneUserProbe) {
		return func(p *paneUserProbe) {
			p.readProc = plantedProc(options, nil)
			p.groups = func() []int { return theDaemonsGroups }
		}
	}
	for _, tc := range []struct {
		name    string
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

	cleanFor := func(t *testing.T, cfg config.Config, account paneuser.Account) paneuser.SelfTestAnswer {
		t.Helper()
		paneEnv, err := paneUserHelperEnvironment(cfg, tmuxBootEnviron(cfg.StateDir), account)
		if err != nil {
			t.Fatal(err)
		}
		names := slices.Sorted(maps.Keys(paneEnv))
		return paneuser.SelfTestAnswer{UID: account.UID, GID: account.GID, PID: os.Getpid(), Names: names}
	}

	selfTestStops := func(fault func(*paneuser.SelfTestAnswer)) func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
		return func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
			fault(&clean)
			h := &probedHelper{}
			h.answerWith(paneusertest.StandInStopping(t, account, paneusertest.Stops(mustJSON(t, clean))).Switch)
			return h
		}
	}
	canReadStops := func(fault paneuser.CanReadAnswer) func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
		return func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper {
			h := &probedHelper{}
			h.answerWith(probeSwitch{self: clean})
			h.answerCanReadWith(paneusertest.StandInStopping(t, account, paneusertest.Stops(mustJSON(t, fault))).Switch)
			return h
		}
	}
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, account paneuser.Account, clean paneuser.SelfTestAnswer) *probedHelper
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

func TestCodexTmuxGatewayTokenIsProbedAsThePaneUser(t *testing.T) {
	t.Parallel()
	tokenFile := filepath.Join(t.TempDir(), "pane-owned-projection")
	cfg := config.Config{
		WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex},
		Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneEnv: map[string]string{
			runtime.CodexTokenFileVariable: tokenFile,
		}}},
	}
	for _, readable := range []bool{false, true} {
		var looked bool
		host := canReadAnswering(func(paths []string) []paneuser.CanReadAnswer {
			var replies []paneuser.CanReadAnswer
			for _, path := range paths {
				switch path {
				case tokenFile:
					looked = true
					replies = append(replies, paneuser.CanReadAnswer{Path: path, Readable: readable, Why: "permission denied"})
				default:
					replies = append(replies, paneuser.CanReadAnswer{Path: path})
				}
			}
			return replies
		})
		probe := newPaneUserProbe(host, paneuser.Account{Name: "legion-pane"}, cfg, nil, lookup(nil))
		err := probe.keys(t.Context())
		if !looked {
			t.Fatal("the daemon never asked the pane user about its designated token file")
		}
		if readable && err != nil || !readable && (err == nil || !strings.Contains(err.Error(), runtime.CodexTokenFileVariable)) {
			t.Fatalf("pane user readability %t: %v", readable, err)
		}
	}
}

func TestABootWithNoPaneUserLogsThatPanesShareTheDaemonsKeys(t *testing.T) {
	t.Parallel()
	const panesAreTheDaemon = "every pane runs as this daemon's own Unix user"
	const natsIsThePaneSeed = "connects to NATS with the pane seed"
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
