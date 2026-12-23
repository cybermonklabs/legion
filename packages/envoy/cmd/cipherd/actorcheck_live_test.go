//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestActorcheckAgainstCipher(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s must name a PostgreSQL test server with a CREATEDB login; this acceptance test cannot run without Cipher's store", storetest.DatabaseURLEnv)
	}
	const (
		session    = "actorcheck-pilot-session"
		uid        = "actorcheck-pilot-uid"
		owner      = "theorem-session"
		account    = "test-pilot@example-project.iam.gserviceaccount.com"
		subject    = "123456789012345678901"
		generation = 7
		origin     = "https://actors.gateway.staging.example"
		target     = origin + "/v1/messages"
		unlisted   = "https://actors.unlisted.example/v1/messages"
		issuer     = "cipher-actor:staging"
		bindings   = "/v1/oauth/exchange/actor-bindings"
	)

	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	googleKey := google.PublishKey(t, "google-key")
	env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds),
		"BROKER_GOOGLE_OIDC_ISSUER="+google.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE="+machineAudience,
		"BROKER_ACTOR_PILOT="+strings.Join([]string{account, subject, uid, registrarAccount, owner, project, person, session, machineAudience}, "="),
	)
	broker := startBroker(t, brokerOptions{Env: env})
	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	registrar := accountToken(t, cluster, clusterKey, registrarAccount)
	binding := map[string]any{"session": session, "actor_uid": uid, "binding_generation": generation}
	registration := map[string]any{"session": session, "actor_uid": uid, "binding_generation": generation, "thumbprint": thumbprint}
	status, registered := live.postJSON(t, bindings, registration, registrar)
	if status != http.StatusOK || registered["binding_id"] == nil || registered["binding_id"] == "" {
		t.Fatalf("Cipher actor registration = HTTP %d, code %v; want 200 with a binding_id", status, registered["code"])
	}

	listener := accountToken(t, cluster, clusterKey, listenerAccount)
	hub := startLiveActorcheckReplay(t)
	client, local, remote := startLiveActorcheck(t, live.base, listener, origin, issuer, hub)
	claims := google.Claims(subject, machineAudience)
	claims["email"], claims["email_verified"] = account, true
	token := live.exchanged(t, machineForm(google.Mint(t, googleKey, claims), session))

	sign := func(t *testing.T, method, url string, at time.Time) string {
		t.Helper()
		signed, err := dpopproof.SignAt(key, method, url, "", dpopproof.TokenHash(token), at)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	wantIdentity := map[string]any{
		"session": session, "owner": owner, "binding_generation": float64(generation),
		"actor_uid": uid, "person": person, "projects": []any{project}, "mapping_issuer": issuer,
	}
	first := sign(t, http.MethodPost, target, time.Now())
	t.Run("live identity", func(t *testing.T) {
		checkLiveActor(t, client, local, token, first, http.MethodPost, target, "", http.StatusOK, wantIdentity)
	})
	t.Run("replayed proof", func(t *testing.T) {
		checkLiveActorRefusal(t, client, local, token, first, target, "", http.StatusUnauthorized, "proof_replayed")
	})
	t.Run("replayed proof at a second verifier process", func(t *testing.T) {
		otherClient, otherLocal, _ := startLiveActorcheck(t, live.base, listener, origin, issuer, hub)
		if otherLocal == local {
			t.Fatalf("second verifier reported the first verifier's listener %s", local)
		}
		fresh := sign(t, http.MethodPost, target, time.Now())
		checkLiveActor(t, client, local, token, fresh, http.MethodPost, target, "", http.StatusOK, wantIdentity)
		checkLiveActorRefusal(t, otherClient, otherLocal, token, fresh, target, "", http.StatusUnauthorized, "proof_replayed")
		unspent := sign(t, http.MethodPost, target, time.Now())
		checkLiveActor(t, otherClient, otherLocal, token, unspent, http.MethodPost, target, "", http.StatusOK, wantIdentity)
	})
	for _, row := range []struct {
		name, proofMethod, proofURL string
		age                         time.Duration
	}{
		{"expired proof", http.MethodPost, target, time.Hour},
		{"wrong proof method", http.MethodGet, target, 0},
		{"wrong proof URL", http.MethodPost, origin + "/v1/other", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			fresh := sign(t, row.proofMethod, row.proofURL, time.Now().Add(-row.age))
			checkLiveActorRefusal(t, client, local, token, fresh, target, "", http.StatusUnauthorized, "invalid_proof")
		})
	}
	t.Run("unnamed delegation direction", func(t *testing.T) {
		fresh := sign(t, http.MethodPost, unlisted, time.Now())
		checkLiveActorRefusal(t, client, local, token, fresh, unlisted, "", http.StatusForbidden, "direction_not_allowed")
	})
	t.Run("actor token substituted for verifier bearer", func(t *testing.T) {
		fresh := sign(t, http.MethodPost, target, time.Now())
		checkLiveActorRefusal(t, client, remote, token, fresh, target, token, http.StatusUnauthorized, "remote_caller_refused")
		checkLiveActor(t, client, local, token, fresh, http.MethodPost, target, "", http.StatusOK, wantIdentity)
	})
	t.Run("ended binding generation", func(t *testing.T) {
		status, _, _ := live.sendWithHeader(t, live.plain, jsonCall(t, bindings+"/end", binding, registrar))
		if status != http.StatusNoContent {
			t.Fatalf("Cipher end binding generation = HTTP %d; want 204", status)
		}
		fresh := sign(t, http.MethodPost, target, time.Now())
		checkLiveActorRefusal(t, client, local, token, fresh, target, "", http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
	})
}

