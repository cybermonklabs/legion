//go:build hotreadsprocess

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

func membershipConnect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal("cannot authenticate to owned disposable database")
	}
	t.Cleanup(func() { ctx, cancel := testdb.DropContext(t); defer cancel(); _ = db.Close(ctx) })
	return db
}
func membershipSQL(t testing.TB, db *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("owned membership fixture SQL failed (SQLSTATE=%s)", membershipSQLState(err))
	}
}
func membershipSQLState(err error) string {
	if err == nil {
		return ""
	}
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return "client-error"
}

type membershipProgress struct {
	Generation       int64  `json:"generation"`
	SeedInstalled    bool   `json:"seed_installed"`
	Cursor           string `json:"seed_cursor"`
	Seeded           int64  `json:"seeded_rows"`
	SeedComplete     bool   `json:"seed_complete"`
	Tracking         bool   `json:"tracking_active"`
	Backfilled       int64  `json:"backfilled_rows"`
	Uncomputed       int64  `json:"uncomputed_rows"`
	Reconciled       bool   `json:"reconciled"`
	Anchors, Records int64
	Ready            bool   `json:"ready"`
	Stage            string `json:"failing_stage"`
}

func membershipRead(t *testing.T, db *pgx.Conn) membershipProgress {
	t.Helper()
	var p membershipProgress
	err := db.QueryRow(t.Context(), `select generation,seed_trigger_installed,seed_cursor,seeded_rows,seed_complete,tracking_active,backfilled_rows,(select count(*) from pending_memberships where not computed),reconciled,reconciled_anchors,reconciled_records,ready,failing_stage from pending_membership_generations where generation=pending_membership_version()`).Scan(&p.Generation, &p.SeedInstalled, &p.Cursor, &p.Seeded, &p.SeedComplete, &p.Tracking, &p.Backfilled, &p.Uncomputed, &p.Reconciled, &p.Anchors, &p.Records, &p.Ready, &p.Stage)
	if err != nil {
		t.Fatal("cannot read committed membership progress")
	}
	return p
}
func (p membershipProgress) complete() bool {
	return p.Generation > 0 && p.SeedInstalled && p.SeedComplete && p.Tracking && p.Reconciled && p.Ready && p.Uncomputed == 0 && p.Anchors >= p.Records && p.Stage == ""
}

type membershipAttempt struct {
	PID             int                        `json:"process_pid"`
	Exit            int                        `json:"exit_code"`
	DurationSeconds float64                    `json:"duration_seconds"`
	Command         []string                   `json:"command"`
	Progress        membershipProgress         `json:"committed_progress"`
	Readback        []string                   `json:"readback"`
	NativeErrors    []string                   `json:"native_errors"`
	ReadbackValid   bool                       `json:"readback_valid"`
	Deadline        membershipDeadlineEvidence `json:"whole_command_deadline"`
}
type membershipRunning struct {
	p        *cmdtest.Process
	start    time.Time
	app      string
	proxy    *membershipProxy
	exit     time.Time
	deadline *membershipCommandDeadline
}

func membershipStartMigrate(t *testing.T, inputs, dsn, app string, proxy *membershipProxy) *membershipRunning {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid fixture URL")
	}
	q := u.Query()
	q.Set("pool_max_conns", "1")
	q.Set("application_name", app)
	u.RawQuery = q.Encode()
	target := u.String()
	if proxy != nil {
		target = proxy.url(t, target)
	}
	cmd := exec.Command(filepath.Join(inputs, "bin/broker"), "migrate")
	cmd.Env = append(pendingEnv(t), "BROKER_DATABASE_URL="+target)
	r := &membershipRunning{start: time.Now(), app: app, proxy: proxy}
	r.p = cmdtest.StartThen(t, app, cmd, func() { r.exit = time.Now() })
	// This is the existing command's external whole-command timeout. Its signal
	// reaches the actual released entry point. A later phase never resets it.
	r.deadline = membershipArmDeadline(r.start, func() error { return cmd.Process.Signal(syscall.SIGTERM) })
	t.Cleanup(func() { r.deadline.stop() })
	return r
}
func (r *membershipRunning) finish(t *testing.T, db *pgx.Conn) membershipAttempt {
	t.Helper()
	r.p.WaitExit(t, "actual migrate command result")
	deadline := r.deadline.stop()
	a := membershipAttempt{PID: r.p.Cmd.Process.Pid, Exit: r.p.Cmd.ProcessState.ExitCode(), DurationSeconds: r.exit.Sub(r.start).Seconds(), Command: []string{r.p.Cmd.Path, "migrate"}, Progress: membershipRead(t, db), Deadline: deadline}
	a.Readback, a.NativeErrors = membershipCollectReadback(r.p.Output.String())
	a.ReadbackValid = membershipReadbackValid(a)
	return a
}

var membershipReadbackPatterns = func() []*regexp.Regexp {
	patterns := []string{
		`generation=[1-9][0-9]*`,
		`seed installed=(true|false) rows=[0-9]+ complete=(true|false)`,
		`tracking active=(true|false)`,
		`backfill rows=[0-9]+ uncomputed=([0-9]+|unknown)`,
		`reconciliation passed=(true|false) anchors=[0-9]+ records=[0-9]+`,
		`completion ready=(true|false)`,
		`failing_stage=(none|active_maintenance|seed|cutover|backfill|reconciliation|index_validity)`,
	}
	compiled := make([]*regexp.Regexp, len(patterns))
	for i, pattern := range patterns {
		compiled[i] = regexp.MustCompile("^migrate: pending membership " + pattern + "$")
	}
	return compiled
}()

// cmdtest captures both streams. The migrate command writes its structured report to stdout
// and a phase error to stderr under the same prefix. Keep phase errors and other command
// errors separately; every other membership-prefixed line stays in Readback, where malformed
// or extra fields invalidate the report rather than disappearing from evidence.
var membershipPhaseError = regexp.MustCompile(`^migrate: pending membership (active_maintenance|seed|cutover|backfill|reconciliation|index_validity): .+$`)

func membershipCollectReadback(output string) (readback, nativeErrors []string) {
	for _, line := range strings.Split(output, "\n") {
		if membershipPhaseError.MatchString(line) {
			nativeErrors = append(nativeErrors, line)
		} else if strings.HasPrefix(line, "migrate: pending membership ") || line == "migrate: all migrations applied" {
			readback = append(readback, line)
		} else if strings.HasPrefix(line, "migrate: ") {
			nativeErrors = append(nativeErrors, line)
		}
	}
	return readback, nativeErrors
}

// membershipReport validates only the existing seven-field protocol, independently
// of exit status, native errors or completion. The strict reader below still
// enforces the original success/failure contract.
func membershipReport(a membershipAttempt) ([]string, bool) {
	lines := a.Readback
	if len(lines) > 0 && lines[0] == "migrate: all migrations applied" {
		lines = lines[1:]
	}
	if len(lines) != len(membershipReadbackPatterns) {
		return nil, false
	}
	for i, pattern := range membershipReadbackPatterns {
		if !pattern.MatchString(lines[i]) {
			return nil, false
		}
	}
	return lines, lines[0] == fmt.Sprintf("migrate: pending membership generation=%d", a.Progress.Generation)
}

func membershipReadbackValid(a membershipAttempt) bool {
	if len(a.NativeErrors) > 1 || a.Exit == 0 && len(a.NativeErrors) != 0 {
		return false
	}
	prefix := "migrate: pending membership "
	if a.Exit == 0 && (len(a.Readback) == 0 || a.Readback[0] != "migrate: all migrations applied") ||
		a.Exit != 0 && len(a.Readback) != len(membershipReadbackPatterns) {
		return false
	}
	lines, valid := membershipReport(a)
	if !valid {
		return false
	}
	if a.Exit != 0 {
		return lines[6] != prefix+"failing_stage=none" &&
			(lines[5] == prefix+"completion ready=false" || lines[6] == prefix+"failing_stage=active_maintenance")
	}
	return a.Progress.complete() &&
		lines[1] == fmt.Sprintf("%sseed installed=true rows=%d complete=true", prefix, a.Progress.Seeded) &&
		lines[2] == prefix+"tracking active=true" &&
		lines[3] == fmt.Sprintf("%sbackfill rows=%d uncomputed=0", prefix, a.Progress.Backfilled) &&
		lines[4] == fmt.Sprintf("%sreconciliation passed=true anchors=%d records=%d", prefix, a.Progress.Anchors, a.Progress.Records) &&
		lines[5] == prefix+"completion ready=true" && lines[6] == prefix+"failing_stage=none"
}

