//go:build e2e

// The world around the automatic-upgrade live proof (automatic_upgrade_live_test.go): the model
// stand-in every pod's Oh My Pi reaches, which scripts the implementer's acts in its workspace —
// a commit it does not push, a push, a read of which commits the workspace holds — and records
// every request whole; the run's own https git server, the origin every clone, fetch and push of
// the run reaches through the daemon's git_base_url and git_ca_file; and GitHub's REST stand-in,
// which answers the repository, its branches, files, trees and blobs from that server. The
// stand-in reads no word of a role prompt or a daemon message: which act a turn takes is the
// driver's queue, and an act that waits for the daemon's refusal waits on the store's record of it.
package daemon

import (
	"bytes"
	"cmp"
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

// upgradeHoldBound is the longest the stand-in holds an answer open for the driver
// (upgradeModel.let): it writes the answer's start at once and a ping every fifteen seconds while
// it holds, so the turn stays open as a long model answer does.
const upgradeHoldBound = 15 * time.Minute

// upgradeAction is one act the stand-in scripts for a turn of the implementer that a message
// opens; the follow-up a tool's result makes takes none.
type upgradeAction struct {
	// kind is "commit" (a new commit of work in the workspace, not pushed), "push" (the work to
	// the issue's branch on origin) or "verify" (which commits of held the workspace holds).
	kind string
	// n is the work's number of a commit.
	n int
	// held are the commits a commit (before it commits) and a verify read the workspace for.
	held []string
	// gate, where set, is what a turn must meet to take the act: a turn that opens while gate
	// answers false is answered with no tool, and the act stays queued.
	gate func() bool
	// holdTurn holds the turn that takes the act open, before the call, until the driver lets it
	// go (let), so the act is the answer to the message that opened that turn and lands only
	// once the driver has read what stood before it.
	holdTurn bool
	// holdEnd holds the turn open after the call's result, before the turn ends, until the driver
	// lets it go: the role is in a turn, so no release or round read of the pod passes over it as
	// quiet, until the driver has set up what the turn's end must meet.
	holdEnd bool
}

// upgradeRequest is one request the stand-in took.
type upgradeRequest struct {
	seq  int
	at   time.Time
	kind string
	// who is "implementer" or "controller" where the request's system prompt names that claim's
	// topic first (ownTopic), and "" for any other.
	who string
	// results are the tool results the request's last message carries, by tool call id: a
	// request with none opens a turn.
	results map[string]string
	toolUse string
	req     roleProfileMessages
	file    string
}

// opensTurn is whether the request is a turn a message opened, not a tool result's follow-up.
func (r *upgradeRequest) opensTurn() bool { return r.kind == "turn" && len(r.results) == 0 }

// upgradeModel is the stand-in.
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
	held     chan struct{}
	heldSeq  int
}

// serveUpgradeModel starts the stand-in on bind and names it at host, recording each request
// under dir. issue is the issue whose branch a push writes, and marker the run's word a commit's
// file holds.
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
		switch ownTopic(r.req.systemText(), func(token string) bool { return token == m.implementer || token == m.controller }) {
		case m.implementer:
			r.who = "implementer"
		case m.controller:
			r.who = "controller"
		}
		r.results = lastToolResults(r.req)
	}
	m.mu.Lock()
	m.seq++
	r.seq = m.seq
	m.requests = append(m.requests, r)
	m.mu.Unlock()
	r.file = filepath.Join(m.dir, fmt.Sprintf("%04d-%s-%s.json", r.seq, r.kind, cmp.Or(r.who, "other")))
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
		m.answerImplementer(w, r, model)
	}
}

