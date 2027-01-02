//go:build actorjobs

package actorjobs

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	brokerAccount  = "actorjobs-broker-account"
	brokerOperator = "actorjobs-operator@example.test"
	dispatchAgent  = "actorjobs-dispatch-agent-token"
	dispatchPerson = "actorjobs"
)

type broker struct {
	url, accountFile, machineTokenFile string
	tokens                             sync.Map
	trades                             sync.Map
}

func startBroker(t *testing.T, dir string) *broker {
	t.Helper()
	b := &broker{accountFile: filepath.Join(dir, "broker-account-token"), machineTokenFile: filepath.Join(dir, "broker-machine-token")}
	writeFile(t, b.accountFile, brokerAccount+"\n")
	writeFile(t, b.machineTokenFile, "actorjobs-daemon-subject-token\n")
	server := httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(server.Close)
	b.url = server.URL
	return b
}

func (b *broker) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/token" && r.ParseForm() == nil:
		b.trade(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/introspect" && r.Header.Get("Authorization") == "Bearer "+brokerAccount && r.ParseForm() == nil:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(b.answer(r.PostForm.Get("token")))
	default:
		http.Error(w, "the actorjobs broker does not serve "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
	}
}

func (b *broker) trade(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	jkt, session := proofThumbprint(r.Header.Get("DPoP")), r.PostForm.Get("session")
	if jkt == "" || session == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request", "error_description": "the trade needs a DPoP proof of a key and a session"})
		return
	}
	count, _ := b.trades.LoadOrStore(session, new(int))
	*count.(*int)++
	project, daemon := strings.CutPrefix(session, dispatch.DaemonSession(""))
	if !daemon {
		project = ""
	}
	answer := ciphertest.Introspection{
		Active: true, Session: session, Person: brokerOperator, ProjectScope: "named",
		ClientID: "dispatch-token-exchange", Thumbprint: jkt, ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}
	if project != "" {
		answer.Projects = []string{project}
	}
	if daemon {
		answer.Scope = "legion-status"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": b.store(answer), "token_type": "DPoP", "expires_in": 3600,
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
	})
}

func (b *broker) store(answer ciphertest.Introspection) string {
	if answer.Active && answer.ValidFor == nil {
		answer.ValidFor = new(int64(8))
	}
	token := "actorjobs-broker-token-" + rand.Text()
	b.tokens.Store(token, answer)
	return token
}

func (b *broker) answer(token string) ciphertest.Introspection {
	if answer, ok := b.tokens.Load(token); ok {
		return answer.(ciphertest.Introspection)
	}
	return ciphertest.Introspection{}
}

func (b *broker) daemonIdentity() []string {
	return []string{"AGENT_SECRETS_URL=" + b.url, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE=" + b.machineTokenFile}
}

func proofThumbprint(proof string) string {
	signed, err := jose.ParseSigned(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 || signed.Signatures[0].Header.JSONWebKey == nil {
		return ""
	}
	sum, err := signed.Signatures[0].Header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(sum)
}

type dispatchServer struct {
	*proc
	base string
}

func startDispatch(t *testing.T, dir string, b *broker, natsURL string) *dispatchServer {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/dispatch")
	database := testdb.PlainDatabase(t, "actorjobs_dispatch")
	port := freePort(t, "127.0.0.1")
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	home := filepath.Join(dir, "dispatch-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary)
	cmd.Dir = filepath.Join(root, "packages", "envoy")
	cmd.Env = append(hostEnv("PATH", "TMPDIR", "LANG"),
		"DATABASE_URL="+database,
		"DISPATCH_AGENT_TOKEN="+dispatchAgent,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"NATS_URLS="+natsURL, "ENVOY_MACHINE_ID=actorjobs-dispatch",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT="+strconv.Itoa(port),
		"DISPATCH_SERVER_URL="+base,
		"DISPATCH_WEB_DIST="+filepath.Join(root, "packages", "dispatch", "web", "dist"),
		"HOME="+home,
		"DISPATCH_AGENT_SECRETS_URL="+b.url, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+b.accountFile,
	)
	d := &dispatchServer{proc: startProc(t, "dispatch", cmd), base: base}
	deadline := time.Now().Add(90 * time.Second)
	for {
		d.requireRunning()
		if resp, err := http.Get(base + "/api/v1"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return d
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Dispatch (PID %d) did not answer %s/api/v1 within 90s:\n%s", d.pid(), base, d.output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (d *dispatchServer) asPerson(t *testing.T, method, path string, body any, want int) []byte {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, d.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", dispatchPerson)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("%s %s = %s, want %d: %s", method, path, resp.Status, want, out.String())
	}
	return out.Bytes()
}

func (d *dispatchServer) createProject(t *testing.T, key string) {
	t.Helper()
	d.asPerson(t, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": "actorjobs " + key}, http.StatusCreated)
}

func (d *dispatchServer) createIssue(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title}
	for k, v := range fields {
		body[k] = v
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(d.asPerson(t, http.MethodPost, "/api/v1/issues", body, http.StatusCreated), &created); err != nil || created.Key == "" {
		t.Fatalf("Dispatch created an issue with no key (%v)", err)
	}
	return created.Key
}

func (d *dispatchServer) String() string { return fmt.Sprintf("Dispatch %s (PID %d)", d.base, d.pid()) }
