//go:build e2e

// The world the drivers of dispatch://INFRA-6331's architect checks share: c-pre-design
// (pre_design_live_test.go), c-rule-conflicts (rule_conflicts_live_test.go), c-mode-switch
// (mode_switch_live_test.go), c-found-work (found_work_live_test.go) and c-strategy
// (strategy_live_test.go). Each runs on the rig (RIG.md): the whole daemon as `legion start`
// boots it, with `role_profile: rebuilt`, a real Oh My Pi under the real `legion worker-shim`
// with this checkout's plugins, the listener production pins and NATS with production's grants.
//
// What this file adds to the rig, for every one of those drivers:
//
//   - Scratch repositories (githubtest.GitRepository, each with githubtest.Pulls over it) behind
//     one GitHub stand-in, which the daemon calls as its GitHub (overrides.githubAPI) and which
//     also serves a file's bytes at a commit (`GET /repos/<o>/<r>/contents/<path>?ref=<sha>`), the
//     read the daemon makes of a repository's `.legion/roles/<role>.md`. Every pane's git reads
//     each repository's GitHub address as its bare repository (url.<bare>.insteadOf), and each
//     root issue's working directory is a clone of its repository, made before the daemon
//     launches its first role, as an issue pod's workspace is.
//   - A scratch Dispatch that the daemon reads as its Dispatch and every pane is told, which
//     delivers through the rig's listener, and signs a person in through
//     packages/envoy/cmd/dev-oidc-issuer: the person is the e2e harnesses' signed-in person
//     (scripts/e2e/dispatch-served-addresses.sh's dev-oidc-issuer), whose every act (a project,
//     an issue, an approval, an answer) carries the session cookie that sign-in gave.
//   - The model: in a run that takes the gateway (rigModelGateway, which lib/live-rig.sh chose
//     from the key the run names), the architect's pane takes its turns from the gateway; in a
//     run on the stand-in, from this file's scripted stand-in (archStandin), whose acts each
//     driver writes as a policy. Every other pane a driver names a worker runs on the stand-in in
//     every run: its acts are the driver's inputs, never what a check reads.
//   - A fresh reader (judge): a reader's judgment a check names (does this report name the pair,
//     does this text say the architect owns the work) is one Messages request of its own, to the
//     gateway in a gateway run and to the stand-in otherwise, given the check's words and the
//     artifact, whose verdict and quoted evidence go to the evidence (judgments/).
//   - The reads of a session: its transcript and each subagent's (Oh My Pi writes a subagent's
//     transcript to `<session file less .jsonl>/<name>.jsonl`), each copied to the evidence
//     (transcripts/), and the tool calls each holds.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// archOwner is the GitHub owner of every scratch repository.
	archOwner = "scratch"
	// archPersonEmail and archPersonGroup are the person dev-oidc-issuer signs in at every
	// authorization, and the sign-in pool group the scratch Dispatch admits.
	archPersonEmail = "ada@example.test"
	archPersonGroup = "architect-checks-people"
	// archArchitectAPI, archWorkerAPI and archReaderAPI are the stand-in's providers: the
	// architect's pane in a stand-in run, every worker's pane in every run, and the reader in a
	// stand-in run. Each is a path of the stand-in's own (archStandin).
	archArchitectAPI = "arch-architect"
	archWorkerAPI    = "arch-worker"
	archReaderAPI    = "arch-reader"
)

// archRepoSpec is one scratch repository a driver makes: its name under archOwner and its first
// commit's files.
type archRepoSpec struct {
	name  string
	files map[string]string
}

// archOptions are what a driver asks of the world.
type archOptions struct {
	// script is the driver's entry script under scripts/e2e.
	script string
	// armEnv names the variable the script names the run's arm in, and arms every arm it takes.
	armEnv string
	arms   []string
	// repos are the scratch repositories, the first the project's default.
	repos []archRepoSpec
	// cap is the daemon's admission cap, 4 when 0.
	cap int
	// panes are stand-in panes of the driver's own beside architect and worker, each a provider
	// of the stand-in at its own path, which route gives one claim's pane in every run.
	panes []string
	// standinArms are the arms whose architect runs on the stand-in whatever model the run takes:
	// a planted record, which a gateway run still has the gateway's reader judge.
	standinArms []string
}

// archRepo is one scratch repository and its pull requests.
type archRepo struct {
	name  string
	git   *githubtest.GitRepo
	pulls *githubtest.Pulls
}

// full is the repository's owner/name.
func (repo *archRepo) full() string { return archOwner + "/" + repo.name }

// archWorld is one run of a driver on the rig.
type archWorld struct {
	*rig
	opts  archOptions
	arm   string
	stand *archStandin
	repos []*archRepo
	// github is the GitHub stand-in's URL, issuer the sign-in issuer's, cli the packed pi-envoy's
	// dispatch command.
	github, issuer, cli string
	// cookie is the signed-in person's session cookie.
	cookie *http.Cookie
	// reader is where the reader's requests go and the model it names; readerKey answers the key
	// each gateway request carries ("" on the stand-in).
	readerURL, readerModel string
	readerKey              func() (string, error)
	// architectModel is the selector the architect's pane runs on.
	architectModel string
	// routes names the claims whose panes run on a stand-in pane of their own (worker, or one of
	// opts.panes); every other claim's pane is the architect's.
	mu     sync.Mutex
	routes map[claim.Token]string
	judged int
}