// answerImplementer answers one turn request of the implementer: a tool result's follow-up keeps
// the result and ends the turn, held first where its act holds the end; a turn a message opened
// takes the queued act it meets, held first where the act holds the turn, and ends with no tool
// where none is due.
func (m *upgradeModel) answerImplementer(w http.ResponseWriter, r *upgradeRequest, model string) {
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
		if !holdEnd {
			streamAnthropicBlocks(w, model, "end_turn", ends)
			return
		}
		stream := anthropicHead(w, model)
		pingUntil(stream, m.hold(r.seq))
		anthropicTail(stream, "end_turn", ends)
		return
	}
	act, ok := m.next()
	if !ok {
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("Automatic upgrade proof: no act is due in this turn, and the workspace stays as it is."))
		return
	}
	id := fmt.Sprintf("upgrade_%s_%d", act.kind, r.seq)
	m.mu.Lock()
	m.issued[id] = act
	r.toolUse = id
	m.mu.Unlock()
	call := anthropicToolUse(id, "bash", map[string]any{"command": m.command(act)})
	if !act.holdTurn {
		streamAnthropicBlocks(w, model, "tool_use", call)
		return
	}
	stream := anthropicHead(w, model)
	if !pingUntil(stream, m.hold(r.seq)) {
		anthropicTail(stream, "end_turn", anthropicText("Automatic upgrade proof: the driver let this turn go past its bound, so it takes no act."))
		return
	}
	anthropicTail(stream, "tool_use", call)
}

// next takes the first queued act, where it has no gate or its gate answers true now; the gate's
// read runs outside the lock, so a slow store read holds no other request.
func (m *upgradeModel) next() (upgradeAction, bool) {
	m.mu.Lock()
	if len(m.queue) == 0 {
		m.mu.Unlock()
		return upgradeAction{}, false
	}
	act := m.queue[0]
	m.mu.Unlock()
	if act.gate != nil && !act.gate() {
		return upgradeAction{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queue = m.queue[1:]
	return act, true
}

// hold is the channel the answer to the request numbered seq waits on, which let closes.
func (m *upgradeModel) hold(seq int) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := make(chan struct{})
	m.held, m.heldSeq = held, seq
	return held
}

// enqueue adds act to the acts the implementer's next turns take.
func (m *upgradeModel) enqueue(act upgradeAction) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queue = append(m.queue, act)
}

// holding is the request whose answer the stand-in holds open, 0 for none.
func (m *upgradeModel) holding() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held == nil {
		return 0
	}
	return m.heldSeq
}

// let lets the answer the stand-in holds go.
func (m *upgradeModel) let() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held != nil {
		close(m.held)
		m.held, m.heldSeq = nil, 0
	}
}

// pingUntil writes a ping on stream every fifteen seconds until held is closed, and answers whether
// it was, or false once upgradeHoldBound has passed.
func pingUntil(stream *modelfake.Stream, held <-chan struct{}) bool {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	bound := time.After(upgradeHoldBound)
	for {
		select {
		case <-held:
			return true
		case <-bound:
			return false
		case <-ticker.C:
			stream.Ping()
		}
	}
}

// last is the number of the newest request.
func (m *upgradeModel) last() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seq
}

// since is every request of who after the one numbered seq.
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

// output is the result of the act the request numbered seq was answered with, and whether its
// result has come back.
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

// command is the shell command of act, run by the implementer's own bash tool in its workspace.
// Each line it prints that the driver reads starts with UPGRADE-.
func (m *upgradeModel) command(act upgradeAction) string {
	var lines []string
	lines = append(lines, `cd "${LEGION_WORKSPACE:-$PWD}" || exit 1`)
	for _, commit := range act.held {
		lines = append(lines, fmt.Sprintf(`echo "UPGRADE-HELD %s $(jj log --no-graph --limit 1 -r 'present(%s)' -T commit_id 2>&1)"`, commit, commit))
	}
	branch := claim.IssueBranch(m.issue)
	switch act.kind {
	case "commit":
		lines = append(lines,
			fmt.Sprintf(`printf '%%s\n' 'Automatic upgrade proof %s: work %d.' > automatic-upgrade-work-%d.txt`, m.marker, act.n, act.n),
			fmt.Sprintf(`jj commit -m 'Automatic upgrade proof: work %d' 2>&1`, act.n),
			fmt.Sprintf(`echo "UPGRADE-WORK %d $(jj log --no-graph --limit 1 -r @- -T commit_id 2>&1)"`, act.n))
	case "push":
		lines = append(lines,
			fmt.Sprintf(`jj bookmark track '%s@origin' 2>&1 || jj bookmark track '%s' --remote origin 2>&1 || true`, branch, branch),
			fmt.Sprintf(`jj bookmark set '%s' -r @- --allow-backwards 2>&1`, branch),
			fmt.Sprintf(`jj git push --bookmark '%s' 2>&1`, branch),
			fmt.Sprintf(`echo "UPGRADE-PUSHED $(jj log --no-graph --limit 1 -r 'present("%s"@origin)' -T commit_id 2>&1)"`, branch))
	}
	return strings.Join(lines, "\n")
}