func TestMembershipReadbackPreservesReadyOnActiveMaintenanceFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stage string
		ready       bool
		exit        int
		valid       bool
	}{
		{"ready_active_failure", "active_maintenance", true, 1, true},
		{"unfinished_active_failure", "active_maintenance", false, 1, true},
		{"unfinished_seed_failure", "seed", false, 1, true},
		{"ready_seed_failure", "seed", true, 1, false},
		{"ready_cutover_failure", "cutover", true, 1, false},
		{"ready_backfill_failure", "backfill", true, 1, false},
		{"ready_reconciliation_failure", "reconciliation", true, 1, false},
		{"ready_index_failure", "index_validity", true, 1, false},
		{"failure_without_stage", "", false, 1, false},
		{"unknown_failure_stage", "unknown", false, 1, false},
		{"unknown_ready_failure_stage", "unknown", true, 1, false},
		{"successful_active_failure", "active_maintenance", true, 0, false},
		{"unfinished_success", "", false, 0, false},
		{"complete_success", "", true, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := store.PendingMembershipReport{
				Generation: 2, SeedTriggerInstalled: true, SeededRows: 1, SeedComplete: true,
				TrackingActive: true, BackfilledRows: 1, Reconciled: true,
				ReconciledAnchors: 1, ReconciledRecords: 1, Ready: tc.ready, FailingStage: tc.stage,
			}
			var out bytes.Buffer
			if tc.exit == 0 {
				out.WriteString("migrate: all migrations applied\n")
			}
			report.Write(&out)
			if tc.exit != 0 {
				fmt.Fprintf(&out, "migrate: pending membership %s: synthetic failure\n", tc.stage)
			}
			attempt := membershipAttempt{
				Exit: tc.exit,
				Progress: membershipProgress{
					Generation: 2, SeedInstalled: true, Seeded: 1, SeedComplete: true,
					Tracking: true, Backfilled: 1, Reconciled: true, Anchors: 1, Records: 1, Ready: tc.ready,
				},
			}
			attempt.Readback, attempt.NativeErrors = membershipCollectReadback(out.String())
			if valid := membershipReadbackValid(attempt); valid != tc.valid {
				t.Fatalf("readback validity=%v, want %v: %+v", valid, tc.valid, attempt)
			}
			if tc.valid && tc.exit != 0 && !slices.Equal(attempt.NativeErrors, []string{"migrate: pending membership " + tc.stage + ": synthetic failure"}) {
				t.Fatalf("native error was not retained separately: %+v", attempt)
			}
			if tc.valid && tc.exit == 0 {
				attempt.Readback, attempt.NativeErrors = membershipCollectReadback(out.String() + "migrate: pending membership reconciliation: synthetic failure\n")
				if membershipReadbackValid(attempt) {
					t.Fatalf("successful readback accepted a native error: %+v", attempt)
				}
			}
		})
	}
	t.Run("collector_rejects_incomplete_or_malformed_reports", func(t *testing.T) {
		report := store.PendingMembershipReport{
			Generation: 2, SeedTriggerInstalled: true, SeedComplete: true,
			TrackingActive: true, FailingStage: "reconciliation",
		}
		var out bytes.Buffer
		report.Write(&out)
		const nativeError = "migrate: pending membership reconciliation: source reconciliation found 1 missing anchors\n"
		text := out.String()
		const seed = "migrate: pending membership seed installed=true rows=0 complete=true\n"
		for _, tc := range []struct {
			name, output string
			valid        bool
		}{
			{"valid_failure", text + nativeError, true},
			{"error_before_report", nativeError + text, true},
			{"missing_field", strings.Replace(text, seed, "", 1) + nativeError, false},
			{"duplicate_field", text + seed + nativeError, false},
			{"malformed_field", strings.Replace(text, "rows=0", "rows=invalid", 1) + nativeError, false},
			{"unknown_prefixed_line", text + "migrate: pending membership unexpected field\n" + nativeError, false},
			{"malformed_phase_error", text + "migrate: pending membership reconciliation: \n", false},
			{"duplicate_phase_error", text + nativeError + nativeError, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := membershipAttempt{Exit: 1, Progress: membershipProgress{Generation: 2}}
				a.Readback, a.NativeErrors = membershipCollectReadback(tc.output)
				if valid := membershipReadbackValid(a); valid != tc.valid {
					t.Fatalf("collected readback validity=%v, want %v: %+v", valid, tc.valid, a)
				}
				if tc.valid && (len(a.Readback) != 7 || !slices.Equal(a.NativeErrors, []string{strings.TrimSuffix(nativeError, "\n")})) {
					t.Fatalf("required report fields or native error lost: %+v", a)
				}
			})
		}
	})
}

func membershipAwaitGate(t *testing.T, g *membershipGate, r *membershipRunning) membershipStatement {
	t.Helper()
	select {
	case got := <-g.entered:
		return got
	case <-r.p.Exited:
		t.Fatal("UNKNOWN: migrate exited before the required in-phase statement")
	case <-t.Context().Done():
		t.Fatal("UNKNOWN: phase observation cancelled")
	}
	return membershipStatement{}
}
func membershipBrokerEnv(f approvalFixture, dsn, public string, extra ...string) []string {
	env := append(f.baseEnv(dsn, public), f.signInEnv()...)
	env = append(env, metricsListenEnv, drainEnv, "BROKER_SECRETS_PREFIX="+testSecretsPrefix, "BROKER_MACHINE_LOGIN_URL="+public+"/approve")
	return append(env, extra...)
}
func membershipStartBroker(t *testing.T, f approvalFixture, binary, dsn, public string, extra ...string) *brokerProcess {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = append(pendingEnv(t), membershipBrokerEnv(f, dsn, public, extra...)...)
	p := &brokerProcess{Process: cmdtest.Start(t, "membership serving broker", cmd)}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.Exited:
		case <-time.After(stopWait(t)):
		}
	})
	p.AwaitListening(t)
	return p
}
func membershipStopBroker(t *testing.T, p *brokerProcess) {
	t.Helper()
	p.Terminate(t)
	p.WaitExit(t, "owned serving shutdown")
	if p.Cmd.ProcessState.ExitCode() != 0 {
		t.Fatal("UNKNOWN: serving process did not stop cleanly")
	}
}

// membershipOracleMachine is the in-process complete reader of a membership scenario's database:
// brokerOracleMachine over the environment membershipBrokerEnv gives that scenario's broker.
// The reader serves until t ends, and t's cleanup releases it then.
func membershipOracleMachine(t *testing.T, f approvalFixture, dsn, public string) *requests.Machine {
	t.Helper()
	values := map[string]string{}
	for _, entry := range membershipBrokerEnv(f, dsn, public) {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	m, _, _ := brokerOracleMachine(t, values, dsn)
	return m
}

// brokerOracleMachine builds in this process the request machine that a broker started with env
// serves on the database at dsn, and returns it with the config it loaded, so that a driver can
// compare the broker's pages with the machine's complete PendingForApprover list. Its project-access
// client keeps nothing (projectaccess.Client.Keep): a keeper writes each answer it fetches into the
// database, and an oracle only reads the database under measurement.
//
// It also returns the function that releases what the machine holds: it cancels the machine's
// serving context, then closes the secret store and the database store that the context's work
// reads through. Calls after the first do nothing. t's cleanup calls the same function, so a build
// that fails part way releases what it had opened, and a caller that retires the machine before t
// ends calls it then.
func brokerOracleMachine(t *testing.T, env map[string]string, dsn string) (*requests.Machine, config.Config, func()) {
	t.Helper()
	serving, stopServing := context.WithCancel(t.Context())
	var (
		st           *store.Store
		closeSecrets func() error
	)
	closeOracle := sync.OnceFunc(func() {
		stopServing()
		if closeSecrets != nil {
			_ = closeSecrets()
		}
		if st != nil {
			st.Close()
		}
	})
	t.Cleanup(closeOracle)
	cfg, err := config.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("load oracle config: %v", err)
	}
	storeBackend, err := backends.Lookup(cfg.Secrets.Store())
	if err != nil {
		t.Fatalf("lookup oracle secret store: %v", err)
	}
	profiles, err := readProfiles(cfg.ProfilesFile, serviceNames(cfg))
	if err != nil {
		t.Fatalf("read oracle profiles: %v", err)
	}
	st, err = store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open oracle store: %v", err)
	}
	opened, err := storeBackend.OpenStore(t.Context(), cfg.Secrets, secretstore.OpenEnv{Log: slog.Default(), Database: st.SecretStoreDatabase(), Now: time.Now})
	if err != nil {
		t.Fatalf("open oracle secret store: %v", err)
	}
	closeSecrets = opened.Close
	registry := metrics.New()
	projectClient, _ := projectAccessClients(cfg.ProjectAccessURL, cfg.ProjectAccessTokenFile, cfg.ProjectAccessTestFailureTTL)
	var projectAccess projectaccess.Access
	if projectClient != nil {
		projectAccess = projectClient
	}
	groupReader := brokerOracleGroups(t, cfg, env)
	loader := policyLoader(cfg, opened.Store, profiles, registry, groupReader)
	loader.ProjectChecks = projectAccess != nil
	identities, err := identityboot.Open(serving, cfg.Identity, issuerKeys)
	if err != nil {
		t.Fatalf("open oracle identities: %v", err)
	}
	current, err := loadFirstPolicy(serving, loader, groupReader, registry, firstGroupReadsWait)
	if err != nil {
		t.Fatalf("load oracle policy: %v", err)
	}
	// Pass a non-nil empty authority matching a broker with no airlock (ReleaseRoots == "").
	ca := proxy.NewPoolAuthority(proxy.AuthorityOptions{})
	m := newRequestMachine(cfg, st, current, opened.Store, nil, ca, secrets.NewRetry(registry), judgeDispatch(cfg), groupReader)
	m.Projects, m.Exchange, m.Subjects = projectAccess, identities.Registry.Policy(), identities.Registry
	m.Issuers = identities.Issuers
	return m, cfg, closeOracle
}

