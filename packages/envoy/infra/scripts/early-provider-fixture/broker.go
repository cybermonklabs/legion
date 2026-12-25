package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	readerAccount   = "example-reader@example-project.iam.gserviceaccount.com"
	unlistedAccount = "example-unlisted@example-project.iam.gserviceaccount.com"
	readerAudience  = "https://broker-readers.example"
)

type brokerProbe struct {
	Call   string `json:"call"`
	Status int    `json:"status"`
}

type brokerEvidence struct {
	PostgresVersion string        `json:"postgresVersion"`
	BrokerExit      *int          `json:"brokerExit,omitempty"`
	Probes          []brokerProbe `json:"probes"`
}

// issuerProcess adapts oidctest's test interface to this command. Fatalf panics, and the
// caller recovers it, so the deferred container removals still run.
type issuerProcess struct{ cleanups []func() }

type issuerFailure struct{ err error }

func (*issuerProcess) Helper() {}

func (*issuerProcess) Fatalf(format string, args ...any) {
	panic(issuerFailure{fmt.Errorf(format, args...)})
}

func (p *issuerProcess) Cleanup(fn func()) { p.cleanups = append(p.cleanups, fn) }

func (p *issuerProcess) close() {
	for i := len(p.cleanups) - 1; i >= 0; i-- {
		p.cleanups[i]()
	}
}

func withIssuer(fn func()) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			failure, ok := recovered.(issuerFailure)
			if !ok {
				panic(recovered)
			}
			err = failure.err
		}
	}()
	fn()
	return nil
}