// lastToolResults is each tool result the request's last message carries, by its call's id.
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

// carries is whether the request's messages hold the tool call id: the session the request is a
// turn of holds that call.
func (r *upgradeRequest) carries(id string) bool {
	for _, raw := range r.req.Messages {
		if bytes.Contains(raw, []byte(`"`+id+`"`)) {
			return true
		}
	}
	return false
}

// The lines a command prints that the driver reads.
var (
	upgradeWorkLine   = regexp.MustCompile(`UPGRADE-WORK (\d+) ([0-9a-f]{40})`)
	upgradeHeldLine   = regexp.MustCompile(`UPGRADE-HELD ([0-9a-f]{40}) ?([0-9a-f]{40})?`)
	upgradePushedLine = regexp.MustCompile(`UPGRADE-PUSHED ([0-9a-f]{40})`)
)

// workOf is the commit the output names for work n, "" where it names none.
func workOf(output string, n int) string {
	for _, match := range upgradeWorkLine.FindAllStringSubmatch(output, -1) {
		if match[1] == strconv.Itoa(n) {
			return match[2]
		}
	}
	return ""
}

// outputHolds is whether the output says the workspace holds commit.
func outputHolds(output, commit string) bool {
	for _, match := range upgradeHeldLine.FindAllStringSubmatch(output, -1) {
		if match[1] == commit {
			return match[2] == commit
		}
	}
	return false
}

// ---- the run's git server -----------------------------------------------------------------------

// upgradeOrigin is the run's own git server: git's http-backend over TLS, under a CA of the run's
// own, serving one bare repository at base/<owner>/<name> and taking pushes with no credential. It
// is the origin the daemon's git_base_url names, so every clone, fetch and push of the run reaches
// it, and the driver reads which commits it holds from the repository itself.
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

// serveUpgradeOrigin makes the bare repository with one commit on its default branch, writes the
// CA, and serves the repository on bind, named at host.
func serveUpgradeOrigin(t *testing.T, work, evidence, bind, host string, repo ghrepo.Repository) *upgradeOrigin {
	t.Helper()
	o := newUpgradeOrigin(t, work, evidence, repo, "main")
	o.must("", "init", "--quiet", "--bare", "--initial-branch", o.branch, o.bare)
	o.must(o.bare, "config", "http.receivepack", "true")
	seed := filepath.Join(work, "origin-seed")
	o.must("", "init", "--quiet", "--initial-branch", o.branch, seed)
	writeProofFile(t, filepath.Join(seed, "README.md"), "The automatic upgrade proof's repository.\n")
	o.must(seed, "add", "README.md")
	o.must(seed, "commit", "--quiet", "-m", "The automatic upgrade proof's repository")
	o.must(seed, "push", "--quiet", o.bare, o.branch)
	o.serve(bind, host)
	return o
}

// newUpgradeOrigin is the run's git server before it serves: its git, its home and its log under
// work and evidence, and the path of the bare repository of repo, whose default branch is branch,
// which the caller makes there before it calls serve.
func newUpgradeOrigin(t *testing.T, work, evidence string, repo ghrepo.Repository, branch string) *upgradeOrigin {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the run's git server runs git's http-backend, and no git is on PATH: %v", err)
	}
	o := &upgradeOrigin{t: t, git: git, home: filepath.Join(work, "origin-home"), root: filepath.Join(work, "origin"), repo: repo, branch: branch,
		log: evidenceFile(t, filepath.Join(evidence, "origin.log"))}
	o.bare = filepath.Join(o.root, repo.Owner(), repo.Name())
	if err := os.MkdirAll(o.home, 0o700); err != nil {
		t.Fatal(err)
	}
	return o
}

