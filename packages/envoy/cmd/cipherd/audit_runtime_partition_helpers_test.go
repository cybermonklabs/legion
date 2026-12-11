//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const partitionAuditSecret = "AUDIT_RUNTIME_KEY"
const generationAuditApp = "AUDIT_RUNTIME_APP"
const partitionAuditReviewer = "system:serviceaccount:example:access-review"

// partitionProcessFixture reuses the existing issuer, memory store, GitHub stand and pod CLI
// identity conventions. Every executable is supplied by audit-check, never rebuilt here.
type partitionProcessFixture struct {
	in      auditInputs
	env     []string
	issuer  *oidctest.Issuer
	podKey  *oidctest.Key
	process *brokerProcess
	base    string
	front   *front
	revoked atomic.Int64
}

type auditStandStatus struct {
	http.ResponseWriter
	status int
}

func (w *auditStandStatus) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func newPartitionProcessFixture(t *testing.T, in auditInputs, dsn string, extra ...string) *partitionProcessFixture {
	t.Helper()
	issuer := oidctest.New(t)
	f := &partitionProcessFixture{in: in, issuer: issuer, podKey: issuer.PublishKey(t, "audit-pod")}
	f.front = newFront(t)
	f.base = f.front.URL
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41, "ada": 42}, DistinctTokens: true})
	service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		status := &auditStandStatus{ResponseWriter: w}
		answered := stand.Answer(status, r, seen)
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" && status.status == http.StatusNoContent {
			// The stand returns 204 only for a token it actually minted and now revoked.
			f.revoked.Add(1)
		}
		return answered
	})
	rows := []memory.Secret{
		policytest.Secret(partitionAuditSecret, personPodPerson, policy.TierAgent, "audit-runtime-fixture-value"),
		policytest.TypeSecret(generationAuditApp, personPodPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
	}
	content, err := json.Marshal(struct {
		Secrets []memory.Secret `json:"secrets"`
	}{rows})
	if err != nil {
		t.Fatal("encode synthetic audit secrets")
	}
	secrets := writeTempFile(t, "audit-secrets.json", content)
	profiles := profilesFile(t, policytest.ProfilesFile(policytest.AppProfile(generationAuditApp)))
	f.env = append([]string{
		"BROKER_DATABASE_URL=" + dsn, "BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=" + f.base,
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + secrets, "BROKER_PROFILES_FILE=" + profiles,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(), "BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_SERVICE_LOGINS=" + personPodAdaService + "=" + personPodAdaAccount,
		"BROKER_POD_OPERATORS=" + personPodPerson + "=" + personPodAdaAccount,
		"BROKER_API_ACCOUNTS=access-review=" + partitionAuditReviewer,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + service.URL(),
		"BROKER_AUDIT_EXPORT_BUCKET=",
	}, extra...)
	f.process = startBroker(t, brokerOptions{Binary: in.broker, Env: f.env})
	f.front.route(t, f.process)
	if len(recordsWith(f.process.Boot, policy.RefusedMessage, nil)) != 0 {
		t.Fatal("the runtime fixture's synthetic secrets were refused at boot")
	}
	return f
}

func (f *partitionProcessFixture) enroll(t *testing.T, name string) requesterSession {
	t.Helper()
	s := requesterSession{name: name, runtimeID: name, person: personPodPerson, keyDir: filepath.Join(t.TempDir(), "identity")}
	token := filepath.Join(t.TempDir(), "pod-token")
	writeWhole(t, token, mintPodToken(t, f.issuer, f.podKey, personPodAdaAccount, personPodAudience, name))
	run := f.cli(t, s, "enroll", "--pod", "--service", personPodAdaService, "--pod-token-file", token, "--out", s.keyDir)
	s.enrollmentID = strings.TrimSpace(run.stdout)
	if run.exit != 0 || s.enrollmentID == "" {
		t.Fatalf("the supplied agent-secrets failed to enroll the synthetic pod: exit %d", run.exit)
	}
	return s
}

// auditCLIRun deliberately reports only statuses, byte counts and safe success markers.
// A failure never prints stdout/stderr, because a broken control could return a credential.
type auditCLIRun struct {
	exit           int
	stdout, stderr string
}

