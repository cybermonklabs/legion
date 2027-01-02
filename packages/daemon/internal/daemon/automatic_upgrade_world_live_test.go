//go:build e2e

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
)

const upgradeHoldBound = 15 * time.Minute

type upgradeAction struct {
	kind          string
	held          []string
	holdEnd       bool
	publishAll    bool
	discardCommit string
	command       string
	dispatchURL   string
	background    bool
}

type upgradeRequest struct {
	seq     int
	at      time.Time
	kind    string
	who     string
	results map[string]string
	toolUse string
	req     roleProfileMessages
	file    string
}

func (r *upgradeRequest) opensTurn() bool { return r.kind == "turn" && len(r.results) == 0 }

type upgradeModel struct {
	t                       *testing.T
	url                     string
	dir                     string
	issue                   string
	marker                  string
	implementer, controller string

	mu       sync.Mutex
	seq      int
	requests []*upgradeRequest
	queue    []upgradeAction
	issued   map[string]upgradeAction
	outputs  map[string]string
	held     chan *upgradeAction
	heldSeq  int
}

func serveUpgradeModel(t *testing.T, bind, host, dir, issue, marker, implementer, controller string) *upgradeModel {
	t.Helper()
	m := &upgradeModel{t: t, dir: dir, issue: issue, marker: marker, implementer: implementer, controller: controller,
		issued: map[string]upgradeAction{}, outputs: map[string]string{}}
	m.url = serveRoleProfileHTTP(t, bind, host, m)
	return m
}

func (m *upgradeModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	r := &upgradeRequest{at: time.Now()}
	switch {
	case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
		r.kind = "count"
	case json.Unmarshal(body, &r.req) != nil:
		r.kind = "unreadable"
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		r.kind = "summary"
	case bytes.Contains(body, []byte(roleProfileSkillHintMarker)):
		r.kind = "hint"
	case isSideQuestion(string(body)):
		r.kind = "side"
	default:
		r.kind = "turn"
	}
	if r.kind == "turn" {
		r.who = m.roleOf(r.req.systemText())
		r.results = lastToolResults(r.req)
	}
	m.mu.Lock()
	m.seq++
	r.seq = m.seq
	r.file = filepath.Join(m.dir, fmt.Sprintf("%04d-%s-%s.json", r.seq, r.kind, cmp.Or(r.who, "other")))
	m.requests = append(m.requests, r)
	m.mu.Unlock()
	_ = os.WriteFile(r.file, body, 0o644)
	model := cmp.Or(r.req.Model, roleProfileModel)
	switch {
	case r.kind == "count":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
	case r.kind == "summary":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("The session so far: the task, what was done and what is still open."))
	case r.kind == "hint":
		streamAnthropicBlocks(w, model, "max_tokens", anthropicText(""))
	case r.kind == "side":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("PROCEEDING"))
	case r.who != "implementer":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("Automatic upgrade proof: the request is recorded."))
	default:
		m.answerImplementer(req.Context(), w, r, model)
	}
}

func (m *upgradeModel) roleOf(system string) string {
	if strings.TrimSpace(system) == "" {
		return ""
	}
	switch ownTopic(system, func(token string) bool { return strings.HasPrefix(token, m.implementer) || token == m.controller }) {
	case m.implementer:
		return "implementer"
	case m.controller, "":
		return "controller"
	}
	return ""
}

func (m *upgradeModel) answerImplementer(ctx context.Context, w http.ResponseWriter, r *upgradeRequest, model string) {
	if !r.opensTurn() {
		holdEnd := false
		m.mu.Lock()
		for id, text := range r.results {
			if act, ours := m.issued[id]; ours {
				m.outputs[id] = text
				holdEnd = holdEnd || act.holdEnd
			}
		}
		m.mu.Unlock()
		ends := anthropicText("Automatic upgrade proof: the command ran, and the turn ends here.")
		var held <-chan *upgradeAction
		if holdEnd {
			held = m.hold(r.seq)
		}
		if held == nil {
			streamAnthropicBlocks(w, model, "end_turn", ends)
			return
		}
		defer m.clearHold(r.seq)
		stream := anthropicHead(w, model)
		if act := pingUntil(ctx, stream, held); act != nil {
			anthropicTail(stream, "tool_use", m.tool(r, *act))
			return
		}
		anthropicTail(stream, "end_turn", ends)
		return
	}
	act, ok := m.next()
	if !ok {
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("Automatic upgrade proof: no act is due in this turn, and the workspace stays as it is."))
		return
	}
	streamAnthropicBlocks(w, model, "tool_use", m.tool(r, act))
}