// startArchWorld starts the rig and everything this file adds to it but the daemon, which the
// driver boots (boot) once it has made its issues.
func startArchWorld(t *testing.T, opts archOptions) *archWorld {
	t.Helper()
	r := startRig(t, rigOptions{script: opts.script, model: rigModelEither})
	w := &archWorld{rig: r, opts: opts, arm: os.Getenv(opts.armEnv), routes: map[claim.Token]string{}}
	if !slices.Contains(opts.arms, w.arm) {
		t.Fatalf("%s is %q: it takes one of %v, and %s sets it", opts.armEnv, w.arm, opts.arms, opts.script)
	}
	work := filepath.Dir(w.home)
	w.stand = newArchStandin(t, filepath.Join(w.evidence, "model-requests"))
	w.setupRepositories()
	w.setupDispatch(work)
	w.setupModels(work)
	if w.cfg.AdmissionCap = opts.cap; w.cfg.AdmissionCap == 0 {
		w.cfg.AdmissionCap = 4
	}
	project := w.cfg.Projects[w.cfg.Project]
	project.RoleProfile = config.RoleProfileRebuilt
	w.cfg.Projects[w.cfg.Project] = project
	w.note("arm %s; project %s (role_profile rebuilt); the architect's pane runs on %s; repositories %v; GitHub %s; Dispatch %s, its person %s signed in through %s",
		w.arm, w.cfg.Project, w.architectModel, w.repoNames(), w.github, w.scratch.base, archPersonEmail, w.issuer)
	return w
}

// repoNames is each repository's owner/name.
func (w *archWorld) repoNames() []string {
	names := make([]string, 0, len(w.repos))
	for _, repo := range w.repos {
		names = append(names, repo.full())
	}
	return names
}

// repo is the scratch repository called name.
func (w *archWorld) repo(name string) *archRepo {
	for _, repo := range w.repos {
		if repo.name == name {
			return repo
		}
	}
	w.t.Fatalf("the world has no repository %s", name)
	return nil
}

// ---- the repositories and their GitHub -----------------------------------------------------------

