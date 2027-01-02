//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

const (
	archOwner        = "scratch"
	archArchitectAPI = "arch-architect"
	archWorkerAPI    = "arch-worker"
)

type archOptions struct {
	repos []archRepoSpec
	panes []string
}

type archWorld struct {
	*rig
	opts                   archOptions
	stand                  *archStandin
	repos                  []*archRepo
	github, architectModel string
	mu                     sync.Mutex
	routes                 map[claim.Token]string
}
type archRepoSpec struct {
	name  string
	files map[string]string
}
type archRepo struct {
	name string
	git  *githubtest.GitRepo
}

// full is the repository's owner/name.
func (repo *archRepo) full() string { return archOwner + "/" + repo.name }
func (w *archWorld) setupRepositories() {
	t := w.t
	var config strings.Builder
	config.WriteString("[user]\n\tname = Scratch agent\n\temail = agent@scratch.invalid\n")
	for _, spec := range w.opts.repos {
		repo := &archRepo{name: spec.name, git: githubtest.GitRepository(t, archOwner, spec.name, "main")}
		repo.git.Commit(t, "main", spec.files, "The repository's first state")
		w.repos = append(w.repos, repo)
		bare := "file://" + repo.git.Dir()
		fmt.Fprintf(&config, "[url %q]\n\tinsteadOf = https://github.com/%s/%s.git\n\tinsteadOf = https://github.com/%s/%s\n\tinsteadOf = git@github.com:%s/%s.git\n",
			bare, archOwner, spec.name, archOwner, spec.name, archOwner, spec.name)
	}
	writeProofFile(t, filepath.Join(w.home, ".gitconfig"), config.String())
	w.github = githubtest.Server(t, githubtest.Spec{Handle: func(rw http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		for _, repo := range w.repos {
			prefix := "/repos/" + repo.full()
			if req.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/contents/") {
				w.serveContents(rw, req, repo, strings.TrimPrefix(path, prefix+"/contents/"))
				return
			}
			if repo.git.Handler(rw, req) {
				return
			}
		}
		rw.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodPost && path == "/graphql" {
			_, _ = io.WriteString(rw, `{"data":{"repository":{"pullRequest":null}}}`)
			return
		}
		rw.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(rw, `{"message":"Not Found"}`)
	}})
}

// serveContents answers a file's bytes at a commit as GitHub's contents route answers a raw read:
// the file at ref (the default branch where none is named), 404 where the commit holds none.
func (w *archWorld) serveContents(rw http.ResponseWriter, req *http.Request, repo *archRepo, file string) {
	ref := req.URL.Query().Get("ref")
	if ref == "" {
		ref = "main"
	}
	out, err := repoShow(repo, ref, file)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(rw, `{"message":"Not Found"}`)
		return
	}
	rw.Header().Set("Content-Type", "application/vnd.github.raw")
	_, _ = rw.Write(out)
}