func (m *upgradeModel) tool(r *upgradeRequest, act upgradeAction) anthropicBlock {
	id := fmt.Sprintf("upgrade_%s_%d", act.kind, r.seq)
	m.mu.Lock()
	m.issued[id] = act
	r.toolUse = id
	m.mu.Unlock()
	input := map[string]any{"command": m.command(act)}
	if act.background {
		input["async"] = true
	}
	return anthropicToolUse(id, "bash", input)
}

func (m *upgradeModel) next() (upgradeAction, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.queue) == 0 {
		return upgradeAction{}, false
	}
	act := m.queue[0]
	m.queue = m.queue[1:]
	return act, true
}

func (m *upgradeModel) hold(seq int) <-chan *upgradeAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.heldSeq != 0 {
		return nil
	}
	m.held, m.heldSeq = make(chan *upgradeAction, 1), seq
	return m.held
}

func (m *upgradeModel) clearHold(seq int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.heldSeq == seq {
		m.held, m.heldSeq = nil, 0
	}
}

func (m *upgradeModel) enqueue(act upgradeAction) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queue = append(m.queue, act)
}

func (m *upgradeModel) holding() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held == nil {
		return 0
	}
	return m.heldSeq
}

func (m *upgradeModel) holdingResult(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held != nil {
		if _, found := m.requests[m.heldSeq-1].results[id]; found {
			return m.heldSeq
		}
	}
	return 0
}

func (m *upgradeModel) let(seq int, action *upgradeAction) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held == nil || m.heldSeq != seq {
		return false
	}
	select {
	case m.held <- action:
		return true
	default:
		return false
	}
}

func pingUntil(ctx context.Context, stream *modelfake.Stream, held <-chan *upgradeAction) *upgradeAction {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	bound := time.After(upgradeHoldBound)
	for {
		select {
		case action := <-held:
			return action
		case <-ctx.Done():
			return nil
		case <-bound:
			return nil
		case <-ticker.C:
			stream.Ping()
		}
	}
}

func (m *upgradeModel) last() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seq
}

func (m *upgradeModel) since(seq int, who string) []*upgradeRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*upgradeRequest
	for _, r := range m.requests {
		if r.seq > seq && r.who == who {
			out = append(out, r)
		}
	}
	return out
}

func (m *upgradeModel) output(seq int) (string, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.requests {
		if r.seq == seq && r.toolUse != "" {
			text, ok := m.outputs[r.toolUse]
			return r.toolUse, text, ok
		}
	}
	return "", "", false
}

