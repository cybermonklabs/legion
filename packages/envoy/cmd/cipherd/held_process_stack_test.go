//go:build heldreadsprocess

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

type heldStack struct {
	root, inputs, work, databaseURL, base string
	ctx                                   context.Context
	exports                               map[string]string
	env                                   map[string]string
	stack                                 *cmdtest.Process
	writer, receiver                      *heldProcess
	writerDB, receiverDB                  *heldPGProxy
	db                                    *pgx.Conn
	notes                                 *heldNotificationCapture
	local                                 *awstest.Local
	writerStand, receiverStand            *awstest.ReadStand
	evidence                              *heldEvidence
	processes                             []*heldProcess
}

type heldProcess struct {
	*cmdtest.Process
	pid          int
	addr, public string
	client       *ciphertest.Client
	http         *http.Client
	proxy        *heldPGProxy
}

type heldProofSession struct {
	id          string
	key         *ecdsa.PrivateKey
	runtime     string
	launcherID  string
	launcherKey *ecdsa.PrivateKey
}

type heldAnswer struct {
	Status    int        `json:"status"`
	Complete  bool       `json:"complete"`
	At        time.Time  `json:"completed_at"`
	State     string     `json:"state,omitempty"`
	Code      string     `json:"code,omitempty"`
	RequestID string     `json:"request_id,omitempty"`
	RecordID  *string    `json:"record_id,omitempty"`
	GrantID   *string    `json:"grant_id,omitempty"`
	Approver  *string    `json:"approver,omitempty"`
	Lifetime  int        `json:"lifetime_seconds,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	Decision  *struct {
		By string    `json:"by"`
		At time.Time `json:"at"`
	} `json:"decision,omitempty"`
	Detail        *string `json:"detail,omitempty"`
	ApproveURL    string  `json:"approve_url,omitempty"`
	JudgeDeciding bool    `json:"judge_deciding,omitempty"`
}

func heldStartStack(t *testing.T, root, inputs string, evidence *heldEvidence) *heldStack {
	t.Helper()
	ctx := t.Context()
	s := &heldStack{root: root, inputs: inputs, ctx: ctx, work: t.TempDir(), local: awstest.NewLocal(), evidence: evidence}
	for _, name := range []string{"HUMAN", "SHARED", "BLOCKED"} {
		s.local.Put(awstest.Secret("HELD_"+name, "ada@example.com", policy.TierHuman, "synthetic-held-value"))
	}
	s.local.Put(awstest.Judged(awstest.Secret("HELD_JUDGED", "ada@example.com", policy.TierHuman, "synthetic-judged-value"), 600, "decide this synthetic request"))
	var err error
	s.writerStand, err = awstest.NewReadStand(s.local)
	if err != nil {
		t.Fatal("cannot start existing AWS SDK stand")
	}
	t.Cleanup(s.writerStand.Close)
	s.receiverStand, err = awstest.NewReadStand(s.local)
	if err != nil {
		t.Fatal("cannot start attributable receiver AWS SDK stand")
	}
	t.Cleanup(s.receiverStand.Close)
	s.writerDB = heldDatabaseProxy(t, ctx, os.Getenv("HELD_POSTGRES_URL"))
	cmd := exec.Command("bash", filepath.Join(root, "packages/envoy/scripts/dev-broker.sh"))
	cmd.Dir = filepath.Join(root, "packages/envoy")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(heldChildEnv(t), "TMPDIR="+s.work, "DEV_BROKER_POSTGRES_URL="+s.writerDB.url,
		"DEV_BROKER_BINARIES="+filepath.Join(inputs, "bin"), "DEV_BROKER_AWS_STAND_URL="+s.writerStand.URL(),
		"BROKER_SWEEP_SECONDS=60")
	s.stack = cmdtest.Start(t, "canonical held dev-broker stack", cmd)
	// Registered before peers: their cleanup closes every shared-DB connection first.
	t.Cleanup(func() {
		if !heldStop(t, s.stack, true) {
			evidence.cleanupFailed = true
		}
		text := s.stack.Output.String()
		if !strings.Contains(text, "dev-broker: dropped this instance's database ") || strings.Contains(text, "dev-broker: could not drop") {
			evidence.cleanupFailed = true
			t.Error("UNKNOWN: canonical stack did not confirm its owned database was dropped")
		}
		for _, process := range s.processes {
			proxy := process.proxy
			proxy.mu.Lock()
			unavailable := proxy.bad
			proxy.mu.Unlock()
			if unavailable {
				evidence.cleanupFailed = true
				t.Error("UNKNOWN: database observer could not reach its owned upstream")
			}
		}
	})
	startCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	heldAwait(t, startCtx, "canonical development stack readiness", func() bool {
		select {
		case <-s.stack.Exited:
			t.Fatal("UNKNOWN: canonical stack exited before readiness; child output is deliberately not captured")
		default:
		}
		return strings.Contains(s.stack.Output.String(), "dev-broker: ready.\n")
	})
	s.exports = map[string]string{}
	for line := range strings.Lines(s.stack.Output.String()) {
		if entry, ok := strings.CutPrefix(strings.TrimSpace(line), "export "); ok {
			if key, value, ok := strings.Cut(entry, "="); ok {
				s.exports[key] = value
			}
		}
	}
	for _, key := range []string{"DEV_BROKER_DIR", "DEV_BROKER_PID", "AGENT_SECRETS_URL", "DEV_BROKER_SERVICE", "DEV_BROKER_POD_UID"} {
		if s.exports[key] == "" {
			t.Fatal("canonical stack is missing export " + key)
		}
	}
	pid, err := strconv.Atoi(s.exports["DEV_BROKER_PID"])
	if err != nil {
		t.Fatal("canonical broker pid is invalid")
	}
	s.env = heldProcessEnvironment(t, pid)
	if s.env["BROKER_PROJECT_ACCESS_URL"] != "" {
		t.Fatal("main held matrix requires BROKER_PROJECT_ACCESS_URL unset")
	}
	s.base = s.env["BROKER_PUBLIC_URL"]
	proxied, err := url.Parse(s.env["BROKER_DATABASE_URL"])
	upstream, upstreamErr := url.Parse(os.Getenv("HELD_POSTGRES_URL"))
	if err != nil || upstreamErr != nil {
		t.Fatal("cannot identify owned database")
	}
	proxied.Host = upstream.Host
	s.databaseURL = proxied.String()
	s.db, err = pgx.Connect(ctx, s.databaseURL)
	if err != nil {
		t.Fatal("cannot connect to this stack's owned whole database")
	}
	t.Cleanup(func() { _ = s.db.Close(context.Background()) })
	s.notes = heldCaptureNotifications(t, ctx, s.databaseURL)
	// Use the canonical complete-JSON log reader, not a second readiness protocol.
	read := exec.CommandContext(startCtx, "bash", "-c", `. "$1/lib/check-stack.sh"; log_records 'broker listening' "$2/broker.log"`,
		"held-listening", filepath.Join(root, "packages/envoy/scripts"), s.exports["DEV_BROKER_DIR"])
	read.Env = heldChildEnv(t)
	raw, err := read.Output()
	var records []struct {
		Addr string `json:"addr"`
	}
	if err != nil || json.Unmarshal(raw, &records) != nil || len(records) != 1 || records[0].Addr == "" {
		t.Fatal("canonical log reader did not identify the writer's listener")
	}
	if !heldCheckProcess(t, pid, filepath.Join(s.exports["DEV_BROKER_DIR"], "bin/broker"), filepath.Join(inputs, "bin/broker")) {
		t.Fatal("actual cipherd process is not the supplied executable")
	}
	s.writer = heldProcessClient(t, s.stack, s.base, records[0].Addr, s.writerDB)
	s.writer.pid = pid
	s.processes = append(s.processes, s.writer)
	s.receiverDB = heldDatabaseProxy(t, ctx, s.databaseURL)
	s.receiver = s.peer(t, "receiver", s.receiverDB, map[string]string{
		"AWS_ENDPOINT_URL": s.receiverStand.URL(), "AWS_ENDPOINT_URL_SECRETS_MANAGER": s.receiverStand.URL(),
		"AWS_ENDPOINT_URL_KMS": s.receiverStand.URL(), "AWS_ENDPOINT_URL_STS": s.receiverStand.URL(),
	})
	heldAwait(t, startCtx, "both real shared listeners", func() bool { return len(s.writerDB.listeners()) == 1 && len(s.receiverDB.listeners()) == 1 })
	s.writerDB.awaitSweep(t, startCtx)
	t.Cleanup(func() {
		// Only the value-free stand event API is retained. The temporary directory,
		// /proc values, raw logs, response bodies and authentication files are not.
		name := strings.ReplaceAll(t.Name(), "/", "-")
		heldWriteJSON(t, filepath.Join(os.Getenv("HELD_CAPTURE"), name+"-provider.json"), map[string]any{
			"writer": s.writerStand.Events(), "receiver": s.receiverStand.Events()})
	})
	return s
}

func heldProcessEnvironment(t *testing.T, pid int) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatal("cannot read owned broker environment identity")
	}
	values := map[string]string{}
	for _, entry := range strings.Split(string(raw), "\x00") {
		if name, value, ok := strings.Cut(entry, "="); ok {
			values[name] = value
		}
	}
	return values
}

func heldCheckProcess(t *testing.T, pid int, command, supplied string) bool {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || string(raw) != command+"\x00" {
		return false
	}
	// Open the proc image itself: reopening its readlink target could hash a
	// replacement on disk rather than the executable this process is running.
	return heldDigest(t, fmt.Sprintf("/proc/%d/exe", pid)) == heldDigest(t, supplied)
}

func TestHeldProcessIdentityRejectsMismatchedLiveImage(t *testing.T) {
	t.Parallel()
	supplied, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	image := filepath.Join(work, "live-image")
	copyImage := exec.CommandContext(t.Context(), "cp", shell, image)
	if output, err := copyImage.CombinedOutput(); err != nil {
		t.Fatalf("copy live shell image: %v\n%s", err, output)
	}
	// Only Bash runs. The test executable is a trusted byte source, never a
	// subprocess; argv[0] deliberately names it while Bash waits on owned stdin.
	cmd := exec.Command(image)
	cmd.Args[0] = supplied
	cmd.Dir, cmd.Env = work, []string{}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	process := cmdtest.Start(t, "held identity live-image control", cmd)
	pid := cmd.Process.Pid
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || string(raw) != supplied+"\x00" {
		t.Fatal("live-image control did not retain the exact trusted argv")
	}
	if heldCheckProcess(t, pid, supplied, supplied) {
		t.Fatal("accepted a different live image whose argv names the trusted executable")
	}
	if !heldCheckProcess(t, pid, supplied, shell) {
		t.Fatal("rejected the actual live image with the exact expected argv")
	}
	if heldCheckProcess(t, pid, shell, shell) {
		t.Fatal("accepted matching image bytes without the exact expected argv")
	}
	// Replace the running image's pathname with the trusted executable. The
	// process still runs the original Bash inode, even after it is unlinked.
	replacement := filepath.Join(work, "replacement")
	if err := os.Symlink(supplied, replacement); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, image); err != nil {
		t.Fatal(err)
	}
	if heldDigest(t, image) != heldDigest(t, supplied) {
		t.Fatal("replacement pathname does not contain the trusted executable bytes")
	}
	if !heldCheckProcess(t, pid, supplied, shell) {
		t.Fatal("reopening a replaced pathname lost the original live image")
	}
	if heldCheckProcess(t, pid, supplied, supplied) {
		t.Fatal("accepted replacement pathname bytes instead of the live image")
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	process.WaitExit(t, "closing its owned stdin")
	if !cmd.ProcessState.Success() {
		t.Fatal("live-image control did not exit successfully")
	}
}

// An observer belongs to one process, including after that process stops. Reusing
// its completed sweep or surviving LISTEN socket cannot establish another boot.
func (s *heldStack) peerDatabase(t *testing.T, proxy *heldPGProxy) *heldPGProxy {
	t.Helper()
	for _, process := range s.processes {
		if process.proxy == proxy {
			return heldDatabaseProxy(t, s.ctx, s.databaseURL)
		}
	}
	return proxy
}

func (s *heldStack) peer(t *testing.T, name string, proxy *heldPGProxy, overrides map[string]string) *heldProcess {
	t.Helper()
	proxy = s.peerDatabase(t, proxy)
	parsed, err := url.Parse(proxy.url)
	if err != nil {
		t.Fatal("invalid private database observer address")
	}
	original, err := url.Parse(s.env["BROKER_DATABASE_URL"])
	if err != nil {
		t.Fatal("invalid canonical database identity")
	}
	original.Host = parsed.Host
	values := map[string]string{"BROKER_DATABASE_URL": original.String(), "BROKER_LISTEN_ADDR": "127.0.0.1:0",
		"BROKER_METRICS_LISTEN_ADDR": "127.0.0.1:0", "BROKER_AIRLOCK_LISTEN_ADDR": "127.0.0.1:0"}
	for key, value := range overrides {
		values[key] = value
	}
	var entries []string
	for key, value := range values {
		entries = append(entries, key+"="+value)
	}
	path := filepath.Join(t.TempDir(), "overrides")
	if err := os.WriteFile(path, []byte(strings.Join(entries, "\x00")+"\x00"), 0o600); err != nil {
		t.Fatal("cannot write private extra-broker settings")
	}
	// start_extra_broker waits for an airlock proxy port, absent in AWS mode. Reuse
	// its exact broker_env_of/with_broker_env boundary and wait for the API bind instead.
	cmd := exec.Command("bash", "-c", `. "$HELD_EXEC_ENV"; broker_env_of "$HELD_TEMPLATE_PID"; mapfile -d '' -t extra < "$HELD_OVERRIDES"; BROKER_ENV+=("${extra[@]}"); with_broker_env "$HELD_BINARY"`)
	cmd.Dir = filepath.Join(s.root, "packages/envoy")
	cmd.Env = append(heldChildEnv(t), "HELD_EXEC_ENV="+filepath.Join(s.root, "packages/envoy/scripts/lib/exec-env.sh"),
		"HELD_TEMPLATE_PID="+s.exports["DEV_BROKER_PID"], "HELD_OVERRIDES="+path, "HELD_BINARY="+filepath.Join(s.inputs, "bin/broker"))
	process := cmdtest.Start(t, "canonical held "+name+" broker", cmd)
	t.Cleanup(func() {
		if !heldStop(t, process, false) {
			s.evidence.cleanupFailed = true
		}
	})
	ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
	defer cancel()
	var addr string
	heldAwait(t, ctx, name+" real API bind", func() bool {
		select {
		case <-process.Exited:
			t.Fatal("UNKNOWN: extra broker exited before its API bind")
		default:
		}
		var ok bool
		addr, _, ok = listeningIn(process.Output.String())
		return ok
	})
	if !heldCheckProcess(t, process.Cmd.Process.Pid, filepath.Join(s.inputs, "bin/broker"), filepath.Join(s.inputs, "bin/broker")) {
		t.Fatal("actual cipherd process is not the supplied executable")
	}
	peer := heldProcessClient(t, process, valuesOr(s.env, values, "BROKER_PUBLIC_URL"), addr, proxy)
	peer.pid = process.Cmd.Process.Pid
	s.processes = append(s.processes, peer)
	proxy.mu.Lock()
	staged := proxy.sweepGate != nil
	proxy.mu.Unlock()
	proxy.awaitReady(t, ctx, staged)
	return peer
}

func valuesOr(original, overrides map[string]string, key string) string {
	if value, ok := overrides[key]; ok {
		return value
	}
	return original[key]
}

func heldProcessClient(t *testing.T, process *cmdtest.Process, public, addr string, proxy *heldPGProxy) *heldProcess {
	t.Helper()
	client := ciphertest.NewClient(t, public, addr)
	base, err := url.Parse(public)
	if err != nil {
		t.Fatal("invalid canonical public URL")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
		if target == base.Host {
			target = addr
		}
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return &heldProcess{Process: process, addr: addr, public: public, client: client,
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, proxy: proxy}
}

func heldStop(t *testing.T, process *cmdtest.Process, group bool) bool {
	t.Helper()
	select {
	case <-process.Exited:
		if process.Cmd.ProcessState == nil || !process.Cmd.ProcessState.Success() {
			t.Error("UNKNOWN: owned process exited unexpectedly before teardown")
			return false
		}
		return true
	default:
	}
	if group {
		_ = syscall.Kill(-process.Cmd.Process.Pid, syscall.SIGTERM)
	} else {
		_ = process.Cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-process.Exited:
	case <-time.After(stopGrace):
		if group {
			_ = syscall.Kill(-process.Cmd.Process.Pid, syscall.SIGKILL)
		} else {
			_ = process.Cmd.Process.Kill()
		}
		<-process.Exited
		t.Error("UNKNOWN: owned process needed an infrastructure kill")
		return false
	}
	if !process.Cmd.ProcessState.Success() {
		status, ok := process.Cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !group || !ok || !(status.Signaled() && status.Signal() == syscall.SIGTERM || status.ExitStatus() == 128+int(syscall.SIGTERM)) {
			t.Error("UNKNOWN: owned process had an unexpected teardown exit")
			return false
		}
	}
	return true
}

func (s *heldStack) session(t *testing.T, process *heldProcess, runtime, session, claim string) heldProofSession {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	signed, err := record.Sign(key, process.public, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "held-proof-" + uuid.NewString(), Service: s.exports["DEV_BROKER_SERVICE"]},
	}, "", "", nil, time.Now())
	if err != nil {
		t.Fatal("cannot sign canonical launcher request")
	}
	token, err := os.ReadFile(filepath.Join(s.exports["DEV_BROKER_DIR"], "registrar-token"))
	if err != nil {
		t.Fatal("missing canonical issuer's registrar token")
	}
	status, raw := process.client.Req(t, http.MethodPost, "/v1/launcher-credentials/token", nil,
		map[string]any{"token": strings.TrimSpace(string(token)), "request": signed})
	var reply struct {
		ID string `json:"credential_id"`
	}
	if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.ID == "" {
		t.Fatal("canonical service login did not return a credential identity")
	}
	return s.enroll(t, process, heldProofSession{launcherID: reply.ID, launcherKey: key}, runtime, session, claim)
}

// A person's launcher must carry its actual approved issuance chain. Clearing a
// token login's subject cannot turn it into one: AuthenticateLauncher refuses a
// subject-less credential without a genuine approved credential-request record.
func (s *heldStack) personLauncher(t *testing.T, process *heldProcess) heldProofSession {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal("cannot thumbprint person-launcher key")
	}
	signed, err := record.Sign(key, process.public, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "held-person-" + uuid.NewString()},
	}, "", "ada@example.com", nil, time.Now())
	if err != nil {
		t.Fatal("cannot sign person-launcher request")
	}
	// The same signed device authorization, code lookup and listed-account approval
	// as the canonical machine-login tests, without retaining codes or reply bodies.
	form := url.Values{"client_id": {oauthwire.ClientID}, "scope": {oauthwire.Scope},
		"dpop_jkt": {thumbprint}, "request": {signed}}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		process.public+"/v1/oauth/device_authorization", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal("cannot construct person-launcher device authorization")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := process.http.Do(request)
	if err != nil {
		t.Fatal("person-launcher device authorization transport did not finish")
	}
	raw, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	var login struct {
		Code string `json:"user_code"`
	}
	if err != nil || response.StatusCode != http.StatusOK || json.Unmarshal(raw, &login) != nil || login.Code == "" {
		t.Fatal("person-launcher device authorization did not return a code")
	}
	token, err := os.ReadFile(filepath.Join(s.exports["DEV_BROKER_DIR"], "account-token"))
	if err != nil {
		t.Fatal("missing canonical API account token for person-launcher approval")
	}
	headers := map[string]string{"Authorization": "Bearer " + strings.TrimSpace(string(token))}
	status, raw := process.client.Req(t, http.MethodPost, "/v1/machine-logins/lookup", headers, map[string]string{"code": login.Code})
	var looked struct {
		RecordID string `json:"record_id"`
		State    string `json:"state"`
	}
	if status != http.StatusOK || json.Unmarshal(raw, &looked) != nil || looked.RecordID == "" || looked.State != "pending" {
		t.Fatal("person-launcher code lookup did not return its pending record")
	}
	status, raw = process.client.Req(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve", headers,
		map[string]string{"approver": "ada@example.com", "code": login.Code})
	var approved struct {
		ID    string `json:"credential_id"`
		State string `json:"state"`
	}
	if status != http.StatusOK || json.Unmarshal(raw, &approved) != nil || approved.ID == "" || approved.State != "approved" {
		t.Fatal("person-launcher approval did not return its genuine credential")
	}
	return heldProofSession{launcherID: approved.ID, launcherKey: key}
}

func (s *heldStack) enroll(t *testing.T, process *heldProcess, by heldProofSession, runtime, session, claim string) heldProofSession {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal("cannot thumbprint session signing key")
	}
	token, err := os.ReadFile(filepath.Join(s.exports["DEV_BROKER_DIR"], "pod-token"))
	if err != nil {
		t.Fatal("missing canonical issuer's pod token")
	}
	// A pod's actual token fixes its UID. Independent slots let this one synthetic
	// pod carry isolated enrollments, as the production enrollment API permits.
	body := map[string]any{"kind": "pod", "runtime_id": s.exports["DEV_BROKER_POD_UID"], "slot": runtime,
		"thumbprint": thumbprint, "pod_token": strings.TrimSpace(string(token))}
	if session != "" {
		body["session_id"] = session
	}
	if claim != "" {
		body["claim"] = claim
	}
	status, raw := process.client.Launcher(t, by.launcherKey, by.launcherID, http.MethodPost, "/v1/enrollments", body)
	var reply struct {
		ID string `json:"enrollment_id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &reply) != nil || reply.ID == "" {
		t.Fatal("canonical authenticated pod enrollment did not return an identity")
	}
	return heldProofSession{id: reply.ID, key: key, runtime: runtime, launcherID: by.launcherID, launcherKey: by.launcherKey}
}