// brokerOracleProcessEnv names what Go's standard library and Google's default credentials read
// of a process's own environment on the group reader's calls: the proxy (httpproxy.FromEnvironment),
// the TLS roots (crypto/x509 on Linux) and the credentials file (google.FindDefaultCredentials).
// A broker process reads them from the environment it was started with, which this process does
// not share.
var brokerOracleProcessEnv = []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD", "SSL_CERT_FILE", "SSL_CERT_DIR", "GOOGLE_APPLICATION_CREDENTIALS"}

// brokerOracleGroups is the group reader of a broker started with env (newGroupReader). When env
// sets none of brokerOracleProcessEnv, it is newGroupReader's own reader, on this process's
// environment. Otherwise the Directory read and the token mint go through brokerOracleTransport,
// and the credential the mint uses is the file that env's GOOGLE_APPLICATION_CREDENTIALS names,
// loaded as google.FindDefaultCredentials loads it, with its token calls on that transport too.
func brokerOracleGroups(t *testing.T, cfg config.Config, env map[string]string) *groups.Reader {
	t.Helper()
	if !slices.ContainsFunc(brokerOracleProcessEnv, func(name string) bool { return env[name] != "" }) {
		return newGroupReader(cfg, "", &secrets.OwnGoogleCredential{})
	}
	client := &http.Client{Transport: brokerOracleTransport(t, env)}
	var own oauth2.TokenSource = &secrets.OwnGoogleCredential{}
	if file := env["GOOGLE_APPLICATION_CREDENTIALS"]; file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read oracle credentials file: %v", err)
		}
		credentials, err := google.CredentialsFromJSONWithParams(context.WithValue(context.Background(), oauth2.HTTPClient, client), data, google.CredentialsParams{Scopes: []string{secrets.GoogleCloudPlatformScope}})
		if err != nil {
			t.Fatalf("load oracle credentials: %v", err)
		}
		own = credentials.TokenSource
	}
	reader := newGroupReader(cfg, "", own)
	reader.HTTP = client
	// The mint's own client keeps the 30-second bound groups.NewTokenSource gives it when none is set.
	reader.Source = groups.NewTokenSource(groups.TokenOptions{Account: cfg.DirectoryAccount, HTTP: &http.Client{Transport: client.Transport, Timeout: 30 * time.Second}, Default: own})
	return reader
}

// brokerOracleTransport is http.DefaultTransport as it behaves in a process whose environment is
// env: it uses the proxy that httpproxy.FromEnvironment reads from env, and the roots that
// crypto/x509 loads on Linux from env's SSL_CERT_FILE and the directories in its SSL_CERT_DIR, or
// the system's roots when env sets neither. A process that sets only one of them reads the system
// default for the other, which this does not reproduce, so it refuses that env.
func brokerOracleTransport(t *testing.T, env map[string]string) *http.Transport {
	t.Helper()
	proxyFor := (&httpproxy.Config{
		HTTPProxy:  cmp.Or(env["HTTP_PROXY"], env["http_proxy"]),
		HTTPSProxy: cmp.Or(env["HTTPS_PROXY"], env["https_proxy"]),
		NoProxy:    cmp.Or(env["NO_PROXY"], env["no_proxy"]),
		CGI:        env["REQUEST_METHOD"] != "",
	}).ProxyFunc()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(r *http.Request) (*url.URL, error) { return proxyFor(r.URL) }
	file, dirs := env["SSL_CERT_FILE"], env["SSL_CERT_DIR"]
	if file == "" && dirs == "" {
		return transport
	}
	if file == "" || dirs == "" {
		t.Fatal("oracle environment sets only one of SSL_CERT_FILE and SSL_CERT_DIR")
	}
	roots := x509.NewCertPool()
	if data, err := os.ReadFile(file); err == nil {
		roots.AppendCertsFromPEM(data)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read oracle SSL_CERT_FILE: %v", err)
	}
	// SSL_CERT_DIR is a colon-separated list, as OpenSSL reads it; crypto/x509 reads every file
	// of each directory and skips a directory that does not exist.
	for _, dir := range strings.Split(dirs, ":") {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read oracle SSL_CERT_DIR: %v", err)
		}
		for _, entry := range entries {
			if data, err := os.ReadFile(filepath.Join(dir, entry.Name())); err == nil {
				roots.AppendCertsFromPEM(data)
			}
		}
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	return transport
}

// The one-times SQL is the hotReadFixtureOn population: a million grants and
// 10,000 enrollments, sparse live rows, pre-0013 requests and revoked history.
// Only irrelevant history and other-approver records grow in the tenfold clone.
func membershipTemplate(t *testing.T, e *membershipEvidence, inputs, admin string, scale int, f approvalFixture, public *front) string {
	t.Helper()
	start := time.Now()
	dsn := testdb.DatabaseOn(t, admin, "", "membership_template")
	db := membershipConnect(t, dsn)
	profiles := membershipBodyConfig(t, f)
	// This compatible release migrates on server boot, not through a subcommand.
	p := membershipStartBroker(t, f, filepath.Join(inputs, "bin/baseline-broker"), dsn, public.URL, "BROKER_PROFILES_FILE="+profiles, "BROKER_LEASE_SECONDS=3600")
	var present bool
	if db.QueryRow(t.Context(), `select to_regclass('pending_memberships') is not null`).Scan(&present) != nil || present {
		t.Fatal("baseline must be an actual pre-membership release")
	}
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	public.route(t, p)
	pods := f.pods(t, public.URL)
	launch := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.Enroll(launch, "membership-template", approvalPodAccount)
	reply := pods.Ask(pod, approvalSecretName)
	if reply.RecordID == nil || reply.State != "pending" {
		t.Fatal("compatible process did not create the canonical pending record")
	}
	// Clone only via the existing canonical-body fixture helper.
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal("cannot open template fixture store")
	}
	storetest.ClonePendingRecords(t, st, *reply.RecordID, 251)
	st.Close()
	membershipSQL(t, db, `create table hot_enrollments as select 1 i,id from enrollments union all select i,gen_random_uuid() id from generate_series(2,10000) i;
 insert into enrollments(id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at) select h.id,'session','hot-history-'||h.i,e.operator,h.id::text,e.launcher_credential_id,now()+interval '1 day' from hot_enrollments h cross join(select * from enrollments limit 1)e where h.i>1`)
	membershipSQL(t, db, `create table hot_history as select g.i,gen_random_uuid() request_id,gen_random_uuid() grant_id,h.id enrollment_id from generate_series(1,$1::int)g(i) join hot_enrollments h on h.i=1+((g.i-1)%10000)`, 1000000*scale)
	membershipSQL(t, db, `insert into credential_requests(id,body,kind,approver,enrollment_id,expires_at,created_at) select replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'historical','agent_secret',case when i%10=0 then 'ada@example.com' else 'history@example.com' end,enrollment_id,now()-interval '1 day',now()-interval '2 days' from hot_history;
 insert into requests(id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at) select request_id,enrollment_id,replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'hot-history','granted','v1',case when i%4=0 then 43200 else 900 end,case when i%4=0 then(select applied_at from broker_schema_migrations where version=13)-interval '1 hour' else now()-interval '1 day' end from hot_history;
 insert into request_secrets(request_id,name,decision,source) select request_id,'HISTORY_KEY','automatic','memory' from hot_history;
 insert into grants(id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by) select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',case when i%2=0 then now() end,case when i%2=0 then 'broker' end from hot_history`)
	membershipRenewEnrollment(t, e, public.URL, pods, pod)
	membershipBodyPopulation(t, e, f, public.URL, pods, pod)
	// Keep valid signed records in both time-derived families. In particular an
	// expired-only comparison must never pass merely because both answers are empty.
	membershipSQL(t, db, `update requests set pending_expires_at=now()-interval '1 hour'where record_id in(select id from credential_requests where approver='ada@example.com'and body<>'historical'order by id limit 125)`)
	membershipStopBroker(t, p)
	counts := map[string]int64{}
	for _, table := range []string{"grants", "enrollments", "credential_requests", "requests"} {
		var n int64
		if db.QueryRow(t.Context(), "select count(*) from "+table).Scan(&n) != nil {
			t.Fatal("read template counts")
		}
		counts[table] = n
	}
	if counts["grants"] < int64(1000000*scale) || counts["enrollments"] != 10000 {
		t.Fatal("pre-change history population is incomplete")
	}
	e.write(t, map[string]any{"kind": "fixture", "scale": scale, "build_seconds": time.Since(start).Seconds(), "counts": counts, "baseline": e.manifest.Baseline})
	u, _ := url.Parse(dsn)
	name := strings.TrimPrefix(u.Path, "/")
	ctx, cancel := testdb.DropContext(t)
	defer cancel()
	if err := db.Close(ctx); err != nil {
		t.Fatal("close template before file-copy cloning")
	}
	return name
}

type membershipThroughputResult struct {
	SeedSeconds, BackfillSeconds, ReconciliationSeconds, WholeSeconds float64
	SeedRows, BackfillRows, ReconciledRows                            int64
}