func (m *upgradeModel) command(act upgradeAction) string {
	if act.command != "" {
		return act.command
	}
	var lines []string
	lines = append(lines, `cd "${LEGION_WORKSPACE:-$PWD}" || exit 1`)
	for _, commit := range act.held {
		if commit == act.discardCommit {
			lines = append(lines, fmt.Sprintf(`jj --ignore-immutable abandon -r '%s' || exit 1`, commit), `echo UPGRADE-DISCARDED`)
		}
		lines = append(lines,
			fmt.Sprintf(`held=$(jj log --no-graph --limit 1 -r '::@ & present(%s)' -T commit_id) || exit 1`, commit),
			fmt.Sprintf(`printf 'UPGRADE-ANCESTRY %s %%s\n' "${held:-absent}"`, commit))
	}
	switch act.kind {
	case "commit":
		lines = append(lines, m.commit(0), m.push(), m.commit(1))
		if act.publishAll {
			lines = append(lines, m.push())
		}
		if act.dispatchURL != "" {
			lines = append(lines,
				fmt.Sprintf(`if [ "${DISPATCH_URL:-}" != %s ]; then echo UPGRADE-ASK-ENDPOINT-MISMATCH; exit 1; fi`, shellQuote(act.dispatchURL)),
				fmt.Sprintf(`if output=$(dispatch ask --issue %s --question %s 2>&1); then :; else
  status=$?
  for reason in BROKER_TOKEN_NOT_ACTIVE DPOP_PROOF_REQUIRED invalid_grant invalid_scope; do
    case "$output" in *"$reason"*) printf 'UPGRADE-ASK-REFUSAL %%s\n' "$reason" ;; esac
  done
  printf 'UPGRADE-ASK-COMMAND-FAILED %%s\n' "$status"
  exit "$status"
fi`, shellQuote(m.issue), shellQuote(upgradeAskQuestion)),
				`printf 'UPGRADE-ASK-OPENED\n'`)
		}
	case "successor":
		lines = append(lines, `printf 'UPGRADE-POD-UID %s\n' "${POD_UID:?the provider tool has no pod UID}"`)
	}
	return strings.Join(lines, "\n")
}

func (m *upgradeModel) commit(n int) string {
	return strings.Join([]string{
		fmt.Sprintf(`printf '%%s\n' 'Automatic upgrade proof %s: work %d.' > automatic-upgrade-work-%d.txt || exit 1`, m.marker, n, n),
		fmt.Sprintf(`jj commit -m 'Automatic upgrade proof: work %d' || exit 1`, n),
		`committed=$(jj log --no-graph --limit 1 -r @- -T commit_id) || exit 1`,
		fmt.Sprintf(`printf 'UPGRADE-WORK %d %%s\n' "$committed"`, n),
	}, "\n")
}

func (m *upgradeModel) push() string {
	branch := claim.IssueBranch(m.issue)
	return fmt.Sprintf("jj bookmark set '%[1]s' -r @- && jj git push --bookmark '%[1]s' --remote origin || exit 1", branch)
}

func lastToolResults(req roleProfileMessages) map[string]string {
	results := map[string]string{}
	if len(req.Messages) == 0 {
		return results
	}
	var message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(req.Messages[len(req.Messages)-1], &message) != nil || message.Role != "user" {
		return results
	}
	var blocks []struct {
		Type      string `json:"type"`
		ToolUseID string `json:"tool_use_id"`
	}
	if json.Unmarshal(message.Content, &blocks) != nil {
		return results
	}
	for _, block := range blocks {
		if block.Type != "tool_result" {
			continue
		}
		text, _, _ := req.toolResult(block.ToolUseID)
		results[block.ToolUseID] = text
	}
	return results
}

func (r *upgradeRequest) carries(id string) bool {
	for _, raw := range r.req.Messages {
		if bytes.Contains(raw, []byte(`"`+id+`"`)) {
			return true
		}
	}
	return false
}

var (
	upgradeWorkLine     = regexp.MustCompile(`UPGRADE-WORK (\d+) ([0-9a-f]{40})`)
	upgradeAncestryLine = regexp.MustCompile(`(?m)^UPGRADE-ANCESTRY ([0-9a-f]{40}) (absent|[0-9a-f]{40})$`)
)

func workOf(output string, n int) string {
	for _, match := range upgradeWorkLine.FindAllStringSubmatch(output, -1) {
		if match[1] == strconv.Itoa(n) {
			return match[2]
		}
	}
	return ""
}

func upgradeAncestry(output, commit string) string {
	for _, match := range upgradeAncestryLine.FindAllStringSubmatch(output, -1) {
		if match[1] == commit {
			return match[2]
		}
	}
	return ""
}

type upgradeOrigin struct {
	t            *testing.T
	git          string
	home         string
	root, bare   string
	repo         ghrepo.Repository
	branch       string
	base, caFile string
	log          *os.File
	logMu        sync.Mutex
}

