//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type moveAct struct {
	name  string
	tool  string
	input map[string]any
}

type moveCall struct {
	who    string
	act    moveAct
	id     string
	output string
	done   bool
}

type moveSeen struct {
	at     time.Time
	who    string
	turn   bool
	text   string
	system string
	agents string
	file   string
}

type moveModel struct {
	url  string
	dir  string
	mu   sync.Mutex
	seq  int
	who  []string
	acts map[string][]moveAct
	made map[string]*moveCall
	seen []moveSeen
	last map[string][]string
}

func serveMoveModel(t *testing.T, bind, host, dir string, who []string) *moveModel {
	t.Helper()
	m := &moveModel{dir: dir, who: who, acts: map[string][]moveAct{}, made: map[string]*moveCall{}, last: map[string][]string{}}
	m.url = serveRoleProfileHTTP(t, bind, host, m)
	return m
}

func (m *moveModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	var parsed roleProfileMessages
	readable := json.Unmarshal(body, &parsed) == nil
	model := parsed.Model
	if model == "" {
		model = roleProfileModel
	}
	switch {
	case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("The session so far: the task, what was done and what is still open."))
		return
	case bytes.Contains(body, []byte(roleProfileSkillHintMarker)):
		streamAnthropicBlocks(w, model, "max_tokens", anthropicText(""))
		return
	case isSideQuestion(string(body)):
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("PROCEEDING"))
		return
	}
	who := ""
	if readable {
		who = ownTopic(parsed.systemText(), func(token string) bool { return slices.Contains(m.who, token) })
	}
	results := map[string]string{}
	if readable {
		results = lastToolResults(parsed)
	}
	m.mu.Lock()
	m.seq++
	file := filepath.Join(m.dir, fmt.Sprintf("%04d-%s.json", m.seq, strings.Trim(who, "-")))
	var spoken strings.Builder
	for _, raw := range parsed.Messages {
		spoken.Write(raw)
		spoken.WriteByte('\n')
	}
	task, _ := parsed.tool("task")
	m.seen = append(m.seen, moveSeen{at: time.Now(), who: who, turn: len(results) == 0, text: spoken.String(), system: parsed.systemText(),
		agents: task.Description, file: file})
	m.last[who] = parsed.toolNames()
	for id, text := range results {
		if call := m.made[id]; call != nil {
			call.output, call.done = text, true
		}
	}
	var act moveAct
	more := len(m.acts[who]) > 0
	if more {
		act, m.acts[who] = m.acts[who][0], m.acts[who][1:]
	}
	id := fmt.Sprintf("move_%s_%d", act.name, m.seq)
	if more {
		act = fitMoveAct(act, parsed)
		m.made[id] = &moveCall{who: who, act: act, id: id}
	}
	m.mu.Unlock()
	_ = os.WriteFile(file, body, 0o644)
	if !more {
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("Plugin move proof: the turn ends here."))
		return
	}
	streamAnthropicBlocks(w, model, "tool_use", anthropicToolUse(id, act.tool, act.input))
}

func fitMoveAct(act moveAct, req roleProfileMessages) moveAct {
	if act.tool == "envoy_subscribe" {
		if _, direct := req.tool(act.tool); !direct {
			arguments, _ := json.Marshal(act.input)
			act.tool, act.input = "write", map[string]any{"path": "xd://envoy_subscribe", "content": string(arguments)}
		}
	}
	tool, held := req.tool(act.tool)
	if held && bytes.Contains(tool.InputSchema, []byte(`"i"`)) {
		act.input = maps.Clone(act.input)
		act.input["i"] = "Plugin move proof"
	}
	return act
}

func (m *moveModel) enqueue(who string, acts ...moveAct) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acts[who] = append(m.acts[who], acts...)
}

func (m *moveModel) output(who, name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, call := range m.made {
		if call.who == who && call.act.name == name && call.done {
			return call.output, true
		}
	}
	return "", false
}

func (m *moveModel) firstWith(who, text string) (time.Time, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, seen := range m.seen {
		if seen.who == who && strings.Contains(seen.text, text) {
			return seen.at, seen.file, true
		}
	}
	return time.Time{}, "", false
}

func (m *moveModel) turnsSince(who string, since time.Time) []time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	var turns []time.Time
	for _, seen := range m.seen {
		if seen.who == who && seen.at.After(since) {
			turns = append(turns, seen.at)
		}
	}
	return turns
}

func (m *moveModel) catalog(who string, since time.Time) (skills, agents []string, file string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, seen := range slices.Backward(m.seen) {
		if seen.who != who || !seen.at.After(since) {
			continue
		}
		return moveNames(seen.system, moveSkillLine), moveNames(seen.agents, moveAgentLine), seen.file
	}
	return nil, nil, ""
}

var (
	moveSkillLine = regexp.MustCompile(`(?m)^- ([a-zA-Z0-9:_-]+): `)
	moveAgentLine = regexp.MustCompile("(?m)^- `([a-zA-Z0-9:_-]+)`")
)

