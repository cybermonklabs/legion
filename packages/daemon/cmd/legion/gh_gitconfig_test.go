package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAGitReadThatOutlivesItsBoundIsStoppedWithWhatItStarted(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	for _, tc := range []struct {
		name, refused string
		read          func(context.Context) error
	}{
		{"the configuration read", "cannot read the repository's git configuration", func(ctx context.Context) error { return ghRepoGitConfigRefusal(ctx, os.Environ()) }},
		{"the remotes read", "git remote -v", func(ctx context.Context) error { _, err := ghroute.ReadGitRemotes(ctx, os.Environ()); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, child := t.TempDir(), filepath.Join(t.TempDir(), "child.pid")
			const childSeconds, gitSeconds = "86397", "86396"
			script := "#!/bin/sh\n" + recordsChild(child, childSeconds) + "\nexec sleep " + gitSeconds + "\n"
			if err := execfile.Write(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			ghroutetest.KillRecordedHelper(t, child, childSeconds)
			deadline := newPassedDeadline()
			t.Cleanup(deadline.pass)
			answered := make(chan error, 1)
			go func() { answered <- tc.read(deadline) }()
			var pid int
			testwait.Eventually(t, "the stand-in git to start its child and record its pid", func() bool {
				var running bool
				pid, running = ghroutetest.RecordedHelper(child, childSeconds)
				return running
			})
			deadline.pass()
			err := testwait.Receive(t, tc.name+" whose git never answers and whose child holds its output to end once its deadline passed", answered)
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Fatalf("%s = %v, want a refusal naming %q", tc.name, err, tc.refused)
			}
			testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll,
				fmt.Sprintf("git's child (pid %d) to end with the read's stop: want the stop to reach git's whole process group", pid),
				func() bool { return !ghroutetest.HelperRunning(pid, childSeconds) })
		})
	}
}

func TestAGitReadCutShortByWhatItStartedIsRefused(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable procgroup.WaitDelayBound.
	previous := procgroup.WaitDelayBound
	procgroup.WaitDelayBound = 100 * time.Millisecond
	t.Cleanup(func() { procgroup.WaitDelayBound = previous })
	for _, tc := range []struct {
		name, refused string
		read          func() error
	}{
		{"the configuration read", "cannot read the repository's git configuration: git exited, but something it started still held its output", func() error { return ghRepoGitConfigRefusal(context.Background(), os.Environ()) }},
		{"the remotes read", "git remote -v exited, but something it started still held its output", func() error { _, err := ghroute.ReadGitRemotes(context.Background(), os.Environ()); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, child := t.TempDir(), filepath.Join(t.TempDir(), "child.pid")
			const childSeconds = "86398"
			script := "#!/bin/sh\n" + recordsChild(child, childSeconds) + "\nexit 0\n"
			if err := execfile.Write(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			ghroutetest.KillRecordedHelper(t, child, childSeconds)
			if err := tc.read(); err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Fatalf("%s = %v, want a refusal naming %q", tc.name, err, tc.refused)
			}
		})
	}
}

func gitConfigEnviron(pairs [][2]string) []string {
	out := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(len(pairs))}
	for i, pair := range pairs {
		out = append(out, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, pair[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, pair[1]))
	}
	return out
}

func gitConfigPairsOf(t *testing.T, block []string) [][2]string {
	t.Helper()
	env := map[string]string{}
	for _, pair := range block {
		name, value, _ := strings.Cut(pair, "=")
		env[name] = value
	}
	count, err := strconv.Atoi(env["GIT_CONFIG_COUNT"])
	if err != nil || len(block) != 1+2*count {
		t.Fatalf("the block %q counts %q pairs and holds %d entries", block, env["GIT_CONFIG_COUNT"], len(block))
	}
	pairs := make([][2]string, 0, count)
	for i := range count {
		pairs = append(pairs, [2]string{env["GIT_CONFIG_KEY_"+strconv.Itoa(i)], env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)]})
	}
	return pairs
}