func serveUpgradeOrigin(t *testing.T, work, evidence, bind, host string, repo ghrepo.Repository) *upgradeOrigin {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the run's git server runs git's http-backend, and no git is on PATH: %v", err)
	}
	o := &upgradeOrigin{t: t, git: git, home: filepath.Join(work, "origin-home"), root: filepath.Join(work, "origin"), repo: repo, branch: "main",
		log: evidenceFile(t, filepath.Join(evidence, "origin.log"))}
	o.bare = filepath.Join(o.root, repo.Owner(), repo.Name())
	if err := os.MkdirAll(o.home, 0o700); err != nil {
		t.Fatal(err)
	}
	o.must("", "init", "--quiet", "--bare", "--initial-branch", o.branch, o.bare)
	o.must(o.bare, "config", "http.receivepack", "true")
	seed := filepath.Join(work, "origin-seed")
	o.must("", "init", "--quiet", "--initial-branch", o.branch, seed)
	writeProofFile(t, filepath.Join(seed, "README.md"), "The automatic upgrade proof's repository.\n")
	o.must(seed, "add", "README.md")
	o.must(seed, "commit", "--quiet", "-m", "The automatic upgrade proof's repository")
	o.must(seed, "push", "--quiet", o.bare, o.branch)
	ip := net.ParseIP(host)
	if ip == nil {
		t.Fatalf("the run's host %q is no IP address, which the git server's certificate names", host)
	}
	ca, leaf := upgradeCertificates(t, ip)
	o.caFile = filepath.Join(work, "origin-ca.pem")
	writeProofFile(t, o.caFile, string(ca))
	backend := &cgi.Handler{Path: git, Root: "/git", Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + o.root, "GIT_HTTP_EXPORT_ALL=1", "HOME=" + o.home, "GIT_CONFIG_NOSYSTEM=1"}}
	listener, err := net.Listen("tcp", net.JoinHostPort(bind, "0"))
	if err != nil {
		t.Fatalf("listen for the git server on %s: %v", bind, err)
	}
	server := &http.Server{ReadHeaderTimeout: 30 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{leaf}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			recorded := &answerStatus{ResponseWriter: w, status: http.StatusOK}
			backend.ServeHTTP(recorded, req)
			o.logMu.Lock()
			defer o.logMu.Unlock()
			_, _ = fmt.Fprintf(o.log, "%s %s %s?%s %d (%s)\n", time.Now().UTC().Format(time.RFC3339), req.Method, req.URL.Path, req.URL.RawQuery,
				recorded.status, req.RemoteAddr)
		})}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = server.Close() })
	o.base = "https://" + net.JoinHostPort(host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)) + "/git"
	return o
}