func heldSignedCall(t *testing.T, process *heldProcess, session heldProofSession, method, path string, body any, launcher bool) func() heldAnswer {
	t.Helper()
	var signed string
	var err error
	if launcher {
		signed, err = proof.SignLauncher(session.launcherKey, session.launcherID, method, process.public+path, time.Now())
	} else {
		signed, err = proof.Sign(session.key, session.id, method, process.public+path, time.Now())
	}
	if err != nil {
		t.Fatal("cannot sign canonical query-free proof")
	}
	return heldCall(t, process, method, path, map[string]string{"Proof": signed}, body)
}

func heldCall(t *testing.T, process *heldProcess, method, path string, headers map[string]string, body any) func() heldAnswer {
	t.Helper()
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatal("cannot encode synthetic API input")
		}
	}
	ctx := t.Context()
	return func() heldAnswer {
		request, err := http.NewRequestWithContext(ctx, method, process.public+path, bytes.NewReader(raw))
		if err != nil {
			return heldAnswer{}
		}
		request.Header.Set("Content-Type", "application/json")
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		return heldSend(process.http, request)
	}
}

func heldSend(client *http.Client, request *http.Request) heldAnswer {
	response, err := client.Do(request)
	if err != nil {
		return heldAnswer{At: time.Now()}
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	completed := time.Now() // H: complete body, before decoding or evidence I/O.
	answer := heldAnswer{}
	complete := err == nil && (response.StatusCode == http.StatusNoContent && len(raw) == 0 || json.Unmarshal(raw, &answer) == nil)
	// Response JSON cannot replace observer-owned metadata or strip H's
	// monotonic reading. Never UTC/serialize H before classifying it.
	answer.Status, answer.Complete, answer.At = response.StatusCode, complete, completed
	return answer
}

func heldStartRead(t *testing.T, process *heldProcess, session heldProofSession, id string, wait int) (<-chan heldAnswer, context.CancelFunc) {
	t.Helper()
	path := "/v1/requests/" + id
	signed, err := proof.Sign(session.key, session.id, http.MethodGet, process.public+path, time.Now())
	if err != nil {
		t.Fatal("cannot sign query-free held status path")
	}
	ctx, cancel := context.WithCancel(t.Context())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, process.public+path+"?wait="+strconv.Itoa(wait), nil)
	if err != nil {
		t.Fatal("cannot construct process-pinned held GET")
	}
	request.Header.Set("Proof", signed)
	answers := make(chan heldAnswer, 1)
	go func() { answers <- heldSend(process.http, request) }()
	t.Cleanup(cancel)
	return answers, cancel
}

