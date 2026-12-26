//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var staleOutputChannels = []string{"owner-role", "issue-message", "controller", "alert-route", "daemon-log"}

type staleOutput struct {
	Sequence  int       `json:"sequence"`
	At        time.Time `json:"at"`
	Channel   string    `json:"channel"`
	Route     string    `json:"route"`
	Body      string    `json:"body"`
	Status    int       `json:"status,omitempty"`
	Forbidden bool      `json:"forbidden"`
}

type staleOutputs struct {
	r       *staleBackgroundLive
	mu      sync.Mutex
	entries map[string][]staleOutput
	err     string
}

func newStaleOutputs(r *staleBackgroundLive) *staleOutputs {
	o := &staleOutputs{r: r, entries: map[string][]staleOutput{}}
	for _, channel := range staleOutputChannels {
		path := filepath.Join(r.evidence, "outputs-"+channel+".jsonl")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	return o
}

func dedicatedStaleOutput(body string) bool {
	lower := strings.ToLower(body)
	return strings.Contains(lower, "refresh-held") || strings.Contains(lower, "held stale-plugin refresh") ||
		(strings.Contains(lower, "plugin refresh of ") && strings.Contains(lower, "is held since ")) ||
		strings.Contains(lower, "did not take this notice") || strings.Contains(lower, "no architect that owns this issue took this notice")
}

func (o *staleOutputs) keep(channel, route, body string, status int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry := staleOutput{Sequence: len(o.entries[channel]) + 1, At: time.Now(), Channel: channel, Route: route,
		Body: body, Status: status, Forbidden: dedicatedStaleOutput(body)}
	o.entries[channel] = append(o.entries[channel], entry)
	line, err := json.Marshal(entry)
	if err == nil {
		var file *os.File
		file, err = os.OpenFile(filepath.Join(o.r.evidence, "outputs-"+channel+".jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, err = file.Write(append(line, '\n'))
			if closed := file.Close(); err == nil {
				err = closed
			}
		}
	}
	if err != nil && o.err == "" {
		o.err = err.Error()
	}
}

func (o *staleOutputs) logLine(line []byte) {
	o.keep("daemon-log", "stdout/stderr", string(line), 0)
}

func (o *staleOutputs) cursors() map[string]int {
	o.mu.Lock()
	defer o.mu.Unlock()
	counts := map[string]int{}
	for _, channel := range staleOutputChannels {
		counts[channel] = len(o.entries[channel])
	}
	return counts
}

func (o *staleOutputs) envoy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			next.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var published struct {
			Topic string `json:"topic"`
		}
		_ = json.Unmarshal(body, &published)
		channel := "owner-role"
		if published.Topic == notify.RoleTopicPrefix+string(o.r.controllerToken) {
			channel = "controller"
		}
		o.keep(channel, published.Topic, string(body), 0)
		req.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, req)
	})
}

func (r *staleBackgroundLive) assertNoDedicatedOutput() {
	r.captureOutboxRows()
	r.outputs.mu.Lock()
	var forbidden []staleOutput
	counts := map[string]int{}
	for _, channel := range staleOutputChannels {
		counts[channel] = len(r.outputs.entries[channel])
		for _, output := range r.outputs.entries[channel] {
			if output.Forbidden {
				forbidden = append(forbidden, output)
			}
		}
	}
	captureErr := r.outputs.err
	r.outputs.mu.Unlock()
	r.appendEvidence("absence-output-cursors.jsonl", map[string]any{"at": time.Now(), "check": r.current, "cursors": counts, "forbidden": forbidden})
	if captureErr != "" {
		r.fail("independent output capture failed: %s", captureErr)
	}
	if len(forbidden) != 0 {
		r.fail("forbidden-held-refresh-output: %d dedicated outputs; channel evidence outputs-{owner-role,issue-message,controller,alert-route,daemon-log}.jsonl; first=%+v; cursors=%v",
			len(forbidden), forbidden[0], counts)
	}
}