func runBroker(ctx context.Context, image, postgresImage, work, out string, obs *observations) (brokerEvidence, error) {
	var evidence brokerEvidence
	name, err := randomHex(6)
	if err != nil {
		return evidence, err
	}
	postgres, broker := "early-provider-pg-"+name, "early-provider-broker-"+name
	defer func() { _, _ = docker(context.WithoutCancel(ctx), "rm", "-f", postgres, broker) }()

	if _, err := docker(ctx, "run", "-d", "--name", postgres, "--shm-size", "1g",
		"--mount", "type=tmpfs,destination=/var/lib/postgresql",
		"--env", "POSTGRES_HOST_AUTH_METHOD=trust", "--env", "POSTGRES_DB=broker",
		"-p", "127.0.0.1::5432", postgresImage); err != nil {
		return evidence, fmt.Errorf("start PostgreSQL: %w", err)
	}
	ready := func() bool {
		_, err := docker(ctx, "exec", postgres, "pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-d", "broker")
		return err == nil
	}
	if !poll(ctx, time.Minute, ready) {
		return evidence, errors.New("PostgreSQL did not accept TCP connections within a minute")
	}
	version, err := docker(ctx, "exec", postgres, "postgres", "--version")
	if err != nil {
		return evidence, err
	}
	evidence.PostgresVersion = strings.TrimSpace(version)
	address, err := docker(ctx, "port", postgres, "5432/tcp")
	if err != nil {
		return evidence, err
	}
	address, _, _ = strings.Cut(strings.TrimSpace(address), "\n")

	process := &issuerProcess{}
	defer process.close()
	var issuer *oidctest.Issuer
	var key *oidctest.Key
	if err := withIssuer(func() { issuer = oidctest.New(process); key = issuer.PublishKey(process, "release-check") }); err != nil {
		return evidence, err
	}

	port, err := freePort()
	if err != nil {
		return evidence, err
	}
	brokerURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	// The image runs as an unprivileged user, so the mounted store must be readable by others
	// whatever this process's umask.
	store := filepath.Join(work, "store")
	if err := os.Mkdir(store, 0o755); err != nil {
		return evidence, err
	}
	if err := errors.Join(os.Chmod(store, 0o755), os.WriteFile(filepath.Join(store, "secrets.json"), []byte(`{"secrets":[]}`), 0o644),
		os.Chmod(filepath.Join(store, "secrets.json"), 0o644)); err != nil {
		return evidence, err
	}
	brokerEnv := filepath.Join(work, "broker.env")
	settings := []string{
		"BROKER_DATABASE_URL=postgres://postgres@" + address + "/broker?sslmode=disable",
		"BROKER_LISTEN_ADDR=127.0.0.1:" + fmt.Sprint(port),
		"BROKER_PUBLIC_URL=" + brokerURL,
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=/fixture/secrets.json",
		"BROKER_SECRETS_PREFIX=example/agent-secrets/",
		"BROKER_SIGNIN=off",
		"BROKER_GOOGLE_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=" + readerAudience,
		"BROKER_NATS_HOLD_READERS=google:" + readerAccount,
		"BROKER_NATS_HOLD_READ=false",
		"KUBERNETES_SERVICE_HOST=",
	}
	if err := os.WriteFile(brokerEnv, []byte(strings.Join(settings, "\n")+"\n"), 0o600); err != nil {
		return evidence, err
	}
	// Host networking lets the container reach this run's loopback issuer and database.
	if _, err := docker(ctx, "run", "-d", "--name", broker, "--network", "host",
		"--entrypoint", "/usr/local/bin/envoy-broker", "-v", store+":/fixture:ro",
		"--env-file", brokerEnv, image); err != nil {
		return evidence, fmt.Errorf("start envoy-broker: %w", err)
	}
	defer func() {
		logs, _ := docker(context.WithoutCancel(ctx), "logs", broker)
		_ = os.WriteFile(filepath.Join(out, "broker.log"), []byte(logs), 0o600)
	}()

	client := &http.Client{Timeout: 10 * time.Second}
	var exited bool
	obs.BrokerStarted = poll(ctx, time.Minute, func() bool {
		if status, _, err := call(ctx, client, http.MethodGet, brokerURL+"/healthz", "", ""); err == nil && status == http.StatusOK {
			return true
		}
		state, err := docker(ctx, "inspect", "-f", "{{.State.Running}} {{.State.ExitCode}}", broker)
		running, code, _ := strings.Cut(strings.TrimSpace(state), " ")
		if err == nil && running == "false" {
			var exit int
			_, _ = fmt.Sscan(code, &exit)
			evidence.BrokerExit, exited = &exit, true
		}
		return exited
	}) && !exited
	if !obs.BrokerStarted {
		return evidence, nil
	}

	before, err := holdTables(ctx, postgres)
	if err != nil {
		return evidence, err
	}
	var reader, unlisted, otherAudience string
	if err := withIssuer(func() {
		reader = googleToken(process, issuer, key, readerAccount, readerAudience)
		unlisted = googleToken(process, issuer, key, unlistedAccount, readerAudience)
		otherAudience = googleToken(process, issuer, key, readerAccount, "https://elsewhere.example")
	}); err != nil {
		return evidence, err
	}
	status, body, err := call(ctx, client, http.MethodGet, brokerURL+"/v1/nats-hold", reader, "")
	if err != nil {
		return evidence, err
	}
	obs.BrokerGETStatus, obs.BrokerGETBody = status, json.RawMessage(strings.TrimSpace(string(body)))
	evidence.Probes = append(evidence.Probes, brokerProbe{Call: "GET /v1/nats-hold (reader)", Status: status})

	obs.RefusedStatuses = map[string]int{}
	for _, probe := range []struct{ name, method, path, token, body string }{
		{"HEAD /v1/nats-hold", http.MethodHead, "/v1/nats-hold", reader, ""},
		{"GET /v1/nats-hold/records", http.MethodGet, "/v1/nats-hold/records?hold_id=h&kind=done", reader, ""},
		{"GET /v1/nats-hold/cutover", http.MethodGet, "/v1/nats-hold/cutover", reader, ""},
		{"PUT /v1/nats-hold", http.MethodPut, "/v1/nats-hold", reader, "{}"},
		{"POST /v1/nats-hold/restore", http.MethodPost, "/v1/nats-hold/restore", reader, "{}"},
		{"PUT /v1/nats-hold/records", http.MethodPut, "/v1/nats-hold/records", reader, "{}"},
		{"DELETE /v1/nats-hold/records", http.MethodDelete, "/v1/nats-hold/records?hold_id=h&kind=cohort&key=k&gen=1&sig=s", reader, ""},
		{"PUT /v1/nats-hold/cutover", http.MethodPut, "/v1/nats-hold/cutover", reader, "{}"},
		{"GET /v1/pending", http.MethodGet, "/v1/pending?approver=example", reader, ""},
		{"POST /v1/requests", http.MethodPost, "/v1/requests", reader, "{}"},
		{"GET /v1/nats-hold (unlisted)", http.MethodGet, "/v1/nats-hold", unlisted, ""},
		{"GET /v1/nats-hold (wrong-audience)", http.MethodGet, "/v1/nats-hold", otherAudience, ""},
	} {
		status, _, err := call(ctx, client, probe.method, brokerURL+probe.path, probe.token, probe.body)
		if err != nil {
			return evidence, fmt.Errorf("%s: %w", probe.name, err)
		}
		obs.RefusedStatuses[probe.name] = status
		evidence.Probes = append(evidence.Probes, brokerProbe{Call: probe.name, Status: status})
	}
	obs.BrokerOIDCDiscovery, obs.BrokerOIDCJWKS = issuer.DiscoveryRequests(), issuer.JWKSFetches()
	after, err := holdTables(ctx, postgres)
	obs.BrokerTablesUnchanged = err == nil && before == after
	return evidence, err
}

func googleToken(t oidctest.TB, issuer *oidctest.Issuer, key *oidctest.Key, account, audience string) string {
	claims := issuer.Claims("1234567890", audience)
	claims["email"], claims["email_verified"] = account, true
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(50*time.Minute).Unix()
	return issuer.Mint(t, key, claims)
}

func call(ctx context.Context, client *http.Client, method, url, token, body string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, err
}

func holdTables(ctx context.Context, postgres string) (string, error) {
	var rows strings.Builder
	for _, table := range []string{"nats_hold", "nats_hold_log", "nats_hold_records", "nats_hold_record_deletes", "nats_cutover"} {
		text, err := docker(ctx, "exec", postgres, "psql", "-XAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "broker",
			"-c", "select t::text from "+table+" t order by 1")
		if err != nil {
			return "", fmt.Errorf("read %s: %w", table, err)
		}
		rows.WriteString(table + "\n" + text)
	}
	return rows.String(), nil
}

func docker(ctx context.Context, args ...string) (string, error) {
	stdout, stderr, _, err := execSplit(ctx, "", nil, "docker", args...)
	if err != nil {
		return string(stdout), fmt.Errorf("docker %s: %w: %s", args[0], err, stderr)
	}
	return string(stdout), nil
}

func poll(ctx context.Context, bound time.Duration, done func() bool) bool {
	deadline := time.Now().Add(bound)
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
	return true
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func randomHex(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