func (s *heldStack) ask(t *testing.T, process *heldProcess, session heldProofSession, names ...string) heldAnswer {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, name := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}
	}
	signed, err := record.Sign(session.key, process.public, details, "synthetic held-process proof", "", new(60), time.Now())
	if err != nil {
		t.Fatal("cannot sign canonical secret request")
	}
	answer := heldSignedCall(t, process, session, http.MethodPost, "/v1/requests", map[string]any{"request": signed}, false)()
	if !answer.Complete || answer.Status != http.StatusOK || answer.State == "pending" && (answer.RequestID == "" || answer.RecordID == nil) {
		t.Fatal("real broker did not complete the synthetic signed request")
	}
	return answer
}

// Sign in through the issuer process that dev-broker already started. The form parser
// is ciphertest's; the small transport wrapper never logs callback URLs, cookies or HTML.
func heldPageDecision(t *testing.T, process *heldProcess, recordID string, approve bool) func() heldAnswer {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal("cannot create isolated browser jar")
	}
	client := *process.http
	client.Jar = heldSecureJar{jar}
	request := func(method, target string, form url.Values) *http.Request {
		if !strings.HasPrefix(target, "http") {
			target = process.public + target
		}
		req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal("cannot construct isolated browser request")
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if method == http.MethodPost {
			req.Header.Set("Origin", process.public)
		}
		return req
	}
	get := func(target string) (int, string, []byte) {
		response, err := client.Do(request(http.MethodGet, target, nil))
		if err != nil {
			t.Fatal("isolated OIDC browser transport failed")
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal("isolated OIDC browser response did not finish")
		}
		return response.StatusCode, response.Header.Get("Location"), raw
	}
	status, location, _ := get("/approve/" + recordID)
	if status != http.StatusFound || location == "" {
		t.Fatal("approval page did not start canonical OIDC sign-in")
	}
	status, location, _ = get(location)
	if status != http.StatusFound || location == "" {
		t.Fatal("canonical local issuer did not return its code callback")
	}
	status, _, _ = get(location)
	if status != http.StatusSeeOther {
		t.Fatal("broker did not complete canonical OIDC sign-in")
	}
	status, _, page := get("/approve/" + recordID)
	if status != http.StatusOK {
		t.Fatal("authenticated broker page did not finish")
	}
	form := ciphertest.DecisionForm(t, string(page), recordID)
	if form == nil {
		t.Fatal("authenticated broker page offered no decision")
	}
	word := "deny"
	if approve {
		word = "approve"
	}
	req := request(http.MethodPost, "/approve", ciphertest.Decision(form, word))
	return func() heldAnswer {
		response, err := client.Do(req)
		if err != nil {
			return heldAnswer{}
		}
		defer response.Body.Close()
		_, err = io.Copy(io.Discard, response.Body)
		return heldAnswer{Status: response.StatusCode, Complete: err == nil, At: time.Now()}
	}
}