// serve writes the CA and serves o's bare repository on bind, named at host.
func (o *upgradeOrigin) serve(bind, host string) {
	t := o.t
	t.Helper()
	ip := net.ParseIP(host)
	if ip == nil {
		t.Fatalf("the run's host %q is no IP address, which the git server's certificate names", host)
	}
	ca, leaf := upgradeCertificates(t, ip)
	o.caFile = filepath.Join(filepath.Dir(o.home), "origin-ca.pem")
	writeProofFile(t, o.caFile, string(ca))
	backend := &cgi.Handler{Path: o.git, Root: "/git", Args: []string{"http-backend"},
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
}

// must runs git in dir ("" for none) with the run's own identity and no configuration of the
// host's, and answers its trimmed output; a failure fails the test.
func (o *upgradeOrigin) must(dir string, args ...string) string {
	o.t.Helper()
	out, err := o.try(dir, args...)
	if err != nil {
		o.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return out
}

// try runs git as `must` does and answers its output and error.
func (o *upgradeOrigin) try(dir string, args ...string) (string, error) {
	cmd := exec.Command(o.git, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Automatic upgrade proof", "GIT_AUTHOR_EMAIL=upgrade-proof@example.invalid",
		"GIT_COMMITTER_NAME=Automatic upgrade proof", "GIT_COMMITTER_EMAIL=upgrade-proof@example.invalid")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// head is the commit the branch name points at on origin, "" where origin has no such branch.
func (o *upgradeOrigin) head(name string) string {
	out, err := o.try("", "--git-dir="+o.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+name+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

// holds is each branch of origin that reaches commit, none where origin lacks it.
func (o *upgradeOrigin) holds(commit string) []string {
	out, err := o.try("", "--git-dir="+o.bare, "for-each-ref", "--contains", commit, "--format=%(refname)", "refs/heads")
	if err != nil || out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// setBranch points the branch name at commit on origin, making it where it is missing.
func (o *upgradeOrigin) setBranch(name, commit string) {
	o.must("", "--git-dir="+o.bare, "update-ref", "refs/heads/"+name, commit)
}

// serveGitHub is GitHub's REST root as the daemon reads it, from the run's git server: the
// repository and its default branch, each branch's head, the create of a branch (on the git
// server itself, so the issue's pod fetches it), a file's bytes at a commit, a tree and a blob as
// the daemon reads a repository role file and the controller's skills, and a GraphQL root that
// knows no pull request. Every other request is logged and answered 404.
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

// gitBytes is git's standard output untrimmed, since a file's or a blob's bytes are its answer.
func (o *upgradeOrigin) gitBytes(args ...string) ([]byte, error) {
	cmd := exec.Command(o.git, append([]string{"--git-dir=" + o.bare}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	return cmd.Output()
}

func notFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

// serveBlob answers the blob object names, or the file at path in the commit object names where
// path is named, in its own bytes where the request asks for GitHub's raw media type, as the
// daemon's reads do, and otherwise as GitHub's JSON of it, with the bytes in base64. object is a
// full commit or blob id, as every read of the daemon's names one.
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

// serveTree answers the tree sha names, a commit's root tree for a commit, each entry's path, mode,
// type and sha as GitHub lists it, and with recursive every entry below it, a tree before what it
// holds.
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

// upgradeHostIP is the address this process reaches the kind network at, which the script names
// (LEGION_E2E_HOST) from docker's own record of the driver's container.
func upgradeHostIP(t *testing.T) string {
	t.Helper()
	host := roleProfileEnv(t, "LEGION_E2E_HOST")
	if net.ParseIP(host) == nil {
		t.Fatalf("LEGION_E2E_HOST %q is no IP address", host)
	}
	return host
}
