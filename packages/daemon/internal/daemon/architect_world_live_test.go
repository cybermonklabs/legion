//go:build e2e

// The world the driver of dispatch://INFRA-6331's c-mode-switch (mode_switch_live_test.go) runs
// in, on the rig (RIG.md): the whole daemon as `legion start` boots it, with `role_profile:
// rebuilt`, a real Oh My Pi under the real `legion worker-shim` with this checkout's plugins, the
// listener production pins and NATS with production's grants.
//
// What this file adds to the rig:
//
//   - Scratch repositories (githubtest.GitRepository) behind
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
//     an issue, an approval) carries the session cookie that sign-in gave.
//   - The model: every pane takes its turns from this file's scripted stand-in (archStandin),
//     whose acts the driver writes as a policy for each pane, so no model's choice is read.
//   - The reads of a session: its transcript, and the copy of it and of each subagent's (Oh My Pi
//     writes a subagent's transcript to `<session file less .jsonl>/<name>.jsonl`) in the
//     evidence (transcripts/).
package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// archOwner is the GitHub owner of every scratch repository.
	archOwner = "scratch"
	// archPersonEmail and archPersonGroup are the person dev-oidc-issuer signs in at every
	// authorization, and the sign-in pool group the scratch Dispatch admits.
	archPersonEmail = "ada@example.test"
	archPersonGroup = "architect-checks-people"
	// archArchitectAPI and archWorkerAPI are the stand-in's providers of the architect's pane and
	// of every worker's pane. Each is a path of the stand-in's own (archStandin).
	archArchitectAPI = "arch-architect"
	archWorkerAPI    = "arch-worker"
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
	// panes are stand-in panes of the driver's own beside architect and worker, each a provider
	// of the stand-in at its own path, which route gives one claim's pane.
	panes []string
}

// archRepo is one scratch repository.
type archRepo struct {
	name string
	git  *githubtest.GitRepo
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
	// architectModel is the selector the architect's pane runs on.
	architectModel string
	// routes names the claims whose panes run on a stand-in pane of their own (worker, or one of
	// opts.panes); every other claim's pane is the architect's.
	mu     sync.Mutex
	routes map[claim.Token]string
}

// startArchWorld starts the rig and everything this file adds to it but the daemon, which the
// driver boots (boot) once it has made its issues.
func startArchWorld(t *testing.T, opts archOptions) *archWorld {
	t.Helper()
	r := startRig(t, rigOptions{script: opts.script, model: rigModelStandin})
	w := &archWorld{rig: r, opts: opts, arm: os.Getenv(opts.armEnv), routes: map[claim.Token]string{}}
	if !slices.Contains(opts.arms, w.arm) {
		t.Fatalf("%s is %q: it takes one of %v, and %s sets it", opts.armEnv, w.arm, opts.arms, opts.script)
	}
	work := filepath.Dir(w.home)
	w.stand = newArchStandin(t, filepath.Join(w.evidence, "model-requests"))
	w.setupRepositories()
	w.setupDispatch(work)
	w.setupModels(work)
	w.cfg.AdmissionCap = 4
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

// setupRepositories makes each repository, the GitHub every call of the daemon's reaches, and
// the git every pane runs.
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
		fmt.Fprintf(&repos, "- `%s`: its git remote is the bare repository `file://%s`, which git also reaches at its GitHub address.\n",
			repo.full(), repo.git.Dir())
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

// keepJSON writes value to the evidence as name, a path under it that may name a directory the run
// has not made yet.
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

// setupModels adds the stand-in's providers to the profile startRig wrote and routes every claim's
// pane to its provider: a claim a driver routes to one of the stand-in's panes (route) to that
// pane, and every other to the architect's.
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

// archSession is one session's transcript.
type archSession struct {
	read sessionsTranscript
}

// session reads token's session file as it stands now; an empty session where the claim names no
// file yet.
func (w *archWorld) session(token claim.Token) archSession {
	held, ok := w.heldClaim(token)
	if !ok || held.SessionFile == "" {
		return archSession{}
	}
	body, _ := os.ReadFile(held.SessionFile)
	return archSession{read: sessionsReadTranscript(body)}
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

// archHead is text's first n bytes, trimmed.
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

// repoShow is file's bytes in repo at ref, as `git show <ref>:<file>` prints them.
func repoShow(repo *archRepo, ref, file string) ([]byte, error) {
	return exec.Command("git", "--git-dir", repo.git.Dir(), "show", ref+":"+file).Output()
}
