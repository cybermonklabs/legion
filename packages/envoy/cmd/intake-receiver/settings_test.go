package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/natscred"
)

// startBound is how long a start that its settings do not refuse is let run before it is
// stopped: a refusal comes before any dial, so far within it.
const startBound = 30 * time.Second

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(heldLinesEnv); ok {
		os.Exit(receiverWithItsLinesHeld())
	}
	os.Exit(cmdtest.Run(func() int { return testnats.Main(m) }))
}

// ownSettings is the receiver's own environment: values from its closed settings list.
// Both listen addresses are deliberately occupied, and its NATS address refuses dials.
func ownSettings(t *testing.T) []string {
	t.Helper()
	values := map[string]string{
		"ENVOY_GITHUB_WEBHOOK_SECRET": "intake-test-github-secret",
		"ENVOY_SLACK_SIGNING_SECRET":  "intake-test-slack-secret",
		"NATS_URLS":                   "nats://" + testport.Refused(t),
		"ENVOY_INTAKE_LISTEN":         testport.Refused(t),
		"ENVOY_INTAKE_METRICS_LISTEN": testport.Refused(t),
	}
	environ := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	for _, setting := range receiver.Settings() {
		if value, ok := values[setting.Name]; ok {
			environ = append(environ, setting.Name+"="+value)
		}
	}
	return environ
}

// startReceiver runs the receiver's binary with environ and no argument, and answers its exit
// code and its standard error. A start that its settings refuse exits 2 before it dials anything.
// Passing settings admission can instead fail at the occupied listen addresses before any dial.
// A start still running after startBound is stopped, which reads as -1.
func startReceiver(t *testing.T, environ []string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), startBound)
	defer cancel()
	command := exec.CommandContext(ctx, cmdtest.Build(t, name))
	command.Env = environ
	var stderr strings.Builder
	command.Stderr = &stderr
	err := command.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatalf("run %s: %v", name, err)
	}
	return 0, stderr.String()
}

// Startup refuses settings belonging to other programs without printing their values.
// The control proves settings admission with the receiver's own settings alone, not a NATS dial.
func TestTheReceiverRefusesEverySettingOutsideItsList(t *testing.T) {
	t.Parallel()
	for _, refused := range []string{
		"GITHUB_TOKEN",                   // a GitHub credential
		"GH_TOKEN",                       // the gh command's GitHub credential
		"DISPATCH_APP_PEM_B64",           // Dispatch's GitHub App key
		"LEGION_PRIVATE_NAME_RULES_FILE", // the private-name term list
		"ENVOY_VERDICT_APP_ID",           // the listener's and the processor's verdict App
		"ENVOY_WEBHOOKS",                 // the listener's webhook routes
		"ENVOY_INTAKE_HOOK_LIST",         // the processor's hook list
		"DATABASE_URL",                   // Dispatch's database
		"BROKER_DATABASE_URL",            // the broker's database
		"AGENT_SECRETS_URL",              // the Cipher client's broker
		"MERGE_WINDOW_LISTEN",            // the merge window's address
	} {
		t.Run(refused, func(t *testing.T) {
			t.Parallel()
			code, stderr := startReceiver(t, append(ownSettings(t), refused+"=a-value"))
			if code != 2 || !strings.Contains(stderr, refused) {
				t.Errorf("the receiver's start beside %s exited %d, want 2 with a refusal naming %s; stderr:\n%s", refused, code, refused, stderr)
			}
			if strings.Contains(stderr, "a-value") {
				t.Errorf("the refusal of %s prints its value; stderr:\n%s", refused, stderr)
			}
		})
	}
	t.Run("control: its own settings alone", func(t *testing.T) {
		t.Parallel()
		code, stderr := startReceiver(t, ownSettings(t))
		if code == 2 {
			t.Errorf("the receiver refused its own settings (exit 2); stderr:\n%s", stderr)
		}
	})
}