func TestGhChildGitConfigKeepsOnlyTheRuntimesPairs(t *testing.T) {
	t.Parallel()
	runtime := sandbox.GitConfigPairs()
	cased := slices.Clone(runtime)
	cased[2][0] = "CREDENTIAL.https://github.com.USEHTTPPATH"
	foreign := [][2]string{
		{"http.proxy", "http://127.0.0.1:1"},
		{"HTTP.https://github.com/.SSLVERIFY", "false"},
		{"http.sslCAInfo", "/tmp/example.pem"},
		{"url.https://example.invalid/.insteadOf", "https://github.com/"},
		{"include.path", "/tmp/example.gitconfig"},
		{"credential.https://github.com.helper", "!/tmp/example-helper"},
		{"core.sshCommand", "/tmp/example-ssh"},
		{"core.hooksPath", "/tmp/example-hooks"},
		{"submodule.recurse", "true"},
		{"FETCH.recurseSubmodules", "on-demand"},
		{"push.recurseSubmodules", "on-demand"},
		{"submodule.sub.fetchRecurseSubmodules", "true"},
	}
	interleaved := append(append(slices.Clone(foreign[:4]), runtime...), foreign[4:]...)
	withCount := func(count string, pairs [][2]string) []string {
		return append(gitConfigEnviron(pairs)[1:], "GIT_CONFIG_COUNT="+count)
	}
	for _, tc := range []struct {
		name    string
		environ []string
		want    [][2]string
	}{
		{"the runtime's pairs", gitConfigEnviron(runtime), runtime},
		{"the runtime's pairs among a caller's own", gitConfigEnviron(interleaved), runtime},
		{"a runtime key cased otherwise", gitConfigEnviron(cased), cased},
		{"a caller's pairs alone", gitConfigEnviron(foreign), nil},
		{"no block", nil, nil},
		{"a count past the pairs", withCount("1000000000", runtime), runtime},
		{"a count that is negative", withCount("-1", runtime), nil},
		{"a count that is no count", withCount("five", runtime), nil},
		{"a runtime key with its value changed", gitConfigEnviron([][2]string{{"core.hooksPath", "/tmp/example-hooks"}}), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := append(slices.Clone(tc.want), ghForcedGitConfig...)
			if got := gitConfigPairsOf(t, ghChildGitConfig(tc.environ)); !slices.Equal(got, want) {
				t.Errorf("ghChildGitConfig = %q, want %q", got, want)
			}
		})
	}
}

func TestGhChildGitConfigKeepsPersistedCloneMaintenance(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	repo := repositoryWith(t, []string{"gc.auto", "0"}, []string{"maintenance.auto", "false"})
	pairs := append(sandbox.GitConfigPairs(), [2]string{"gc.auto", "1"}, [2]string{"maintenance.auto", "true"})
	caller := append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, gitConfigEnviron(pairs)...)
	env := ghChildEnviron(caller, nil)
	for key, want := range map[string]string{"gc.auto": "0", "maintenance.auto": "false"} {
		cmd := exec.Command("git", "config", "--get", key)
		cmd.Dir = repo
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git config --get %s under gh's environment: %v", key, err)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("gh's git reads %s=%s, want the persisted %s", key, got, want)
		}
	}
}

func isolatedGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
}

func repositoryWith(t *testing.T, settings ...[]string) string {
	t.Helper()
	dir := t.TempDir()
	isolatedGit(t, dir, fixturegit.InitWorkTree("", "")[1:]...)
	for _, args := range settings {
		isolatedGit(t, dir, append([]string{"config"}, args...)...)
	}
	return dir
}