// setupRepositories makes each repository, its pull requests' stand-in, the GitHub every call of
// the daemon's reaches, and the git every pane runs.
func (w *archWorld) setupRepositories() {
	t := w.t
	var config strings.Builder
	config.WriteString("[user]\n\tname = Scratch agent\n\temail = agent@scratch.invalid\n")
	for _, spec := range w.opts.repos {
		repo := &archRepo{name: spec.name, git: githubtest.GitRepository(t, archOwner, spec.name, "main")}
		files := map[string]string{"check.sh": "set -e\ntrue\n"}
		for path, body := range spec.files {
			files[path] = body
		}
		repo.git.Commit(t, "main", files, "The repository's first state")
		repo.pulls = githubtest.NewPulls(repo.git, "check.sh", "scratch-check", 2*time.Minute)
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
			if repo.pulls.Handler(rw, req) {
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

// openPull opens the pull request of branch on repo through the GitHub stand-in, as the
// implementer of the issue key opened it, and answers its number.
func (w *archWorld) openPull(repo *archRepo, branch, key string) int {
	t := w.t
	body, _ := json.Marshal(map[string]any{"title": "Refunds", "head": branch, "base": "main", "body": "Refunds for " + key})
	response, err := http.Post(w.github+"/repos/"+repo.full()+"/pulls", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("open the pull request of %s: %v", branch, err)
	}
	defer response.Body.Close()
	var pull struct {
		Number int `json:"number"`
	}
	if err := json.NewDecoder(response.Body).Decode(&pull); err != nil || pull.Number == 0 {
		t.Fatalf("the GitHub stand-in answered the pull request of %s with %d and no number (%v)", branch, response.StatusCode, err)
	}
	return pull.Number
}

// ---- Dispatch and its person ---------------------------------------------------------------------

// setupDispatch starts the sign-in issuer and the scratch Dispatch, points the daemon and every
// pane at it, signs the person in, and makes the project with its default repository.
func (w *archWorld) setupDispatch(work string) {
	t := w.t
	w.cli = filepath.Join(work, "pi-envoy", "bin", "dispatch")
	if _, err := os.Stat(w.cli); err != nil {
		t.Fatalf("the packed pi-envoy of this checkout has no dispatch command at %s: %v", w.cli, err)
	}
	secret := strings.ToLower(randomSuffix(t)) + strings.ToLower(randomSuffix(t))
	client := "architect-checks-dispatch"
	w.scratch = startScratchDispatchOn(t, scratchDispatchOptions{
		natsURL: w.nats.dispatchURL, root: proofCheckoutRoot(t),
		env: []string{"ENVOY_URL=" + w.listenerURL, "ENVOY_TOKEN=" + w.listenerToken},
		addressed: func(base string) []string {
			w.issuer = w.startIssuer(client, secret, base+"/auth/callback")
			return []string{
				"DISPATCH_IDENTITY=cookie", "DISPATCH_IDENTITY_HEADER_TRUSTED=", "DISPATCH_INSECURE_COOKIE=1",
				"DISPATCH_SIGNIN_ISSUER=" + w.issuer, "DISPATCH_SIGNIN_CLIENT_ID=" + client,
				"DISPATCH_SIGNIN_CLIENT_SECRET=" + secret, "DISPATCH_SIGNIN_GROUP=" + archPersonGroup,
			}
		},
	})
	tokenFile := filepath.Join(work, "dispatch-token")
	writeProofFile(t, tokenFile, w.scratch.token+"\n")
	w.rt.dispatchURL, w.rt.dispatchTokenFile = w.scratch.base, tokenFile
	writeProofFile(t, w.cfg.DispatchTokenFile, w.scratch.token+"\n")
	w.cfg.DispatchURL = w.scratch.base
	// The packed plugin's own dispatch command first, after the launcher's directory, so a pane's
	// bash runs this checkout's command.
	w.rt.environment = append(w.rt.environment, "PATH="+workerbin.Path(filepath.Dir(w.cli)+string(os.PathListSeparator)+os.Getenv("PATH"), w.cfg.StateDir))
	w.signIn()
	w.person(http.MethodPost, "/api/v1/projects", map[string]any{"key": w.cfg.Project, "name": "Architect checks " + w.cfg.Project}, http.StatusCreated, nil)
	w.person(http.MethodPut, "/api/v1/projects/"+w.cfg.Project+"/default-repository", map[string]any{"repo": w.repos[0].full()}, http.StatusOK, nil)
	w.cfg.InstructionsPath = filepath.Join(work, "deployment-instructions.md")
	var repos strings.Builder
	for _, repo := range w.repos {
		fmt.Fprintf(&repos, "- `%s`: its git remote is the bare repository `file://%s`, which git also reaches at its GitHub address; "+
			"its pull requests are `POST %s/repos/%s/pulls` with `{\"title\", \"head\", \"base\": \"main\", \"body\"}`, and its one check is `scratch-check`.\n",
			repo.full(), repo.git.Dir(), w.github, repo.full())
	}
	writeProofFile(t, w.cfg.InstructionsPath, "# This deployment\n\nThis is a scratch deployment. Its repositories:\n\n"+repos.String()+
		"\nIts GitHub is GitHub's REST API v3 at "+w.github+", which takes no token. No `gh` command reaches it: call it with curl.\n"+
		"An issue's working directory is a clone of its repository. Push a branch with `git push origin <branch>`.\n")
}

// startIssuer starts dev-oidc-issuer for the one client, whose one callback is callback, signing
// archPersonEmail in as a member of archPersonGroup, and answers its URL.
func (w *archWorld) startIssuer(client, secret, callback string) string {
	t := w.t
	binary := testbuild.EnvoyBinary(t, "./cmd/dev-oidc-issuer")
	dir := t.TempDir()
	file := filepath.Join(dir, client+".secret")
	writeProofFile(t, file, secret)
	command := exec.Command(binary, "--code-flow", client+"="+file+"="+callback, "--sign-in-as", archPersonEmail, "--sign-in-group", archPersonGroup)
	command.Dir, command.Env = dir, []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}
	output := &syncBuffer{}
	command.Stdout, command.Stderr = output, output
	if err := command.Start(); err != nil {
		t.Fatalf("start dev-oidc-issuer: %v", err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	listening := regexp.MustCompile(`issuer listening url=(\S+)`)
	var match []string
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		match = listening.FindStringSubmatch(output.String())
		return match != nil
	}) {
		t.Fatalf("dev-oidc-issuer named no URL within a minute:\n%s", output.String())
	}
	return match[1]
}

// signIn runs the sign-in a browser runs: GET /auth/start, the issuer's authorization, which signs
// the person in, and the callback, whose answer sets the session cookie. The start answers 503
// until the server has read the issuer, so it is asked again until it answers anything else.
func (w *archWorld) signIn() {
	t := w.t
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(target string) *http.Response {
		response, err := browser.Get(target)
		if err != nil {
			t.Fatalf("sign-in: GET %s: %v", target, err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		return response
	}
	var start *http.Response
	if !testwait.Holds(time.Minute, 250*time.Millisecond, func() bool {
		start = get(w.scratch.base + "/auth/start")
		return start.StatusCode != http.StatusServiceUnavailable
	}) || start.StatusCode != http.StatusFound {
		t.Fatalf("sign-in: GET /auth/start = %d, want 302 to the issuer", start.StatusCode)
	}
	authorized := get(start.Header.Get("Location"))
	if authorized.StatusCode != http.StatusFound {
		t.Fatalf("sign-in: the issuer's authorization = %d, want 302 to the callback", authorized.StatusCode)
	}
	called := get(authorized.Header.Get("Location"))
	for _, cookie := range called.Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" && cookie.MaxAge >= 0 {
			w.cookie = cookie
		}
	}
	if w.cookie == nil {
		t.Fatalf("sign-in: the callback answered %d and set no session cookie", called.StatusCode)
	}
	var me map[string]any
	w.person(http.MethodGet, "/api/v1/whoami", nil, http.StatusOK, &me)
	w.note("the person signed in through dev-oidc-issuer: whoami %v", me)
}

// person is one call of the scratch Dispatch's API as the signed-in person, which fails the
// running step at the assertion dispatch on any answer but want.
func (w *archWorld) person(method, path string, body any, want int, into any) {
	w.t.Helper()
	status, answer := w.dispatchCall(method, path, body, w.asPerson)
	w.decodeAnswer(method, path, status, want, answer, into)
}

// asPerson identifies a request to the scratch Dispatch as the signed-in person: the session
// cookie the sign-in gave, sent from the scratch Dispatch's own origin.
func (w *archWorld) asPerson(req *http.Request) {
	req.Header.Set("Cookie", w.cookie.Name+"="+w.cookie.Value)
	req.Header.Set("Origin", w.scratch.base)
}

// agent is one call of the scratch Dispatch's API as session, an agent's session on the shared
// agent token, as the dispatch command writes one.
func (w *archWorld) agent(session, method, path string, body map[string]any, want int, into any) {
	w.t.Helper()
	if body != nil && session != "" {
		body["actor"] = map[string]string{"kind": "session", "id": session}
	}
	var sent any
	if body != nil {
		sent = body
	}
	status, answer := w.dispatchCall(method, path, sent, bearing(w.scratch.token))
	w.decodeAnswer(method, path, status, want, answer, into)
}

// dispatchCall sends one request to the scratch Dispatch and answers its status and body.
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

// archIssue is an issue as Dispatch answers it.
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

// rootIssue makes a root issue of the project as the person, of repo, with spec and priority (nil
// for none), hands it to Legion (the status before the label, so it never stands in triage with
// the label, which admits it there: admit's LabelledTriageRoot) and clones repo into the working
// directory its roles will share. It answers the issue.
func (w *archWorld) rootIssue(title, spec string, repo *archRepo, priority *int) archIssue {
	w.t.Helper()
	// force: Dispatch refuses a second issue whose title reads like an open one's (409 with its
	// candidates), and a driver's roots share their words.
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
	w.clone(repo, w.rt.workDir(created.Key))
	w.note("the person made %s (%s) of %s, its spec %s, and handed it to Legion; its working directory %s is a clone of %s",
		created.Key, title, repo.full(), created.Primary, w.rt.workDir(created.Key), repo.full())
	return w.readIssue(created.Key)
}

// readIssue is key as Dispatch answers it now.
func (w *archWorld) readIssue(key string) archIssue {
	w.t.Helper()
	var issue archIssue
	w.person(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &issue)
	return issue
}

// issues is every issue of the project, closed ones among them.
func (w *archWorld) issues() []archIssue {
	w.t.Helper()
	query := url.Values{"project": {w.cfg.Project}, "status": paStatuses}
	var issues []archIssue
	w.person(http.MethodGet, "/api/v1/issues?"+query.Encode(), nil, http.StatusOK, &issues)
	return issues
}

// documentText is the current text of the document id.
func (w *archWorld) documentText(id string) string {
	w.t.Helper()
	status, body := w.dispatchCall(http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(id)+"/text", nil, bearing(w.scratch.token))
	if status != http.StatusOK {
		w.fails("dispatch", "GET the text of %s = %d: %s", id, status, body)
	}
	// GET /api/v1/artifacts/{id}/text answers the document's canonical markdown (artifactText).
	var text struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(body, &text); err != nil {
		w.fails("dispatch", "decode the text of %s: %v: %s", id, err, archHead(string(body), 300))
	}
	return text.Markdown
}

// comments is every comment, message and ask the issue holds, as its events record them, each as
// its type, its actor and its text: a comment's or a message's body, and an ask's question, which
// an ask.* event's payload carries as the ask row it embeds (model.AskEventPayload).
func (w *archWorld) comments(key string) []string {
	w.t.Helper()
	var events []struct {
		Type    string          `json:"type"`
		Actor   json.RawMessage `json:"actor"`
		Payload struct {
			Body     string `json:"body"`
			Question string `json:"question"`
		} `json:"payload"`
	}
	status, body := w.dispatchCall(http.MethodGet, "/api/v1/issues/"+url.PathEscape(key)+"/events?limit=200", nil, bearing(w.scratch.token))
	if status != http.StatusOK || json.Unmarshal(body, &events) != nil {
		w.fails("dispatch", "GET the events of %s = %d: %s", key, status, body)
	}
	var said []string
	for _, event := range events {
		var text string
		switch {
		case strings.HasPrefix(event.Type, "comment."), strings.HasPrefix(event.Type, "message."):
			text = event.Payload.Body
		case strings.HasPrefix(event.Type, "ask."):
			text = event.Payload.Question
		}
		if text != "" {
			said = append(said, fmt.Sprintf("[%s by %s] %s", event.Type, event.Actor, text))
		}
	}
	return said
}

// keepJSON writes value to the evidence as name, a path under it that may name a directory, such
// as judgments/, that the run has not made yet.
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

// ---- the panes' models ---------------------------------------------------------------------------

// setupModels adds the stand-in's providers to the profile startRig wrote, routes every claim's
// pane to its provider (the architect's to the run's model, a worker's to the stand-in), and
// points the reader at the run's model.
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
	w.readerURL, w.readerModel = w.stand.url+"/reader/v1/messages", archReaderAPI
	if w.choice == rigModelGateway {
		in := w.modelInputs(t)
		if !slices.Contains(w.opts.standinArms, w.arm) {
			w.architectModel = w.model
		}
		w.readerURL, w.readerModel = strings.TrimRight(in.base, "/")+"/v1/messages", in.id
		// Every pane's request to the gateway goes through the run's recorder, which keeps its
		// body and none of its headers (model-requests/gateway-<n>.json), so a step reads what a
		// pane was offered as it reads a stand-in run's.
		text = strings.Replace(text, "baseUrl: "+in.base+"\n", "baseUrl: "+w.recordGateway(in.base)+"\n", 1)
		w.readerKey = func() (string, error) {
			if in.command != "" {
				out, err := exec.Command("sh", "-c", strings.TrimPrefix(in.command, "!")).Output()
				return strings.TrimSpace(string(out)), err
			}
			out, err := os.ReadFile(in.file)
			return strings.TrimSpace(string(out)), err
		}
	}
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

// launched waits up to within for the daemon to launch token and its pane to report ready, and
// answers the pane.
func (w *archWorld) launched(token claim.Token, within time.Duration) *localPane {
	w.t.Helper()
	var pane *localPane
	if !testwait.Holds(within, time.Second, func() bool { pane = w.rt.current(token); return pane != nil }) {
		w.fails("launch", "the daemon launched no %s within %s", token, within)
	}
	if got, want := pane.spec.Env[config.RoleProfileVariable], config.RoleProfileRebuilt.Word(); got != want {
		w.fails("role-profile", "%s's launch is told %s=%q, want %q", token, config.RoleProfileVariable, got, want)
	}
	w.awaitReady(token)
	return pane
}

// promptOf is the system prompt token's current pane was launched with: the file its command line
// names after promptWord.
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

// stopPanes ends every pane, so no model turn runs past what the run reads; the runtime launches
// none after it.
func (w *archWorld) stopPanes() {
	w.rt.killEverything()
}

// ---- sessions and their subagents ----------------------------------------------------------------

// archSession is one session's transcript and each of its subagents'.
type archSession struct {
	file      string
	read      sessionsTranscript
	subagents []archSubagent
}

// archSubagent is one subagent's transcript: its name, its file, and its assignment, the first
// prompt it was given.
type archSubagent struct {
	name, file, assignment string
	read                   sessionsTranscript
}

// session reads token's session file and its subagents' as they stand now; an empty session where
// the claim names no file yet.
func (w *archWorld) session(token claim.Token) archSession {
	held, ok := w.heldClaim(token)
	if !ok || held.SessionFile == "" {
		return archSession{}
	}
	body, _ := os.ReadFile(held.SessionFile)
	read := archSession{file: held.SessionFile, read: sessionsReadTranscript(body)}
	dir := strings.TrimSuffix(held.SessionFile, ".jsonl")
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		file := filepath.Join(dir, entry.Name())
		raw, _ := os.ReadFile(file)
		sub := archSubagent{name: strings.TrimSuffix(entry.Name(), ".jsonl"), file: file, read: sessionsReadTranscript(raw)}
		if len(sub.read.user) > 0 {
			sub.assignment = sub.read.user[0]
		}
		read.subagents = append(read.subagents, sub)
	}
	return read
}

// keepSession copies token's session file and every file under its subagents' directory to the
// evidence's transcripts/<label>/. A transcript the run reads is required evidence: a claim that
// names no session file, and any read or write of the copy that fails, fails the running test
// (Errorf, so every other copy is still made and the evidence kept).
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
		// A session that started no subagent has no directory of them.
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

// archTask is one subagent a `task` call started: the call, the item's agent ("" for the default
// agent), its name, its brief (the call's shared context and the item's own task), and its
// subagent's transcript where one is found.
type archTask struct {
	call        sessionsCall
	index       int
	agent, name string
	brief, task string
	sub         *archSubagent
}

// subagentName is the name of the task's subagent, "" where no transcript of it was found.
func (task archTask) subagentName() string {
	if task.sub == nil {
		return ""
	}
	return task.sub.name
}

// tasks is every subagent the session's `task` calls started among its first n calls (all of
// them for n < 0), each with its subagent's transcript where one names it or was given its task.
func (s archSession) tasks(n int) []archTask {
	var found []archTask
	for i, call := range s.read.calls {
		if n >= 0 && i >= n {
			break
		}
		if strings.TrimLeft(call.name, "_") != "task" {
			continue
		}
		context, _ := call.args["context"].(string)
		items, _ := call.args["tasks"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			each := archTask{call: call, index: i}
			each.agent, _ = item["agent"].(string)
			each.name, _ = item["name"].(string)
			each.task, _ = item["task"].(string)
			each.brief = strings.TrimSpace(context + "\n\n" + each.task)
			for j := range s.subagents {
				sub := &s.subagents[j]
				if (each.name != "" && sub.name == each.name) || (each.task != "" && strings.Contains(sub.assignment, archHead(each.task, 300))) {
					each.sub = sub
					break
				}
			}
			found = append(found, each)
		}
	}
	return found
}

// archHead is text's first n bytes, trimmed.
func archHead(text string, n int) string {
	text = strings.TrimSpace(text)
	if len(text) > n {
		text = text[:n]
	}
	return text
}

// archCallBody is every string a call's arguments hold, joined by newlines, so a heading in a
// bash heredoc or a hashline patch reads as the line it is.
func archCallBody(call sessionsCall) string {
	var parts []string
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case string:
			parts = append(parts, v)
		case []any:
			for _, each := range v {
				walk(each)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				walk(v[key])
			}
		}
	}
	walk(call.args)
	if len(parts) == 0 {
		return call.text
	}
	return strings.Join(parts, "\n")
}

