// Command standin is a GitHub stand-in that outlives any one daemon: a single-node run of a
// staging scenario (scripts/e2e/plugin-resend-single-node.sh) points two daemon builds in turn at it
// (internal/stagefault's GitHubVariable), and every pane's gh at its socket (cmd/ghshim), so the run
// reaches no real GitHub.
//
// It serves one repository, githubtest.GitRepository's fake over a real bare repository, on a TCP
// port of loopback and on a unix socket, and answers beside it a file's bytes at a ref (the read
// the daemon makes of `.legion/roles/<role>.md`), GraphQL with no pull request, and issue comments
// kept in memory. Every other request is 404, as GitHub answers a path it lacks. Each request is
// one JSON line of requests.jsonl: when, how it came (tcp or socket), its method, path and query,
// and the status answered.
//
// The fake needs a testing.T, so the command runs as the one test of testing.Main, which a run
// starts directly (no -test.timeout, so no deadline) and stops with SIGTERM. Its settings come
// from the environment, since the testing flags own the command line:
//
//	STANDIN_DIR    directory of ready.json, requests.jsonl and github.sock (required)
//	STANDIN_OWNER  the repository's owner (required)
//	STANDIN_REPO   the repository's name (required)
//	STANDIN_PORT   the loopback port, 0 or unset for any
//
// ready.json, written once both listeners serve, holds {"url", "socket", "bare"}: the REST root,
// the socket gh reaches, and the bare repository a pane's git reaches by url.<bare>.insteadOf.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

func main() {
	testing.Main(func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: "TestStandIn", F: serve}}, nil, nil)
}

// standIn is the served repository and what the stand-in keeps beside it.
type standIn struct {
	repo        *githubtest.GitRepo
	owner, name string
	gitEnv      []string

	mu       sync.Mutex
	log      *os.File
	comments map[int][]map[string]any
	nextID   int64
}

func serve(t *testing.T) {
	dir, owner, name := os.Getenv("STANDIN_DIR"), os.Getenv("STANDIN_OWNER"), os.Getenv("STANDIN_REPO")
	if dir == "" || owner == "" || name == "" {
		t.Fatalf("STANDIN_DIR, STANDIN_OWNER and STANDIN_REPO must each be set")
	}
	port := 0
	if text := os.Getenv("STANDIN_PORT"); text != "" {
		var err error
		if port, err = strconv.Atoi(text); err != nil {
			t.Fatalf("STANDIN_PORT %q: %v", text, err)
		}
	}
	log, err := os.OpenFile(filepath.Join(dir, "requests.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	s := &standIn{
		repo: githubtest.GitRepository(t, owner, name, "main"), owner: owner, name: name, log: log,
		comments: map[int][]map[string]any{}, nextID: 9_000_000,
		gitEnv: []string{"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH")},
	}
	tcp, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "github.sock")
	_ = os.Remove(socket)
	unix, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	servers := []*http.Server{{Handler: s.handler("tcp")}, {Handler: s.handler("socket")}}
	go servers[0].Serve(tcp)
	go servers[1].Serve(unix)
	ready, err := json.Marshal(map[string]string{"url": "http://" + tcp.Addr().String(), "socket": socket, "bare": s.repo.Dir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ready.json.tmp"), ready, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "ready.json.tmp"), filepath.Join(dir, "ready.json")); err != nil {
		t.Fatal(err)
	}
	t.Logf("stand-in serves %s/%s at %s and %s; bare repository %s", owner, name, tcp.Addr(), socket, s.repo.Dir())
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop
	for _, server := range servers {
		_ = server.Close()
	}
}

// handler answers each request, and logs it as come over via.
func (s *standIn) handler(via string) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		recorder := &statusRecorder{ResponseWriter: rw, status: http.StatusOK}
		s.route(recorder, r)
		line, _ := json.Marshal(map[string]any{
			"at": time.Now().UTC().Format(time.RFC3339Nano), "via": via, "method": r.Method,
			"path": r.URL.Path, "query": r.URL.RawQuery, "status": recorder.status,
		})
		s.mu.Lock()
		_, _ = s.log.Write(append(line, '\n'))
		s.mu.Unlock()
	})
}

func (s *standIn) route(rw http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	prefix := "/repos/" + s.owner + "/" + s.name
	if r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/contents/") {
		s.contents(rw, r, strings.TrimPrefix(path, prefix+"/contents/"))
		return
	}
	if rest, ok := strings.CutPrefix(path, prefix+"/issues/"); ok {
		if number, tail, ok := strings.Cut(rest, "/"); ok && tail == "comments" {
			if n, err := strconv.Atoi(number); err == nil {
				s.issueComments(rw, r, n)
				return
			}
		}
	}
	if s.repo.Handler(rw, r) {
		return
	}
	if r.Method == http.MethodPost && path == "/graphql" {
		answerJSON(rw, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": nil}}})
		return
	}
	answerJSON(rw, http.StatusNotFound, map[string]any{"message": "Not Found", "documentation_url": "https://docs.github.com/rest"})
}

// contents answers a file's bytes at ref (the default branch where none is named), raw, or 404.
func (s *standIn) contents(rw http.ResponseWriter, r *http.Request, file string) {
	ref := r.URL.Query().Get("ref")
	if ref == "" {
		ref = "main"
	}
	command := exec.Command("git", "--git-dir", s.repo.Dir(), "show", "--end-of-options", ref+":"+file)
	command.Env = s.gitEnv
	out, err := command.Output()
	if err != nil {
		answerJSON(rw, http.StatusNotFound, map[string]any{"message": "Not Found", "documentation_url": "https://docs.github.com/rest/repos/contents#get-repository-content"})
		return
	}
	rw.Header().Set("Content-Type", "application/vnd.github.raw")
	_, _ = rw.Write(out)
}

// issueComments lists issue number's comments, or stores a new one (201).
func (s *standIn) issueComments(rw http.ResponseWriter, r *http.Request, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		list := s.comments[number]
		if list == nil {
			list = []map[string]any{}
		}
		answerJSON(rw, http.StatusOK, list)
	case http.MethodPost:
		var request struct {
			Body string `json:"body"`
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err := json.Unmarshal(raw, &request); err != nil || request.Body == "" {
			answerJSON(rw, http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"})
			return
		}
		s.nextID++
		comment := map[string]any{
			"id": s.nextID, "body": request.Body, "user": map[string]any{"login": "legion-implement[bot]", "type": "Bot"},
			"created_at": time.Now().UTC().Format(time.RFC3339),
			"html_url":   fmt.Sprintf("https://github.com/%s/%s/issues/%d#issuecomment-%d", s.owner, s.name, number, s.nextID),
		}
		s.comments[number] = append(s.comments[number], comment)
		answerJSON(rw, http.StatusCreated, comment)
	default:
		answerJSON(rw, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

func answerJSON(rw http.ResponseWriter, status int, body any) {
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(body)
}

// statusRecorder keeps the status an answer was sent with, for the request log.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}
