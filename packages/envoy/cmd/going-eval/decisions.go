package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// decisionRecorder stands between each try's server and the decision model. It sends each call
// on unchanged, and writes the whole call beside the try's record: the questions with their
// options, the state the model read, and the answers with each option's probability. The bearer
// the server presents goes on to the model and is never written.
type decisionRecorder struct {
	server   *http.Server
	listener net.Listener
	upstream *url.URL
	client   *http.Client
	out      string
	bundle   string
	mu       sync.Mutex
}

var recordedTask = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func decisionsName(task string, try int) string {
	return filepath.Join("tries", task, strconv.Itoa(try)+".decisions.jsonl")
}

func eventsName(task string, try int) string {
	return filepath.Join("tries", task, strconv.Itoa(try)+".events.jsonl")
}

// startDecisionRecorder serves https on loopback in front of upstream. trusted is the bundle of
// authorities the upstream's certificate chains to, or "" for the system's. The servers trust the
// bundle the recorder writes under out.
func startDecisionRecorder(upstream, trusted, out string) (*decisionRecorder, error) {
	base, err := url.Parse(upstream)
	if err != nil || base.Host == "" {
		return nil, fmt.Errorf("the decision endpoint %q is no URL with a host", upstream)
	}
	authorities, err := systemAuthorities()
	if trusted != "" {
		authorities, err = os.ReadFile(trusted)
	}
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authorities) {
		return nil, fmt.Errorf("the bundle of authorities for the decision model holds no certificate")
	}
	certificate, certPEM, err := selfSigned()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(out, "decision-recorder")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	bundle := filepath.Join(dir, "authorities.pem")
	if err := os.WriteFile(bundle, append(append(authorities, '\n'), certPEM...), 0o600); err != nil {
		return nil, err
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, fmt.Errorf("listen for the decision recorder: %w", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	d := &decisionRecorder{listener: listener, upstream: base, client: &http.Client{Transport: transport}, out: out, bundle: bundle}
	d.server = &http.Server{Handler: d, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = d.server.Serve(listener) }()
	return d, nil
}

// endpoint is the base URL a server of the given try calls; "probe" names the probe's server.
func (d *decisionRecorder) endpoint(task string, try int) string {
	return "https://" + d.listener.Addr().String() + "/" + task + "/" + strconv.Itoa(try)
}

func (d *decisionRecorder) close() {
	_ = d.server.Close()
}

func (d *decisionRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
	if len(parts) < 3 || !recordedTask.MatchString(parts[0]) {
		http.Error(w, "the decision recorder serves /<task>/<try>/<route>", http.StatusNotFound)
		return
	}
	try, err := strconv.Atoi(parts[1])
	if err != nil {
		http.Error(w, "the decision recorder serves /<task>/<try>/<route>", http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read the call: "+err.Error(), http.StatusBadRequest)
		return
	}
	started := time.Now()
	target := *d.upstream
	target.Path = strings.TrimSuffix(d.upstream.Path, "/") + "/" + parts[2]
	target.RawQuery = r.URL.RawQuery
	forward, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for name, values := range r.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Host", "Content-Length", "Accept-Encoding", "Connection":
		default:
			forward.Header[name] = values
		}
	}
	answer, status := []byte(nil), http.StatusBadGateway
	response, err := d.client.Do(forward)
	if err == nil {
		answer, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
		status = response.StatusCode
	}
	d.write(parts[0], try, started, status, body, answer, err)
	if response == nil || err != nil {
		http.Error(w, "the decision recorder could not reach the decision model", http.StatusBadGateway)
		return
	}
	for name, values := range response.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Content-Length", "Content-Encoding", "Transfer-Encoding", "Connection":
		default:
			w.Header()[name] = values
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(answer)
}

func (d *decisionRecorder) write(task string, try int, started time.Time, status int, request, answer []byte, failed error) {
	line := map[string]any{"at": started.UTC().Format(time.RFC3339Nano), "ms": time.Since(started).Milliseconds(), "status": status}
	for key, data := range map[string][]byte{"request": request, "answer": answer} {
		if json.Valid(data) {
			line[key] = json.RawMessage(data)
		} else if len(data) > 0 {
			line[key] = string(data)
		}
	}
	if failed != nil {
		line["failed"] = failed.Error()
	}
	encoded, err := json.Marshal(line)
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	path := filepath.Join(d.out, decisionsName(task, try))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(encoded, '\n'))
}

// writeEvents writes the frames of a try's run, one JSON line each, beside the try's record.
func writeEvents(out, task string, try int, frames []runFrame) error {
	path := filepath.Join(out, eventsName(task, try))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var lines bytes.Buffer
	for _, frame := range frames {
		encoded, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		lines.Write(append(encoded, '\n'))
	}
	return os.WriteFile(path, lines.Bytes(), 0o600)
}