func (o *upgradeOrigin) must(dir string, args ...string) string {
	o.t.Helper()
	out, err := o.try(dir, args...)
	if err != nil {
		o.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return out
}

func (o *upgradeOrigin) try(dir string, args ...string) (string, error) {
	cmd := exec.Command(o.git, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Automatic upgrade proof", "GIT_AUTHOR_EMAIL=upgrade-proof@example.invalid",
		"GIT_COMMITTER_NAME=Automatic upgrade proof", "GIT_COMMITTER_EMAIL=upgrade-proof@example.invalid")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (o *upgradeOrigin) head(name string) string {
	out, err := o.try("", "--git-dir="+o.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+name+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

func (o *upgradeOrigin) setBranch(name, commit string) {
	o.must("", "--git-dir="+o.bare, "update-ref", "refs/heads/"+name, commit)
}

func (o *upgradeOrigin) serveGitHub(evidence string) string {
	t := o.t
	repoPath := "/repos/" + o.repo.String()
	log := evidenceFile(t, filepath.Join(evidence, "github.log"))
	var mu sync.Mutex
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		mu.Lock()
		_, _ = fmt.Fprintf(log, "%s %s %s\n", time.Now().UTC().Format(time.RFC3339), req.Method, req.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodPost && path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case req.Method == http.MethodGet && path == repoPath:
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":%q,"private":false}`, o.repo.String(), o.branch)
		case req.Method == http.MethodGet && strings.HasPrefix(path, repoPath+"/git/ref/heads/"):
			name := strings.TrimPrefix(path, repoPath+"/git/ref/heads/")
			head := o.head(name)
			if head == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q,"type":"commit"}}`, "refs/heads/"+name, head)
		case req.Method == http.MethodPost && path == repoPath+"/git/refs":
			var create struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			}
			if json.NewDecoder(req.Body).Decode(&create) != nil || !strings.HasPrefix(create.Ref, "refs/heads/") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Invalid request"}`)
				return
			}
			name := strings.TrimPrefix(create.Ref, "refs/heads/")
			if o.head(name) != "" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Reference already exists"}`)
				return
			}
			if _, err := o.try("", "--git-dir="+o.bare, "update-ref", create.Ref, create.SHA); err != nil {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Object does not exist"}`)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q,"type":"commit"}}`, create.Ref, create.SHA)
		case req.Method == http.MethodGet && strings.HasPrefix(path, repoPath+"/contents/"):
			o.serveBlob(w, req, req.URL.Query().Get("ref"), strings.TrimPrefix(path, repoPath+"/contents/"))
		case req.Method == http.MethodGet && strings.HasPrefix(path, repoPath+"/git/blobs/"):
			o.serveBlob(w, req, strings.TrimPrefix(path, repoPath+"/git/blobs/"), "")
		case req.Method == http.MethodGet && strings.HasPrefix(path, repoPath+"/git/trees/"):
			o.serveTree(w, strings.TrimPrefix(path, repoPath+"/git/trees/"), req.URL.Query().Get("recursive") != "")
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

var upgradeObjectID = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (o *upgradeOrigin) gitBytes(args ...string) ([]byte, error) {
	cmd := exec.Command(o.git, append([]string{"--git-dir=" + o.bare}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	return cmd.Output()
}

func notFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

func (o *upgradeOrigin) serveBlob(w http.ResponseWriter, req *http.Request, object, path string) {
	if !upgradeObjectID.MatchString(object) || strings.HasPrefix(path, "/") {
		notFound(w)
		return
	}
	name := object
	if path != "" {
		name = object + ":" + path
	}
	out, err := o.gitBytes("cat-file", "blob", name)
	if err != nil {
		notFound(w)
		return
	}
	if strings.Contains(req.Header.Get("Accept"), "raw") {
		w.Header().Set("Content-Type", "application/vnd.github.raw")
		_, _ = w.Write(out)
		return
	}
	answer := map[string]any{"encoding": "base64", "size": len(out), "content": base64.StdEncoding.EncodeToString(out)}
	if path != "" {
		answer["type"], answer["path"], answer["name"] = "file", path, path[strings.LastIndexByte(path, '/')+1:]
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (o *upgradeOrigin) serveTree(w http.ResponseWriter, sha string, recursive bool) {
	if !upgradeObjectID.MatchString(sha) {
		notFound(w)
		return
	}
	args := []string{"ls-tree"}
	if recursive {
		args = append(args, "-r", "-t")
	}
	out, err := o.gitBytes(append(args, "--end-of-options", sha+"^{tree}")...)
	if err != nil {
		notFound(w)
		return
	}
	entries := []map[string]string{}
	for line := range strings.Lines(string(out)) {
		meta, file, cut := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		fields := strings.Fields(meta)
		if !cut || len(fields) != 3 {
			continue
		}
		entries = append(entries, map[string]string{"path": file, "mode": fields[0], "type": fields[1], "sha": fields[2]})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "tree": entries, "truncated": false})
}

func upgradeHostIP(t *testing.T) string {
	t.Helper()
	host := roleProfileEnv(t, "LEGION_E2E_HOST")
	if net.ParseIP(host) == nil {
		t.Fatalf("LEGION_E2E_HOST %q is no IP address", host)
	}
	return host
}

type answerStatus struct {
	http.ResponseWriter
	status int
}

func (a *answerStatus) WriteHeader(code int) {
	a.status = code
	a.ResponseWriter.WriteHeader(code)
}