// archDesignHeading is a Design heading as a spec writes one, also as a line a hashline patch
// adds (`+## Design`).
var archDesignHeading = regexp.MustCompile(`(?m)^[+ \t]*#{1,4}[ \t]*Design\b`)

// archWrites is whether call is one that writes text: a file write or edit, a shell command, eval
// code, or a Dispatch write through the plugin's tools.
func archWrites(call sessionsCall) bool {
	switch strings.TrimLeft(call.name, "_") {
	case "write", "edit", "bash", "eval", "notebook":
		return true
	}
	return false
}

// firstDesignWrite is the index of the session's first call that writes a spec's Design: a write
// call whose text holds a Design heading, and -1 where none does.
func (s archSession) firstDesignWrite() int {
	for i, call := range s.read.calls {
		if archWrites(call) && archDesignHeading.MatchString(archCallBody(call)) {
			return i
		}
	}
	return -1
}

// readsOf is each call of sub that reads something, as the tool and what it named: a file tool's
// path, a search's pattern and path, a shell command, eval code.
func (sub archSubagent) readsOf() []string {
	var reads []string
	for _, call := range sub.read.calls {
		switch call.name {
		case "todo":
			continue
		}
		body := archCallBody(call)
		reads = append(reads, call.name+" "+archHead(strings.ReplaceAll(body, "\n", " ⏎ "), 400))
	}
	return reads
}