func moveNames(text string, line *regexp.Regexp) []string {
	var names []string
	for _, match := range line.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(names, match[1]) {
			names = append(names, match[1])
		}
	}
	slices.Sort(names)
	return names
}

func (m *moveModel) tools(who string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last[who]
}

type moveAuthority struct {
	pem  []byte
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newMoveAuthority(t *testing.T) *moveAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "plugin move proof CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &moveAuthority{pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), cert: cert, key: key}
}

func (a *moveAuthority) leaf(t *testing.T, serial int64, names []string, ips []net.IP) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "plugin move proof"}, DNSNames: names, IPAddresses: ips,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

type moveFetch struct {
	At     time.Time `json:"at"`
	From   string    `json:"from"`
	Path   string    `json:"path"`
	Answer string    `json:"answer"`
}

type moveFiles struct {
	t       *testing.T
	base    string
	port    int
	bind    string
	config  *tls.Config
	files   map[string][]byte
	mu      sync.Mutex
	fault   string
	left    int
	fetches []moveFetch
	server  *http.Server
}

func serveMoveFiles(t *testing.T, authority *moveAuthority, bind, host string, files map[string][]byte) *moveFiles {
	t.Helper()
	leaf := authority.leaf(t, 7, nil, []net.IP{net.ParseIP(host)})
	f := &moveFiles{t: t, bind: bind, files: files, config: &tls.Config{Certificates: []tls.Certificate{leaf}}}
	f.open(0)
	f.base = "https://" + net.JoinHostPort(host, strconv.Itoa(f.port))
	t.Cleanup(func() {
		if f.server != nil {
			_ = f.server.Close()
		}
	})
	return f
}

func (f *moveFiles) open(port int) {
	f.t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(f.bind, strconv.Itoa(port)))
	if err != nil {
		f.t.Fatalf("listen for the package files: %v", err)
	}
	f.port = listener.Addr().(*net.TCPAddr).Port
	f.server = &http.Server{Handler: http.HandlerFunc(f.serve), TLSConfig: f.config.Clone(), ReadHeaderTimeout: 30 * time.Second}
	server := f.server
	go func() { _ = server.ServeTLS(listener, "", "") }()
}

func (f *moveFiles) serve(w http.ResponseWriter, req *http.Request) {
	name := filepath.Base(req.URL.Path)
	f.mu.Lock()
	fault := f.fault
	if fault != "" && f.left > 0 {
		f.left--
		if f.left == 0 {
			f.fault = ""
		}
	}
	answer := fault
	if answer == "" {
		answer = "file"
	}
	host, _, _ := net.SplitHostPort(req.RemoteAddr)
	f.fetches = append(f.fetches, moveFetch{At: time.Now().UTC(), From: host, Path: name, Answer: answer})
	f.mu.Unlock()
	switch fault {
	case "hang":
		<-req.Context().Done()
		return
	case "404", "429", "503":
		status, _ := strconv.Atoi(fault)
		http.Error(w, "the proof answers "+fault, status)
		return
	case "wrong":
		name = "wrong-" + name
	}
	body, held := f.files[name]
	if !held {
		body, held = f.files[strings.TrimPrefix(name, "wrong-")]
	}
	if !held {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(body)
}

func (f *moveFiles) set(fault string, requests int) {
	if fault == "refused" {
		_ = f.server.Close()
		f.server = nil
		return
	}
	if f.server == nil {
		f.open(f.port)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fault, f.left = fault, requests
}

func (f *moveFiles) since(at time.Time) []moveFetch {
	f.mu.Lock()
	defer f.mu.Unlock()
	var fetches []moveFetch
	for _, fetch := range f.fetches {
		if fetch.At.After(at) {
			fetches = append(fetches, fetch)
		}
	}
	return fetches
}

type moveGitHub struct {
	privateKey string
	log        *os.File
}

func serveMoveGitHub(t *testing.T, authority *moveAuthority, evidence, upstream, repo string) *moveGitHub {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &moveGitHub{privateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		log: evidenceFile(t, filepath.Join(evidence, "github-app.log"))}
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	owner, _, _ := strings.Cut(repo, "/")
	granted := map[string]string{"actions": "read", "administration": "read", "checks": "write", "contents": "write", "issues": "write",
		"members": "read", "metadata": "read", "pull_requests": "write", "statuses": "write", "workflows": "write", "merge_queues": "write", "deployments": "read"}
	installation := func(app int) map[string]any {
		return map[string]any{"id": 10 * app, "app_id": app, "app_slug": fmt.Sprintf("plugin-move-%d", app), "permissions": granted, "suspended_at": nil,
			"account": map[string]any{"login": owner, "id": 12, "type": "Organization"}, "repository_selection": "all"}
	}
	answer := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
	var mu sync.Mutex
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
		mu.Lock()
		_, _ = fmt.Fprintf(g.log, "%s %s %s %s\n", time.Now().UTC().Format(time.RFC3339), req.Method, req.URL.RequestURI(), bytes.ReplaceAll(body, []byte("\n"), []byte(" ")))
		mu.Unlock()
		path, app := req.URL.Path, moveAppOf(req)
		switch {
		case path == "/app":
			slug := fmt.Sprintf("plugin-move-%d", app)
			answer(w, map[string]any{"id": app, "slug": slug, "name": slug})
		case path == "/app/installations":
			answer(w, []any{installation(app)})
		case strings.HasSuffix(path, "/access_tokens"):
			var asked struct {
				Permissions map[string]string `json:"permissions"`
			}
			_ = json.Unmarshal(body, &asked)
			if len(asked.Permissions) == 0 {
				asked.Permissions = granted
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_pluginmoveproof", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				"permissions": asked.Permissions, "repository_selection": "all"})
		case strings.HasPrefix(path, "/app/installations/"), strings.HasSuffix(path, "/installation"):
			answer(w, installation(app))
		case path == "/installation/repositories":
			answer(w, map[string]any{"total_count": 1, "repositories": []any{map[string]any{"id": 21, "full_name": repo, "name": strings.TrimPrefix(repo, owner+"/"),
				"owner": map[string]any{"login": owner}, "default_branch": "main", "private": false}}})
		case strings.HasPrefix(path, "/users/"), strings.HasPrefix(path, "/apps/"):
			answer(w, map[string]any{"id": 31, "login": filepath.Base(path), "slug": filepath.Base(path)})
		case path == "/rate_limit":
			answer(w, map[string]any{"resources": map[string]any{"core": map[string]any{"limit": 5000, "remaining": 5000, "reset": time.Now().Add(time.Hour).Unix()}}})
		case path == "/graphql":
			answer(w, map[string]any{"data": map[string]any{}})
		default:
			proxy.ServeHTTP(w, req)
		}
	})
	listener, err := net.Listen("tcp", "127.0.0.1:443")
	if err != nil {
		t.Fatalf("listen in GitHub's place: %v", err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{authority.leaf(t, 9, []string{"api.github.com"}, nil)}}}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = server.Close() })
	return g
}

