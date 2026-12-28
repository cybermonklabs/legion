package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	claimpkg "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	runtimefake "github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestABranchPushCredentialFollowsTheEffectiveGitConfiguration(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	const branch = "legion/ACME-9.join"
	const repo = "acme/widgets"
	dir := t.TempDir()
	hosts := ghconfig.Render("ghs_branch_reviewer", "review", time.Now().Add(time.Hour)).
		WithBranchCredential(ghconfig.BranchCredential{Repository: repo, Branch: branch, Token: "ghs_branch_preparer"}).Hosts
	if err := os.WriteFile(filepath.Join(dir, ghconfig.HostsFile), []byte(hosts), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, global string
		local        [][2]string
		push         []string
		want         string
	}{
		{name: "follow tags in global file", global: "[push]\n\tfollowTags = true\n", push: []string{"origin", "HEAD"}},
		{name: "configured remote push refspec", local: [][2]string{{"remote.origin.push", "refs/heads/*:refs/heads/x/*"}}, push: []string{"origin"}},
		{name: "source-only push maps to upstream", local: [][2]string{{"push.default", "upstream"}, {"branch." + branch + ".remote", "origin"}, {"branch." + branch + ".merge", "refs/heads/main"}}, push: []string{"origin", branch}},
		{name: "matching default", local: [][2]string{{"push.default", "matching"}}, push: []string{"origin"}},
		{name: "mirror remote", local: [][2]string{{"remote.origin.mirror", "true"}}, push: []string{"origin", branch}},
		{name: "on-demand submodule pushes", local: [][2]string{{"push.recurseSubmodules", "on-demand"}}, push: []string{"origin", branch}},
		{name: "inherited submodule recursion", local: [][2]string{{"submodule.recurse", "true"}}, push: []string{"origin", branch}},
		{name: "local submodule recursion overrides global check", global: "[push]\n\trecurseSubmodules = check\n", local: [][2]string{{"submodule.recurse", "true"}}, push: []string{"origin", branch}},
		{name: "malformed config", global: "[push\n", push: []string{"origin", branch}},
		{name: "no-follow-tags overrides config", global: "[push]\n\tfollowTags = true\n", push: []string{"--no-follow-tags", "origin", "HEAD"}, want: branch},
		{name: "local false overrides global follow tags", global: "[push]\n\tfollowTags = true\n", local: [][2]string{{"push.followTags", "false"}}, push: []string{"origin", "HEAD"}, want: branch},
		{name: "no submodule recursion overrides config", local: [][2]string{{"push.recurseSubmodules", "on-demand"}}, push: []string{"--recurse-submodules=no", "origin", branch}, want: branch},
		{name: "current default", local: [][2]string{{"push.default", "current"}}, push: []string{"origin"}, want: branch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			work, home := t.TempDir(), t.TempDir()
			run := fixturegit.Isolated(t, home)
			run.Run(work, git, "init", "-q", "--initial-branch="+branch)
			run.Run(work, git, "commit", "-q", "--allow-empty", "-m", "Prepare the task")
			run.Run(work, git, "remote", "add", "origin", "https://github.com/"+repo)
			for _, pair := range tc.local {
				run.Run(work, git, "config", "--local", "--add", pair[0], pair[1])
			}
			global := filepath.Join(home, "global.gitconfig")
			if err := os.WriteFile(global, []byte(tc.global), 0o600); err != nil {
				t.Fatal(err)
			}
			env := withVariable(run.Env, "GIT_CONFIG_GLOBAL", global)
			env = withVariable(env, "GH_CONFIG_DIR", dir)
			args := slices.Concat([]string{"-C", work, "push"}, tc.push)
			pushing := gitBranchPushEnvironment(testwait.Context(t), git, args, 2, env)
			if got := envValue(pushing, ghconfig.GitPushCredentialEnv); got != tc.want {
				t.Errorf("git push %q selects preparation branch %q, want %q", tc.push, got, tc.want)
			}
		})
	}
	t.Run("the pod wrapper selects after removing its include", func(t *testing.T) {
		t.Parallel()
		work, home := t.TempDir(), t.TempDir()
		run := fixturegit.Isolated(t, home)
		run.Run(work, git, "init", "-q", "--initial-branch="+branch)
		run.Run(work, git, "commit", "-q", "--allow-empty", "-m", "Prepare the task")
		run.Run(work, git, "remote", "add", "origin", "https://github.com/"+repo)
		included := filepath.Join(home, "pod.gitconfig")
		if err := os.WriteFile(included, []byte("[push]\n\tdefault = matching\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		marker, err := json.Marshal([]string{included})
		if err != nil {
			t.Fatal(err)
		}
		run = run.With("GH_CONFIG_DIR="+dir, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path",
			"GIT_CONFIG_VALUE_0="+included, workspace.PodGitIncludesEnv+"="+string(marker))
		args := []string{"-C", work, "push", "origin"}
		if got := envValue(gitBranchPushEnvironment(testwait.Context(t), git, args, 2, run.Env), ghconfig.GitPushCredentialEnv); got != "" {
			t.Fatalf("push with the pod include still installed selects %q, want the ordinary credential", got)
		}
		downstream := filepath.Join(home, "git")
		script := "#!/bin/sh\nif [ \"$3\" = push ]; then\n" +
			"printf '%s\\n' \"${" + ghconfig.GitPushCredentialEnv + "-unset}\"\n" +
			"else\nexec " + shellprefix.Literal(git) + " \"$@\"\nfi\n"
		if err := execfile.Write(downstream, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		run = run.With(legionCopyEnviron()...).With(testMainEnv + "=1")
		if got := run.Run(work, slices.Concat([]string{legionCopy(t), "git", "--real", downstream, "--"}, args)...); got != branch {
			t.Fatalf("the pod wrapper selected %q after removing its include, want %q", got, branch)
		}
	})
}

func TestABranchPreparingWorkerUsesTheImplementAppThroughTheShippedWrappers(t *testing.T) {
	t.Parallel()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no real gh on PATH; set LEGION_GH_PATH to run the real pr create path")
	}
	gh, git, jj := candidates[0], fixturegit.CompiledGit(t), fixturegit.PinnedJJ(t)
	const branch = "legion/ACME-9.join"
	const joinRef = "refs/heads/" + branch
	const reviewToken, writeToken = "ghs_branch_reviewer", "ghs_branch_preparer"
	roleRoot := writePreparingPaneCredential(t, gh, branch, reviewToken, writeToken)
	proxy := startCaptureProxy(t)
	daemonURL, bootFile := ghPullTestDaemon(t, "acme/widgets", branch, func() int { return http.StatusOK })
	home, bin, hooks, tmuxBin := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	legion := filepath.Join(bin, "legion")
	hookLog := filepath.Join(hooks, "ran")
	gitShim, jjShim := filepath.Join(bin, "git"), filepath.Join(bin, "jj")
	tmuxGit := filepath.Join(tmuxBin, "git")
	for _, script := range []struct{ path, body string }{
		{legion, "#!/bin/sh\n" + testMainEnv + "=1 exec " + shellprefix.Literal(legionCopy(t)) + " \"$@\"\n"},
		{filepath.Join(bin, "gh"), "#!/bin/sh\nexec " + shellprefix.Literal(legion) + " gh \"$@\"\n"},
		{filepath.Join(hooks, "pre-push"), "#!/bin/sh\nprintf 'ran\\n' >> " + shellprefix.Literal(hookLog) + "\n"},
		{tmuxGit, "#!/bin/sh\nexec " + shellprefix.Literal(legion) + " git --after " + shellprefix.Literal(tmuxBin) + " -- \"$@\"\n"},
	} {
		if err := execfile.Write(script.path, []byte(script.body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	leakguardtest.RepointedCopy(t, "git", gitShim, 0o700,
		[2]string{"real=/usr/bin/git", "real=" + shellprefix.Literal(git)},
		[2]string{"hooks=/opt/legion/githooks", "hooks=" + shellprefix.Literal(hooks)},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + shellprefix.Literal(legion)},
	)
	leakguardtest.RepointedCopy(t, "jj", jjShim, 0o700,
		[2]string{"real=/usr/local/bin/jj", "real=" + shellprefix.Literal(jj)},
		[2]string{"wrapper=/opt/legion/bin/git", "wrapper=" + shellprefix.Literal(gitShim)},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + shellprefix.Literal(legion)},
		[2]string{`force="--config=git.executable-path=\"$wrapper\""`, "force=" + shellprefix.Literal("--config=git.executable-path="+workspace.TOMLString(gitShim))},
	)
	path := bin + ":" + filepath.Dir(git) + ":/usr/bin:/bin"
	tmuxPath := tmuxBin + ":" + filepath.Dir(git) + ":" + bin + ":/usr/bin:/bin"
	env := append([]string{
		"PATH=" + path, "HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_STATE_HOME=" + filepath.Join(home, ".state"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".data"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"HTTPS_PROXY=" + proxy.url, "https_proxy=" + proxy.url, "NO_PROXY=", "no_proxy=",
		"SSL_CERT_FILE=" + proxy.caFile, "GIT_SSL_CAINFO=" + proxy.caFile,
		"GH_NO_UPDATE_NOTIFIER=1", "GH_PROMPT_DISABLED=1", "GH_TELEMETRY=false", "NO_COLOR=1",
		"GH_CONFIG_DIR=" + ghconfig.Dir(roleRoot, "acme"), "LEGION_GH_OWNERS_DIR=" + roleRoot, "LEGION_GH_PATH=" + gh,
		"LEGION_DAEMON_URL=" + daemonURL, "LEGION_BOOT_TOKEN_FILE=" + bootFile, "LEGION_GENERATION=1",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
		"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		leakguard.RulesFileVar + "=" + leakguardtest.WriteRules(t, t.TempDir()),
		testGhChildEnv + "=SSL_CERT_FILE=" + proxy.caFile + "\nSSL_CERT_DIR=" + t.TempDir(),
	}, legionCopyEnviron()...)
	dir := t.TempDir()
	run := func(at, name string, extra []string, args ...string) (string, error) {
		cmd := exec.CommandContext(testwait.Context(t), name, args...)
		cmd.Dir, cmd.Env, cmd.WaitDelay = at, slices.Concat(env, extra), commandWaitDelay
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	mustRun := func(at, tool string, args ...string) string {
		t.Helper()
		out, err := run(at, tool, nil, args...)
		if err != nil {
			t.Fatalf("%s %q: %v: %s", tool, args, err, out)
		}
		return out
	}
	mustRun(dir, git, "init", "-q", "--initial-branch="+branch)
	mustRun(dir, git, "remote", "add", "origin", "https://github.com/acme/widgets")
	mustRun(dir, git, "config", "credential.helper", workspace.GitHubCredentialHelper)
	mustRun(dir, git, "config", "credential.useHttpPath", "true")
	oldHead, newHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	gitDir := filepath.Join(dir, ".git")
	for _, tc := range []struct {
		globals, push []string
		want          string
	}{
		{nil, []string{"origin", branch}, branch},
		{nil, []string{"origin", "HEAD"}, branch},
		{nil, []string{"origin", "+HEAD"}, branch},
		{nil, []string{"origin", "@"}, branch},
		{nil, []string{"origin", "HEAD:HEAD"}, ""},
		{nil, []string{"origin", "HEAD:" + branch}, ""},
		{nil, []string{"origin", "HEAD:" + joinRef}, branch},
		{nil, []string{"origin", "+HEAD:" + branch}, ""},
		{nil, []string{"origin", "HEAD:refs/tags/" + branch}, ""},
		{nil, []string{"origin", "HEAD:refs/heads/main"}, ""},
		{nil, []string{"origin", "main", branch}, ""},
		{nil, []string{"--tag", "origin"}, ""},
		{nil, []string{"--del", "origin", branch}, ""},
		{nil, []string{"--mirr", "origin"}, ""},
		{nil, []string{"--al", "origin"}, ""},
		{nil, []string{"--follow-tags", "origin", "HEAD"}, ""},
		{nil, []string{"--prune", "origin", branch}, ""},
		{nil, []string{"--recurse-submodules=on-demand", "origin", branch}, ""},
		{nil, []string{"origin", ":" + branch}, ""},
		{nil, []string{"origin", "+:" + branch}, ""},
		{nil, []string{"origin"}, branch},
		{nil, nil, branch},
		{nil, []string{"--repo", "origin", branch}, ""},
		{nil, []string{"-u", "origin", branch}, branch},
		{[]string{"-C", dir, "-c", "push.followTags=true"}, []string{"origin", "HEAD"}, ""},
		{[]string{"-C", dir, "--namespace", "x"}, []string{"origin", branch}, ""},
		{[]string{"--git-dir=" + gitDir}, []string{"--no-follow-tags", "--recurse-submodules=no", "--force-with-lease=" + joinRef + ":" + oldHead, "origin", newHead + ":" + joinRef}, branch},
		{[]string{"-c", "core.fsmonitor=false", "-c", "submodule.recurse=false", "--git-dir", gitDir,
			"-c", "remote.origin.fetch=refs/jj/dummy/*:refs/*", "-c", "remote.origin.fetch=^refs/*", "-c", "core.hooksPath=" + hooks},
			[]string{"--porcelain", "--no-verify", "--progress", "--push-option=option", "--force-with-lease=" + joinRef + ":" + oldHead, "--", "origin", newHead + ":" + joinRef}, branch},
	} {
		globals := tc.globals
		if globals == nil {
			globals = []string{"-C", dir}
		}
		args := slices.Concat(globals, []string{"push"}, tc.push)
		envForPush := gitBranchPushEnvironment(testwait.Context(t), git, args, len(globals), env)
		if got := envValue(envForPush, ghconfig.GitPushCredentialEnv); got != tc.want {
			t.Errorf("git %q selects %q, want %q", args, got, tc.want)
		}
	}
	commit := func(text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "join.txt"), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mustRun(dir, git, "add", "join.txt")
		mustRun(dir, git, "-c", "user.name=Legion test", "-c", "user.email=legion-test@example.invalid", "commit", "-q", "-m", text)
		return mustRun(dir, git, "rev-parse", "HEAD")
	}
	baseHead := commit("Base")
	gitRoot := t.TempDir()
	bare := filepath.Join(gitRoot, "acme", "widgets")
	mustRun(dir, git, "init", "-q", "--bare", "--initial-branch=main", bare)
	mustRun(dir, git, "push", bare, "HEAD:refs/heads/main")
	mustRun(bare, git, "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: filepath.Join(mustRun(dir, git, "--exec-path"), "git-http-backend"), Root: "/",
		Env: []string{"GIT_PROJECT_ROOT=" + gitRoot, "GIT_HTTP_EXPORT_ALL=1"}}
	proxy.answer("graphql RepositoryInfo", `{"data":{"repository":{"id":"R_1","name":"widgets","owner":{"login":"acme"},"viewerPermission":"WRITE","defaultBranchRef":{"name":"main"}}}}`)
	proxy.answer("graphql PullRequestForBranch", `{"data":{"repository":{"pullRequests":{"nodes":[]},"defaultBranchRef":{"name":"main"}}}}`)
	var author string
	proxy.mu.Lock()
	proxy.handle = func(w http.ResponseWriter, req *http.Request, body []byte) bool {
		token := strings.TrimPrefix(strings.TrimPrefix(req.Header.Get("Authorization"), "token "), "Bearer ")
		switch {
		case req.Host == "github.com" && strings.HasPrefix(req.URL.Path, "/acme/widgets/"):
			_, password, _ := req.BasicAuth()
			if password == "" {
				w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
				w.WriteHeader(http.StatusUnauthorized)
				return true
			}
			want := reviewToken
			if req.URL.Query().Get("service") == "git-receive-pack" || strings.HasSuffix(req.URL.Path, "/git-receive-pack") {
				want = writeToken
			}
			if password != want {
				http.Error(w, "Git used the wrong App for this operation", http.StatusForbidden)
				return true
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			backend.ServeHTTP(w, req)
		case req.Host == "api.github.com" && req.Method == http.MethodGet && req.URL.Path == "/repos/acme/widgets":
			if token != reviewToken {
				http.Error(w, "The repository read must use the review App", http.StatusForbidden)
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"full_name":"acme/widgets","fork":false,"visibility":"private","node_id":"R_1"}`)
		case req.Method == "POST" && req.URL.Path == "/repos/acme/widgets/git/refs":
			var create struct{ Ref, SHA string }
			if json.Unmarshal(body, &create) != nil || create.Ref != joinRef || create.SHA != baseHead {
				http.Error(w, "wrong ref", http.StatusUnprocessableEntity)
				return true
			}
			if token != writeToken {
				t.Error("branch creation did not use the implement App")
				http.Error(w, "The branch must be created by the implement App", http.StatusForbidden)
				return true
			}
			if out, err := run(bare, git, nil, "update-ref", joinRef, baseHead); err != nil {
				t.Errorf("create the branch in the fake GitHub: %v: %s", err, out)
				w.WriteHeader(http.StatusInternalServerError)
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, joinRef, baseHead)
		case req.Method == "POST" && req.URL.Path == "/graphql" && bytes.Contains(body, []byte("createPullRequest(")):
			if token != writeToken {
				http.Error(w, "The pull request must be created by the implement App", http.StatusForbidden)
				return true
			}
			proxy.mu.Lock()
			author = token
			proxy.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"createPullRequest":{"pullRequest":{"id":"PR_17","url":"https://github.com/acme/widgets/pull/17"}}}}`)
		case req.Method == "POST" && req.URL.Path == "/repos/acme/widgets/pulls/17/reviews":
			proxy.mu.Lock()
			selfReview := author == "" || author == token
			proxy.mu.Unlock()
			if selfReview || token != reviewToken {
				http.Error(w, "The review App must not be the pull request's author", http.StatusUnprocessableEntity)
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":18,"state":"APPROVED"}`)
		default:
			if token == writeToken {
				t.Errorf("the implement credential reached an unrelated request: %s %s", req.Method, req.URL.Path)
			}
			return false
		}
		return true
	}
	proxy.mu.Unlock()
	if out := mustRun(dir, legion, "gh", "api", "--method", "POST", "repos/{owner}/{repo}/git/refs", "-f", "ref="+joinRef, "-f", "sha="+baseHead); !strings.Contains(out, baseHead) {
		t.Fatalf("branch creation did not return its starting commit: %s", out)
	}
	first := commit("First input")
	if out, err := run(dir, gitShim, nil, "push", "--no-verify", "origin", "HEAD:"+joinRef); err != nil {
		t.Errorf("pod git push: %v: %s", err, out)
	}
	if got := mustRun(bare, git, "rev-parse", joinRef); got != first {
		t.Errorf("pod git push left origin at %s, want %s", got, first)
	}
	second := commit("Second input")
	if out, err := run(dir, tmuxGit, []string{"PATH=" + tmuxPath}, "push", "origin", "HEAD"); err != nil {
		t.Errorf("tmux git push origin HEAD: %v: %s", err, out)
	}
	if got := mustRun(bare, git, "rev-parse", joinRef); got != second {
		t.Errorf("tmux git push left origin at %s, want %s", got, second)
	}
	mustRun(dir, jj, "git", "init", "--colocate")
	mustRun(dir, jjShim, "-R", dir, "bookmark", "track", branch+"@origin")
	if err := os.WriteFile(filepath.Join(dir, "join.txt"), []byte("Third input\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRun(dir, jjShim, "-R", dir, "commit", "-m", "Third input")
	mustRun(dir, jjShim, "-R", dir, "bookmark", "set", branch, "-r", "@-")
	third := mustRun(dir, jjShim, "-R", dir, "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	if out, err := run(dir, jjShim, nil, "-R", dir, "git", "push", "--remote", "origin", "--bookmark", branch); err != nil {
		t.Errorf("pod jj git push: %v: %s", err, out)
	}
	if got := mustRun(bare, git, "rev-parse", joinRef); got != third {
		t.Errorf("pod jj git push left origin at %s, want %s", got, third)
	}
	if hooks, err := os.ReadFile(hookLog); err != nil || string(hooks) != "ran\nran\n" {
		t.Errorf("both pod pushes should run the installed pre-push hook: %q, %v", hooks, err)
	}
	if out := mustRun(dir, legion, "gh", "pr", "create", "--head", branch, "--base", "main", "--title", "Join inputs", "--body", "Join the input commits."); !strings.Contains(out, "/pull/17") {
		t.Errorf("gh pr create did not return the pull request: %s", out)
	}
	proxy.mu.Lock()
	openedByImplement := author == writeToken
	proxy.mu.Unlock()
	if !openedByImplement {
		t.Error("the App that authored the pull request was not the implement App")
	}
	if out := mustRun(dir, legion, "gh", "api", "--method", "POST", "repos/acme/widgets/pulls/17/reviews", "-f", "event=APPROVE"); !strings.Contains(out, "APPROVED") {
		t.Errorf("the review App did not approve the pull request: %s", out)
	}
	if got := mustRun(dir, git, "ls-remote", "origin", joinRef); !strings.HasPrefix(got, third+"\t") {
		t.Errorf("git ls-remote with the ordinary credential returned %q, want %s", got, third)
	}
}

var errPaneCredentialReached = errors.New("tmux launch reached the agent command after writing the pane's credential")

type credentialCaptureLauncher struct{ tmux.Launcher }

func (credentialCaptureLauncher) Launch(runtime.SpawnSpec, tmux.Host, string) (string, []string, error) {
	return "", nil, errPaneCredentialReached
}

func writePreparingPaneCredential(t *testing.T, gh, branch, reviewToken, implementToken string) string {
	t.Helper()
	const issue = "ACME-9"
	const project = "acme"
	repo := ghrepo.MustParse("acme/widgets")
	state := t.TempDir()
	at, err := tmux.WorkspaceDir(state, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(at, 0o700); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(state, "role.md")
	if err := os.WriteFile(prompt, []byte("# Tester\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := func(_ context.Context, _ string, role claimpkg.Role, _ ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := appauth.AppRoleFor(role, appauth.Planned{})
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		token := reviewToken
		if app == appauth.Implement {
			token = implementToken
		}
		return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
			"acme": ghconfig.Render(token, string(app), time.Now().Add(time.Hour)),
		}}, nil
	}
	rt, err := tmux.New(tmux.Options{
		Project: project, StateDir: state, StreamAddress: "unix:///unused",
		DaemonURL: "http://127.0.0.1:1", EnvoyURL: "http://127.0.0.1:2",
		TmuxPath: filepath.Join(state, "unused-tmux"), Environ: []string{"PATH=/usr/bin:/bin", "HOME=" + state},
		Conns: runtimefake.NewConns(), StopGrace: time.Second, ProbeInterval: time.Second,
		Launchers: map[runtime.Backend]tmux.Launcher{
			runtime.BackendOmp: credentialCaptureLauncher{tmux.NewOmpLauncher(nil, "omp")},
		},
		Executable:      func() (string, error) { return legionCopy(t), nil },
		GitHubBundles:   appauth.BundlesOf(bundle),
		GH:              gh,
		ClaimRepository: func(context.Context, claimpkg.Token) (ghrepo.Repository, error) { return repo, nil },
		ClaimRole:       func(context.Context, claimpkg.Token) (claimpkg.Role, error) { return claimpkg.RoleTester, nil },
		ControllerCredential: func(context.Context, string) (ghconfig.Bundle, error) {
			return ghconfig.Bundle{}, runtime.ErrNoGitHubOwner
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := claimpkg.NewToken(project, issue, claimpkg.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.Spawn(testwait.Context(t), runtime.SpawnSpec{
		Claim: token, Project: project, Tree: issue, Issue: issue, Role: claimpkg.RoleTester,
		BootToken: "test-boot-token", Generation: 1, Repository: repo, DefaultBranch: "main",
		PrepareBranch: branch, Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
	})
	if !errors.Is(err, errPaneCredentialReached) {
		t.Fatalf("tmux spawn stopped before writing the role's credentials: %v", err)
	}
	return runtime.GHConfigDir(state, token)
}