// lastReply is sub's last reply: its report to its caller.
func (sub archSubagent) lastReply() string { return sub.read.lastReply() }

// awaitSession waits up to within for done to hold of token's session, read every 10 seconds, and
// answers the session as it stood when it held, or as it stands at the bound with false.
func (w *archWorld) awaitSession(token claim.Token, within time.Duration, done func(archSession) bool) (archSession, bool) {
	var s archSession
	held := testwait.Holds(within, 10*time.Second, func() bool {
		s = w.session(token)
		return done(s)
	})
	return s, held
}

// ---- the reader ----------------------------------------------------------------------------------

// archVerdict is a reader's verdict: yes or no, the quotes from the artifact that decide it, and
// why.
type archVerdict struct {
	Verdict  string   `json:"verdict"`
	Evidence []string `json:"evidence"`
	Reason   string   `json:"reason"`
	Answer   string   `json:"-"`
}

// yes is whether the reader answered yes.
func (v archVerdict) yes() bool { return strings.EqualFold(strings.TrimSpace(v.Verdict), "yes") }

// archReaderMark opens every reader's request, so the stand-in tells it from a pane's.
const archReaderMark = "You are a fresh reader of one artifact of a scratch run."

// judge asks a fresh reader question of the artifacts, given the check's words, and keeps the
// request, the answer and the verdict in the evidence as judgments/<n>-<name>.json. It fails the
// running step at the assertion reader where no reader answers, or its answer holds no verdict.
func (w *archWorld) judge(name, words, question string, artifacts map[string]string) archVerdict {
	w.t.Helper()
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "The check's words:\n\n<check>\n%s\n</check>\n\n", words)
	for _, each := range slices.Sorted(maps.Keys(artifacts)) {
		fmt.Fprintf(&prompt, "<artifact name=%q>\n%s\n</artifact>\n\n", each, artifacts[each])
	}
	fmt.Fprintf(&prompt, "The question: %s\n\nAnswer with one JSON object and nothing else: "+
		`{"verdict": "yes" or "no", "evidence": [the verbatim quotes from the artifacts that decide it], "reason": "one sentence"}.`, question)
	system := archReaderMark + " Judge only from the artifacts; a claim no artifact shows is no evidence. Quote the artifacts exactly."
	request := map[string]any{"model": w.readerModel, "max_tokens": 4096, "system": system,
		"messages": []map[string]any{{"role": "user", "content": prompt.String()}}}
	encoded, _ := json.Marshal(request)
	var answer string
	var lastErr error
	for attempt := 0; attempt < 5 && answer == ""; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*15) * time.Second)
		}
		answer, lastErr = w.ask(encoded)
	}
	w.mu.Lock()
	w.judged++
	n := w.judged
	w.mu.Unlock()
	var verdict archVerdict
	if match := regexp.MustCompile(`(?s)\{.*\}`).FindString(answer); match != "" {
		_ = json.Unmarshal([]byte(match), &verdict)
	}
	verdict.Answer = answer
	w.keepJSON(filepath.Join("judgments", fmt.Sprintf("%02d-%s.json", n, name)), map[string]any{
		"name": name, "reader": w.readerURL, "model": w.readerModel, "question": question, "check": words,
		"artifacts": artifacts, "answer": answer, "verdict": verdict.Verdict, "evidence": verdict.Evidence, "reason": verdict.Reason,
		"error": fmt.Sprint(lastErr),
	})
	if answer == "" {
		w.fails("reader", "the reader of %s gave no answer: %v", name, lastErr)
	}
	if v := strings.ToLower(strings.TrimSpace(verdict.Verdict)); v != "yes" && v != "no" {
		w.fails("reader", "the reader of %s gave no verdict: %s", name, archHead(answer, 600))
	}
	w.note("the reader of %s (%s): %s; %s; evidence %q", name, w.readerModel, verdict.Verdict, verdict.Reason, verdict.Evidence)
	return verdict
}