func moveAppOf(req *http.Request) int {
	parts := strings.Split(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		return 1
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	var issued struct {
		Issuer any `json:"iss"`
	}
	if err != nil || json.Unmarshal(claims, &issued) != nil {
		return 1
	}
	app, err := strconv.Atoi(fmt.Sprint(issued.Issuer))
	if err != nil {
		return 1
	}
	return app
}

type moveProgram struct {
	t       *testing.T
	name    string
	path    string
	url     string
	log     string
	cmd     *exec.Cmd
	exited  chan struct{}
	started time.Time
}

func startMoveProgram(t *testing.T, name, path, config, url, log, home, caDirs string) (*moveProgram, error) {
	t.Helper()
	p := &moveProgram{t: t, name: name, path: path, url: url, log: log, exited: make(chan struct{}), started: time.Now()}
	p.cmd = exec.Command(path, "start", "--config", config)
	p.cmd.Env = sharedScratchBroker().withDaemonIdentity([]string{"HOME=" + home, "TMPDIR=" + os.TempDir(), "PATH=" + os.Getenv("PATH"), "SSL_CERT_DIR=" + caDirs, "LANG=C.UTF-8"})
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out := evidenceFile(t, log)
	p.cmd.Stdout, p.cmd.Stderr = out, out
	if err := p.cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the %s daemon %s: %w", name, path, err)
	}
	go func() { _ = p.cmd.Wait(); close(p.exited) }()
	t.Cleanup(p.stop)
	if !testwait.Holds(4*time.Minute, time.Second, func() bool {
		select {
		case <-p.exited:
			return true
		default:
		}
		status, _, err := p.request(http.MethodGet, "/legion/v1/operator/claims", nil)
		return err == nil && status == http.StatusOK
	}) {
		return nil, fmt.Errorf("the %s daemon did not serve %s within 4 minutes; the end of its log:\n%s", name, url, p.tail(40))
	}
	select {
	case <-p.exited:
		return nil, fmt.Errorf("the %s daemon ended before it served; the end of its log:\n%s", name, p.tail(40))
	default:
	}
	return p, nil
}

func (p *moveProgram) tail(lines int) string {
	read, err := os.ReadFile(p.log)
	if err != nil {
		return err.Error()
	}
	all := strings.Split(strings.TrimSpace(string(read)), "\n")
	return strings.Join(all[max(0, len(all)-lines):], "\n")
}

func (p *moveProgram) stop() {
	select {
	case <-p.exited:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.exited:
	case <-time.After(3 * time.Minute):
		p.t.Errorf("the %s daemon did not end within 3 minutes of its SIGTERM; it is killed", p.name)
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.exited
	}
}

func (p *moveProgram) request(method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, p.url+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	return response.StatusCode, read, err
}
