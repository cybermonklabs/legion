//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	archOwner       = "scratch"
	archPersonEmail = "ada@example.test"
	archPersonGroup = "architect-checks-people"
	archWorkerAPI   = "arch-worker"
)

type archRepoSpec struct {
	name  string
	files map[string]string
}

type archOptions struct {
	script string
	armEnv string
	arms   []string
	repos  []archRepoSpec
	panes  []string
}

type archRepo struct {
	name string
	git  *githubtest.GitRepo
}

func (repo *archRepo) full() string { return archOwner + "/" + repo.name }

type archWorld struct {
	*rig
	opts                archOptions
	arm                 string
	stand               *archStandin
	repos               []*archRepo
	github, issuer, cli string
	cookie              *http.Cookie
	architectModel      string
	mu                  sync.Mutex
	routes              map[claim.Token]string
}

func (w *archWorld) repo(name string) *archRepo {
	for _, repo := range w.repos {
		if repo.name == name {
			return repo
		}
	}
	w.t.Fatalf("the world has no repository %s", name)
	return nil
}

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

func (w *archWorld) person(method, path string, body any, want int, into any) {
	w.t.Helper()
	status, answer := w.dispatchCall(method, path, body, w.asPerson)
	w.decodeAnswer(method, path, status, want, answer, into)
}

func (w *archWorld) asPerson(req *http.Request) {
	req.Header.Set("Cookie", w.cookie.Name+"="+w.cookie.Value)
	req.Header.Set("Origin", w.scratch.base)
}

func (w *archWorld) dispatchCall(method, path string, body any, identify func(*http.Request)) (int, []byte) {
	w.t.Helper()
	status, answer, err := dispatchExchange(&http.Client{Timeout: 30 * time.Second}, w.scratch.base, method, path, body, identify)
	if err != nil {
		w.fails("dispatch", "%v", err)
	}
	return status, answer
}

func (w *archWorld) decodeAnswer(method, path string, status, want int, answer []byte, into any) {
	w.t.Helper()
	if status != want {
		w.fails("dispatch", "%s %s = %d, want %d: %s", method, path, status, want, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			w.fails("dispatch", "decode %s %s: %v: %s", method, path, err, answer)
		}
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

func (w *archWorld) rootIssue(title, spec string, repo *archRepo, priority *int) archIssue {
	w.t.Helper()
	body := map[string]any{"project": w.cfg.Project, "title": title, "spec": spec, "repo": repo.full(), "force": true}
	var created archIssue
	w.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	if created.Key == "" {
		w.fails("dispatch", "Dispatch created the issue %q with no key", title)
	}
	if priority != nil {
		w.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"priority": *priority}, http.StatusOK, nil)
	}
	w.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "todo"}, http.StatusOK, nil)
	w.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	dir := w.rt.workDir(repo.full(), created.Key)
	w.clone(repo, dir)
	w.note("the person made %s (%s) of %s, its spec %s, and handed it to Legion; its working directory %s is a clone of %s",
		created.Key, title, repo.full(), created.Primary, dir, repo.full())
	return w.readIssue(created.Key)
}

func (w *archWorld) readIssue(key string) archIssue {
	w.t.Helper()
	var issue archIssue
	w.person(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &issue)
	return issue
}

func (w *archWorld) keepJSON(name string, value any) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		encoded = []byte(fmt.Sprintf("%q", fmt.Sprint(value)))
	}
	path := filepath.Join(w.evidence, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.t.Fatalf("make %s: %v", filepath.Dir(path), err)
	}
	writeProofFile(w.t, path, string(encoded)+"\n")
}

func (w *archWorld) worker(token claim.Token) { w.route(token, "worker") }

func (w *archWorld) route(token claim.Token, pane string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[token] = pane
}

func (w *archWorld) boot() {
	w.bootWith(func(o *overrides) { o.githubAPI = w.github })
}

func (w *archWorld) launched(token claim.Token, within time.Duration) *localPane {
	w.t.Helper()
	var pane *localPane
	if !testwait.Holds(within, time.Second, func() bool { pane = w.rt.current(token); return pane != nil }) {
		w.fails("launch", "the daemon launched no %s within %s", token, within)
	}
	if got, want := pane.spec.Env[runtime.RoleProfileVariable], runtime.RebuiltRoleProfile; got != want {
		w.fails("launch-catalog", "%s's launch is told %s=%q, want %q", token, runtime.RoleProfileVariable, got, want)
	}
	w.awaitReady(token)
	return pane
}

func (w *archWorld) promptOf(token claim.Token) string {
	w.t.Helper()
	pane := w.rt.current(token)
	if pane == nil {
		w.fails("prompt", "%s has no pane", token)
	}
	args := pane.cmd.Args
	for i, arg := range args {
		if arg == promptWord && i+1 < len(args) {
			body, err := os.ReadFile(args[i+1])
			if err != nil {
				w.fails("prompt", "read %s's prompt file %s: %v", token, args[i+1], err)
			}
			return string(body)
		}
	}
	w.fails("prompt", "%s's command line names no %s: %q", token, promptWord, args)
	return ""
}

type archSession struct {
	read sessionsTranscript
}

func (w *archWorld) session(token claim.Token) archSession {
	held, ok := w.heldClaim(token)
	if !ok || held.SessionFile == "" {
		return archSession{}
	}
	body, _ := os.ReadFile(held.SessionFile)
	return archSession{read: sessionsReadTranscript(body)}
}

func (w *archWorld) keepSession(token claim.Token, label string) {
	held, ok := w.heldClaim(token)
	if !ok || held.SessionFile == "" {
		w.t.Errorf("keep the transcript of %s: the claim names no session file", token)
		return
	}
	into := filepath.Join(w.evidence, "transcripts", label)
	if err := os.MkdirAll(into, 0o700); err != nil {
		w.t.Errorf("keep the transcript of %s: %v", token, err)
		return
	}
	body, err := os.ReadFile(held.SessionFile)
	if err == nil {
		err = os.WriteFile(filepath.Join(into, "session.jsonl"), body, 0o600)
	}
	if err != nil {
		w.t.Errorf("keep the transcript of %s from %s: %v", token, held.SessionFile, err)
	}
	dir := strings.TrimSuffix(held.SessionFile, ".jsonl")
	if err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if path == dir && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || info.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(into, "subagents", rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return os.WriteFile(target, body, 0o600)
	}); err != nil {
		w.t.Errorf("keep the subagents' transcripts of %s from %s: %v", token, dir, err)
	}
}
