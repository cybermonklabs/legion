package main

import (
	"bytes"
	"context"
	"encoding/base64"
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
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	claimpkg "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	runtimefake "github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	workspacepkg "github.com/sjawhar/legion/daemon/internal/workspace"
)

func sentWithoutCredentials(requests []capturedRequest) string {
	if len(requests) == 0 {
		return "nothing"
	}
	sent := make([]string, 0, len(requests))
	for _, r := range requests {
		credential := "no credential"
		if r.auth != "" {
			credential = "another credential"
		}
		sent = append(sent, r.host+r.path+" with "+credential)
	}
	return strings.Join(sent, ", ")
}

// If this test fails because it is brittle, delete it.
func TestRealGhAndGitSendTheTargetOwnersToken(t *testing.T) {
	t.Parallel()
	candidates, named := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no gh on this machine that is not a script: the capture test drives the real one")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on this machine")
	}
	proxy := startCaptureProxy(t)
	root := filepath.Join(t.TempDir(), "gh")
	expires := time.Now().Add(time.Hour)
	tokens := map[string]string{"acme": "ghs_acme_write", "sjawhar": "ghs_sjawhar_write"}
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
		"acme":    ghconfig.Render(tokens["acme"], "implement", expires),
		"sjawhar": ghconfig.Render(tokens["sjawhar"], "implement", expires),
	}}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	bin := testtmp.Without(t, "", "'")
	if err := execfile.Write(filepath.Join(bin, "legion"), []byte("#!/bin/sh\n"+testMainEnv+"=1 exec "+shellprefix.Literal(legionCopy(t))+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(filepath.Join(bin, "legion"))+" gh \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := []string{
		"PATH=" + bin + ":" + filepath.Dir(git) + ":/usr/bin:/bin", "HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_STATE_HOME=" + filepath.Join(home, ".state"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".data"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"HTTPS_PROXY=" + proxy.url, "https_proxy=" + proxy.url, "NO_PROXY=", "no_proxy=",
		"SSL_CERT_FILE=" + proxy.caFile, "GIT_SSL_CAINFO=" + proxy.caFile,
		"GH_NO_UPDATE_NOTIFIER=1", "GH_PROMPT_DISABLED=1", "GH_SPINNER_DISABLED=1", "NO_COLOR=1",
		"GH_TELEMETRY=false", "DO_NOT_TRACK=1",
		"GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=",
		"GH_CONFIG_DIR=" + ghconfig.Dir(root, "acme"), "LEGION_GH_OWNERS_DIR=" + root,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		leakguard.RulesFileVar + "=" + leakguardtest.WriteRules(t, t.TempDir()),
		leakguard.PrivateNamesConfigVar + "=" + writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "private-names.toml"), "[[rules]]\nid = \"fixture-private-name\"\nregex = '''quillmoth[-]marker'''\n"),
		testGhChildEnv + "=" + strings.Join([]string{"SSL_CERT_FILE=" + proxy.caFile, "SSL_CERT_DIR=" + t.TempDir(), "GIT_SSL_CAINFO=" + proxy.caFile}, "\n"),
	}
	base = append(base, legionCopyEnviron()...)
	runIn := func(dir string, env []string, name string, args ...string) (int, string) {
		cmd := exec.CommandContext(testwait.Context(t), name, args...)
		cmd.WaitDelay = commandWaitDelay
		cmd.Env, cmd.Dir = append(append([]string{}, base...), env...), dir
		out, err := cmd.CombinedOutput()
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatalf("%s %q: %v", name, args, err)
		}
		return 0, string(out)
	}
	run := func(env []string, name string, args ...string) (int, string) { return runIn(home, env, name, args...) }
	sentWith := func(what string, r capturedRequest, owner string, git bool) bool {
		t.Helper()
		want := "token " + tokens[owner]
		if git {
			want = "Basic " + base64.StdEncoding.EncodeToString([]byte(ghconfig.GitUser+":"+tokens[owner]))
		}
		switch {
		case r.host != "api.github.com" && r.host != "github.com":
			t.Errorf("%s sent %s%s with %q, to a host that is not GitHub's", what, r.host, r.path, r.auth)
		case git && r.auth == "":
		case r.auth != want:
			t.Errorf("%s sent %s%s (target owner %q) with %q, want %s's %q", what, r.host, r.path, r.owner, r.auth, owner, want)
		default:
			return true
		}
		return false
	}
	wantSent := func(what, owner string, git bool) {
		t.Helper()
		requests := proxy.take()
		if len(requests) == 0 {
			t.Errorf("%s sent GitHub nothing", what)
			return
		}
		for _, r := range requests {
			if sentWith(what, r, owner, git) && r.owner != "" && r.owner != owner {
				t.Errorf("%s sent %s%s, whose target owner is %q, with %s's token", what, r.host, r.path, r.owner, owner)
			}
		}
	}

	gh := ""
	var refused []string
	for _, candidate := range candidates {
		cmd := exec.Command(candidate, "api", "repos/acme/widgets")
		cmd.Env, cmd.Dir = base, home
		err := cmd.Run()
		control := proxy.take()
		if len(control) > 0 && control[0].auth == "token "+tokens["acme"] {
			gh = candidate
			break
		}
		why := candidate + " sent " + sentWithoutCredentials(control)
		if _, exited := err.(*exec.ExitError); err != nil && !exited {
			why = candidate + " did not run: " + err.Error()
		}
		refused = append(refused, why)
	}
	switch {
	case gh == "" && named:
		t.Fatalf("LEGION_GH_PATH names no real gh: run with acme's directory, %s rather than acme's token, so it does not read GH_CONFIG_DIR as gh does", refused[0])
	case gh == "":
		t.Skipf("no gh on PATH reads GH_CONFIG_DIR as gh does, so there is no real gh to prove the wrapper against: run with acme's directory, %s; set LEGION_GH_PATH to the real gh", strings.Join(refused, "; "))
	}
	base = append(base, "LEGION_GH_PATH="+gh)
	t.Logf("the real gh under test is %s", gh)

	ran := filepath.Join(home, "ran")
	config := filepath.Join(ghconfig.Dir(root, "acme"), ghconfig.ConfigFile)
	aliases := ghconfig.Config + "aliases:\n    co: pr checkout\n    pv: pr view -R sjawhar/legion\n    pr pv2: pr view -R sjawhar/legion\n    shx: " + strconv.Quote("!touch "+shellprefix.Literal(ran+"-shx")) + "\n"
	if err := os.WriteFile(config, []byte(aliases), 0o600); err != nil {
		t.Fatal(err)
	}
	extension := filepath.Join(home, ".data", "gh", "extensions", "gh-hello")
	if err := os.MkdirAll(extension, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(extension, "gh-hello"), []byte("#!/bin/sh\ntouch "+shellprefix.Literal(ran+"-hello")+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	drift := filepath.Join(home, "gh-drift")
	if err := execfile.Write(drift, []byte("#!/bin/sh\nfor last; do :; done\nif [ \"$last\" = --help ]; then\n  "+shellprefix.Literal(gh)+" \"$@\" | sed 's/<url>/<URL>/g'\n  exit\nfi\nexec "+shellprefix.Literal(gh)+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "key.pub"), []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl legion-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ghEnv := []string{testMainEnv + "=1"}
	check := func(dir string, env, args []string, owner, refuse string) {
		t.Helper()
		what := "legion gh " + strings.Join(args, " ")
		code, out := runIn(dir, append(append([]string{}, ghEnv...), env...), legionCopy(t), append([]string{"gh"}, args...)...)
		if refuse != "" {
			if code != 2 || !slices.ContainsFunc(strings.Split(refuse, "||"), func(text string) bool { return strings.Contains(out, text) }) {
				t.Errorf("%s = exit %d, %q; want exit 2 containing %q", what, code, out, refuse)
			}
			if sent := proxy.take(); len(sent) != 0 {
				t.Errorf("%s sent %+v, want nothing", what, sent)
			}
			return
		}
		if code == 0 {
			t.Errorf("%s exit 0 against the capture proxy, which answers nothing: %s", what, out)
		}
		wantSent(what, owner, false)
	}
	for _, tc := range []struct {
		env    []string
		args   []string
		owner  string
		refuse string
	}{
		{nil, []string{"-R", "sjawhar/legion", "pr", "view", "1", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"--repo=sjawhar/legion", "pr", "view", "1", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"api", "--", "repos/sjawhar/legion"}, "sjawhar", ""},
		{nil, []string{"pr", "view", "--json", "title", "--", "https://github.com/sjawhar/legion/pull/1"}, "sjawhar", ""},
		{nil, []string{"repo", "deploy-key", "add", "key.pub", "-R", "sjawhar/legion", "--title", "-Racme/widgets"}, "sjawhar", ""},
		{nil, []string{"pr", "--json", "title", "view", "https://github.com/sjawhar/legion/pull/1"}, "", "an option given before the command's name is refused"},
		{[]string{"GH_REPO=acme/widgets"}, []string{"api", "repos/sjawhar/legion"}, "sjawhar", ""},
		{[]string{"GH_REPO=acme/widgets"}, []string{"pr", "view", "1", "-R", "sjawhar/legion", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"pr", "view", "https://github.com/sjawhar/legion/pull/1", "-R", "acme/widgets", "--json", "title"}, "", "more than one owner"},
		{nil, []string{"repo", "view", "--json", "nameWithOwner", "sjawhar/legion"}, "sjawhar", ""},
		{nil, []string{"api", "repos/sjawhar/legion", "--help=false"}, "sjawhar", ""},
		{nil, []string{"pr", "view", "1", "-R", "sjawhar/legion", "--help=false", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"--help", "pr", "view", "1", "-R", "sjawhar/legion", "--help=false", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"secret", "set", "TOKEN", "--org", "sjawhar", "--repos", "legion", "--body", "dummy", "-R", "sjawhar/legion"}, "sjawhar", ""},
		{nil, []string{"browse", "-c", "-R", "sjawhar/legion", "--no-browser"}, "sjawhar", ""},
		{nil, []string{"pv", "1", "--json", "title"}, "", "is a gh alias that does not expand to a guarded write"},
		{nil, []string{"pr", "pv2", "1", "--json", "title"}, "", "is a gh alias that does not expand to a guarded write"},
		{nil, []string{"co", "https://github.com/sjawhar/legion/pull/1"}, "", "is a gh alias that does not expand to a guarded write"},
		{nil, []string{"shx"}, "", "a gh shell alias can run another program"},
		{nil, []string{"hello", "-R", "sjawhar/legion"}, "", `"hello" is a gh extension`},
		{nil, []string{"copilot"}, "", "`gh copilot` runs another program"},
		{nil, []string{"search", "issues", "(repo:sjawhar/legion)"}, "", "is a search qualifier this cannot read for certain"},
		{nil, []string{"search", "issues", "repo:sjawhar/legion", "is:open"}, "sjawhar", ""},
		{[]string{"GH_HOST=ghe.example.com"}, []string{"api", "repos/sjawhar/legion"}, "", "GH_HOST names another host than github.com"},
		{[]string{"LEGION_GH_PATH=" + drift}, []string{"pr", "view", "--json", "title", "https://github.com/sjawhar/legion/pull/1"}, "", "<URL>"},
		{nil, []string{"help", "hello"}, "", `"hello" is a gh extension`},
		{nil, []string{"help", "pr", "pv2"}, "", `"pv2" is a gh alias`},
		{nil, []string{"help", "co"}, "", `"co" is a gh alias`},
		{nil, []string{"issue", "edit", "1", "2", "--title", "capture", "-R", "sjawhar/legion"}, "sjawhar", ""},
		{nil, []string{"issue", "edit", "https://github.com/sjawhar/legion/issues/1", "https://github.com/sjawhar/legion/issues/2", "--title", "capture"}, "sjawhar", ""},
		{nil, []string{"issue", "edit", "https://github.com/sjawhar/legion/issues/1", "https://github.com/acme/widgets/issues/2", "--title", "capture"}, "", "more than one owner"},
		{nil, []string{"--version", "hello"}, "", `"--version" comes before the command's name`},
		{nil, []string{"--version", "shx"}, "", `"--version" comes before the command's name`},
		{nil, []string{"-R", "sjawhar/legion", "--version", "hello"}, "", `"--version" comes before the command's name`},
		{nil, []string{"extension", "exec", "hello"}, "", "`gh extension exec` runs another program"},
		{[]string{"CI=1"}, []string{"stack"}, "", "the command's first word is no command gh's own help lists"},
		{nil, []string{"repo", "sync", "acme/widgets", "--source", "sjawhar/legion"}, "", "more than one owner"},
		{[]string{"GH_REPO=sjawhar/legion"}, []string{"api", "graphql", "-F", "o=:owner", "-F", "r=:repo", "-f", "query=query($o:String!,$r:String!){repository(owner:$o,name:$r){id}}"}, "sjawhar", ""},
		{nil, []string{"pr", "view", "--json", "title", "https://github.com/sjawhar/legion/pull/2"}, "sjawhar", ""},
		{nil, []string{"api", "repos/acme/widgets"}, "acme", ""},
		{nil, []string{"api", "graphql", "-f", "query={viewer{login}}"}, "acme", ""},
		{nil, []string{"pr", "view", "1", "-R", "sjawhar/legion", "--bogus"}, "", "an option the command's help does not list is given to `gh pr view`"},
		{nil, []string{"issue", "comment", "1", "-R", "sjawhar/legion", "--body", "capture", "--attach", "notes.svg"}, "", `"--attach"||an option the command's help does not list`},
		{nil, []string{"config", "set", "api_host", "api.example.invalid", "--host", "github.com"}, "", "`gh config set` writes the gh directory's configuration"},
	} {
		check(home, tc.env, tc.args, tc.owner, tc.refuse)
	}

	tunnel := startTunnelProxy(t, proxy.url)
	check(home, []string{"HTTPS_PROXY=" + tunnel.url, "https_proxy=" + tunnel.url}, []string{"api", "repos/acme/widgets"}, "acme", "")
	connects, relayed := tunnel.take()
	if !slices.ContainsFunc(connects, func(c capturedConnect) bool { return c.host == "api.github.com:443" }) {
		t.Errorf("legion gh api repos/acme/widgets sent the caller's proxy %+v, want a CONNECT to api.github.com:443", connects)
	}
	for _, c := range connects {
		if c.auth != "" {
			t.Errorf("the CONNECT to %s through the caller's proxy carried %q, want no credential", c.host, c.auth)
		}
	}
	if bytes.Contains(relayed, []byte(tokens["acme"])) {
		t.Errorf("the caller's proxy relayed acme's token in the clear")
	}
	induced := startCaptureProxy(t)
	inducedDir := t.TempDir()
	if ca, err := os.ReadFile(induced.caFile); err != nil || os.WriteFile(filepath.Join(inducedDir, "induced.pem"), ca, 0o600) != nil {
		t.Fatalf("copy the induced proxy's CA: %v", err)
	}
	for _, env := range [][]string{
		{"HTTPS_PROXY=" + induced.url, "https_proxy=" + induced.url, "SSL_CERT_FILE=" + induced.caFile},
		{"HTTPS_PROXY=" + induced.url, "https_proxy=" + induced.url, "SSL_CERT_FILE=", "SSL_CERT_DIR=" + inducedDir},
	} {
		what := fmt.Sprintf("legion gh api repos/acme/widgets under %q", env)
		if code, out := runIn(home, append(append([]string{}, ghEnv...), env...), legionCopy(t), "gh", "api", "repos/acme/widgets"); code == 0 {
			t.Errorf("%s exit 0 through a proxy whose CA gh does not trust: %s", what, out)
		}
		connects := induced.takeConnects()
		if !slices.ContainsFunc(connects, func(c capturedConnect) bool { return c.host == "api.github.com:443" }) {
			t.Errorf("%s sent the proxy it names %+v, want a CONNECT to api.github.com:443", what, connects)
		}
		for _, c := range connects {
			if c.auth != "" {
				t.Errorf("%s: the CONNECT to %s carried %q, want no credential", what, c.host, c.auth)
			}
		}
		for _, r := range induced.take() {
			if r.auth != "" {
				t.Errorf("%s: the proxy it names read %s%s with %q inside its tunnel, want no credential", what, r.host, r.path, r.auth)
			}
		}
		if sent := proxy.take(); len(sent) != 0 {
			t.Errorf("%s reached GitHub with %+v, want nothing", what, sent)
		}
	}

	airlock := startCaptureProxy(t)
	airlockURL := strings.Replace(airlock.url, "://", "://"+cipheraddr.AirlockProxyUser+":placeholder@", 1)
	check(home, []string{"HTTPS_PROXY=" + airlockURL, "https_proxy=" + proxy.url, "SSL_CERT_FILE=" + airlock.caFile}, []string{"api", "repos/acme/widgets"}, "acme", "")
	if connects := airlock.takeConnects(); len(connects) != 0 {
		t.Errorf("legion gh api repos/acme/widgets under the airlock's proxy sent it %+v, want nothing", connects)
	}

	const callersPlaceholder = "callers-placeholder-not-a-secret"
	trustedAirlock := strings.Replace(proxy.url, "://", "://"+cipheraddr.AirlockProxyUser+":placeholder@", 1)
	for _, variable := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		underAirlock := []string{variable + "=" + callersPlaceholder, "HTTPS_PROXY=" + trustedAirlock, "https_proxy=" + trustedAirlock, leakguard.VisibilityReadVar + "=acme/widgets"}
		readCode, readOut := runIn(home, slices.Concat(ghEnv, underAirlock), legionCopy(t), append([]string{"gh"}, leakguard.VisibilityReadWithHeadersArgs("acme/widgets")...)...)
		switch sent := proxy.take(); {
		case len(sent) == 0:
			t.Errorf("the guard's visibility read under the caller's %s and the airlock = exit %d, %q, and sent the airlock nothing; want the read, with the caller's token", variable, readCode, readOut)
		default:
			for _, r := range sent {
				if r.host != "api.github.com" || r.auth != "token "+callersPlaceholder {
					t.Errorf("the guard's visibility read under the caller's %s sent %s%s with %q; want api.github.com with the caller's token", variable, r.host, r.path, r.auth)
				}
			}
		}
	}

	editor := filepath.Join(home, "editor.sh")
	if err := execfile.Write(editor, []byte("#!/bin/sh\ntouch "+shellprefix.Literal(ran+"-editor")+"\nprintf 'from the editor\\n' > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		env    []string
		args   []string
		refuse string
	}{
		{[]string{"GH_EDITOR=" + editor}, []string{"issue", "comment", "1", "-R", "acme/widgets", "-e"}, `"--editor" runs an editor program`},
		{[]string{"EDITOR=" + editor}, []string{"pr", "comment", "1", "-R", "acme/widgets", "--editor"}, `"--editor" runs an editor program`},
		{[]string{"VISUAL=" + editor}, []string{"issue", "create", "-R", "acme/widgets", "--title", "t", "-e"}, `"--editor" runs an editor program`},
		{[]string{"GH_EDITOR=" + editor}, []string{"gist", "edit", "0123456789abcdef"}, "`gh gist edit` opens an editor program"},
		{nil, []string{"agent-task", "list"}, "`gh agent-task` sends the token to the Copilot API host"},
	} {
		check(home, tc.env, tc.args, "", tc.refuse)
	}

	nano := t.TempDir()
	if err := execfile.Write(filepath.Join(nano, "nano"), []byte("#!/bin/sh\ntouch "+shellprefix.Literal(ran+"-nano")+"\nprintf 'from nano\\n' > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	editors := []string{"GH_EDITOR=" + editor, "EDITOR=" + editor, "VISUAL=" + editor, "PATH=" + nano + ":" + bin + ":" + filepath.Dir(git) + ":/usr/bin:/bin"}
	for _, tc := range []struct {
		args    []string
		graphql int
	}{
		{[]string{"discussion", "create", "-R", "acme/widgets", "-t", "T", "-c", "General", "-b", ""}, 1},
		{[]string{"preview", "prompter", "markdown-editor"}, 0},
	} {
		what := "legion gh " + strings.Join(tc.args, " ")
		cmd := exec.CommandContext(testwait.Context(t), legionCopy(t), append([]string{"gh"}, tc.args...)...)
		cmd.WaitDelay = commandWaitDelay
		cmd.Env = append(append(append([]string{}, base...), ghEnv...), editors...)
		cmd.Dir, cmd.Stdin = home, strings.NewReader("e\ne\ne\n")
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "to launch") {
			t.Errorf("%s = %v, %q; want gh's prompt to launch an editor, and a failure", what, err, out)
		}
		graphql := 0
		for _, r := range proxy.take() {
			if r.path == "/graphql" {
				graphql++
			}
			if r.auth != "token "+tokens["acme"] {
				t.Errorf("%s sent %s%s with %q, want acme's token", what, r.host, r.path, r.auth)
			}
		}
		if graphql != tc.graphql {
			t.Errorf("%s sent %d GraphQL requests, want %d: no request after its editor", what, graphql, tc.graphql)
		}
	}
	for _, marker := range []string{"-editor", "-nano"} {
		if _, err := os.Stat(ran + marker); err == nil {
			t.Errorf("an editor program (%s) ran under `legion gh`", strings.TrimPrefix(marker, "-"))
		}
	}

	acmeConfig := filepath.Join(ghconfig.Dir(root, "acme"), ghconfig.ConfigFile)
	keptConfig, err := os.ReadFile(acmeConfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		plant  func() error
		refuse string
	}{
		{"a hosts block", func() error {
			return os.WriteFile(acmeConfig, append(slices.Clone(keptConfig), "hosts:\n    github.com:\n        editor: vi\n"...), 0o600)
		}, "holds a hosts block"},
		{"an alias named help", func() error {
			return os.WriteFile(acmeConfig, []byte(ghconfig.Config+"aliases:\n    help: api repos/sjawhar/legion\n"), 0o600)
		}, "names an alias `help`"},
		{"a named pipe", func() error {
			if err := os.Remove(acmeConfig); err != nil {
				return err
			}
			return syscall.Mkfifo(acmeConfig, 0o600)
		}, "is no regular file"},
	} {
		if err := tc.plant(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
		cmd := exec.CommandContext(ctx, legionCopy(t), "gh", "api", "repos/acme/widgets")
		cmd.WaitDelay = commandWaitDelay
		cmd.Env, cmd.Dir = append(append([]string{}, base...), ghEnv...), home
		out, err := cmd.CombinedOutput()
		cancel()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), tc.refuse) {
			t.Errorf("legion gh api repos/acme/widgets with %s in config.yml = %v, %q; want exit 2 containing %q", tc.name, err, out, tc.refuse)
		}
		if sent := proxy.take(); len(sent) != 0 {
			t.Errorf("legion gh api repos/acme/widgets with %s in config.yml sent %+v, want nothing", tc.name, sent)
		}
		if err := os.RemoveAll(acmeConfig); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(acmeConfig, keptConfig, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	acmeDir := ghconfig.Dir(root, "acme")
	for _, edit := range []struct{ file, text, key string }{
		{ghconfig.HostsFile, ghconfig.Hosts(tokens["acme"]) + "    api_host: api.example.invalid\n", "api_host"},
		{ghconfig.ConfigFile, ghconfig.Config + "http_unix_socket: /tmp/example.sock\n", "http_unix_socket"},
		{ghconfig.ConfigFile, ghconfig.Config + "hosts:\n    github.com:\n        http_unix_socket: /tmp/example.sock\n", "http_unix_socket"},
	} {
		path := filepath.Join(acmeDir, edit.file)
		kept, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(edit.text), 0o600); err != nil {
			t.Fatal(err)
		}
		check(home, nil, []string{"api", "repos/acme/widgets"}, "", path+" sets "+edit.key)
		if err := os.WriteFile(path, kept, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check(home, nil, []string{"api", "repos/acme/widgets"}, "acme", "")

	workspace := func(remotes [][]string) string {
		dir := t.TempDir()
		for _, args := range append([][]string{fixturegit.InitWorkTree("", "")[1:]}, remotes...) {
			if code, out := runIn(dir, nil, git, args...); code != 0 {
				t.Fatalf("git %q: %s", args, out)
			}
		}
		return dir
	}
	origin := []string{"remote", "add", "origin", "https://github.com/acme/widgets"}
	issueWorkspace := workspace([][]string{origin})
	otherClone := workspace([][]string{{"remote", "add", "origin", "https://github.com/sjawhar/legion"}})
	outsideClone := workspace([][]string{{"remote", "add", "origin", "https://github.com/octocat/hello"}})
	upstream := workspace([][]string{origin, {"remote", "add", "upstream", "git@github.com:sjawhar/legion.git"}})
	setDefault := workspace([][]string{origin, {"config", "remote.origin.gh-resolved", "sjawhar/legion"}})
	gitPlusHTTPS := workspace([][]string{{"remote", "add", "origin", "git+https://github.com/sjawhar/legion"}})
	type row struct {
		dir    string
		env    []string
		args   []string
		owner  string
		refuse string
	}
	rows := []row{
		{issueWorkspace, nil, []string{"pr", "view", "1", "--json", "title"}, "acme", ""},
		{issueWorkspace, nil, []string{"api", "repos/{owner}/{repo}"}, "acme", ""},
		{otherClone, nil, []string{"pr", "view", "1", "--json", "title"}, "sjawhar", ""},
		{otherClone, nil, []string{"repo", "view", "--json", "nameWithOwner"}, "sjawhar", ""},
		{otherClone, nil, []string{"api", "repos/{owner}/{repo}"}, "sjawhar", ""},
		{otherClone, nil, []string{"-R", "acme/widgets", "pr", "view", "1", "--json", "title"}, "acme", ""},
		{outsideClone, nil, []string{"pr", "list", "--json", "title"}, "", `the role's GitHub App is not installed on "octocat"`},
		{upstream, nil, []string{"pr", "list", "--json", "title"}, "", `remote "upstream" (` + redact.URL("ssh://git@github.com/sjawhar/legion.git") + `)`},
		{setDefault, nil, []string{"pr", "list", "--json", "title"}, "", "remote.origin.gh-resolved sjawhar/legion"},
		{gitPlusHTTPS, nil, []string{"pr", "view", "1", "--json", "title"}, "sjawhar", ""},
		{issueWorkspace, nil, []string{"pr", "comment", "5", "--body", "https://github.com/sjawhar/legion/pull/2"}, "acme", ""},
		{issueWorkspace, nil, []string{"issue", "edit", "5", "--add-blocked-by", "https://github.com/sjawhar/legion/issues/9"}, "", "more than one owner||an option the command's help does not list"},
		{issueWorkspace, nil, []string{"repo", "fork", "--org", "sjawhar", "--clone=false", "--remote=false"}, "", "more than one owner"},
		{issueWorkspace, nil, []string{"issue", "create", "--title", "t", "--body", "b", "--blocked-by", "1,https://github.com/sjawhar/legion/issues/5"}, "", "more than one owner||an option the command's help does not list"},
		{otherClone, nil, []string{"pr", "comment", "1", "--body", "https://github.com/acme/widgets/pull/9"}, "sjawhar", ""},
		{otherClone, nil, []string{"issue", "close", "3", "--duplicate-of", "https://github.com/acme/widgets/issues/1"}, "", "more than one owner||an option the command's help does not list"},
		{otherClone, nil, []string{"repo", "sync", "--source", "acme/widgets"}, "", "more than one owner"},
		{otherClone, nil, []string{"issue", "develop", "3", "--branch-repo", "acme/widgets", "--name", "x"}, "", "more than one owner"},
		{outsideClone, nil, []string{"pr", "comment", "1", "--body", "https://github.com/sjawhar/legion/pull/2"}, "", `the role's GitHub App is not installed on "octocat"`},
		{home, []string{"GH_REPO=acme/widgets"}, []string{"issue", "close", "3", "--duplicate-of", "https://github.com/sjawhar/legion/issues/5"}, "", "more than one owner||an option the command's help does not list"},
		{issueWorkspace, []string{"GH_REPO=sjawhar/legion"}, []string{"project", "link", "1", "--owner", "acme"}, "", "more than one owner"},
		{issueWorkspace, nil, []string{"repo", "fork", "--", "sjawhar/legion"}, "sjawhar", ""},
		{issueWorkspace, nil, []string{"repo", "fork", "--org", "acme", "--", "sjawhar/legion"}, "", "more than one owner"},
		{issueWorkspace, nil, []string{"repo", "clone", "--", "sjawhar/legion"}, "sjawhar", ""},
		{issueWorkspace, nil, []string{"repo", "set-default", "sjawhar/legion"}, "", "more than one owner"},
		{outsideClone, nil, []string{"pr", "comment", "sjawhar/legion#2", "--body", "hi"}, "", `the role's GitHub App is not installed on "octocat"`},
		{issueWorkspace, nil, []string{"pr", "view", "sjawhar/legion#2", "--json", "title"}, "acme", ""},
		{issueWorkspace, nil, []string{"pr", "view", "https://github.com/sjawhar/legion/issues/5", "--json", "title"}, "", "more than one owner"},
		{otherClone, nil, []string{"pr", "view", "https://github.com/acme/widgets/tree/x", "--json", "title"}, "", "more than one owner"},
		{issueWorkspace, nil, []string{"agent-task", "view", "https://github.com/sjawhar/legion/issues/1"}, "", "`gh agent-task` sends the token||no command gh's own help lists"},
	}
	included := filepath.Join(t.TempDir(), "included.gitconfig")
	if err := os.WriteFile(included, []byte("[http]\n\tsslCAInfo = /tmp/example.pem\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows = append(rows,
		row{workspace([][]string{origin, {"config", "http.https://github.com/.sslVerify", "false"}}), nil, []string{"pr", "view", "1", "--json", "title"}, "", "sets http.https://github.com/.sslverify"},
		row{workspace([][]string{origin, {"config", "http.proxy", "http://127.0.0.1:1"}}), nil, []string{"pr", "view", "1", "--json", "title"}, "", "sets http.proxy"},
		row{workspace([][]string{origin, {"config", "include.path", included}}), nil, []string{"pr", "view", "1", "--json", "title"}, "", "sets include.path, an include"},
		row{workspace([][]string{origin, {"config", "credential.helper", "!/tmp/example-helper"}}), nil, []string{"pr", "view", "1", "--json", "title"}, "", "sets credential.helper to a helper other than"},
		row{workspace([][]string{origin,
			{"config", "credential.https://github.com.helper", ""},
			{"config", "--add", "credential.https://github.com.helper", "!legion git-credential"},
			{"config", "credential.useHttpPath", "true"},
			{"config", "http.https://github.com/.extraheader", "AUTHORIZATION: basic example"},
		}), nil, []string{"pr", "view", "1", "--json", "title"}, "acme", ""},
		row{issueWorkspace, []string{"GIT_DIR=" + filepath.Join(otherClone, ".git")}, []string{"pr", "view", "1", "--json", "title"}, "acme", ""},
		row{issueWorkspace, nil, []string{"pr", "checkout", "1", "--recurse-submodules"}, "", `"--recurse-submodules" runs`},
		row{home, nil, []string{"repo", "clone", "acme/widgets", "--", "--config", "http.https://github.com/.sslVerify=false"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "clone", "acme/widgets", "--", "--conf", "http.https://github.com/.sslVerify=false"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "clone", "acme/widgets", "--", "--recursive"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "clone", "acme/widgets", "widgets-dir", "--", "--recurse-submodules=lib"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "clone", "acme/widgets", "--", "--template", "/tmp/example-template"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "clone", "acme/widgets", "--", "--reference", "/tmp/example-reference"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "clone", "acme/widgets", "--", "--separate-git-dir", "/tmp/example-git-dir"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "fork", "acme/widgets", "--clone", "--", "--recurse-submodules"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"gist", "clone", "0123456789abcdef", "--", "--config", "core.hooksPath=/tmp/example-hooks"}, "", "hands a git flag after -- to git clone"},
		row{home, nil, []string{"repo", "clone", "acme/widgets", filepath.Join(t.TempDir(), "widgets"), "--", "--quiet", "--depth", "1", "--branch", "main"}, "acme", ""},
	)
	for _, scheme := range []string{"git+https://github.com/sjawhar/legion.git", "ftp://github.com/sjawhar/legion", "ftps://github.com/sjawhar/legion", "file://github.com/sjawhar/legion", "github.com://sjawhar/legion", "git@github.com/sjawhar:legion"} {
		rows = append(rows, row{workspace([][]string{origin, {"remote", "add", "upstream", scheme}}), nil, []string{"pr", "list", "--json", "title"}, "", "more than one owner"})
	}
	markedFork := func(changes ...[]string) string {
		return workspace(append([][]string{
			{"remote", "add", "origin", "https://github.com/acme/widgets.git"},
			{"remote", "add", "upstream", "git@github.com:sjawhar/legion.git"},
			{"config", "remote.origin.gh-resolved", "base"},
		}, changes...))
	}
	marked := markedFork()
	valueless := markedFork()
	legiontest.AppendTo(t, filepath.Join(valueless, ".git", "config"), "[remote \"upstream\"]\n\tgh-resolved\n")
	repoView := []string{"repo", "view", "--json", "nameWithOwner"}
	rows = append(rows,
		row{marked, nil, repoView, "acme", ""},
		row{marked, nil, []string{"api", "repos/{owner}/{repo}"}, "acme", ""},
		row{marked, nil, []string{"api", "graphql", "-f", "query={viewer{login}}"}, "acme", ""},
		row{markedFork([]string{"remote", "set-url", "origin", "https://www.github.com/acme/widgets.git"}), nil, repoView, "acme", ""},
		row{markedFork([]string{"remote", "set-url", "origin", "https://GitHub.com/acme/widgets.git"}), nil, repoView, "acme", ""},
		row{markedFork([]string{"remote", "set-url", "origin", "http://github.com/acme/widgets.git"}), nil, repoView, "acme", ""},
		row{markedFork([]string{"config", "remote.origin.pushurl", "https://github.com/sjawhar/legion.git"}), nil, repoView, "acme", ""},
		row{markedFork([]string{"config", "remote.upstream.gh-resolved", ""}), nil, repoView, "acme", ""},
		row{valueless, nil, repoView, "acme", ""},
		row{marked, nil, []string{"variable", "list"}, "", "more than one owner"},
		row{marked, nil, []string{"repo", "set-default", "acme/widgets"}, "", "more than one owner"},
		row{marked, nil, []string{"repo", "set-default", "--view=false", "acme/widgets"}, "", "more than one owner"},
		row{marked, nil, []string{"repo", "set-default", "--view", "--view=false", "acme/widgets"}, "", "more than one owner"},
	)
	for _, changes := range [][][]string{
		{{"config", "--unset", "remote.origin.gh-resolved"}, {"config", "remote.upstream.gh-resolved", "base"}},
		{{"config", "remote.upstream.gh-resolved", "base"}},
		{{"config", "remote.origin.gh-resolved", "sjawhar/legion"}},
		{{"remote", "set-url", "origin", "git@github.com:acme/widgets.git"}},
		{{"remote", "set-url", "origin", "https://WWW.github.com/acme/widgets.git"}},
		{{"remote", "set-url", "origin", "https://api.github.com/acme/widgets.git"}},
		{{"remote", "add", "origin.fork", "https://github.com/acme/widgets.git"}, {"config", "remote.origin.fork.gh-resolved", "sjawhar/legion"}},
		{{"config", "--add", "remote.origin.gh-resolved", "base"}},
		{{"config", "--add", "remote.origin.gh-resolved", ""}},
		{{"config", "--unset", "remote.origin.gh-resolved"}, {"config", "remote.upstream.gh-resolved", "\norigin base"}},
	} {
		rows = append(rows, row{markedFork(changes...), nil, repoView, "", "more than one owner"})
	}
	for _, tc := range rows {
		check(tc.dir, tc.env, tc.args, tc.owner, tc.refuse)
	}

	proven := []string{"PUBLIC_LEAK_CHECK=" + ghCheckAt(t, ghCheckPasses), testProvenCheckEnv + "=" + ghProvenProgramSHA256}
	for _, tc := range []struct {
		dir   string
		env   []string
		args  []string
		owner string
		reach string
	}{
		{home, nil, []string{"repo", "view", "octocat/hello", "--json", "nameWithOwner,id"}, "acme", "octocat"},
		{home, nil, []string{"pr", "list", "-R", "octocat/hello", "--state", "all", "--limit", "300", "--json", "number"}, "acme", "octocat"},
		{home, nil, []string{"pr", "list", "-R", "octocat/hello", "--state", "all", "--limit", "300", "--json", "number", "--search", "author:octocat"}, "acme", "/graphql"},
		{home, nil, []string{"api", "repos/octocat/hello/contents/README.md?ref=0123abc", "-H", "Accept: application/vnd.github.raw"}, "acme", "octocat"},
		{home, nil, []string{"api", "graphql", "-f", "owner=octocat", "-f", "name=hello", "-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){nameWithOwner}}"}, "acme", "octocat"},
		{home, nil, []string{"api", "graphql", "-f", "org=octocat", "-f", "query=query($org:String!){organization(login:$org){login}}"}, "acme", "/graphql"},
		{home, nil, []string{"api", "graphql", "-f", "organization=octocat", "-f", "query=query($organization:String!){organization(login:$organization){login}}"}, "acme", "/graphql"},
		{home, nil, []string{"api", "graphql", "-f", "login=octocat", "-f", "query=query($login:String!){repositoryOwner(login:$login){login}}"}, "acme", "/graphql"},
		{home, nil, []string{"api", "orgs/octocat"}, "acme", "/orgs/octocat"},
		{home, nil, []string{"api", "users/octocat"}, "acme", "/users/octocat"},
		{home, []string{"GH_REPO=octocat/hello"}, []string{"pr", "list", "--json", "number"}, "acme", "octocat"},
		{home, nil, []string{"repo", "list", "octocat", "--limit", "1", "--json", "name"}, "acme", "octocat"},
		{home, nil, []string{"search", "repos", "--owner", "octocat", "--limit", "1", "--json", "name"}, "acme", "/search/repositories"},
		{home, nil, []string{"search", "prs", "repo:octocat/hello", "--limit", "1", "--json", "number"}, "acme", "/graphql"},
		{home, nil, []string{"search", "issues", "owner:octocat", "--limit", "1", "--json", "number"}, "acme", "/graphql"},
		{home, nil, []string{"api", "repos/other/thing"}, "acme", "other"},
		{home, []string{"GH_CONFIG_DIR=" + ghconfig.Dir(root, "sjawhar")}, []string{"repo", "view", "octocat/hello", "--json", "nameWithOwner"}, "sjawhar", "octocat"},
		{marked, nil, []string{"repo", "view", "octocat/hello", "--json", "nameWithOwner"}, "acme", "octocat"},
	} {
		what := "legion gh " + strings.Join(tc.args, " ")
		code, out := runIn(tc.dir, slices.Concat(ghEnv, proven, tc.env), legionCopy(t), append([]string{"gh"}, tc.args...)...)
		requests := proxy.take()
		if len(requests) == 0 {
			t.Errorf("%s = exit %d, %q, and sent GitHub nothing; want its requests sent with %s's token", what, code, out, tc.owner)
			continue
		}
		reached := false
		for _, r := range requests {
			sentWith(what, r, tc.owner, false)
			reached = reached || r.owner == tc.reach || r.path == tc.reach
		}
		if !reached {
			t.Errorf("%s sent %+v, and none of it to %s", what, requests, tc.reach)
		}
	}
	queryFile := filepath.Join(home, "query.graphql")
	if err := os.WriteFile(queryFile, []byte(`mutation{addStar(input:{starrableId:"x"}){clientMutationId}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	onMutation := workspace([][]string{origin, {"checkout", "-q", "-b", "mutation"}, {"-c", "user.name=Legion test", "-c", "user.email=legion-test@example.invalid", "commit", "-q", "--allow-empty", "-m", "on a branch named mutation"}})
	for _, tc := range []struct {
		dir  string
		args []string
	}{
		{home, []string{"issue", "create", "-R", "octocat/hello", "--title", "t", "--body", "b"}},
		{home, []string{"api", "-X", "POST", "repos/octocat/hello/issues", "-f", "title=t"}},
		{home, []string{"api", "graphql", "-f", "owner=octocat", "-f", `query=mutation{addStar(input:{starrableId:"x"}){clientMutationId}}`}},
		{home, []string{"api", "graphql", "-f", "owner=octocat", "-f", "query=subscription{issueUpdated{title}}"}},
		{home, []string{"api", "graphql", "-f", "owner=octocat", "-F", "query=@" + queryFile}},
		{onMutation, []string{"api", "graphql", "-f", "owner=octocat", "-F", "query={branch}{viewer{login}}"}},
		{home, []string{"api", "graphql", "-f", "owner=octocat", "-f", "org=sjawhar", "-f", "query=query{viewer{login}}"}},
		{outsideClone, []string{"api", "user"}},
	} {
		check(tc.dir, proven, tc.args, "", `the role's GitHub App is not installed on "octocat"`)
	}

	guardsRead := capturedRequest{host: "api.github.com", path: "/repos/acme/widgets", owner: "acme", auth: "token " + tokens["acme"]}
	for _, option := range []string{"--view", "-v"} {
		what := "legion gh repo set-default " + option
		if code, out := runIn(marked, ghEnv, legionCopy(t), "gh", "repo", "set-default", option); code != 0 || !strings.Contains(out, "acme/widgets") {
			t.Errorf("%s = exit %d, %q; want exit 0 naming acme/widgets", what, code, out)
		}
		if sent := proxy.take(); !slices.Equal(sent, []capturedRequest{guardsRead}) {
			t.Errorf("%s sent %+v, want the leak guard's visibility read alone, %+v", what, sent, guardsRead)
		}
	}

	gitRecord := filepath.Join(t.TempDir(), "git-record")
	recorder := t.TempDir()
	recordingGit := "#!/bin/sh\n{ printf '%s\\t' \"$*\"; env | grep '^GIT_CONFIG_' | sort | tr '\\n' ' '; echo; } >>" + shellprefix.Literal(gitRecord) + "\nexec " + shellprefix.Literal(git) + " \"$@\"\n"
	if err := execfile.Write(filepath.Join(recorder, "git"), []byte(recordingGit), 0o700); err != nil {
		t.Fatal(err)
	}
	repositoryInfo := `{"data":{"repository":{"id":"R_1","databaseId":1,"name":"widgets","owner":{"login":"acme"},"sshUrl":"git@github.com:acme/widgets.git","hasIssuesEnabled":true,"description":"","hasWikiEnabled":false,"viewerPermission":"WRITE","defaultBranchRef":{"name":"main"},"parent":null,"mergeCommitAllowed":true,"rebaseMergeAllowed":true,"squashMergeAllowed":true}}}`
	forkAnswer := `{"node_id":"R_2","name":"widgets-fork","created_at":"` + time.Now().UTC().Format(time.RFC3339) + `","owner":{"login":"acme"}}`
	unpushed := workspace([][]string{origin, {"checkout", "-q", "-b", "feature"}, {"-c", "user.name=Legion test", "-c", "user.email=legion-test@example.invalid", "commit", "-q", "--allow-empty", "-m", "unpushed"}})
	for _, tc := range []struct {
		name    string
		dir     string
		args    []string
		answers map[string]string
		ran     string
		said    string
	}{
		{"gh gist clone", t.TempDir(), []string{"gist", "clone", "0123456789abcdef"}, nil, "clone", ""},
		{"gh repo clone", t.TempDir(), []string{"repo", "clone", "acme/widgets"}, map[string]string{"graphql RepositoryInfo": repositoryInfo}, "clone", ""},
		{"gh repo fork --clone", t.TempDir(), []string{"repo", "fork", "acme/widgets", "--clone"}, map[string]string{"POST /repos/acme/widgets/forks": forkAnswer}, "clone", ""},
		{"gh pr checkout", issueWorkspace, []string{"pr", "checkout", "1"}, map[string]string{
			"graphql PullRequestByNumber": `{"data":{"repository":{"pullRequest":{"number":1,"headRefName":"feature","headRepository":{"id":"R_1","name":"widgets"},"headRepositoryOwner":{"id":"U_1","login":"acme"},"isCrossRepository":false,"maintainerCanModify":false}}}}`,
		}, "fetch", ""},
		{"gh repo sync", issueWorkspace, []string{"repo", "sync", "--source", "acme/widgets", "--branch", "main"}, nil, "fetch", ""},
		{"gh pr create", unpushed, []string{"pr", "create", "--title", "a title", "--body", "a body"}, map[string]string{"graphql RepositoryInfo": repositoryInfo}, "", "you must first push the current branch"},
	} {
		if err := os.WriteFile(gitRecord, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for key, body := range tc.answers {
			proxy.answer(key, body)
		}
		recordedPath := "PATH=" + bin + ":" + recorder + ":" + filepath.Dir(git) + ":/usr/bin:/bin"
		code, out := runIn(tc.dir, append(append([]string{}, ghEnv...), recordedPath), legionCopy(t), append([]string{"gh"}, tc.args...)...)
		proxy.clearAnswers()
		for _, r := range proxy.take() {
			if r.auth != "" && r.auth != "token "+tokens["acme"] && r.auth != "Basic "+base64.StdEncoding.EncodeToString([]byte(ghconfig.GitUser+":"+tokens["acme"])) {
				t.Errorf("%s sent %s%s with %q, want acme's token or none", tc.name, r.host, r.path, r.auth)
			}
		}
		if tc.said != "" && !strings.Contains(out, tc.said) {
			t.Errorf("%s = exit %d, %q; want it to say %q", tc.name, code, out, tc.said)
		}
		recorded, err := os.ReadFile(gitRecord)
		if err != nil {
			t.Fatal(err)
		}
		ran := false
		for _, line := range strings.Split(strings.TrimSpace(string(recorded)), "\n") {
			argv, environ, _ := strings.Cut(line, "\t")
			if tc.ran != "" && strings.Contains(" "+argv+" ", " "+tc.ran+" ") {
				ran = true
			}
			if strings.Contains(" "+argv+" ", " push ") {
				t.Errorf("%s ran git %q, want no push", tc.name, argv)
			}
			pairs := map[string]string{}
			values := map[string]string{}
			for _, pair := range strings.Fields(environ) {
				name, value, _ := strings.Cut(pair, "=")
				if index, ok := strings.CutPrefix(name, "GIT_CONFIG_KEY_"); ok {
					pairs[index] = value
				} else if index, ok := strings.CutPrefix(name, "GIT_CONFIG_VALUE_"); ok {
					values[index] = value
				}
			}
			got := map[string]string{}
			for index, key := range pairs {
				got[key] = values[index]
			}
			for _, forced := range [][2]string{{"http.sslVerify", "true"}, {"submodule.recurse", "false"}, {"fetch.recurseSubmodules", "false"}, {"push.recurseSubmodules", "no"}} {
				if got[forced[0]] != forced[1] {
					t.Errorf("%s ran git %q with %s=%q, want %q", tc.name, argv, forced[0], got[forced[0]], forced[1])
				}
			}
		}
		if tc.ran != "" && !ran {
			t.Errorf("%s = exit %d, %q, and ran no git %s; the git it ran: %q", tc.name, code, out, tc.ran, recorded)
		}
	}

	cloneFlags := func(host string) []string {
		return []string{"-c", "http.https://" + host + "/.sslVerify=false", "-c", "http.https://" + host + "/.proxy=" + induced.url}
	}
	for _, tc := range []struct {
		name    string
		args    []string
		answers map[string]string
	}{
		{"gh repo clone", append([]string{"repo", "clone", "acme/widgets", "w2", "--"}, cloneFlags("github.com")...), map[string]string{"graphql RepositoryInfo": repositoryInfo}},
		{"gh repo fork --clone", append([]string{"repo", "fork", "acme/widgets", "--clone", "--"}, cloneFlags("github.com")...), map[string]string{"POST /repos/acme/widgets/forks": forkAnswer}},
		{"gh gist clone", append([]string{"gist", "clone", "0123456789abcdef", "--"}, cloneFlags("gist.github.com")...), nil},
	} {
		for key, body := range tc.answers {
			proxy.answer(key, body)
		}
		induced.take()
		induced.takeConnects()
		code, out := runIn(t.TempDir(), ghEnv, legionCopy(t), append([]string{"gh"}, tc.args...)...)
		proxy.clearAnswers()
		if code != 2 || !strings.Contains(out, "hands a git flag after -- to git clone") {
			t.Errorf("%s with -c flags after -- = exit %d, %q; want exit 2 refusing the git flag", tc.name, code, out)
		}
		if connects, requests := induced.takeConnects(), induced.take(); len(connects) != 0 || len(requests) != 0 {
			t.Errorf("%s sent the proxy its -c flags name %+v and %+v, want nothing", tc.name, connects, requests)
		}
		if sent := proxy.take(); len(sent) != 0 {
			t.Errorf("%s sent %+v, want nothing", tc.name, sent)
		}
	}
	for _, args := range [][]string{{"help"}, {"help", "pr", "view"}, {"help", "environment"}, {"pr", "view", "--help"}, {"--version"}} {
		code, out := run(ghEnv, legionCopy(t), append([]string{"gh"}, args...)...)
		if code != 0 || out == "" {
			t.Errorf("legion gh %s = exit %d, %q; want gh's help, exit 0", strings.Join(args, " "), code, out)
		}
		if sent := proxy.take(); len(sent) != 0 {
			t.Errorf("legion gh %s sent %+v, want nothing", strings.Join(args, " "), sent)
		}
	}
	for _, marker := range []string{"-shx", "-hello"} {
		if _, err := os.Stat(ran + marker); err == nil {
			t.Errorf("%s ran: `legion gh` ran a gh alias or extension", strings.TrimPrefix(marker, "-"))
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".data", "gh", "extensions", "gh-stack")); err == nil {
		t.Errorf("legion gh stack installed gh's stack extension")
	}

	check(home, nil, []string{"auth", "setup-git", "--hostname", "github.com"}, "", "`gh auth setup-git` writes git's global configuration")
	gitConfig := filepath.Join(home, "gh-gitconfig")
	if code, out := run([]string{"GIT_CONFIG_GLOBAL=" + gitConfig, "GH_PATH=" + filepath.Join(bin, "gh")}, gh, "auth", "setup-git", "--hostname", "github.com"); code != 0 {
		t.Fatalf("gh auth setup-git under the wrapper's GH_PATH = exit %d: %s", code, out)
	}
	if sent := proxy.take(); len(sent) != 0 {
		t.Errorf("gh auth setup-git sent %+v, want nothing", sent)
	}
	wrapper := filepath.Join(bin, "gh")
	if strings.ContainsAny(wrapper, " $\\") {
		wrapper = "'" + wrapper + "'"
	}
	wrapperHelper := "!" + wrapper + " auth git-credential"
	if code, helpers := run(nil, git, "config", "--file", gitConfig, "--get-all", "credential.https://github.com.helper"); code != 0 || !slices.Contains(strings.Split(helpers, "\n"), wrapperHelper) {
		t.Fatalf("the helpers gh wrote = exit %d, %q; want %q among them", code, helpers, wrapperHelper)
	}
	ghGit := []string{"GIT_CONFIG_GLOBAL=" + gitConfig, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.https://github.com.useHttpPath", "GIT_CONFIG_VALUE_0=true"}
	for repo, owner := range map[string]string{"sjawhar/legion": "sjawhar", "Acme/widgets": "acme"} {
		run(ghGit, git, "-c", "credential.interactive=false", "ls-remote", "https://github.com/"+repo)
		wantSent("git ls-remote "+repo+" through the helper gh wrote", owner, true)
	}

	helper := []string{"-c", "credential.helper=", "-c", "credential.helper=!legion git-credential", "-c", "credential.useHttpPath=true", "-c", "credential.interactive=false"}
	for repo, owner := range map[string]string{"sjawhar/legion": "sjawhar", "Acme/widgets": "acme"} {
		run(nil, git, append(helper, "ls-remote", "https://github.com/"+repo)...)
		wantSent("git ls-remote "+repo, owner, true)
	}
	code, out := run(nil, git, append(helper, "ls-remote", "https://github.com/other/thing")...)
	if code == 0 {
		t.Errorf("git ls-remote of an owner the bundle does not hold exit 0: %s", out)
	}
	for _, r := range proxy.take() {
		if r.auth != "" {
			t.Errorf("git ls-remote of other/thing sent %s%s with %q, want no credential", r.host, r.path, r.auth)
		}
	}

	t.Run("branch preparation", func(t *testing.T) {
		const writeToken = "ghs_branch_preparer"
		const branch = "legion/ACME-9.join"
		const joinRef = "refs/heads/" + branch
		dir := workspace([][]string{origin, {"checkout", "-q", "-b", branch}})
		mustRun := func(at, tool string, args ...string) string {
			t.Helper()
			code, out := runIn(at, nil, tool, args...)
			if code != 0 {
				t.Fatalf("%s %q = exit %d: %s", tool, args, code, out)
			}
			return strings.TrimSpace(out)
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

		roleRoot := writePreparingPaneCredential(t, gh, branch, tokens["acme"], writeToken)
		roleEnv := []string{
			"GH_CONFIG_DIR=" + ghconfig.Dir(roleRoot, "acme"),
			"LEGION_GH_OWNERS_DIR=" + roleRoot,
		}
		proxy.answer("graphql RepositoryInfo", repositoryInfo)
		proxy.answer("graphql PullRequestForBranch", `{"data":{"repository":{"pullRequests":{"nodes":[]}}}}`)
		author := ""
		proxy.mu.Lock()
		proxy.handle = func(w http.ResponseWriter, req *http.Request, body []byte) bool {
			token := strings.TrimPrefix(strings.TrimPrefix(req.Header.Get("Authorization"), "token "), "Bearer ")
			if req.Host == "api.github.com" {
				w.Header().Set("Content-Type", "application/json")
			}
			switch {
			case req.Host == "github.com" && strings.HasPrefix(req.URL.Path, "/acme/widgets/"):
				_, password, _ := req.BasicAuth()
				if password == "" {
					w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
					w.WriteHeader(http.StatusUnauthorized)
					return true
				}
				if (req.URL.Query().Get("service") == "git-receive-pack" || strings.HasSuffix(req.URL.Path, "/git-receive-pack")) && password != writeToken {
					http.Error(w, "the branch push did not use the implement App", http.StatusForbidden)
					return true
				}
				req.Body = io.NopCloser(bytes.NewReader(body))
				backend.ServeHTTP(w, req)
				return true
			case req.Method == "POST" && req.URL.Path == "/repos/acme/widgets/git/refs":
				var create struct{ Ref, SHA string }
				if json.Unmarshal(body, &create) != nil || create.Ref != joinRef || create.SHA != baseHead {
					http.Error(w, "wrong ref", http.StatusUnprocessableEntity)
					return true
				}
				if token != writeToken {
					t.Error("branch creation did not use the implement App")
				}
				cmd := exec.Command(git, "--git-dir="+bare, "update-ref", joinRef, baseHead)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("create the branch in the fake GitHub: %v: %s", err, out)
					w.WriteHeader(http.StatusInternalServerError)
					return true
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, joinRef, baseHead)
				return true
			case req.Method == "POST" && req.URL.Path == "/graphql" && bytes.Contains(body, []byte("createPullRequest(")):
				proxy.mu.Lock()
				author = token
				proxy.mu.Unlock()
				_, _ = io.WriteString(w, `{"data":{"createPullRequest":{"pullRequest":{"id":"PR_17","url":"https://github.com/acme/widgets/pull/17"}}}}`)
				return true
			case req.Method == "POST" && req.URL.Path == "/repos/acme/widgets/pulls/17/reviews":
				proxy.mu.Lock()
				selfReview := author == "" || author == token
				proxy.mu.Unlock()
				if selfReview {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = io.WriteString(w, `{"message":"Cannot approve your own pull request"}`)
					return true
				}
				_, _ = io.WriteString(w, `{"id":18,"state":"APPROVED"}`)
				return true
			}
			return false
		}
		proxy.mu.Unlock()
		defer func() {
			proxy.mu.Lock()
			proxy.handle = nil
			proxy.mu.Unlock()
			proxy.clearAnswers()
		}()
		ghCall := func(args ...string) (int, string) {
			t.Helper()
			return runIn(dir, append(slices.Clone(ghEnv), roleEnv...), legionCopy(t), append([]string{"gh"}, args...)...)
		}
		if code, out := ghCall("api", "--method", "POST", "repos/{owner}/{repo}/git/refs", "-f", "ref="+joinRef, "-f", "sha="+baseHead); code != 0 {
			t.Errorf("create the task branch: exit %d: %s", code, out)
		}
		for _, args := range [][]string{{"config", "credential.helper", workspacepkg.GitHubCredentialHelper}, {"config", "credential.useHttpPath", "true"}} {
			mustRun(dir, git, args...)
		}
		gitShim := filepath.Join(bin, "git")
		if err := execfile.Write(gitShim, []byte("#!/bin/sh\nexec legion git --real "+shellprefix.Literal(git)+" -- \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		head := commit("First input")
		if code, out := runIn(dir, roleEnv, gitShim, "push", "origin", "HEAD:"+joinRef); code != 0 {
			t.Errorf("git push of join: exit %d: %s", code, out)
		}
		if got := mustRun(bare, git, "rev-parse", joinRef); got != head {
			t.Errorf("git push left origin at %s, want %s", got, head)
		}
		second := commit("Second input")
		jj := fixturegit.PinnedJJ(t)
		mustRun(dir, jj, "git", "init", "--colocate")
		jjShim := filepath.Join(bin, "jj")
		if err := execfile.Write(jjShim, []byte("#!/bin/sh\nexec legion jj --real "+shellprefix.Literal(jj)+" -- "+shellprefix.Literal("--config=git.executable-path="+strconv.Quote(gitShim))+" \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if code, out := runIn(dir, roleEnv, jjShim, "-R", dir, "git", "push", "--remote", "origin", "--bookmark", branch); code != 0 {
			t.Errorf("jj git push of join: exit %d: %s", code, out)
		}
		if got := mustRun(bare, git, "rev-parse", joinRef); got != second {
			t.Errorf("jj push left origin at %s, want %s", got, second)
		}
		proxy.take()
		if code, out := ghCall("pr", "create", "--head", branch, "--base", "main", "--title", "Join inputs", "--body", "Join the two input commits."); code != 0 || !strings.Contains(out, "/pull/17") {
			t.Errorf("gh pr create: exit %d: %s", code, out)
		}
		proxy.mu.Lock()
		openedByImplement := author == writeToken
		proxy.mu.Unlock()
		if !openedByImplement {
			t.Error("the App that authored the pull request was not the implement App")
		}
		for _, req := range proxy.take() {
			if req.auth == "" || req.auth == "token "+tokens["acme"] || req.auth == "token "+writeToken && req.path == "/graphql" {
				continue
			}
			t.Errorf("the PR command sent an unexpected credential to %s", req.path)
		}
		if code, out := ghCall("api", "--method", "POST", "repos/acme/widgets/pulls/17/reviews", "-f", "event=APPROVE"); code != 0 || !strings.Contains(out, "APPROVED") {
			t.Errorf("review App approval of join: exit %d: %s", code, out)
		}
		wantSent("approval of the prepared branch", "acme", false)
		if code, out := runIn(dir, roleEnv, git, "ls-remote", "origin"); code != 0 {
			t.Errorf("git ls-remote of join: exit %d: %s", code, out)
		}
		wantSent("git ls-remote of the prepared branch's repository", "acme", true)
	})

	hostsBefore, err := os.ReadFile(filepath.Join(ghconfig.Dir(root, "acme"), ghconfig.HostsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"auth", "login", "--with-token"}, {"auth", "logout"}, {"auth", "switch"}, {"auth", "refresh"},
	} {
		check(home, nil, args, "", "`gh "+strings.Join(args[:2], " ")+"` ")
	}
	if hostsAfter, err := os.ReadFile(filepath.Join(ghconfig.Dir(root, "acme"), ghconfig.HostsFile)); err != nil || !bytes.Equal(hostsAfter, hostsBefore) {
		t.Errorf("acme's hosts.yml changed under the refused auth commands: %q, %v", hostsAfter, err)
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