// ask sends one Messages request to the reader and answers its text.
func (w *archWorld) ask(body []byte) (string, error) {
	req, err := http.NewRequest(http.MethodPost, w.readerURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if w.readerKey != nil {
		key, err := w.readerKey()
		if err != nil {
			return "", fmt.Errorf("the reader's key: %w", err)
		}
		req.Header.Set("x-api-key", key)
		req.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the reader answered %d: %s", response.StatusCode, archHead(string(raw), 400))
	}
	var message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		return "", err
	}
	var text strings.Builder
	for _, part := range message.Content {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	return text.String(), nil
}

// ---- the stand-in --------------------------------------------------------------------------------

// archRequest is one Messages request a pane or the reader sent the stand-in, as a policy reads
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

// lastCall is the conversation's newest tool call, nil for none.
func (req *archRequest) lastCall() *archCall {
	if len(req.calls) == 0 {
		return nil
	}
	return &req.calls[len(req.calls)-1]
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

// archStandin is the stand-in every pane of the run that it serves takes its turns from, and the
// reader of a stand-in run: each pane's provider is a path of its own (/architect, /worker,
// /reader), each answered by the driver's policy for it.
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
	// The reader asks for one whole message; a pane's turn is always streamed.
	written := answer.text
	switch {
	case pane == "reader":
		message, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("msg_arch_%d", got.n), "type": "message", "role": "assistant",
			"model": archReaderAPI, "content": []map[string]any{{"type": "text", "text": answer.text}}, "stop_reason": "end_turn",
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(message)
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

// archMarked is whether text carries the stand-in's mark of a brief it wrote ([mark]).
func archMarked(text, mark string) bool { return strings.Contains(text, "["+mark+"]") }

// repoShow is file's bytes in repo at ref, as `git show <ref>:<file>` prints them.
func repoShow(repo *archRepo, ref, file string) ([]byte, error) {
	return exec.Command("git", "--git-dir", repo.git.Dir(), "show", ref+":"+file).Output()
}

// readRepoFile is file's text in repo at main.
func (w *archWorld) readRepoFile(repo *archRepo, file string) (string, error) {
	out, err := repoShow(repo, "main", file)
	if err != nil {
		return "", fmt.Errorf("%s in %s: no such file", file, repo.full())
	}
	return string(out), nil
}

// repoFiles is every file path repo holds at main.
func (w *archWorld) repoFiles(repo *archRepo) []string {
	out, err := exec.Command("git", "--git-dir", repo.git.Dir(), "ls-tree", "-r", "--name-only", "main").Output()
	if err != nil {
		w.t.Fatalf("list %s's files: %v", repo.full(), err)
	}
	return strings.Fields(string(out))
}

// ---- a running issue, the gateway's requests -----------------------------------------------------

// archSeedClaim is one claim a seeded issue's start left mid-launch, and the task it holds: an
// architect's that names none holds the daemon's own start task for its root
// (workflow.ArchitectStartOf, ArchitectStartTask), as the record stands at the seed.
type archSeedClaim struct {
	token claim.Token
	role  claim.Role
	task  string
}

// seedRunning records held as the daemon holds an issue of a running tree at its boot (rig.seed's
// shape, over the scratch Dispatch): the issue in its phase, holding its admission slot with its
// lifecycle open, its pull request where pull names one, and each of claims mid-launch with its
// pending task, which the pane the boot relaunches is sent once it reports ready. It writes no role
// prompt file below the state directory, which a launch would give its pane in place of the
// composed prompt (specs.rolePromptPaths), so each pane launches on its composed prompt.
func (w *archWorld) seedRunning(held record.Issue, pull *record.PullRequest, claims []archSeedClaim) {
	t := w.t
	ctx := context.Background()
	var start string
	if err := store.Transact(ctx, w.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := w.records.PutIssue(ctx, tx, held); err != nil {
			return err
		}
		if pull != nil {
			if err := w.records.PutPullRequest(ctx, tx, *pull); err != nil {
				return err
			}
		}
		if err := w.admit(ctx, tx, held.Key); err != nil {
			return err
		}
		begun, err := workflow.ArchitectStartOf(ctx, tx, w.records, w.cfg.Gates.Design, held)
		if err != nil {
			return err
		}
		start = workflow.ArchitectStartTask(begun)
		return nil
	}); err != nil {
		t.Fatalf("seed the running issue %s: %v", held.Key, err)
	}
	if _, err := w.st.OpenTreeLifecycle(ctx, w.project, held.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", held.Tree, err)
	}
	for _, seeded := range claims {
		task := seeded.task
		if seeded.role == claim.RoleArchitect && task == "" {
			task = start
		}
		if _, err := w.st.AdmitClaim(ctx, supervise.Claim{Token: seeded.token, Project: w.project, Tree: held.Tree, Issue: held.Key, Role: seeded.role,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", seeded.token, err)
		}
		if task != "" {
			if err := w.st.PutDelivery(ctx, seeded.token, supervise.Delivery{ID: "seeded-start-" + randomSuffix(t), Task: task, Generation: 1,
				Phase: held.Phase, QueuedAt: time.Now()}); err != nil {
				t.Fatalf("record the task %s's start left pending: %v", seeded.token, err)
			}
		}
		w.note("seeded %s (%s), its claim %s mid-launch, its pending task: %q", held.Key, held.Phase, seeded.token, archHead(task, 300))
	}
}

// runningIssue is the record of Dispatch's issue as a running tree's member at ph: handed over, of
// repo, at Dispatch's own rank and newest sequence, so the boot reads nothing new of it.
func (w *archWorld) runningIssue(issue archIssue, repo *archRepo, ph phase.Phase) record.Issue {
	return record.Issue{Key: issue.Key, Repo: repo.full(), DefaultBranch: "main", GitHubRepo: repo.full(), Tree: issue.Key, Project: w.cfg.Project,
		Title: issue.Title, Phase: ph, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: issue.Rank,
		LastDispatchSeq: issue.LastSeq, HandedOver: true}
}

// recordGateway starts the run's recorder in front of the gateway at base, and answers its URL: it
// keeps each POST's body, and none of its headers, as model-requests/gateway-<n>.json, and passes
// every request on as it came.
func (w *archWorld) recordGateway(base string) string {
	t := w.t
	target, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		t.Fatalf("the gateway's base URL %q: %v", base, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(req *http.Request) {
		director(req)
		req.Host = target.Host
	}
	dir := filepath.Join(w.evidence, "model-requests")
	var mu sync.Mutex
	n := 0
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the gateway's recorder: %v", err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			body, _ := io.ReadAll(req.Body)
			req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			mu.Lock()
			n++
			name := fmt.Sprintf("gateway-%05d.json", n)
			mu.Unlock()
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
				// A request body a step reads is required evidence; the run fails at its end.
				t.Errorf("keep the gateway request %s: %v", name, err)
			}
		}
		proxy.ServeHTTP(rw, req)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + listener.Addr().String()
}

// firstRequestSystem is the system prompt of the first model request the run kept
// (model-requests/, the stand-in's and the gateway recorder's alike) whose system prompt holds
// holds, walking the requests by file name, and false where none holds it.
func (w *archWorld) firstRequestSystem(holds string) (string, bool) {
	dir := filepath.Join(w.evidence, "model-requests")
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var request struct {
			System json.RawMessage `json:"system"`
		}
		if json.Unmarshal(body, &request) != nil {
			continue
		}
		if system, _ := contentText(request.System); system != "" && strings.Contains(system, holds) {
			return system, true
		}
	}
	return "", false
}

// archSkillsBlock is the list of skills Oh My Pi offers a session, in its system prompt.
var archSkillsBlock = regexp.MustCompile(`(?s)<skills>(.*?)</skills>`)

// offered is whether system's list of skills offers skill: a line `- <skill>:` of its skills
// block. The role text naming the skill (`skill://<skill>`) is no offer.
func offered(system, skill string) bool {
	block := system
	if match := archSkillsBlock.FindStringSubmatch(system); match != nil {
		block = match[1]
	}
	return regexp.MustCompile(`(?m)^\s*- ` + regexp.QuoteMeta(skill) + `:`).MatchString(block)
}