func TestGhChildGitReadsNoConfigurationOfTheCallers(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	home := t.TempDir()
	proxyFile := "[http]\n\tproxy = http://127.0.0.1:1\n\tsslCAInfo = /tmp/example.pem\n[submodule]\n\trecurse = true\n[fetch]\n\trecurseSubmodules = true\n"
	for _, path := range []string{filepath.Join(home, ".gitconfig"), filepath.Join(home, ".config", "git", "config"), filepath.Join(home, "global.gitconfig")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(proxyFile), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repo := repositoryWith(t, []string{"user.name", "Legion test"})
	caller := append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"GIT_CONFIG_GLOBAL=" + filepath.Join(home, "global.gitconfig"), "GIT_CONFIG_NOSYSTEM=",
		"GIT_CONFIG_PARAMETERS='http.proxy'='http://127.0.0.1:2' 'submodule.recurse'='true'",
	}, gitConfigEnviron(append(sandbox.GitConfigPairs(), [2]string{"http.proxy", "http://127.0.0.1:3"}, [2]string{"fetch.recurseSubmodules", "true"}))...)
	cmd := exec.Command("git", "config", "--show-scope", "--get-regexp", ".*")
	cmd.Dir = repo
	cmd.Env = ghChildEnviron(caller, nil)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git config under gh's environment: %v", err)
	}
	var command []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		scope, entry, _ := strings.Cut(line, "\t")
		switch scope {
		case "local":
		case "command":
			command = append(command, entry)
		default:
			t.Errorf("gh's git read %q from %s scope, want the repository's own and the command line alone", entry, scope)
		}
		if strings.HasPrefix(entry, "http.proxy") || strings.HasPrefix(entry, "http.sslcainfo") {
			t.Errorf("gh's git read %q (%s)", entry, scope)
		}
	}
	var want []string
	for _, pair := range append(sandbox.GitConfigPairs(), ghForcedGitConfig...) {
		want = append(want, strings.TrimSpace(gitConfigKey(pair[0])+" "+pair[1]))
	}
	for i, entry := range command {
		command[i] = strings.TrimSpace(entry)
	}
	if !slices.Equal(command, want) {
		t.Errorf("gh's git read %q from its command line, want the runtime's pairs and http.sslVerify, %q", command, want)
	}
}