type heldSecureJar struct{ *cookiejar.Jar }

func (j heldSecureJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	copy := *u
	copy.Scheme = "https"
	j.Jar.SetCookies(&copy, cookies)
}

func (j heldSecureJar) Cookies(u *url.URL) []*http.Cookie {
	copy := *u
	copy.Scheme = "https"
	return j.Jar.Cookies(&copy)
}

type heldModelGate struct {
	entered, release  chan struct{}
	once, enteredOnce sync.Once
}

func (s *heldStack) judge(t *testing.T, text string) (*heldProcess, *heldModelGate) {
	t.Helper()
	model, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal("cannot start canonical model provider")
	}
	t.Cleanup(model.Close)
	gate := &heldModelGate{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { gate.once.Do(func() { close(gate.release) }) })
	stand := proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{Text: text}})
	model.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		gate.enteredOnce.Do(func() { close(gate.entered) })
		select {
		case <-gate.release:
		case <-r.Context().Done():
			return true
		}
		return stand.Answer(w, r, seen)
	})
	dispatch, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal("cannot start canonical judge-data provider")
	}
	t.Cleanup(dispatch.Close)
	dispatch.AnswerWith(proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{}).Answer)
	metadata, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal("cannot start canonical metadata provider")
	}
	t.Cleanup(metadata.Close)
	metadata.AnswerWith(proxyrulestest.NewMetadataStand(proxyrulestest.MetadataOptions{}).Answer)
	token := filepath.Join(t.TempDir(), "judge-provider-token")
	if err := os.WriteFile(token, []byte("synthetic-judge-provider-token"), 0o600); err != nil {
		t.Fatal("cannot write isolated judge-provider input")
	}
	peer := s.peer(t, "judge", s.writerDB, map[string]string{"BROKER_JUDGE_MODEL_URL": model.URL(),
		"BROKER_JUDGE_MODEL": "synthetic-held-model", "BROKER_JUDGE_MODEL_AUDIENCE": "https://model.example",
		"BROKER_JUDGE_DISPATCH_URL": dispatch.URL(), "BROKER_JUDGE_DISPATCH_TOKEN_FILE": token,
		"GCE_METADATA_HOST": strings.TrimPrefix(metadata.URL(), "http://")})
	return peer, gate
}