// clone makes dir a clone of repo at main, with its origin at the repository's GitHub address,
// which every pane's git reads as the bare repository: the working directory an issue's roles
// share. A jj on PATH colocates a jj repository with it, as an issue pod's workspace is one.
func (w *archWorld) clone(repo *archRepo, dir string) {
	t := w.t
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) {
		command := exec.Command(name, args...)
		command.Env = append(os.Environ(), "HOME="+w.home, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run("git", "clone", "-q", "https://github.com/"+repo.full()+".git", dir)
	if _, err := exec.LookPath("jj"); err == nil {
		run("jj", "git", "init", "--colocate", dir)
	}
}

type archIssue struct {
	Key              string   `json:"key"`
	Title            string   `json:"title"`
	Status           string   `json:"status"`
	Priority         *int     `json:"priority"`
	ResolvedPriority *int     `json:"resolved_priority"`
	Labels           []string `json:"labels"`
	Parent           *string  `json:"parent"`
	Primary          string   `json:"primary_artifact_id"`
	Repo             string   `json:"repo"`
	CreatedBy        any      `json:"created_by"`
	Rank             string   `json:"rank"`
	LastSeq          int64    `json:"last_seq"`
	Plan             string   `json:"plan_artifact_id"`
}

func (w *archWorld) setupModels(work string) {
	t := w.t
	agent := filepath.Join(w.home, ".omp", "profiles", w.profile, "agent")
	models, err := os.ReadFile(filepath.Join(agent, "models.yml"))
	if err != nil {
		t.Fatalf("read the rig's models.yml: %v", err)
	}
	panes := append([]string{"worker"}, w.opts.panes...)
	providers := w.stand.provider(archArchitectAPI, "architect")
	for _, pane := range panes {
		providers += w.stand.provider(archPaneAPI(pane), pane)
	}
	text := string(models)
	w.architectModel = standinModel(archArchitectAPI)
	writeProofFile(t, filepath.Join(agent, "models.yml"), text+providers)
	enabled := "  - " + w.model + "\n  - " + standinModel(archArchitectAPI) + "\n"
	for _, pane := range panes {
		enabled += "  - " + standinModel(archPaneAPI(pane)) + "\n"
	}
	writeProofFile(t, filepath.Join(agent, "config.yml"), "# Written by architect_world_live_test.go.\nenabledModels:\n"+enabled+"startup:\n  setupWizard: false\n")
	overlays := filepath.Join(work, "arch-overlays")
	if err := os.MkdirAll(overlays, 0o700); err != nil {
		t.Fatal(err)
	}
	architect := filepath.Join(overlays, "architect.yml")
	writeRoleOverlay(t, architect, w.architectModel)
	files := map[string]string{}
	for _, pane := range panes {
		files[pane] = filepath.Join(overlays, pane+".yml")
		writeRoleOverlay(t, files[pane], standinModel(archPaneAPI(pane)))
	}
	w.rt.overlays = func(token claim.Token) []string {
		w.mu.Lock()
		defer w.mu.Unlock()
		if pane, ok := w.routes[token]; ok {
			return []string{files[pane]}
		}
		return []string{architect}
	}
}

// archPaneAPI is the stand-in's provider for pane: archWorkerAPI for the worker, arch-<pane>
// for a driver's own.
func archPaneAPI(pane string) string {
	if pane == "worker" {
		return archWorkerAPI
	}
	return "arch-" + pane
}

// worker routes token's pane to the stand-in's worker provider.
func (w *archWorld) worker(token claim.Token) { w.route(token, "worker") }

// route gives token's pane the stand-in's pane, a driver's own (archOptions.panes) or worker.
func (w *archWorld) route(token claim.Token, pane string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[token] = pane
}

// boot boots the daemon over the rig, with the GitHub stand-in as its GitHub.
func (w *archWorld) boot() {
	w.bootWith(func(o *overrides) { o.githubAPI = w.github })
}
func archHead(text string, n int) string {
	text = strings.TrimSpace(text)
	if len(text) > n {
		text = text[:n]
	}
	return text
}

// ---- the stand-in --------------------------------------------------------------------------------

// archRequest is one Messages request a pane sent the stand-in, as a policy reads
// it: its pane (the provider's path), its kind, its body's size in bytes, its system prompt, its
// user text, and every tool call the conversation holds with each call's result.
//
// first is the conversation's opening, every user message before its first assistant message:
// Oh My Pi sends a session's reminder as a user message of its own, so a pane's task or a
// subagent's assignment is the second message of the opening, never the first. last is the newest
// user message, and recent every user message after the last assistant message, which is what the
// turn answers: Envoy messages that arrive together come as messages of their own, so the one a
// policy waits for need not be the newest.
type archRequest struct {
	n      int
	pane   string
	kind   string
	at     time.Time
	bytes  int
	system string
	first  string
	last   string
	recent string
	calls  []archCall
	answer string
}

// archCall is one tool call a conversation holds, and its result where the conversation holds
// one.
type archCall struct {
	id, name string
	input    map[string]any
	result   string
	answered bool
}

// called is how many calls of tool the conversation holds.
func (req *archRequest) called(tool string) int {
	n := 0
	for _, call := range req.calls {
		if call.name == tool {
			n++
		}
	}
	return n
}

// archAnswer is one answer of the stand-in: a text that ends the turn, or one tool call.
type archAnswer struct {
	text  string
	tool  string
	input map[string]any
}

// archSay ends the turn with text.
func archSay(text string) archAnswer { return archAnswer{text: text} }

// archTool calls tool with input, its intent named as every Oh My Pi tool takes one.
func archTool(tool string, input map[string]any) archAnswer {
	if _, ok := input["i"]; !ok {
		input["i"] = "Running the scratch check's step"
	}
	return archAnswer{tool: tool, input: input}
}

// archStandin is the stand-in every pane of the run takes its turns from: each pane's provider is
// a path of its own (/architect, /worker, or a driver's own pane), each answered by the driver's
// policy for it.
type archStandin struct {
	t      *testing.T
	url    string
	dir    string
	mu     sync.Mutex
	seen   []*archRequest
	policy map[string]func(*archRequest) archAnswer
}

func newArchStandin(t *testing.T, dir string) *archStandin {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := &archStandin{t: t, dir: dir, policy: map[string]func(*archRequest) archAnswer{}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stand-in: %v", err)
	}
	server := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); s.writeIndex() })
	s.url = "http://" + listener.Addr().String()
	return s
}

// provider is the models.yml entry of the provider name at the stand-in's path.
func (s *archStandin) provider(name, path string) string {
	return standinProviderEntry(name, s.url+"/"+path, true)
}

// set makes policy the answer of every turn of pane.
func (s *archStandin) set(pane string, policy func(*archRequest) archAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policy[pane] = policy
}