func (f *partitionProcessFixture) command(t *testing.T, session requesterSession, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), f.in.agentSecrets, args...)
	cmd.Env = agentSecretsEnv(f.base, session.keyDir)
	return cmd
}

func partitionCLIRun(t *testing.T, cmd *exec.Cmd) auditCLIRun {
	t.Helper()
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if cmd.ProcessState == nil {
		t.Fatalf("start supplied audit CLI: %v", err)
	}
	return auditCLIRun{cmd.ProcessState.ExitCode(), out.String(), errs.String()}
}

func (f *partitionProcessFixture) cli(t *testing.T, session requesterSession, args ...string) auditCLIRun {
	t.Helper()
	return partitionCLIRun(t, f.command(t, session, args...))
}

func (f *partitionProcessFixture) request(t *testing.T, session requesterSession, name string) {
	t.Helper()
	run := f.cli(t, session, "request", name, "--reason", "audit runtime fixture")
	if run.exit != 0 || cliField(t, run.stdout, "state") != "granted" {
		t.Fatalf("the supplied CLI's fixture request was not granted: exit %d, stdout bytes %d, stderr bytes %d", run.exit, len(run.stdout), len(run.stderr))
	}
}

func (f *partitionProcessFixture) releaseCommand(t *testing.T, session requesterSession, name string) *exec.Cmd {
	t.Helper()
	return f.command(t, session, "--wait", "0s", "--reason", "audit runtime fixture", name, "--", "sh", "-c", `test -n "$`+name+`" && printf audit-command-ran`)
}

func auditFixtureExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("audit fixture SQL failed: %v", err)
	}
}

func auditGenerationState(t *testing.T, db *pgx.Conn) string {
	t.Helper()
	var state string
	if err := db.QueryRow(testwait.Context(t), `select jsonb_build_object(
		'registry', (select jsonb_agg(to_jsonb(r)) from audit_generation_registry r),
		'generations', (select jsonb_agg(to_jsonb(g) order by id) from audit_generations g),
		'cursors', (select jsonb_agg(to_jsonb(c) order by source_generation) from audit_export_cursor c))::text`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func auditWaitBehind(t *testing.T, db *pgx.Conn, holder uint32, like string) uint32 {
	t.Helper()
	return testwait.Until(t, "the real audit operation queues behind its fence", func() (uint32, bool) {
		var pid uint32
		if err := db.QueryRow(testwait.Context(t), `select coalesce((select pid from pg_stat_activity
			where datname=current_database() and $1=any(pg_blocking_pids(pid)) and query ilike $2 limit 1),0)`, int32(holder), like).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
}

func auditRotationCommand(t *testing.T, in auditInputs, dsn string, fresh string) *exec.Cmd {
	t.Helper()
	return migrationCommand(t, in.broker, dsn, auditGenerationCommand, auditGenerationRotateCommand, fresh)
}

func auditCount(t *testing.T, db *pgx.Conn, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(testwait.Context(t), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func partitionReviewer(t *testing.T, f *partitionProcessFixture) *ciphertest.Client {
	t.Helper()
	client := ciphertest.NewClient(t, f.base, f.process.Addr)
	client.UIToken = f.issuer.Mint(t, f.podKey, f.issuer.Claims(partitionAuditReviewer, personPodAudience))
	return client
}

func partitionMonth(at time.Time) time.Time {
	u := at.UTC()
	return time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func auditRuntimeProblems(e *auditEvidence, selected map[string]bool, caseName string, properties map[string][]string) {
	for property, problems := range properties {
		if selected[property] {
			e.judge(auditProperty(property), caseName, len(problems) == 0, "no catalog/data invariant violations", problems)
		}
	}
}

func partitionCLIObservation(run auditCLIRun) map[string]any {
	return map[string]any{"exit": run.exit, "stdout_bytes": len(run.stdout), "stderr_bytes": len(run.stderr)}
}

func partitionFixtureActor(caseName string, i int) string {
	return fmt.Sprintf("fixture:partition-%s-%d", caseName, i)
}