func TestGhRepoGitConfigRefusalNamesWhatHandsTheTokenOn(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	included := filepath.Join(t.TempDir(), "included.gitconfig")
	if err := os.WriteFile(included, []byte("[http]\n\tsslCAInfo = /tmp/example.pem\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(t.TempDir(), "global.gitconfig")
	if err := os.WriteFile(global, []byte("[http]\n\tproxy = http://127.0.0.1:9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legion := [][]string{
		{"credential.helper", ""}, {"--add", "credential.helper", workspace.GitHubCredentialHelper},
		{"credential.https://github.com.helper", ""}, {"--add", "credential.https://github.com.helper", workspace.GitHubCredentialHelper},
		{"credential.interactive", "false"}, {"credential.useHttpPath", "true"},
		{"http.https://github.com/.extraheader", "AUTHORIZATION: basic example"},
	}
	broken := repositoryWith(t)
	if err := os.WriteFile(filepath.Join(broken, ".git", "config"), []byte("[http\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	valueless := repositoryWith(t)
	config, err := os.OpenFile(filepath.Join(valueless, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.WriteString("[http]\n\tsslVerify\n"); err != nil {
		t.Fatal(err)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
	sparse := repositoryWith(t)
	isolatedGit(t, sparse, "sparse-checkout", "set", "--no-cone", "/kept/")
	besideSparse := repositoryWith(t)
	isolatedGit(t, besideSparse, "-c", "user.name=Legion test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "init")
	linked := filepath.Join(t.TempDir(), "linked")
	isolatedGit(t, besideSparse, "worktree", "add", linked)
	isolatedGit(t, linked, "sparse-checkout", "set", "--no-cone", "/kept/")
	for _, tc := range []struct {
		name   string
		dir    string
		caller []string
		want   string
	}{
		{name: "a Legion clone", dir: repositoryWith(t, legion...)},
		{name: "no repository", dir: t.TempDir()},
		{name: "a caller's command-line proxy", dir: repositoryWith(t), caller: gitConfigEnviron([][2]string{{"http.proxy", "http://127.0.0.1:1"}})},
		{name: "a caller's global proxy", dir: repositoryWith(t), caller: []string{"GIT_CONFIG_GLOBAL=" + global}},
		{name: "a URL-scoped sslVerify off", dir: repositoryWith(t, []string{"http.https://github.com/acme/.sslVerify", "false"}), want: "sets http.https://github.com/acme/.sslverify"},
		{name: "a generic sslVerify off", dir: repositoryWith(t, []string{"http.sslVerify", "false"}), want: "sets http.sslverify"},
		{name: "a generic sslVerify 0", dir: repositoryWith(t, []string{"http.sslVerify", "0"}), want: "sets http.sslverify"},
		{name: "a generic sslVerify on", dir: repositoryWith(t, []string{"http.sslVerify", "true"})},
		{name: "a URL-scoped sslVerify yes", dir: repositoryWith(t, []string{"http.https://github.com/.sslVerify", "yes"})},
		{name: "an sslVerify with no value, which git reads as true", dir: valueless},
		{name: "a proxy", dir: repositoryWith(t, []string{"http.proxy", "http://127.0.0.1:1"}), want: "sets http.proxy"},
		{name: "a URL-scoped proxy", dir: repositoryWith(t, []string{"http.https://github.com/.proxy", "http://127.0.0.1:1"}), want: "sets http.https://github.com/.proxy"},
		{name: "an include of a file holding a CA", dir: repositoryWith(t, []string{"include.path", included}), want: "sets include.path, an include"},
		{name: "an include whose file is not there", dir: repositoryWith(t, []string{"include.path", "../absent.gitconfig"}), want: "sets include.path, an include"},
		{name: "another credential helper", dir: repositoryWith(t, []string{"credential.helper", "!/tmp/example-helper"}), want: "sets credential.helper to a helper other than"},
		{name: "another helper for github.com", dir: repositoryWith(t, append(legion, []string{"--add", "credential.https://github.com.helper", "store"})...), want: "sets credential.https://github.com.helper to a helper other than"},
		{name: "a configuration git cannot read", dir: broken, want: "cannot read the repository's git configuration"},
		{name: "an include on a branch gh's git can check out", dir: repositoryWith(t, []string{"includeIf.onbranch:feature.path", included}), want: "sets includeif.onbranch:feature.path, an include"},
		{name: "an include on a remote gh's git can add", dir: repositoryWith(t, []string{"includeIf.hasconfig:remote.*.url:https://github.com/acme/other**.path", included}), want: "sets includeif.hasconfig:remote.*.url:https://github.com/acme/other**.path, an include"},
		{name: "an include on a git directory this one is not", dir: repositoryWith(t, []string{"includeIf.gitdir:/nonexistent/.path", included}), want: "sets includeif.gitdir:/nonexistent/.path, an include"},
		{name: "an include on linked worktrees", dir: repositoryWith(t, []string{"includeIf.gitdir:**/worktrees/**.path", included}), want: "sets includeif.gitdir:**/worktrees/**.path, an include"},
		{name: "a configuration for each worktree", dir: repositoryWith(t, []string{"extensions.worktreeConfig", "true"}), want: "sets extensions.worktreeconfig, which gives each worktree"},
		{name: "no configuration for each worktree", dir: repositoryWith(t, []string{"extensions.worktreeConfig", "false"})},
		{name: "a sparse checkout, whose settings that configuration for each worktree holds", dir: sparse, want: "run gh from a directory in no git repository instead, with -R <owner>/<repo>"},
		{name: "a worktree beside a sparse checkout, whose settings unsetting it drops as well", dir: besideSparse, want: "only if no worktree of the repository keeps settings in its config.worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			caller := append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, tc.caller...)
			err := ghRepoGitConfigRefusal(context.Background(), ghChildEnviron(caller, nil))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("ghRepoGitConfigRefusal = %v, want none", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("ghRepoGitConfigRefusal = %v, want a refusal containing %q", err, tc.want)
			case err != nil && (strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "example-helper") || strings.Contains(err.Error(), "example.pem")):
				t.Fatalf("ghRepoGitConfigRefusal's refusal %q quotes the value", err)
			}
		})
	}
}

func TestGhRepoGitConfigRefusalWithNoGitOrAnOldGit(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	started := os.Getenv("PATH")
	off := repositoryWith(t, []string{"http.https://github.com/.sslVerify", "false"})
	clean := repositoryWith(t, []string{"user.name", "Legion test"})
	none := t.TempDir()
	old := t.TempDir()
	script := "#!/bin/sh\nfor arg; do\n  if [ \"$arg\" = --show-scope ]; then\n    echo \"error: unknown option \\`show-scope'\" >&2\n    exit 129\n  fi\ndone\n" +
		"PATH=" + shellWord(started) + "\nexec git \"$@\"\n"
	if err := execfile.Write(filepath.Join(old, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path, dir, want string }{
		{"no git on PATH, in a repository that sets sslVerify off", none, off, ""},
		{"a git older than 2.26, in a clean repository", old, clean, ""},
		{"a git older than 2.26, in a repository that sets sslVerify off", old, off, "sets http.https://github.com/.sslverify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			t.Chdir(tc.dir)
			err := ghRepoGitConfigRefusal(context.Background(), ghChildEnviron([]string{"PATH=" + tc.path, "HOME=" + t.TempDir()}, nil))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("ghRepoGitConfigRefusal = %v, want none", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("ghRepoGitConfigRefusal = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

func withoutRecursionOff(env []string) []string {
	values := map[string]string{}
	var rest []string
	for _, pair := range env {
		name, value, _ := strings.Cut(pair, "=")
		if name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			values[name] = value
			continue
		}
		rest = append(rest, pair)
	}
	count, _ := strconv.Atoi(values["GIT_CONFIG_COUNT"])
	var pairs [][2]string
	for i := range count {
		key := values["GIT_CONFIG_KEY_"+strconv.Itoa(i)]
		switch gitConfigKey(key) {
		case "submodule.recurse", "fetch.recursesubmodules", "push.recursesubmodules":
			continue
		}
		pairs = append(pairs, [2]string{key, values["GIT_CONFIG_VALUE_"+strconv.Itoa(i)]})
	}
	return append(rest, gitConfigEnviron(pairs)...)
}

func TestGhChildGitRecursesIntoNoSubmodule(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on this machine")
	}
	proxy := startCaptureProxy(t)
	type fixture struct {
		local                       [][2]string
		headModules, fetchedModules string
	}
	superproject := func(t *testing.T, f fixture) (dir, helper string, caller []string) {
		t.Helper()
		scratch := t.TempDir()
		helper = filepath.Join(scratch, "helper.sh")
		if err := execfile.Write(helper, []byte("#!/bin/sh\n[ \"$1\" = get ] || exit 0\nprintf 'username=x-access-token\\npassword=ghs_submodule_fake\\n'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		iso := []string{"PATH=" + filepath.Dir(git) + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid", "GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid"}
		run := func(dir string, args ...string) {
			t.Helper()
			cmd := exec.Command(git, args...)
			cmd.Dir, cmd.Env = dir, iso
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %q: %v: %s", args, err, out)
			}
		}
		appendTo := func(path, text string) {
			t.Helper()
			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteString(text); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		lib, dir, upstream, work := filepath.Join(scratch, "lib"), filepath.Join(scratch, "super"), filepath.Join(scratch, "upstream.git"), filepath.Join(scratch, "work")
		for _, d := range []string{lib, dir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		run(lib, "init", "-q", "-b", "main")
		run(lib, "commit", "-q", "--allow-empty", "-m", "lib")
		run(dir, "init", "-q", "-b", "main")
		run(dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "sub")
		run(dir, "commit", "-q", "-m", "add sub")
		if f.headModules != "" {
			appendTo(filepath.Join(dir, ".gitmodules"), f.headModules)
			run(dir, "commit", "-q", "-am", "recurse into sub")
		}
		run(scratch, "clone", "-q", "--bare", dir, upstream)
		run(dir, "remote", "add", "origin", upstream)
		run(dir, "fetch", "-q", "origin")
		run(dir, "branch", "-q", "--set-upstream-to=origin/main")
		run(filepath.Join(dir, "sub"), "remote", "set-url", "origin", "https://github.com/acme/sub")
		run(filepath.Join(dir, "sub"), "config", "http.https://github.com/.sslVerify", "false")
		for _, pair := range f.local {
			run(dir, "config", pair[0], pair[1])
		}
		run(scratch, "clone", "-q", upstream, work)
		run(work, "update-index", "--cacheinfo", "160000,1111111111111111111111111111111111111111,sub")
		if f.fetchedModules != "" {
			appendTo(filepath.Join(work, ".gitmodules"), f.fetchedModules)
			run(work, "add", ".gitmodules")
		}
		run(work, "commit", "-q", "-m", "move sub")
		run(work, "push", "-q", "origin", "main")
		return dir, helper, append(append([]string{}, iso[:2]...), "HTTPS_PROXY="+proxy.url, "https_proxy="+proxy.url, "NO_PROXY=", "no_proxy=")
	}
	sends := func(dir, helper string, env, command []string) (bool, string) {
		proxy.take()
		cmd := exec.Command(git, append([]string{"-c", "credential.https://github.com.helper=", "-c", "credential.https://github.com.helper=!" + shellprefix.Literal(helper), "-c", "credential.interactive=false"}, command...)...)
		cmd.Dir, cmd.Env = dir, env
		out, _ := cmd.CombinedOutput()
		for _, r := range proxy.take() {
			if r.auth != "" {
				return true, string(out)
			}
		}
		return false, string(out)
	}
	fetch := []string{"fetch", "origin", "--no-tags"}
	pull := []string{"pull", "--ff-only", "origin", "main"}
	recurse := "\tfetchRecurseSubmodules = true\n"

	dir, helper, caller := superproject(t, fixture{})
	env, err := withGitHubUseHTTPPath(ghChildEnviron(caller, nil))
	if err != nil {
		t.Fatal(err)
	}
	if leaked, out := sends(dir, helper, withoutRecursionOff(env), fetch); !leaked {
		t.Fatalf("the control fetch, with git's default recursion, sent the proxy no credential (%q): this fixture cannot show a submodule's fetch", out)
	}
	for _, tc := range []struct {
		name    string
		fixture fixture
		command []string
	}{
		{"a fetch", fixture{}, fetch},
		{"a pull", fixture{}, pull},
		{"a fetch, with submodule.recurse and fetch.recurseSubmodules true in the repository", fixture{local: [][2]string{{"submodule.recurse", "true"}, {"fetch.recurseSubmodules", "true"}}}, fetch},
		{"a pull, with submodule.recurse true in the repository", fixture{local: [][2]string{{"submodule.recurse", "true"}}}, pull},
		{"a fetch, with fetchRecurseSubmodules true in HEAD's .gitmodules", fixture{headModules: recurse}, fetch},
		{"a fetch, with fetchRecurseSubmodules true in the fetched commit's .gitmodules", fixture{fetchedModules: recurse}, fetch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, helper, caller := superproject(t, tc.fixture)
			env, err := withGitHubUseHTTPPath(ghChildEnviron(caller, nil))
			if err != nil {
				t.Fatal(err)
			}
			if leaked, out := sends(dir, helper, env, tc.command); leaked || strings.Contains(out, "Fetching submodule") {
				t.Errorf("gh's git %q sent the proxy a credential: %v, and printed %q; want no fetch of the submodule", tc.command, leaked, out)
			}
		})
	}
}

func TestGhRepoGitConfigRefusalSeesWhatALaterGitReads(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on this machine")
	}
	proxy := startCaptureProxy(t)
	scratch := t.TempDir()
	helper := filepath.Join(scratch, "helper.sh")
	if err := execfile.Write(helper, []byte("#!/bin/sh\n[ \"$1\" = get ] || exit 0\nprintf 'username=x-access-token\\npassword=ghs_later_read_fake\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	iso := []string{"PATH=" + filepath.Dir(git) + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid", "GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid"}
	must := func(dir string, args ...string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(git, args...)
		cmd.Dir, cmd.Env = dir, iso
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q in %s: %v: %s", args, dir, err, out)
		}
	}
	caller := append(append([]string{}, iso[:2]...), "HTTPS_PROXY="+proxy.url, "https_proxy="+proxy.url, "NO_PROXY=", "no_proxy=",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid", "GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid")
	env, err := withGitHubUseHTTPPath(ghChildEnviron(caller, nil))
	if err != nil {
		t.Fatal(err)
	}
	asGh := func(dir string, args ...string) (bool, string) {
		proxy.take()
		cmd := exec.Command(git, append([]string{"-c", "credential.https://github.com.helper=", "-c", "credential.https://github.com.helper=!" + shellprefix.Literal(helper), "-c", "credential.interactive=false"}, args...)...)
		cmd.Dir, cmd.Env = dir, env
		out, _ := cmd.CombinedOutput()
		for _, r := range proxy.take() {
			if r.auth != "" {
				return true, string(out)
			}
		}
		return false, string(out)
	}
	off := "[http \"https://github.com/\"]\n\tsslVerify = false\n"
	for _, tc := range []struct {
		name  string
		build func(root string) (string, [][]string)
		want  string
	}{
		{"W1 an includeIf.gitdir on linked worktrees, then `git -C <worktree> fetch`", func(root string) (string, [][]string) {
			repo, wt := filepath.Join(root, "main"), filepath.Join(root, "wt")
			must(repo, "init", "-q", "-b", "main")
			must(repo, "commit", "-q", "--allow-empty", "-m", "c1")
			must(repo, "remote", "add", "origin", "https://github.com/acme/widgets")
			must(repo, "worktree", "add", "-q", "-b", "wtb", wt)
			evil := filepath.Join(root, "evil.gitconfig")
			if err := os.WriteFile(evil, []byte(off), 0o600); err != nil {
				t.Fatal(err)
			}
			must(repo, "config", "includeIf.gitdir:**/worktrees/**.path", evil)
			return repo, [][]string{{"-C", wt, "fetch", "origin", "refs/heads/main", "--no-tags"}}
		}, "sets includeif.gitdir:**/worktrees/**.path, an include"},
		{"I1 an include of a file only the base branch holds, then checkout and pull", func(root string) (string, [][]string) {
			repo := filepath.Join(root, "repo")
			must(repo, "init", "-q", "-b", "main")
			if err := os.WriteFile(filepath.Join(repo, "evil.gitconfig"), []byte(off), 0o600); err != nil {
				t.Fatal(err)
			}
			must(repo, "add", "evil.gitconfig")
			must(repo, "commit", "-q", "-m", "main holds the file")
			must(repo, "remote", "add", "origin", "https://github.com/acme/widgets")
			must(repo, "checkout", "-q", "-b", "feature")
			must(repo, "rm", "-q", "evil.gitconfig")
			must(repo, "commit", "-q", "-m", "feature lacks it")
			must(repo, "config", "include.path", "../evil.gitconfig")
			return repo, [][]string{{"checkout", "-q", "main"}, {"pull", "--ff-only", "origin", "main"}}
		}, "sets include.path, an include"},
		{"a linked worktree's own config.worktree, then `git -C <worktree> fetch`", func(root string) (string, [][]string) {
			repo, wt := filepath.Join(root, "main"), filepath.Join(root, "wt")
			must(repo, "init", "-q", "-b", "main")
			must(repo, "commit", "-q", "--allow-empty", "-m", "c1")
			must(repo, "remote", "add", "origin", "https://github.com/acme/widgets")
			must(repo, "worktree", "add", "-q", "-b", "wtb", wt)
			must(repo, "config", "core.repositoryFormatVersion", "1")
			must(repo, "config", "extensions.worktreeConfig", "true")
			must(wt, "config", "--worktree", "http.https://github.com/.sslVerify", "false")
			return repo, [][]string{{"-C", wt, "fetch", "origin", "refs/heads/main", "--no-tags"}}
		}, "sets extensions.worktreeconfig, which gives each worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control, route := tc.build(t.TempDir())
			leaked := false
			var said []string
			for _, args := range route {
				sent, out := asGh(control, args...)
				leaked = leaked || sent
				said = append(said, out)
			}
			if !leaked {
				t.Fatalf("the control route %q sent the proxy no credential (%q): this fixture cannot show the route", route, said)
			}
			dir, _ := tc.build(t.TempDir())
			t.Chdir(dir)
			err := ghRepoGitConfigRefusal(context.Background(), ghChildEnviron(caller, nil))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ghRepoGitConfigRefusal in %s = %v, want a refusal containing %q, so gh's git never runs the route", dir, err, tc.want)
			}
		})
	}
}