func (s *archStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	pane, rest, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
	body, _ := io.ReadAll(req.Body)
	if req.Method != http.MethodPost || !strings.HasSuffix(rest, "v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		} else {
			_, _ = io.WriteString(w, `{"data":[]}`)
		}
		return
	}
	got := parseArchRequest(pane, body)
	s.mu.Lock()
	got.n = len(s.seen) + 1
	s.seen = append(s.seen, got)
	policy := s.policy[pane]
	s.mu.Unlock()
	if err := os.WriteFile(filepath.Join(s.dir, fmt.Sprintf("%04d-%s-%s.json", got.n, pane, got.kind)), body, 0o600); err != nil {
		s.t.Errorf("keep the stand-in's request %d: %v", got.n, err)
	}
	answer := archSay("DONE")
	switch {
	case got.kind == "summary":
		answer = archSay("The session so far, written as text: the turns before this one ran the scratch check's steps.")
	case got.kind == "side":
		answer = archSay("PROCEEDING")
	case got.kind == "aux":
		answer = archSay("ANSWERED")
	case policy != nil:
		answer = policy(got)
	}
	provider := archArchitectAPI
	if pane != "architect" {
		provider = archPaneAPI(pane)
	}
	written := answer.text
	switch {
	case answer.tool != "":
		streamAnthropicToolUse(w, provider, fmt.Sprintf("toolu_arch_%d", got.n), answer.tool, answer.input)
		encoded, _ := json.Marshal(answer.input)
		written = answer.tool + " " + string(encoded)
	default:
		streamAnthropicText(w, provider, answer.text)
	}
	s.mu.Lock()
	got.answer = written
	s.mu.Unlock()
}

// parseArchRequest reads one Messages request's body.
func parseArchRequest(pane string, body []byte) *archRequest {
	got := &archRequest{pane: pane, at: time.Now(), bytes: len(body), kind: "turn"}
	switch {
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		got.kind = "summary"
	case isSideQuestion(string(body)):
		got.kind = "side"
	case bytes.Contains(body, []byte("The agent under review runs with this system prompt")) || bytes.Contains(body, []byte("Compress into one routing hint")):
		got.kind = "aux"
	}
	var request struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil {
		return got
	}
	got.system, _ = contentText(request.System)
	byID := map[string]int{}
	// replied is whether an assistant message has come; opening and recent are the user texts
	// before the first assistant message and after the last one.
	replied := false
	var opening, recent []string
	for _, message := range request.Messages {
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     map[string]any  `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
		}
		var text strings.Builder
		var plain string
		if json.Unmarshal(message.Content, &plain) == nil {
			text.WriteString(plain)
		} else {
			_ = json.Unmarshal(message.Content, &blocks)
		}
		for _, block := range blocks {
			switch block.Type {
			case "text":
				text.WriteString(block.Text)
			case "tool_use":
				byID[block.ID] = len(got.calls)
				// Oh My Pi replays some of its own tools under a leading underscore (`_task`).
				got.calls = append(got.calls, archCall{id: block.ID, name: strings.TrimLeft(block.Name, "_"), input: block.Input})
			case "tool_result":
				result, _ := contentText(block.Content)
				if i, ok := byID[block.ToolUseID]; ok {
					got.calls[i].result, got.calls[i].answered = result, true
				}
				text.WriteString(result)
			}
		}
		if message.Role != "user" {
			replied, recent = true, nil
			continue
		}
		got.last = text.String()
		if got.last == "" {
			continue
		}
		if !replied {
			opening = append(opening, got.last)
		}
		recent = append(recent, got.last)
	}
	got.first, got.recent = strings.Join(opening, "\n\n"), strings.Join(recent, "\n\n")
	return got
}

// seenOf is every request of pane the stand-in took so far.
func (s *archStandin) seenOf(pane string) []*archRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*archRequest
	for _, got := range s.seen {
		if got.pane == pane {
			out = append(out, got)
		}
	}
	return out
}

// writeIndex writes model-requests/index.jsonl: one line per request.
func (s *archStandin) writeIndex() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines bytes.Buffer
	for _, got := range s.seen {
		line, _ := json.Marshal(map[string]any{"n": got.n, "pane": got.pane, "kind": got.kind, "at": got.at.UTC().Format(time.RFC3339Nano),
			"bytes": got.bytes, "first": archHead(got.first, 200), "last": archHead(got.last, 300), "answer": archHead(got.answer, 300)})
		lines.Write(append(line, '\n'))
	}
	if err := os.WriteFile(filepath.Join(s.dir, "index.jsonl"), lines.Bytes(), 0o600); err != nil {
		s.t.Errorf("keep the stand-in's request index: %v", err)
	}
}

func repoShow(repo *archRepo, ref, file string) ([]byte, error) {
	return exec.Command("git", "--git-dir", repo.git.Dir(), "show", ref+":"+file).Output()
}