func startLiveActorcheckReplay(t *testing.T) string {
	t.Helper()
	_, hub := testnats.Start(t)
	admin := testnats.Connect(t, hub)
	defer admin.Close()
	for _, row := range topology.Declared() {
		if row.Name() == "KV_"+topology.ActorcheckReplayBucket {
			config := row.Config()
			config.Replicas = 1
			testnats.CreateStreamOn(t, admin, config)
			return hub
		}
	}
	t.Fatalf("topology does not declare the %s replay bucket", topology.ActorcheckReplayBucket)
	return ""
}

func startLiveActorcheck(t *testing.T, cipherURL, listener, origin, issuer, hub string) (*http.Client, string, string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ca, leaf := fakeGoogleCertificate(t, "localhost")
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	const ephemeral = "127.0.0.1:0"
	config, err := json.Marshal(map[string]any{
		"listen": ephemeral, "cipher_url": cipherURL,
		"cipher_account_token_file": write("cipher-account", []byte(listener+"\n")),
		"mapping_issuer":            issuer, "local_origins": []string{origin},
		"replay": map[string]string{"nats_url": hub},
		"remote": map[string]any{
			"listen":        ephemeral,
			"tls_cert_file": write("remote.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})),
			"tls_key_file":  write("remote.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
			"audience":      "https://actorcheck.staging.example",
			"caller_email":  "actorcheck@production-example.iam.gserviceaccount.com",
			"origins":       []string{origin},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	process := launchLiveActorcheck(t, write("actorcheck.json", config))
	var localAddr, remoteAddr string
	testwait.Eventually(t, "actorcheck to report both bound listener addresses", func() bool {
		log := process.Output.String()
		for line := range strings.SplitSeq(log, "\n") {
			var bound struct {
				Local  string `json:"listen"`
				Remote string `json:"remote_listen"`
			}
			if json.Unmarshal([]byte(line), &bound) == nil && bound.Local != "" && bound.Remote != "" {
				localAddr, remoteAddr = bound.Local, bound.Remote
				return true
			}
		}
		select {
		case <-process.Exited:
			t.Fatalf("actorcheck exited before binding both listeners: %s\n%s", process.Cmd.ProcessState, strings.ReplaceAll(log, listener, "[redacted]"))
		default:
		}
		return false
	})
	for _, addr := range []string{localAddr, remoteAddr} {
		if host, port, err := net.SplitHostPort(addr); err != nil || host != "127.0.0.1" || port == "0" || port == "" {
			t.Fatalf("actorcheck reported %q; want a bound IPv4 loopback port", addr)
		}
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("load the remote listener's test certificate authority")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost"}}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	local := "http://" + localAddr
	testwait.Eventually(t, "actorcheck /healthz to return 200", func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, local+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	return client, local, "https://" + remoteAddr
}

func launchLiveActorcheck(t *testing.T, config string) *cmdtest.Process {
	t.Helper()
	binary, image := os.Getenv("ACTORCHECK_BINARY"), os.Getenv("ACTORCHECK_DOCKER_IMAGE")
	if binary != "" && image != "" {
		t.Fatal("set at most one of ACTORCHECK_BINARY and ACTORCHECK_DOCKER_IMAGE")
	}
	args := []string{"serve", "--config", config}
	if image != "" {
		t.Logf("actorcheck image: %s", image)
		dir := filepath.Dir(config)
		name := "actorcheck-" + filepath.Base(filepath.Dir(dir)) + "-" + filepath.Base(dir)
		// Keep Cipher and both verifier listeners on the same loopback without reserving ports in advance.
		user := strconv.Itoa(os.Geteuid()) + ":" + strconv.Itoa(os.Getegid())
		args = append([]string{"container", "create", "--init", "--name", name, "--network=host",
			"--pull=never", "--no-healthcheck", "--read-only", "--user", user,
			"--mount", "type=bind,src=" + dir + ",dst=" + dir + ",readonly",
			"--entrypoint", "/usr/local/bin/actorcheck", image}, args...)
		ctx, cancel := callContext(t)
		defer cancel()
		create := exec.CommandContext(ctx, "docker", args...)
		var stderr bytes.Buffer
		create.Stderr = &stderr
		out, err := create.Output()
		if err != nil {
			t.Fatalf("create actorcheck container %s: %v: %s", name, err, stderr.String())
		}
		id := strings.TrimSpace(string(out))
		if len(id) != 64 {
			t.Fatalf("create actorcheck container %s: expected a full container ID, got %q", name, id)
		}
		// Register even if attach fails, and run before cmdtest kills the attached client.
		defer t.Cleanup(func() { removeLiveActorcheckContainer(t, id) })
		return cmdtest.Start(t, "actorcheck", exec.Command("docker", "container", "start", "--attach", id))
	}
	if binary == "" {
		binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "actorcheck", Dir: "../actorcheck"})
	}
	t.Logf("actorcheck executable: %s", binary)
	return cmdtest.Start(t, "actorcheck", exec.Command(binary, args...))
}

func removeLiveActorcheckContainer(t *testing.T, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stopWait(t))
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "container", "stop", "--timeout", "5", id).CombinedOutput(); err != nil {
		t.Errorf("docker container stop %s: %v: %s", id, err, out)
	}
	out, err := exec.CommandContext(ctx, "docker", "container", "rm", id).CombinedOutput()
	if err == nil {
		t.Logf("removed stopped actorcheck container %s", id)
		return
	}
	if ctx.Err() != context.DeadlineExceeded {
		t.Errorf("docker container rm %s: %v: %s", id, err, out)
		return
	}
	// The daemon can finish removing the container after the Docker client times out.
	inspectCtx, cancelInspect := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelInspect()
	state, inspectErr := exec.CommandContext(inspectCtx, "docker", "container", "inspect", "--format", "{{.State.Status}}", id).CombinedOutput()
	if inspectErr != nil && inspectCtx.Err() == nil &&
		strings.TrimSpace(string(state)) == "Error response from daemon: No such container: "+id {
		t.Logf("Docker confirmed actorcheck container %s was removed after the remove command timed out", id)
		return
	}
	t.Errorf("docker container rm %s timed out: %v: %s; exact container inspect: %v: %s", id, err, out, inspectErr, state)
}

func checkLiveActorRefusal(t *testing.T, client *http.Client, base, token, proof, url, bearer string, status int, code string) {
	t.Helper()
	checkLiveActor(t, client, base, token, proof, http.MethodPost, url, bearer, status, map[string]any{"code": code})
}

func checkLiveActor(t *testing.T, client *http.Client, base, token, proof, method, url, bearer string, status int, want map[string]any) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"token": token, "dpop": proof, "method": method, "url": url})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/v1/check", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("actorcheck = HTTP %d, Content-Type %q, Cache-Control %q; want JSON with no-store", res.StatusCode, res.Header.Get("Content-Type"), res.Header.Get("Cache-Control"))
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("actorcheck returned HTTP %d without a JSON object", res.StatusCode)
	}
	if res.StatusCode != status || !reflect.DeepEqual(got, want) {
		answer := strings.NewReplacer(token, "[redacted]", proof, "[redacted]").Replace(string(body))
		t.Fatalf("actorcheck = HTTP %d %s; want HTTP %d %v", res.StatusCode, answer, status, want)
	}
	t.Logf("actorcheck returned HTTP %d %v", status, want)
}