func membershipThroughput(t *testing.T, e *membershipEvidence, inputs, admin, template string) membershipThroughputResult {
	t.Helper()
	dsn := testdb.DatabaseOn(t, admin, template, "membership_throughput")
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	r := membershipStartMigrate(t, inputs, dsn, "membership-throughput", proxy)
	a := r.finish(t, db)
	e.write(t, map[string]any{"kind": "throughput-attempt", "attempt": a})
	if a.Exit != 0 || !a.Progress.complete() {
		t.Fatal("one-times initialization measurement failed; retain evidence before the race matrix")
	}
	var seed, backfill, reconcile, end time.Time
	for _, s := range proxy.snapshot() {
		switch s.Class {
		case "seed_select":
			if seed.IsZero() {
				seed = s.At
			}
		case "backfill_select":
			if backfill.IsZero() {
				backfill = s.At
			}
		case "reconcile_anchors":
			if reconcile.IsZero() {
				reconcile = s.At
			}
		case "ready_commit":
			end = s.At
		}
	}
	if seed.IsZero() || backfill.IsZero() || reconcile.IsZero() || end.IsZero() {
		t.Fatal("throughput phase statement history is incomplete")
	}
	return membershipThroughputResult{backfill.Sub(seed).Seconds(), reconcile.Sub(backfill).Seconds(), end.Sub(reconcile).Seconds(), a.DurationSeconds, a.Progress.Seeded, a.Progress.Backfilled, a.Progress.Anchors}
}

func membershipHTTP(t *testing.T, base, token, method, path string, body any) (int, map[string]json.RawMessage) {
	t.Helper()
	reader := membershipJSONReader(t, body)
	status, raw, err := pendingFetch(t.Context(), brokerHTTP, method, base+path, token, reader)
	if err != nil {
		t.Fatal("UNKNOWN: synthetic broker request did not complete")
	}
	var answer map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &answer) != nil {
		t.Fatal("UNKNOWN: broker returned an undecodable answer")
	}
	return status, answer
}

const membershipAuthoritative = `with expected as(select cr.id,cr.approver,cr.created_at,
 (cr.kind='agent_secret' and req.state='pending' and(req.judge_until is null or req.judge_until<=now()) or cr.kind='launcher_credential' and not exists(select 1 from credential_request_events e where e.record_id=cr.id and e.event in('approved','denied','expired','cancelled'))) stored,
 case cr.kind when 'agent_secret' then case when req.state='pending' and(req.pending_expires_at is null or req.pending_expires_at>now()) and req.judge_until>now() then 'held' when req.state='pending' and(req.pending_expires_at is null or req.pending_expires_at>now())then 'pending' when req.state in('pending','expired')then 'expired' when req.state='cancelled' and req.pending_expires_at<=req.decided_at then 'expired' end when 'launcher_credential' then case coalesce((select e.event from credential_request_events e where e.record_id=cr.id and e.event in('approved','denied','expired','cancelled')),'')when 'expired' then 'expired' when '' then case when cr.expires_at<=now()then 'expired' else 'pending' end end end state,
 exists(select 1 from credential_request_dismissals d where d.record_id=cr.id)dismissed from credential_requests cr left join requests req on req.record_id=cr.id)`

type membershipQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func membershipLists(t *testing.T, db membershipQueryer) bool {
	t.Helper()
	var mismatch, activeMismatch int64
	// Independent legacy predicates, including retained empty anchors for deletions.
	err := db.QueryRow(t.Context(), membershipAuthoritative+`
 select count(*) from expected e full join pending_memberships a on a.record_id=e.id where
 (e.id is null and(a.stored_pending is not null or a.pending is not null or a.expired is not null))or e.id is not null and(a.record_id is null or not a.computed or(a.approver,a.created_at)is distinct from(e.approver,e.created_at)or coalesce(a.stored_pending @>now(),false)is distinct from coalesce(e.stored,false)or coalesce(a.pending @>now(),false)is distinct from coalesce(e.state='pending',false)or coalesce(a.expired @>now(),false)is distinct from coalesce(e.state='expired' and not e.dismissed,false))`).Scan(&mismatch)
	if err != nil || mismatch != 0 {
		return false
	}
	// Active entries are exactly the anchors with a non-empty interval, in both directions.
	err = db.QueryRow(t.Context(), `select count(*)from pending_memberships a full join pending_membership_entries e using(record_id)where
 (coalesce(not isempty(a.stored_pending),false)or coalesce(not isempty(a.pending),false)or coalesce(not isempty(a.expired),false))is distinct from(e.record_id is not null)
 or e.record_id is not null and(e.approver,e.created_at,e.stored_pending,e.pending,e.expired)is distinct from(a.approver,a.created_at,a.stored_pending,a.pending,a.expired)`).Scan(&activeMismatch)
	return err == nil && activeMismatch == 0
}
func membershipJSONReader(t testing.TB, body any) io.Reader {
	t.Helper()
	if body == nil {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal("encode synthetic membership input")
	}
	return bytes.NewReader(raw)
}
func membershipIndexValidity(t *testing.T, db membershipQueryer) bool {
	t.Helper()
	var valid bool
	// Match the production readiness check's five canonical active-index definitions.
	// Both checks require all eleven indexes to be valid and ready on their required relations.
	// This proof also pins PostgreSQL's canonical definitions for the six anchor indexes.
	err := db.QueryRow(t.Context(), `with anchor_definitions(name,definition) as (values
 ('pending_memberships_pkey','CREATE UNIQUE INDEX pending_memberships_pkey ON %s USING btree (record_id)'),
 ('pending_memberships_stored_pending','CREATE INDEX pending_memberships_stored_pending ON %s USING btree (approver, created_at DESC, record_id DESC, stored_pending_from) WITH (deduplicate_items=off) WHERE (stored_pending IS NOT NULL)'),
 ('pending_memberships_pending','CREATE INDEX pending_memberships_pending ON %s USING btree (approver, created_at DESC, record_id DESC, pending_from, pending_until) WITH (deduplicate_items=off) WHERE (pending IS NOT NULL)'),
 ('pending_memberships_expired_stored','CREATE INDEX pending_memberships_expired_stored ON %s USING btree (approver, created_at DESC, record_id DESC) WHERE ((expired IS NOT NULL) AND lower_inf(expired))'),
 ('pending_memberships_expired_due','CREATE INDEX pending_memberships_expired_due ON %s USING btree (approver, lower(expired)) INCLUDE (created_at, record_id) WHERE ((expired IS NOT NULL) AND (NOT lower_inf(expired)))'),
 ('pending_memberships_uncomputed','CREATE INDEX pending_memberships_uncomputed ON %s USING btree (record_id) WHERE (NOT computed)')
 ), anchors as (
 select count(*)=6 and coalesce(bool_and(
 i.indisvalid and i.indisready and i.indrelid='pending_memberships'::regclass
 and pg_get_indexdef(i.indexrelid)=format(d.definition,format('%I.%I',n.nspname,t.relname))),false) as valid
 from anchor_definitions d join pg_index i on i.indexrelid=to_regclass(d.name)
 join pg_class t on t.oid=i.indrelid join pg_namespace n on n.oid=t.relnamespace
 ), definitions(name,definition) as (values
 ('pending_membership_entries_pkey','CREATE UNIQUE INDEX pending_membership_entries_pkey ON %s USING btree (record_id)'),
 ('pending_membership_entries_stored_pending','CREATE INDEX pending_membership_entries_stored_pending ON %s USING btree (approver, created_at DESC, record_id DESC, stored_pending_from) WITH (deduplicate_items=off) WHERE (stored_pending IS NOT NULL)'),
 ('pending_membership_entries_pending','CREATE INDEX pending_membership_entries_pending ON %s USING btree (approver, created_at DESC, record_id DESC, pending_from, pending_until) WITH (deduplicate_items=off) WHERE (pending IS NOT NULL)'),
 ('pending_membership_entries_expired_stored','CREATE INDEX pending_membership_entries_expired_stored ON %s USING btree (approver, created_at DESC, record_id DESC) WHERE ((expired IS NOT NULL) AND lower_inf(expired))'),
 ('pending_membership_entries_expired_due','CREATE INDEX pending_membership_entries_expired_due ON %s USING btree (approver, lower(expired)) INCLUDE (created_at, record_id) WHERE ((expired IS NOT NULL) AND (NOT lower_inf(expired)))')
 ) select (select valid from anchors) and count(*)=5 and coalesce(bool_and(
 i.indisvalid and i.indisready and i.indrelid='pending_membership_entries'::regclass
 and pg_get_indexdef(i.indexrelid)=format(d.definition,format('%I.%I',n.nspname,t.relname))),false)
 from definitions d join pg_index i on i.indexrelid=to_regclass(d.name)
 join pg_class t on t.oid=i.indrelid join pg_namespace n on n.oid=t.relnamespace`).Scan(&valid)
	return err == nil && valid
}