// standInNATS is a NATS server on loopback that asks each client for a credential, with nonce
// to sign, and answers each connection's CONNECT with an authorization error, as a server that
// refuses it does. connects receives each CONNECT's fields, in the order the connections sent them.
func standInNATS(t *testing.T, nonce string) (url string, connects <-chan map[string]any) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	received := make(chan map[string]any, 64)
	info, err := json.Marshal(map[string]any{
		"server_id": "stand-in", "version": "2.11.0", "proto": 1, "headers": true,
		"max_payload": 1 << 20, "auth_required": true, "nonce": nonce,
	})
	require.NoError(t, err)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				if _, err := fmt.Fprintf(conn, "INFO %s\r\n", info); err != nil {
					return
				}
				line, err := bufio.NewReader(conn).ReadString('\n')
				fields := map[string]any{}
				if err != nil || !strings.HasPrefix(line, "CONNECT ") || json.Unmarshal([]byte(strings.TrimPrefix(line, "CONNECT ")), &fields) != nil {
					return
				}
				select {
				case received <- fields:
				default:
				}
				_, _ = io.WriteString(conn, "-ERR 'Authorization Violation'\r\n")
			}()
		}
	}()
	return "nats://" + listener.Addr().String(), received
}

// The running receiver dials NATS with whichever credential row of its settings is set: for each
// of the four rows set alone, the CONNECT its connection sends carries that credential, read at a
// stand-in server. A seed's CONNECT names its public key and signs the server's nonce with it; a
// service's CONNECT presents its token, from its file or from the metadata server for its
// audience, as the password of natscred.ServiceUser.
func TestTheRunningReceiverDialsWithEachCredentialRow(t *testing.T) {
	const nonce = "stand-in-nonce"
	dir := t.TempDir()
	seed, public := testnats.User(t)
	seedFile := filepath.Join(dir, "seed")
	require.NoError(t, os.WriteFile(seedFile, []byte(seed), 0o600))
	tokenFile := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("file-service-token\n"), 0o600))
	var audiences sync.Map
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" || r.Header.Get("Metadata-Flavor") != "Google" {
			http.NotFound(w, r)
			return
		}
		audiences.Store(r.URL.Query().Get("audience"), true)
		w.Header().Set("Metadata-Flavor", "Google")
		_, _ = io.WriteString(w, "google-identity-token")
	}))
	t.Cleanup(metadata.Close)
	for _, row := range []struct {
		setting, value string
		platform       []string
		presents       string // the service token the CONNECT presents; empty for a seed
	}{
		{setting: "NATS_NKEY_SEED", value: seed},
		{setting: "NATS_NKEY_SEED_FILE", value: seedFile},
		{setting: "NATS_SERVICE_TOKEN_FILE", value: tokenFile, presents: "file-service-token"},
		{setting: "NATS_SERVICE_GOOGLE_AUDIENCE", value: "receiver-audience", platform: []string{"GCE_METADATA_HOST=" + strings.TrimPrefix(metadata.URL, "http://")}, presents: "google-identity-token"},
	} {
		t.Run(row.setting, func(t *testing.T) {
			url, connects := standInNATS(t, nonce)
			process, _, _ := receiverProcess(t, url, append([]string{row.setting + "=" + row.value}, row.platform...)...)
			var connect map[string]any
			select {
			case connect = <-connects:
			case <-process.Exited:
				t.Fatalf("the receiver exited before it sent a CONNECT:\n%s", process.Output.String())
			case <-time.After(startBound):
				t.Fatalf("no CONNECT within %s:\n%s", startBound, process.Output.String())
			}
			if row.presents == "" {
				require.Equal(t, public, connect["nkey"], "the CONNECT's nkey: %v", connect)
				signature, err := base64.RawURLEncoding.DecodeString(fmt.Sprint(connect["sig"]))
				require.NoError(t, err, "the CONNECT's signature: %v", connect)
				key, err := nkeys.FromPublicKey(public)
				require.NoError(t, err)
				require.NoError(t, key.Verify([]byte(nonce), signature), "the CONNECT's signature is not the seed's of the nonce")
				require.NotContains(t, connect, "pass")
				return
			}
			require.Equal(t, natscred.ServiceUser, connect["user"], "the CONNECT's user: %v", connect)
			require.Equal(t, row.presents, connect["pass"], "the CONNECT's password")
			require.NotContains(t, connect, "nkey")
			if row.setting == "NATS_SERVICE_GOOGLE_AUDIENCE" {
				_, asked := audiences.Load(row.value)
				require.True(t, asked, "the metadata server was not asked for a token for %s", row.value)
			}
		})
	}
}