func (r *staleBackgroundLive) outputWitness(marker string) {
	l := r.byName["L"]
	owner, err := claim.NewToken(r.project, l.issue, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	payloads := []struct {
		issue   string
		payload record.OutboxPayload
	}{
		{l.issue, record.RoleMessage{Role: string(owner), Body: marker}},
		{l.issue, record.MessagePost{Body: marker}},
		{r.cfg.Project, record.ControllerNotice{Kind: record.TickNotice, Reason: marker}},
		{l.issue, record.ControllerNotice{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer, Reason: marker}},
	}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, witness := range payloads {
			row, err := record.NewOutboxRow(witness.issue, witness.payload, time.Now())
			if err != nil {
				return err
			}
			if err := r.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.fail("queue ordinary output capture witnesses: %v", err)
	}
	r.await("the daemon's ordinary output witness on each independent channel", staleSweepWithin, func() bool {
		r.outputs.mu.Lock()
		defer r.outputs.mu.Unlock()
		for _, channel := range staleOutputChannels {
			found := false
			for _, output := range r.outputs.entries[channel] {
				found = found || strings.Contains(output.Body, marker)
			}
			if !found {
				return false
			}
		}
		return true
	})
	r.appendEvidence("absence-output-witnesses.jsonl", map[string]any{"at": time.Now(), "marker": marker, "cursors": r.outputs.cursors()})
}

func (r *staleBackgroundLive) isolateAlerts(githubProxy, githubCA string) (string, string) {
	t := r.t
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "isolated live proof"},
		DNSNames: []string{"pubsub.googleapis.com", "oauth2.googleapis.com"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sink := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Host == "oauth2.googleapis.com" && req.Method == http.MethodPost && req.URL.Path == "/token" {
			_, _ = io.WriteString(w, `{"access_token":"isolated-fixture-token","token_type":"Bearer","expires_in":7200}`)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.outputs.keep("alert-route", req.Method+" "+req.Host+req.URL.Path, string(body), http.StatusOK)
		var published struct {
			Messages []struct {
				Data string `json:"data"`
			} `json:"messages"`
		}
		if json.Unmarshal(body, &published) != nil || req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, ":publish") {
			http.Error(w, "not a Pub/Sub publish", http.StatusBadRequest)
			return
		}
		for _, message := range published.Messages {
			decoded, err := base64.StdEncoding.DecodeString(message.Data)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.outputs.keep("alert-route", "decoded program notification", string(decoded), http.StatusOK)
		}
		_, _ = io.WriteString(w, `{"messageIds":["isolated-proof"]}`)
	}))
	sink.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	sink.StartTLS()
	t.Cleanup(sink.Close)
	upstream, err := url.Parse(githubProxy)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusBadGateway)
			return
		}
		switch req.Host {
		case "pubsub.googleapis.com:443", "oauth2.googleapis.com:443":
			relayConnect(w, sink.Listener.Addr().String(), "isolated alert route unavailable")
		case "api.github.com:443", "github.com:443":
			staleForwardConnect(w, req, upstream.Host)
		default:
			http.Error(w, "only isolated fixture hosts are available", http.StatusBadGateway)
		}
	}))
	t.Cleanup(proxy.Close)
	ca, err := os.ReadFile(githubCA)
	if err != nil {
		t.Fatal(err)
	}
	combined := filepath.Join(r.work, "fixture-ca.pem")
	writeProofFile(t, combined, string(ca)+string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	credentials := filepath.Join(r.work, "isolated-alert-credentials.json")
	writeProofFile(t, credentials, `{"type":"authorized_user","client_id":"isolated-live-proof","client_secret":"fixture-only","refresh_token":"fixture-only"}`)
	r.alertEnv = []string{"LEGION_ALERT_TOPIC=projects/scratch-project/topics/isolated-live-proof", "GOOGLE_APPLICATION_CREDENTIALS=" + credentials,
		"GOOGLE_API_USE_MTLS_ENDPOINT=never", "GOOGLE_API_USE_CLIENT_CERTIFICATE=false", "GOOGLE_CLOUD_UNIVERSE_DOMAIN=googleapis.com"}
	return proxy.URL, combined
}

func staleForwardConnect(w http.ResponseWriter, req *http.Request, proxy string) {
	upstream, err := net.DialTimeout("tcp", proxy, time.Second)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	if err := req.Write(upstream); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	reader := bufio.NewReader(upstream)
	answer, err := http.ReadResponse(reader, req)
	if err != nil || answer.StatusCode != http.StatusOK {
		http.Error(w, "fixture proxy refused CONNECT", http.StatusBadGateway)
		return
	}
	downstream, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer downstream.Close()
	if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buffered.Flush() != nil {
		return
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(upstream, buffered); _ = upstream.Close(); close(done) }()
	_, _ = io.Copy(downstream, reader)
	_ = downstream.Close()
	<-done
}