type membershipListKey struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"at"`
	Expired   bool      `json:"expired"`
}

func membershipExpectedPages(t *testing.T, db *pgx.Conn, approver string, states []string) []membershipListKey {
	t.Helper()
	predicate, order := `coalesce(stored,false)`, `created_at desc,id desc`
	if len(states) > 0 {
		predicate = `state=any($2::text[])and(state<>'expired'or not dismissed)`
		order = `state='expired',` + order
	}
	args := []any{approver}
	if len(states) > 0 {
		args = append(args, states)
	}
	rows, err := db.Query(t.Context(), membershipAuthoritative+`select id,created_at,coalesce(state='expired',false)from expected where approver=$1 and `+predicate+` order by `+order, args...)
	if err != nil {
		t.Fatal("read authoritative ordered list")
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (membershipListKey, error) {
		var key membershipListKey
		err := row.Scan(&key.ID, &key.CreatedAt, &key.Expired)
		// No-state cursor keys describe stored-pending, not the displayed state.
		key.Expired = len(states) > 0 && key.Expired
		return key, err
	})
	if err != nil {
		t.Fatal("decode authoritative ordered list")
	}
	return keys
}

type membershipCompleteOracle func(context.Context, string, requests.PendingStates) ([]requests.PendingSummary, error)
type membershipPageFetch func(url.Values) (int, map[string]json.RawMessage)

// Compare each page in its SQL order and decode every boundary, including
// timestamp ties and the pending/expired transition. Sorting the joined result
// would conceal both a reversed page and an incorrectly placed cursor. Every one
// of ada's four filters must hold rows: an empty comparison cannot pass. The
// complete answer is oracle, the in-process complete reader on the same
// database, never an unmarked HTTP call, which this build answers 409 above 100.
func membershipComparePages(t *testing.T, e *membershipEvidence, db *pgx.Conn, oracle membershipCompleteOracle, fetch membershipPageFetch) bool {
	t.Helper()
	return membershipCompareApproverPages(t, e, db, ada, false, oracle, fetch)
}

// membershipCompareApproverPages compares approver's four filters as membershipComparePages
// compares ada's. allowEmpty accepts a filter with no authoritative row, and then only as an
// empty complete answer and one empty terminal page whose next_after is the empty string.
func membershipCompareApproverPages(t *testing.T, e *membershipEvidence, db *pgx.Conn, approver string, allowEmpty bool, oracle membershipCompleteOracle, fetch membershipPageFetch) bool {
	t.Helper()
	ok := true
	for _, states := range [][]string{nil, {"pending"}, {"expired"}, {"pending", "expired"}} {
		keys := membershipExpectedPages(t, db, approver, states)
		want := make([]string, len(keys))
		for i, key := range keys {
			want[i] = key.ID
		}
		pendingStates := requests.PendingStates{
			Pending: slices.Contains(states, "pending"),
			Expired: slices.Contains(states, "expired"),
		}
		complete, completeErr := oracle(t.Context(), approver, pendingStates)
		completeIDs := make([]string, len(complete))
		for i, row := range complete {
			completeIDs[i] = row.RecordID
		}
		a, b := slices.Clone(want), slices.Clone(completeIDs)
		slices.Sort(a)
		slices.Sort(b)
		equal := (len(want) > 0 || allowEmpty) && completeErr == nil && slices.Equal(a, b)
		var got, cursors []string
		q := url.Values{"approver": {approver}, "state": states, "limit": {"100"}}
		terminal := false
		for offset := 0; equal && offset <= len(want); offset += 100 {
			status, answer := fetch(q)
			var page []struct {
				ID string `json:"record_id"`
			}
			var next string
			pageErr := json.Unmarshal(answer["pending"], &page)
			cursorErr := json.Unmarshal(answer["next_after"], &next)
			end := min(offset+100, len(want))
			ids := make([]string, len(page))
			for i, row := range page {
				ids[i] = row.ID
			}
			equal = status == 200 && pageErr == nil && cursorErr == nil && slices.Equal(ids, want[offset:end])
			got = append(got, ids...)
			cursors = append(cursors, next)
			if end == len(want) {
				equal = equal && next == ""
				terminal = true
				break
			}
			var cursor struct {
				Version  int               `json:"v"`
				Approver string            `json:"approver"`
				Pending  bool              `json:"pending"`
				Expired  bool              `json:"expired"`
				Key      membershipListKey `json:"key"`
			}
			raw, err := base64.RawURLEncoding.DecodeString(next)
			decodeErr := json.Unmarshal(raw, &cursor)
			equal = equal && err == nil && decodeErr == nil && cursor.Version == 1 && cursor.Approver == approver &&
				cursor.Pending == slices.Contains(states, "pending") && cursor.Expired == slices.Contains(states, "expired") &&
				cursor.Key.ID == keys[end-1].ID && cursor.Key.CreatedAt.Equal(keys[end-1].CreatedAt) && cursor.Key.Expired == keys[end-1].Expired
			q.Set("after", next)
		}
		equal = equal && terminal && slices.Equal(got, want)
		ok = ok && equal
		e.write(t, map[string]any{"kind": "lists", "approver": approver, "states": states, "authoritative_ids": want, "complete_ids": completeIDs, "page_ids": got, "cursors": cursors, "equal": equal})
	}
	return ok
}

// membershipBodyFailure captures the evidence already on disk when Fatal stops
// the caller, without failing the smoke test that expects the driver's refusal.
type membershipBodyFailure struct {
	testing.TB
	path     string
	message  string
	evidence []byte
	readErr  error
}

func (f *membershipBodyFailure) Fatal(args ...any) {
	f.Fatalf("%s", fmt.Sprint(args...))
}

func (f *membershipBodyFailure) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	f.evidence, f.readErr = os.ReadFile(f.path)
	runtime.Goexit()
}

// membershipEvidenceRow decodes one evidence line, so rows compare by their field set and
// values, whatever the key order or number spelling of the encoding.
func membershipEvidenceRow(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatalf("decode evidence row %s: %v", raw, err)
	}
	return row
}

// membershipWantRow is an expected evidence row after the same JSON round trip a written row
// takes, so its numbers decode as a written row's do.
func membershipWantRow(t *testing.T, want map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	return membershipEvidenceRow(t, raw)
}

// membershipCheckoutModule is the packages/envoy module root of the checkout this test
// binary was built from.
func membershipCheckoutModule(t *testing.T) string {
	t.Helper()
	module := testcheckout.Dir(t)
	for {
		if _, err := os.Stat(filepath.Join(module, "go.mod")); err == nil {
			return module
		}
		parent := filepath.Dir(module)
		if parent == module {
			t.Fatal("cannot locate packages/envoy module root from ", testcheckout.Dir(t))
		}
		module = parent
	}
}

// TestMembershipDriverSmoke proves the driver's own refusal and comparison
// seams without starting brokers, building controls, or loading history.
func TestMembershipDriverSmoke(t *testing.T) {
	// Not parallel: this smoke has a wall-clock bound and starts restricted psql children.
	started := time.Now()
	for _, tc := range []struct {
		name                       string
		liveStatus, sampleStatus   int
		state, recordID, requestID string
		wantSamples                int64
	}{
		{name: "supported_body_lapsed_enrollment", liveStatus: 401},
		{name: "supported_body_evidence_before_fatal/unauthorized", liveStatus: 200, sampleStatus: 401, wantSamples: 1},
		{name: "supported_body_evidence_before_fatal/unexpected_status", liveStatus: 200, sampleStatus: 202, state: "pending", recordID: "sample-record", requestID: "sample-request", wantSamples: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "evidence.jsonl")
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			var selfCalls, sampleCalls atomic.Int64
			requestDigest := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proof") == "" {
					t.Error("synthetic broker request has no signed enrollment proof")
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/enrollments/self":
					selfCalls.Add(1)
					raw, err := io.ReadAll(r.Body)
					if err != nil || len(raw) != 0 {
						t.Error("enrollment precondition GET must have no body")
					}
					w.WriteHeader(tc.liveStatus)
					_, _ = io.WriteString(w, `{}`)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/requests":
					sampleCalls.Add(1)
					var body struct {
						Request string `json:"request"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Request == "" {
						t.Error("body sample must carry its signed request")
					}
					select {
					case requestDigest <- membershipTextDigest(body.Request):
					default:
					}
					w.WriteHeader(tc.sampleStatus)
					_ = json.NewEncoder(w).Encode(map[string]string{"state": tc.state, "record_id": tc.recordID, "request_id": tc.requestID, "request": "do-not-record-signed-body", "pod_token": "do-not-record-token"})
				default:
					t.Errorf("unexpected body population route: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			defer server.Close()
			key, err := proof.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			pod := podclient.Pod{Key: key, EnrollmentID: "00000000-0000-4000-8000-000000000001"}
			stopped := &membershipBodyFailure{TB: t, path: path}
			done := make(chan struct{})
			go func() {
				defer close(done)
				membershipBodyPopulation(stopped, &membershipEvidence{file: file}, approvalFixture{}, server.URL, podclient.Pods{}, pod)
			}()
			testwait.Receive(t, "body population refusal", done)
			if stopped.message == "" || stopped.readErr != nil {
				t.Fatalf("driver did not capture its pre-fatal evidence: message=%q read_error=%v", stopped.message, stopped.readErr)
			}
			if selfCalls.Load() != 1 || sampleCalls.Load() != tc.wantSamples {
				t.Fatalf("self calls=%d sample calls=%d, want 1 and %d", selfCalls.Load(), sampleCalls.Load(), tc.wantSamples)
			}
			lines := bytes.Split(bytes.TrimSpace(stopped.evidence), []byte("\n"))
			if len(lines) != 1+int(tc.wantSamples) {
				t.Fatalf("pre-fatal evidence rows=%d, want %d", len(lines), 1+tc.wantSamples)
			}
			wantPrecondition := map[string]any{"kind": "supported-body-enrollment-precondition", "status": tc.liveStatus, "live": tc.liveStatus == 200}
			if got, want := membershipEvidenceRow(t, lines[0]), membershipWantRow(t, wantPrecondition); !reflect.DeepEqual(got, want) {
				t.Fatalf("enrollment precondition evidence=%v, want %v", got, want)
			}
			if tc.wantSamples == 0 {
				t.Logf("precondition refused status=401 samples=0 evidence_before_fatal=%s", lines[0])
				return
			}
			wantBody := map[string]any{"kind": "supported-body", "index": 0, "class": "four_byte_reason_sweep", "runes": 0, "locations": 0, "request_sha256": testwait.Receive(t, "signed body digest", requestDigest), "status": tc.sampleStatus, "state": tc.state, "record_id": tc.recordID, "request_id": tc.requestID}
			if got, want := membershipEvidenceRow(t, lines[1]), membershipWantRow(t, wantBody); !reflect.DeepEqual(got, want) {
				t.Fatalf("supported-body evidence=%v, want %v", got, want)
			}
			t.Logf("sample=0 response recorded before fatal: status=%d state=%q record_id=%q request_id=%q; evidence contains only metadata and request_sha256", tc.sampleStatus, tc.state, tc.recordID, tc.requestID)
		})
	}
	for _, tc := range []struct {
		name   string
		status int
	}{
		{name: "supported_body_enrollment_renewal/ok", status: http.StatusOK},
		{name: "supported_body_enrollment_renewal/unauthorized", status: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const requestToken = "do-not-record-request-pod-token"
			const responseToken = "do-not-record-response-pod-token"
			path := filepath.Join(t.TempDir(), "evidence.jsonl")
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			key, err := proof.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			pod := podclient.Pod{Key: key, EnrollmentID: "00000000-0000-4000-8000-000000000001", RuntimeID: "membership-template"}
			var renewCalls, tokenCalls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proof") == "" {
					t.Error("synthetic renewal request has no signed enrollment proof")
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodPost || r.URL.Path != "/v1/enrollments/"+pod.EnrollmentID+"/renew" {
					t.Errorf("unexpected enrollment renewal route: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{}`)
					return
				}
				renewCalls.Add(1)
				var body struct {
					PodToken string `json:"pod_token"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.PodToken != requestToken {
					t.Errorf("renewal body pod_token mismatch: err=%v got=%q", err, body.PodToken)
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"pod_token": responseToken})
			}))
			defer server.Close()
			pods := podclient.Pods{Token: func(account, uid string) string {
				tokenCalls.Add(1)
				if account != approvalPodAccount || uid != pod.RuntimeID {
					t.Errorf("renewal token arguments = (%q, %q), want (%q, %q)", account, uid, approvalPodAccount, pod.RuntimeID)
				}
				return requestToken
			}}
			var rawEvidence []byte
			if tc.status == http.StatusOK {
				membershipRenewEnrollment(t, &membershipEvidence{file: file}, server.URL, pods, pod)
				rawEvidence, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				stopped := &membershipBodyFailure{TB: t, path: path}
				done := make(chan struct{})
				go func() {
					defer close(done)
					membershipRenewEnrollment(stopped, &membershipEvidence{file: file}, server.URL, pods, pod)
				}()
				testwait.Receive(t, "enrollment renewal refusal", done)
				if stopped.message == "" || stopped.readErr != nil {
					t.Fatalf("driver did not capture its pre-fatal renewal evidence: message=%q read_error=%v", stopped.message, stopped.readErr)
				}
				rawEvidence = stopped.evidence
			}
			if tokenCalls.Load() != 1 || renewCalls.Load() != 1 {
				t.Fatalf("token calls=%d renew calls=%d, want 1 and 1", tokenCalls.Load(), renewCalls.Load())
			}
			if bytes.Contains(rawEvidence, []byte(requestToken)) || bytes.Contains(rawEvidence, []byte(responseToken)) {
				t.Fatalf("renewal evidence leaked pod_token sentinel: %s", rawEvidence)
			}
			lines := bytes.Split(bytes.TrimSpace(rawEvidence), []byte("\n"))
			if len(lines) != 1 {
				t.Fatalf("renewal evidence rows=%d, want 1", len(lines))
			}
			wantRenewal := map[string]any{"kind": "supported-body-enrollment-renewal", "status": tc.status, "renewed": tc.status == http.StatusOK}
			if got, want := membershipEvidenceRow(t, lines[0]), membershipWantRow(t, wantRenewal); !reflect.DeepEqual(got, want) {
				t.Fatalf("enrollment renewal evidence=%v, want %v", got, want)
			}
			t.Logf("enrollment renewal status=%d evidence=%s", tc.status, lines[0])
		})
	}
	t.Run("mutation_anchors", func(t *testing.T) {
		module := membershipCheckoutModule(t)
		anchors, created := 0, 0
		for _, mutation := range membershipMutations() {
			for i, edit := range mutation.edits() {
				if edit.before == "" {
					// A file-creating edit: the candidate must not already hold the file.
					_, err := os.Lstat(filepath.Join(module, edit.path))
					t.Logf("%s anchor=%d creates=%s absent=%t", mutation.label, i+1, edit.path, errors.Is(err, fs.ErrNotExist))
					if !errors.Is(err, fs.ErrNotExist) {
						t.Fatalf("%s anchor=%d creates %s, which the candidate already holds", mutation.label, i+1, edit.path)
					}
					created++
					continue
				}
				raw, err := os.ReadFile(filepath.Join(module, edit.path))
				if err != nil {
					t.Fatal("read mutation source: ", err)
				}
				count := bytes.Count(raw, []byte(edit.before))
				t.Logf("%s anchor=%d count=%d", mutation.label, i+1, count)
				if count != 1 {
					t.Fatalf("%s anchor=%d count=%d, want 1", mutation.label, i+1, count)
				}
				anchors++
			}
		}
		t.Logf("mutation anchors checked=%d; every count==1; created files absent=%d", anchors, created)
	})
	dsn := storetest.URL(t)
	db := membershipConnect(t, dsn)
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	role := membershipRestrictedRole(t, db, dsn)
	membershipSQL(t, db, membershipGrantFile)
	t.Run("restricted_psql_tcp_and_42501", func(t *testing.T) {
		guard := `do $$ begin if current_user<> '` + role.name + `' or inet_client_addr() is null then raise exception 'wrong authenticated TCP actor'; end if; end $$;
`
		sql := guard + `insert into credential_requests(id,kind,approver,body,expires_at)values('smoke-allowed','launcher_credential','ada@example.com','{}',now()+interval '1 hour');`
		exit, code := membershipPSQL(t, role.dsn, sql)
		t.Logf("allowed current_user=%s tcp=true exit=%d sqlstate=%q", role.name, exit, code)
		if exit != 0 || code != "" {
			t.Fatal("restricted TCP actor or allowed source insert failed")
		}
		membershipSQL(t, db, "revoke update on pending_memberships from "+pgx.Identifier{role.name}.Sanitize())
		exit, code = membershipPSQL(t, role.dsn, `insert into credential_requests(id,kind,approver,body,expires_at)values('smoke-revoked','launcher_credential','ada@example.com','{}',now()+interval '1 hour');`)
		var committed bool
		if db.QueryRow(t.Context(), `select exists(select 1 from credential_requests where id='smoke-revoked')`).Scan(&committed) != nil {
			t.Fatal("read refused transaction outcome")
		}
		t.Logf("revoked UPDATE exit=%d sqlstate=%q source_committed=%t", exit, code, committed)
		if exit == 0 || exit == 2 || code != "42501" || committed {
			t.Fatal("revoked UPDATE did not produce exact insufficient_privilege")
		}
		membershipSQL(t, db, "grant update on pending_memberships to "+pgx.Identifier{role.name}.Sanitize())

		// The event-only sequence sandwich: the inventoried machine terminal event INSERT, unchanged and
		// leaving id to its serial default, on three separate launcher_credential records that have no
		// event yet. It runs first with the fixture's USAGE on the sequence, then with that USAGE
		// withheld, then with only USAGE granted back. No request UPDATE runs in it, so no refusal of
		// another statement can stand for the sequence's.
		quoted := pgx.Identifier{role.name}.Sanitize()
		presentID, withheldID, restoredID := "smoke-event-present", "smoke-event-withheld", "smoke-event-restored"
		prepare := guard
		for _, id := range []string{presentID, withheldID, restoredID} {
			prepare += `insert into credential_requests(id,kind,approver,body,expires_at)values('` + id + `','launcher_credential','ada@example.com','{}',now()+interval '1 hour');
`
		}
		if exit, code := membershipPSQL(t, role.dsn, prepare); exit != 0 || code != "" {
			t.Fatalf("UNKNOWN: the restricted login's event-target source inserts answered exit=%d sqlstate=%q", exit, code)
		}
		event := func(id string) string {
			return guard + `insert into credential_request_events(record_id,event,actor)values('` + id + `','expired','broker');`
		}
		// rights reads the login's effective privileges, which count PUBLIC's and every inherited grant:
		// USAGE, UPDATE and SELECT on the sequence, and whether it holds every other right the INSERT
		// and its maintenance use: USAGE on the schema, INSERT on the events, SELECT on the four sources
		// the derivation reads, and exactly the membership inventory. A failed read stops the test as
		// UNKNOWN.
		type sequenceRights struct{ Usage, Update, Select, Others bool }
		rights := func() sequenceRights {
			t.Helper()
			var r sequenceRights
			var source bool
			if db.QueryRow(t.Context(), `select has_sequence_privilege($1,$2,'USAGE'),has_sequence_privilege($1,$2,'UPDATE'),has_sequence_privilege($1,$2,'SELECT'),
 has_schema_privilege($1,current_schema(),'USAGE') and has_table_privilege($1,'credential_request_events','INSERT')
 and has_table_privilege($1,'credential_requests','SELECT') and has_table_privilege($1,'requests','SELECT')
 and has_table_privilege($1,'credential_request_events','SELECT') and has_table_privilege($1,'credential_request_dismissals','SELECT')`, role.name, role.eventSequence).Scan(&r.Usage, &r.Update, &r.Select, &source) != nil {
				t.Fatal("UNKNOWN: read the restricted login's effective event rights")
			}
			reading, err := membershipAnchorRights(t, db, role.name)
			r.Others = source && err == nil && reading.exact()
			return r
		}
		// read is one event target as the owner reads it: its launcher_credential source and request
		// counts, its events, the id of its expired broker event (0 for none), its anchor revision,
		// whether the anchor is computed and agrees with a fresh derivation that finds no request and
		// the given number of terminal events, and whether it has an active entry.
		type eventTarget struct {
			Sources, Requests, Events, EventID, Revision int64
			Derived, Entry                               bool
		}
		read := func(id string, terminal int64) eventTarget {
			t.Helper()
			var r eventTarget
			if db.QueryRow(t.Context(), `select (select count(*) from credential_requests where id=$1 and kind='launcher_credential'),
 (select count(*) from requests where record_id=$1),(select count(*) from credential_request_events where record_id=$1),
 coalesce((select max(id) from credential_request_events where record_id=$1 and event='expired' and actor='broker'),0),coalesce(a.revision,0),
 coalesce((select a.computed and (a.stored_pending,a.pending,a.expired,a.dismissed) is not distinct from (d.stored_pending,d.pending,d.expired,d.dismissed)
  and d.request_count=0 and d.terminal_event_count=$2 from pending_membership_derive(array[$1::text]) d),false),
 exists(select 1 from pending_membership_entries where record_id=$1)
 from (select 1) one left join pending_memberships a on a.record_id=$1`, id, terminal).Scan(&r.Sources, &r.Requests, &r.Events, &r.EventID, &r.Revision, &r.Derived, &r.Entry) != nil {
				t.Fatal("UNKNOWN: read an event target")
			}
			return r
		}
		prepared := func(r eventTarget) bool {
			return r.Sources == 1 && r.Requests == 0 && r.Events == 0 && r.EventID == 0 && r.Revision > 0 && r.Derived
		}
		// sequenceAt reads the largest committed event id and the sequence's last value.
		sequenceAt := func() (maxEvent, last int64) {
			t.Helper()
			if db.QueryRow(t.Context(), `select coalesce((select max(id) from credential_request_events),0),(select last_value from `+role.eventSequence+`)`).Scan(&maxEvent, &last) != nil {
				t.Fatal("UNKNOWN: read the event ids and the sequence's last value")
			}
			return maxEvent, last
		}
		// succeed sends the INSERT for id while the login holds exactly USAGE on the sequence. It must
		// commit one event whose id the default drew from the sequence: above every id committed before
		// it and at most the sequence's last value after it. The anchor must take a later revision and
		// agree with the derivation over that one terminal event, and the lists must agree. The
		// derivation, not this check, decides whether the active entry stays: an undismissed expired
		// machine login keeps one.
		succeed := func(leg, id string) {
			t.Helper()
			r, before := rights(), read(id, 0)
			if !r.Usage || r.Update || r.Select || !r.Others || !prepared(before) {
				t.Fatalf("UNKNOWN: %s leg: rights %+v or target %+v are not exactly sequence USAGE on a prepared record", leg, r, before)
			}
			maxBefore, _ := sequenceAt()
			exit, code := membershipPSQL(t, role.dsn, event(id))
			_, last := sequenceAt()
			after := read(id, 1)
			lists := membershipLists(t, db)
			t.Logf("event sequence %s leg=%s record=%s usage=%t update=%t select=%t other_rights=%t exit=%d sqlstate=%q default_event_id=%d prior_max_id=%d last_value=%d revision=%d->%d derived=%t active_entry=%t lists=%t",
				role.eventSequence, leg, id, r.Usage, r.Update, r.Select, r.Others, exit, code, after.EventID, maxBefore, last, before.Revision, after.Revision, after.Derived, after.Entry, lists)
			if exit != 0 || code != "" || after.Sources != 1 || after.Requests != 0 || after.Events != 1 || after.EventID <= maxBefore || after.EventID > last ||
				after.Revision <= before.Revision || !after.Derived || !lists {
				t.Fatalf("%s leg: the default-id event INSERT did not commit a new event with its membership effect", leg)
			}
		}
		succeed("present", presentID)
		// A revoke alone proves nothing while PUBLIC or another grant still allows nextval. The withheld
		// attempt runs only when the effective reading shows neither USAGE nor UPDATE on the sequence and
		// every other right held; otherwise it stops as UNKNOWN. A deferred grant restores the USAGE if
		// a failure stops this leg first.
		membershipSQL(t, db, "revoke usage on sequence "+role.eventSequence+" from "+quoted)
		regranted := false
		defer func() {
			if regranted {
				return
			}
			ctx, cancel := testdb.DropContext(t)
			defer cancel()
			if _, err := db.Exec(ctx, "grant usage on sequence "+role.eventSequence+" to "+quoted); err != nil {
				t.Errorf("restore the restricted login's event sequence USAGE (SQLSTATE=%s)", membershipSQLState(err))
			}
		}()
		withheld, before := rights(), read(withheldID, 0)
		if withheld.Usage || withheld.Update || !withheld.Others || !prepared(before) {
			t.Fatalf("UNKNOWN: withheld leg: rights %+v or target %+v are not sequence USAGE and UPDATE effectively absent, every other right held, on a prepared record", withheld, before)
		}
		snapshot := membershipActiveDeleteSnapshot(t, db, withheldID)
		exit, code = membershipPSQL(t, role.dsn, event(withheldID))
		membershipSQL(t, db, "grant usage on sequence "+role.eventSequence+" to "+quoted)
		regranted = true
		unchanged := snapshot != "" && snapshot == membershipActiveDeleteSnapshot(t, db, withheldID)
		after := read(withheldID, 0)
		t.Logf("event sequence %s leg=withheld record=%s usage=%t update=%t select=%t other_rights=%t exit=%d sqlstate=%q rows_unchanged=%t events=%d revision=%d->%d active_entry=%t",
			role.eventSequence, withheldID, withheld.Usage, withheld.Update, withheld.Select, withheld.Others, exit, code, unchanged, after.Events, before.Revision, after.Revision, after.Entry)
		if exit != 3 || code != "42501" || !unchanged || after != before {
			t.Fatal("withheld leg: the event INSERT without sequence USAGE did not end in a native 42501 with its record's rows unchanged")
		}
		succeed("restored", restoredID)
	})
	membershipSQL(t, db, `insert into credential_requests(id,kind,approver,body,created_at,expires_at)
select lpad(to_hex(i),64,'0'),'launcher_credential','ada@example.com','{}',now()-interval '1 day',
case when i<=103 then now()-interval '1 hour'else now()+interval '1 hour'end from generate_series(1,205)i;
create temporary table membership_smoke_anchors as table pending_memberships`)
	if !membershipLists(t, db) {
		t.Fatal("small source fixture disagrees before corruption")
	}
	t.Run("index_catalog", func(t *testing.T) {
		if !membershipRead(t, db).complete() || !membershipIndexValidity(t, db) {
			t.Fatal("ready smoke fixture does not have all 11 canonical indexes on their required relations")
		}
		t.Log("membershipIndexValidity accepted all 11 canonical indexes on the ready fixture")
		for _, fault := range []struct {
			name, index, relation, definition string
		}{
			{
				name:       "anchor_wrong_table",
				index:      "pending_memberships_expired_due",
				relation:   "pending_membership_entries",
				definition: "(approver, lower(expired)) include (created_at, record_id) where expired is not null and not lower_inf(expired)",
			},
			{
				name:       "active_wrong_table",
				index:      "pending_membership_entries_expired_due",
				relation:   "pending_memberships",
				definition: "(approver, lower(expired)) include (created_at, record_id) where expired is not null and not lower_inf(expired)",
			},
			{
				name:       "anchor_wrong_predicate",
				index:      "pending_memberships_uncomputed",
				relation:   "pending_memberships",
				definition: "(record_id) where computed",
			},
			{
				name:       "active_wrong_keys",
				index:      "pending_membership_entries_pending",
				relation:   "pending_membership_entries",
				definition: "(approver, created_at desc, record_id desc, pending_from) with (deduplicate_items = off) where pending is not null",
			},
			{
				name:       "active_wrong_include",
				index:      "pending_membership_entries_expired_due",
				relation:   "pending_membership_entries",
				definition: "(approver, lower(expired)) include (created_at) where expired is not null and not lower_inf(expired)",
			},
			{
				name:       "active_wrong_expression",
				index:      "pending_membership_entries_expired_due",
				relation:   "pending_membership_entries",
				definition: "(approver, upper(expired)) include (created_at, record_id) where expired is not null and not lower_inf(expired)",
			},
			{
				name:       "active_wrong_predicate",
				index:      "pending_membership_entries_expired_due",
				relation:   "pending_membership_entries",
				definition: "(approver, lower(expired)) include (created_at, record_id) where expired is not null and lower_inf(expired)",
			},
			{
				name:       "active_wrong_order",
				index:      "pending_membership_entries_expired_stored",
				relation:   "pending_membership_entries",
				definition: "(approver, created_at, record_id desc) where expired is not null and lower_inf(expired)",
			},
			{
				name:       "active_wrong_dedup",
				index:      "pending_membership_entries_stored_pending",
				relation:   "pending_membership_entries",
				definition: "(approver, created_at desc, record_id desc, stored_pending_from) where stored_pending is not null",
			},
			{
				name:       "active_wrong_opclass",
				index:      "pending_membership_entries_expired_stored",
				relation:   "pending_membership_entries",
				definition: "(approver pg_catalog.text_pattern_ops, created_at desc, record_id desc) where expired is not null and lower_inf(expired)",
			},
		} {
			t.Run(fault.name, func(t *testing.T) {
				var original, schema string
				err := db.QueryRow(t.Context(), `select pg_get_indexdef(i.indexrelid),n.nspname
 from pg_index i join pg_class t on t.oid=i.indrelid join pg_namespace n on n.oid=t.relnamespace
 where i.indexrelid=to_regclass($1)`, fault.index).Scan(&original, &schema)
				if err != nil || original == "" {
					t.Fatalf("read smoke index restore definition (SQLSTATE=%s)", membershipSQLState(err))
				}
				index := pgx.Identifier{schema, fault.index}.Sanitize()
				relation := pgx.Identifier{schema, fault.relation}.Sanitize()
				// Only standalone indexes are replaced. The original definition comes
				// from this database, and cleanup restores it even after a refusal.
				restore := "drop index if exists " + index + ";" + original
				restored := false
				t.Cleanup(func() {
					if restored {
						return
					}
					ctx, cancel := testdb.DropContext(t)
					defer cancel()
					if _, err := db.Exec(ctx, restore); err != nil {
						t.Errorf("restore smoke index %s (SQLSTATE=%s)", fault.index, membershipSQLState(err))
					}
				})
				membershipSQL(t, db, "drop index "+index+";create index "+pgx.Identifier{fault.index}.Sanitize()+" on "+relation+" "+fault.definition)
				var count int
				var validReady, changed bool
				err = db.QueryRow(t.Context(), `select count(*),coalesce(bool_and(i.indisvalid and i.indisready),false),
 coalesce(bool_or(names.name=$1 and i.indrelid=to_regclass($2) and pg_get_indexdef(i.indexrelid)<>$3),false)
 from unnest(array['pending_memberships_pkey','pending_memberships_stored_pending','pending_memberships_pending',
 'pending_memberships_expired_stored','pending_memberships_expired_due','pending_memberships_uncomputed',
 'pending_membership_entries_pkey','pending_membership_entries_stored_pending','pending_membership_entries_pending',
 'pending_membership_entries_expired_stored','pending_membership_entries_expired_due']) names(name)
 join pg_index i on i.indexrelid=to_regclass(names.name)`, fault.index, relation, original).Scan(&count, &validReady, &changed)
				if err != nil || count != 11 || !validReady || !changed {
					t.Fatalf("index fault was not installed with all 11 names valid/ready: count=%d valid_ready=%t changed_on_target=%t (SQLSTATE=%s)", count, validReady, changed, membershipSQLState(err))
				}
				if membershipIndexValidity(t, db) {
					t.Fatal("membershipIndexValidity accepted ", fault.name)
				}
				membershipSQL(t, db, restore)
				restored = true
				if !membershipIndexValidity(t, db) {
					t.Fatal("membershipIndexValidity rejected the restored canonical indexes")
				}
				t.Logf("membershipIndexValidity rejected %s with count=%d valid_ready=%t changed_on_target=%t; canonical indexes restored", fault.name, count, validReady, changed)
			})
		}
	})
	for _, fault := range []string{"missing_anchor", "extra_row", "wrong_order_key"} {
		t.Run("lists_"+fault, func(t *testing.T) {
			t.Cleanup(func() {
				ctx, cancel := testdb.DropContext(t)
				defer cancel()
				if _, err := db.Exec(ctx, `truncate pending_memberships,pending_membership_entries;insert into pending_memberships(record_id,approver,created_at,stored_pending,pending,expired,dismissed,computed,revision)select record_id,approver,created_at,stored_pending,pending,expired,dismissed,computed,revision from membership_smoke_anchors`); err != nil {
					t.Fatalf("restore smoke anchors (SQLSTATE=%s)", membershipSQLState(err))
				}
			})
			switch fault {
			case "missing_anchor":
				membershipSQL(t, db, `delete from pending_memberships where record_id=(select min(record_id)from pending_memberships)`)
			case "extra_row":
				membershipSQL(t, db, `insert into pending_memberships(record_id,approver,created_at,stored_pending,pending,computed)values('extra','ada@example.com',now(),tstzrange(null,null,'[)'),tstzrange(null,null,'[)'),true)`)
			case "wrong_order_key":
				membershipSQL(t, db, `update pending_memberships set created_at=created_at+interval '1 second'where record_id=(select min(record_id)from pending_memberships)`)
			}
			if membershipLists(t, db) {
				t.Fatal("membershipLists accepted ", fault)
			}
			t.Log("membershipLists rejected " + fault)
		})
	}
	for _, fault := range []string{"none", "missing_row", "extra_row", "wrong_page_order", "wrong_cursor"} {
		t.Run("pages_"+fault, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "page-evidence-")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			e := &membershipEvidence{file: file}
			oracle := func(_ context.Context, approver string, states requests.PendingStates) ([]requests.PendingSummary, error) {
				if approver != ada {
					t.Fatalf("oracle approver=%q, want %q", approver, ada)
				}
				var names []string
				if states.Pending {
					names = append(names, "pending")
				}
				if states.Expired {
					names = append(names, "expired")
				}
				keys := membershipExpectedPages(t, db, approver, names)
				rows := make([]requests.PendingSummary, len(keys))
				for i, key := range keys {
					rows[i] = requests.PendingSummary{RecordID: key.ID}
				}
				return rows, nil
			}
			fetch := func(q url.Values) (int, map[string]json.RawMessage) {
				if q.Get("limit") == "" {
					t.Fatal("membershipComparePages must not issue an unmarked HTTP oracle request")
				}
				keys := membershipExpectedPages(t, db, q.Get("approver"), q["state"])
				offset := 0
				if after := q.Get("after"); after != "" {
					var cursor struct {
						Key membershipListKey `json:"key"`
					}
					raw, err := base64.RawURLEncoding.DecodeString(after)
					if err != nil || json.Unmarshal(raw, &cursor) != nil {
						t.Fatal("decode smoke cursor")
					}
					offset = slices.IndexFunc(keys, func(key membershipListKey) bool { return key.ID == cursor.Key.ID }) + 1
				}
				end := min(offset+100, len(keys))
				page := make([]map[string]string, 0, end-offset)
				for _, key := range keys[offset:end] {
					page = append(page, map[string]string{"record_id": key.ID})
				}
				next := ""
				if end < len(keys) {
					raw, _ := json.Marshal(map[string]any{"v": 1, "approver": ada, "pending": slices.Contains(q["state"], "pending"), "expired": slices.Contains(q["state"], "expired"), "key": keys[end-1]})
					next = base64.RawURLEncoding.EncodeToString(raw)
				}
				if offset == 0 {
					switch fault {
					case "missing_row":
						page = page[1:]
					case "extra_row":
						page = append(page, map[string]string{"record_id": "extra"})
					case "wrong_page_order":
						slices.Reverse(page)
					case "wrong_cursor":
						next = "invalid-boundary"
					}
				}
				body, _ := json.Marshal(page)
				nextJSON, _ := json.Marshal(next)
				return 200, map[string]json.RawMessage{"pending": body, "next_after": nextJSON}
			}
			equal := membershipComparePages(t, e, db, oracle, fetch)
			if equal != (fault == "none") {
				t.Fatalf("membershipComparePages fault=%s equal=%t", fault, equal)
			}
			t.Logf("membershipComparePages fault=%s equal=%t", fault, equal)
		})
	}
	if elapsed := time.Since(started); elapsed >= 30*time.Second {
		t.Fatalf("small smoke exceeded 30s: %s", elapsed)
	}
}
