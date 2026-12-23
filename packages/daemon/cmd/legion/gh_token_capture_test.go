package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sentWithoutCredentials says what a control run sent by host and path, and of each credential
// only whether there was one: a gh the control refuses is a machine's own wrapper, which may carry
// a real credential, and a test log is no place for it.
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

// Through the real gh and the real git, against a capture proxy standing in for GitHub: every
// request `legion gh` and `legion git-credential` let through goes to GitHub alone and carries the
// token of the owner of the repository it targets — -R before the command, a selector after `--`,
// an option's value read as that option's from the leaf command's own help, GH_REPO under an
// explicit endpoint, -R under GH_REPO, --help=false, a name in --repos under --org, -R after an
// optional-value shorthand, every argument of a plural slot, a placeholder gh fills from GH_REPO,
// the working directory's own repository as gh reads its remotes whatever their scheme, origin's
// alone in a fork's checkout whose origin carries gh's default marker, `remote.origin.gh-resolved
// base`, for a command of a group gh resolves through that marker — the issue owner's token only
// for the issue owner's repository and for a command naming none run where only that owner's
// remotes are or where that marker makes the issue owner's origin the repository gh acts on, each
// other owner's own token for that owner's, and the git gh runs itself asking the wrapper for the
// owner in its path. A command the wrapper cannot read for certain (a gh alias or an extension,
// run, as `gh help`'s target or after --version, a command gh's own help does not list, `gh
// extension exec`, a search qualifier it cannot read, GH_HOST naming another host, an argument a
// later gh's usage names otherwise), one naming two owners — an option or another repository
// naming one owner while gh takes the command's own from the working directory or GH_REPO, or a
// workspace whose remotes name two, every one but that marked checkout: a group that never reads
// the marker, repo set-default reading every remote's network, a second marker line gh reads, a
// marker that is not origin's `base`, an origin URL gh may read otherwise — and one naming an owner
// the bundle does not hold are refused with exit 2 and send nothing, but a read naming only such
// owners where no remote names a github.com repository for it, which carries GH_CONFIG_DIR's token
// (R4 of dispatch://INFRA-3399); no alias or extension runs, none is installed, and gh's own help
// and version answer.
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
	// bin holds no `'`: the credential helper `gh auth setup-git` writes below names the wrapper
	// here, and gh quotes that path only when it holds a space, `$` or `\` (cli/cli
	// gitcredentials.shellQuote), so under a `'` the sh git runs the helper through would read an
	// unterminated quote.
	bin := testtmp.Without(t, "", "'")
	if err := execfile.Write(filepath.Join(bin, "legion"), []byte("#!/bin/sh\n"+testMainEnv+"=1 exec "+shellprefix.Literal(legionCopy(t))+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The pane's `gh` wrapper, first on PATH, as the runtimes install it.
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
		// `legion gh` passes every call through the leak guard, which refuses one it can run no
		// shared check for; what this test reads is which token each call carries, so its check
		// clears every call and the guard's own visibility read is answered by the proxy. The guard
		// reads the visibility only where the deployment names its rule file, so the fixture's is.
		"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		leakguard.RulesFileVar + "=" + leakguardtest.WriteRules(t, t.TempDir()),
		// A pull request or issue write to sjawhar/legion, a Legion repository, is refused unless
		// Legion's private-name rules load (leakguard.PrivateNamesConfigVar), and a deployment
		// installs them. The fixture's one rule matches an invented marker that no row's text
		// holds, so such a write passes the rules and still shows which token it carries.
		leakguard.PrivateNamesConfigVar + "=" + writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "private-names.toml"), "[[rules]]\nid = \"fixture-private-name\"\nregex = '''quillmoth[-]marker'''\n"),
		// The capture proxy's CA, for the gh `legion gh` runs: its environment keeps the caller's
		// proxy, the capture proxy above, but no trust store (ghChildEnviron), so only the test
		// binary hands it this CA, which stands in for GitHub's own. SSL_CERT_DIR names an empty
		// directory, so gh trusts no system CA either, and a request that bypassed the proxy would
		// fail its handshake with GitHub rather than reach it.
		testGhChildEnv + "=" + strings.Join([]string{"SSL_CERT_FILE=" + proxy.caFile, "SSL_CERT_DIR=" + t.TempDir(), "GIT_SSL_CAINFO=" + proxy.caFile}, "\n"),
	}
	// What a copy takes from this binary (legionCopyEnviron): its deadline and span, which bound
	// what each `legion gh` here waits for (boundByTheDeadline), and an exit with no sleep of the
	// race detector's.
	base = append(base, legionCopyEnviron()...)
	// Each run is killed at the end of testwait.Context's span from its start, and a gh or git it
	// started that still holds the output then has commandWaitDelay to let go of it.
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
	// sentWith checks that r, a request what sent, went to GitHub, api.github.com or github.com,
	// with owner's token: gh's `token` header, or, for git (git), the Basic credential the helper
	// answers. It says whether r carried that token, and reads no target owner of r's. A git
	// request with no credential, which git sends before GitHub asks it for one, carries none and
	// fails nothing.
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

	// The control, which also chooses the gh under test: a real gh, run directly with acme's
	// directory, sends acme's token. A gh that does not (a wrapper of the machine's own that routes
	// credentials elsewhere, or finds no gh past itself on this test's PATH) is no real gh to prove
	// the wrapper against, and the next candidate is tried. Its exit status says nothing, since the
	// proxy answers no request with a success and a real gh exits non-zero too. The candidates run
	// before base names one as LEGION_GH_PATH, so a wrapper that looks its gh up on PATH and finds
	// this test's `legion gh` there is refused by it for that unset variable, rather than run again.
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

	// acme's directory, the issue owner's, holds gh aliases of its own beside gh's default co
	// (which an aliases key of the file's own replaces, so it is listed again): one naming
	// sjawhar's repository, one nested under pr, and a shell alias; and gh has an extension.
	// Neither alias nor extension may run: each would touch its marker. A gh printing pr view's
	// usage with <URL> for <url>, as no gh this was read from does, stands for a later gh's help.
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
	// Every command of the three reviews' reproductions, and controls: each either sends GitHub
	// the token of the owner it targets, and only that token, or is refused with exit 2 and sends
	// nothing. Each asks for a field only the server answers (title, nameWithOwner), so no gh
	// version answers it locally without a request. deploy-key add reads its key file from the
	// working directory.
	if err := os.WriteFile(filepath.Join(home, "key.pub"), []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl legion-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ghEnv := []string{testMainEnv + "=1"}
	// check runs `legion gh args…` in dir: refused with exit 2 and refuse's text, sending nothing,
	// or sending GitHub alone owner's token on every request. A refusal of an option a gh version
	// lacks names both texts, joined by "||", either of which passes.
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
		// The first re-review's reproductions.
		{nil, []string{"-R", "sjawhar/legion", "pr", "view", "1", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"--repo=sjawhar/legion", "pr", "view", "1", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"api", "--", "repos/sjawhar/legion"}, "sjawhar", ""},
		{nil, []string{"pr", "view", "--json", "title", "--", "https://github.com/sjawhar/legion/pull/1"}, "sjawhar", ""},
		{nil, []string{"repo", "deploy-key", "add", "key.pub", "-R", "sjawhar/legion", "--title", "-Racme/widgets"}, "sjawhar", ""},
		{nil, []string{"pr", "--json", "title", "view", "https://github.com/sjawhar/legion/pull/1"}, "", "an option given before the command's name is refused"},
		// The first review's reproductions.
		{[]string{"GH_REPO=acme/widgets"}, []string{"api", "repos/sjawhar/legion"}, "sjawhar", ""},
		{[]string{"GH_REPO=acme/widgets"}, []string{"pr", "view", "1", "-R", "sjawhar/legion", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"pr", "view", "https://github.com/sjawhar/legion/pull/1", "-R", "acme/widgets", "--json", "title"}, "", "more than one owner"},
		{nil, []string{"repo", "view", "--json", "nameWithOwner", "sjawhar/legion"}, "sjawhar", ""},
		// The second re-review's reproductions: --help=false, before the command's name or
		// after; a name in --repos, which gh reads under --org; -c taking its optional value.
		{nil, []string{"api", "repos/sjawhar/legion", "--help=false"}, "sjawhar", ""},
		{nil, []string{"pr", "view", "1", "-R", "sjawhar/legion", "--help=false", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"--help", "pr", "view", "1", "-R", "sjawhar/legion", "--help=false", "--json", "title"}, "sjawhar", ""},
		{nil, []string{"secret", "set", "TOKEN", "--org", "sjawhar", "--repos", "legion", "--body", "dummy", "-R", "sjawhar/legion"}, "sjawhar", ""},
		{nil, []string{"browse", "-c", "-R", "sjawhar/legion", "--no-browser"}, "sjawhar", ""},
		// The gaps it found that fail open: a gh alias at any depth, gh's default co among them;
		// a shell alias; an extension; the Copilot CLI; a search qualifier gh and GitHub read
		// otherwise; GH_HOST naming another host; and a usage spelling an argument otherwise.
		// `legion gh` expands an alias first, for the private-name check of a write to Legion, and
		// refuses there, in its own words, one that expands to no such write and a shell alias.
		// `gh help` expands none, so its alias rows below keep the refusal that names the alias.
		{nil, []string{"pv", "1", "--json", "title"}, "", "is a gh alias that does not expand to a guarded write"},
		{nil, []string{"pr", "pv2", "1", "--json", "title"}, "", "is a gh alias that does not expand to a guarded write"},
		{nil, []string{"co", "https://github.com/sjawhar/legion/pull/1"}, "", "is a gh alias that does not expand to a guarded write"},
		{nil, []string{"shx"}, "", "a gh shell alias can run another program"},
		{nil, []string{"hello", "-R", "sjawhar/legion"}, "", `"hello" is a gh extension`},
		// gh 2.65.0 has no copilot; both refuse it before reading its help.
		{nil, []string{"copilot"}, "", "`gh copilot` runs another program"},
		{nil, []string{"search", "issues", "(repo:sjawhar/legion)"}, "", "is a search qualifier this cannot read for certain"},
		{nil, []string{"search", "issues", "repo:sjawhar/legion", "is:open"}, "sjawhar", ""},
		{[]string{"GH_HOST=ghe.example.com"}, []string{"api", "repos/sjawhar/legion"}, "", "GH_HOST names another host than github.com"},
		{[]string{"LEGION_GH_PATH=" + drift}, []string{"pr", "view", "--json", "title", "https://github.com/sjawhar/legion/pull/1"}, "", "<URL>"},
		// The third re-review's: gh's help of an extension runs the extension, so a help target is
		// read as a command, a gh alias or an extension refused; and a plural slot takes one or
		// more arguments, every one a selector.
		{nil, []string{"help", "hello"}, "", `"hello" is a gh extension`},
		{nil, []string{"help", "pr", "pv2"}, "", `"pv2" is a gh alias`},
		{nil, []string{"help", "co"}, "", `"co" is a gh alias`},
		{nil, []string{"issue", "edit", "1", "2", "--title", "capture", "-R", "sjawhar/legion"}, "sjawhar", ""},
		{nil, []string{"issue", "edit", "https://github.com/sjawhar/legion/issues/1", "https://github.com/sjawhar/legion/issues/2", "--title", "capture"}, "sjawhar", ""},
		{nil, []string{"issue", "edit", "https://github.com/sjawhar/legion/issues/1", "https://github.com/acme/widgets/issues/2", "--title", "capture"}, "", "more than one owner"},
		// The final gates' at 96e1672cd: --version before a word gh runs as an alias or an
		// extension; `gh extension exec`; a first word gh's help does not list, an official
		// extension's stub gh installs under CI; an option naming a repository; gh api's colon
		// placeholders, filled from GH_REPO.
		{nil, []string{"--version", "hello"}, "", `"--version" comes before the command's name`},
		{nil, []string{"--version", "shx"}, "", `"--version" comes before the command's name`},
		{nil, []string{"-R", "sjawhar/legion", "--version", "hello"}, "", `"--version" comes before the command's name`},
		{nil, []string{"extension", "exec", "hello"}, "", "`gh extension exec` runs another program"},
		{[]string{"CI=1"}, []string{"stack"}, "", "the command's first word is no command gh's own help lists"},
		{nil, []string{"repo", "sync", "acme/widgets", "--source", "sjawhar/legion"}, "", "more than one owner"},
		{[]string{"GH_REPO=sjawhar/legion"}, []string{"api", "graphql", "-F", "o=:owner", "-F", "r=:repo", "-f", "query=query($o:String!,$r:String!){repository(owner:$o,name:$r){id}}"}, "sjawhar", ""},
		// Controls: the issue owner's repository, a command naming none, and an option the leaf's
		// help does not list. (A read naming an owner outside the bundle is R4's, below.)
		{nil, []string{"pr", "view", "--json", "title", "https://github.com/sjawhar/legion/pull/2"}, "sjawhar", ""},
		{nil, []string{"api", "repos/acme/widgets"}, "acme", ""},
		{nil, []string{"api", "graphql", "-f", "query={viewer{login}}"}, "acme", ""},
		{nil, []string{"pr", "view", "1", "-R", "sjawhar/legion", "--bogus"}, "", "an option the command's help does not list is given to `gh pr view`"},
		// gh 2.104.0's --attach uploads a file the leak guard does not read, so it is refused by
		// name; a gh with no --attach refuses it as an option its help does not list, by its place.
		{nil, []string{"issue", "comment", "1", "-R", "sjawhar/legion", "--body", "capture", "--attach", "notes.svg"}, "", `"--attach"||an option the command's help does not list`},
		// gh 2.104.0 sends github.com's API requests, with the directory's token, to the host
		// api_host names; gh writes that key, and any key it does not know, with `config set`.
		{nil, []string{"config", "set", "api_host", "api.example.invalid", "--host", "github.com"}, "", "`gh config set` writes the gh directory's configuration"},
	} {
		check(home, tc.env, tc.args, tc.owner, tc.refuse)
	}

	// The caller's proxy is kept, since a deployment that reaches GitHub only through a proxy names
	// it there, and its trust store is not. Through a forwarding proxy, the shape of such a
	// deployment's, the call reaches GitHub, here the capture proxy, with acme's token, and the
	// proxy is sent a CONNECT to api.github.com carrying no credential and, after it, TLS bytes
	// that never hold the token. A second proxy that reads TLS with a CA of its own, given gh as
	// SSL_CERT_FILE or in SSL_CERT_DIR, is sent the same CONNECT and reads no credential inside it:
	// gh does not trust its CA, so it sends no request through it, and nothing reaches GitHub.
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

	// The secrets broker's airlock proxy, as `agent-secrets NAME -- command` names it to a command
	// whose NAME the broker holds back: a URL whose user is cipheraddr.AirlockProxyUser, a proxy
	// that reads TLS with a CA of its own, and SSL_CERT_FILE naming that CA. This is the mixed
	// case, HTTPS_PROXY naming the airlock and https_proxy another proxy; agent-secrets itself
	// writes the airlock into both, which the curl read's test holds (leakguard's
	// TestTheCurlReadLeavesTheAirlocksProxyOutForADirectorysTokenAlone). gh, carrying acme's
	// directory's token, keeps neither the airlock nor the CA (leakguard.TokenChildKeeps), so the
	// call takes the route the other variable names, the capture proxy, and sends acme's token
	// there and nothing to the airlock. A gh that kept the airlock's proxy and no trust store of
	// the caller's failed verifying it and sent GitHub nothing, which refused every push under
	// such a command.
	airlock := startCaptureProxy(t)
	airlockURL := strings.Replace(airlock.url, "://", "://"+cipheraddr.AirlockProxyUser+":placeholder@", 1)
	check(home, []string{"HTTPS_PROXY=" + airlockURL, "https_proxy=" + proxy.url, "SSL_CERT_FILE=" + airlock.caFile}, []string{"api", "repos/acme/widgets"}, "acme", "")
	if connects := airlock.takeConnects(); len(connects) != 0 {
		t.Errorf("legion gh api repos/acme/widgets under the airlock's proxy sent it %+v, want nothing", connects)
	}

	// Under `agent-secrets GH_TOKEN -- git push`, the guard's visibility read carries the caller's
	// own token (ghVisibilityRead), the airlock's placeholder, which only the airlock's proxy puts
	// the real token in place of, so that read keeps the airlock's proxy; and so does a read under
	// the caller's GITHUB_TOKEN, which gh sends where GH_TOKEN is empty. The capture proxy stands
	// for an airlock whose roots the machine's store holds, where agent-secrets writes no trust
	// bundle: its CA is the one this test hands every gh (ghChildTestEnviron). A read that left
	// the airlock out sent the placeholder past it, which GitHub refuses, and the push was refused.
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

	// An editor gh runs after the leak guard has read the call posts what it wrote, which the
	// guard never read; the Copilot API host GitHub names is handed the token by `gh agent-task`.
	// Each is refused before gh runs, whatever names the editor, and the editor never runs.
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

	// An editor gh opens beyond the routes refused by name runs no program of the caller's: gh is
	// handed an editor that fails (ghNoEditor) whatever GH_EDITOR, EDITOR or VISUAL name, and the
	// nano gh falls back to is never reached. `gh discussion create` given an empty body, after it
	// reads the repository's categories, and `gh preview prompter markdown-editor` each ask to
	// launch an editor whatever prompts allow, and launch it on the `e` they read here; each
	// editor fails, so nothing it wrote is sent. Measured with the editor left to gh's own choice:
	// nano ran in both, and discussion create posted what it wrote.
	nano := t.TempDir()
	if err := execfile.Write(filepath.Join(nano, "nano"), []byte("#!/bin/sh\ntouch "+shellprefix.Literal(ran+"-nano")+"\nprintf 'from nano\\n' > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	editors := []string{"GH_EDITOR=" + editor, "EDITOR=" + editor, "VISUAL=" + editor, "PATH=" + nano + ":" + bin + ":" + filepath.Dir(git) + ":/usr/bin:/bin"}
	for _, tc := range []struct {
		args    []string
		graphql int // the GraphQL requests gh may send: discussion create's category list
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

	// A gh directory whose config.yml holds a hosts block, which carries settings gh reads per
	// host (an editor, a pager, a browser, a socket gh sends its requests through), or an alias
	// named `help`, which gh would run on `legion gh help`, is refused before gh runs; one whose
	// config.yml is no regular file is refused without being opened, so a named pipe there stalls
	// nothing. The pane's own directory is judged before gh reads any help, so each is refused
	// promptly. Each run's bound is testwait.Remaining, which a gh stalled on the pipe would meet
	// and fail its row by name, while a run a loaded machine makes slow is waited for.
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
	// A directory whose files send gh's requests elsewhere, as a pane can write its own between
	// two of the daemon's refreshes, is refused before anything is sent: api_host in hosts.yml's
	// github.com block, http_unix_socket at the top of config.yml or in a host's block of it.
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

	// A command naming no repository, or naming another while gh takes the command's own from the
	// working directory, acts on the repository gh reads from the working directory's git remotes,
	// as gh reads them whatever their scheme: in the issue's own workspace it carries acme's
	// token; in a clone of sjawhar's, sjawhar's; in a clone outside the project, or a workspace
	// whose remotes name two owners, or an option naming another owner than the one gh acts on, it
	// is refused; -R names the repository there.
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
		// gh reads the scp-like remote as an ssh URL, which the refusal names as the URL rule
		// writes it (redact.URL, read from the rule, never written out here).
		{upstream, nil, []string{"pr", "list", "--json", "title"}, "", `remote "upstream" (` + redact.URL("ssh://git@github.com/sjawhar/legion.git") + `)`},
		{setDefault, nil, []string{"pr", "list", "--json", "title"}, "", "remote.origin.gh-resolved sjawhar/legion"},
		// Round 4's: remote spellings gh reads as github.com's (deep 2, quality A, final B1).
		{gitPlusHTTPS, nil, []string{"pr", "view", "1", "--json", "title"}, "sjawhar", ""},
		// Round 4's: an option or another repository naming one owner while gh acts on the
		// working directory's (deep 1, quality B, final B2), and the options of deep 3.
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
		// Round 5's: a passthrough leaf's repository after `--` (deep 1); repo set-default's
		// remotes whatever its argument names (deep 2, quality 1); a pr command's OWNER/REPO#N or
		// non-pull-request URL, a branch of its own repository (final F1).
		{issueWorkspace, nil, []string{"repo", "fork", "--", "sjawhar/legion"}, "sjawhar", ""},
		{issueWorkspace, nil, []string{"repo", "fork", "--org", "acme", "--", "sjawhar/legion"}, "", "more than one owner"},
		{issueWorkspace, nil, []string{"repo", "clone", "--", "sjawhar/legion"}, "sjawhar", ""},
		{issueWorkspace, nil, []string{"repo", "set-default", "sjawhar/legion"}, "", "more than one owner"},
		{outsideClone, nil, []string{"pr", "comment", "sjawhar/legion#2", "--body", "hi"}, "", `the role's GitHub App is not installed on "octocat"`},
		{issueWorkspace, nil, []string{"pr", "view", "sjawhar/legion#2", "--json", "title"}, "acme", ""},
		{issueWorkspace, nil, []string{"pr", "view", "https://github.com/sjawhar/legion/issues/5", "--json", "title"}, "", "more than one owner"},
		{otherClone, nil, []string{"pr", "view", "https://github.com/acme/widgets/tree/x", "--json", "title"}, "", "more than one owner"},
		// `gh agent-task` sends the token to the Copilot API host GitHub names, so it is refused
		// whatever it names; a gh with no agent-task refuses it as no command its help lists.
		{issueWorkspace, nil, []string{"agent-task", "view", "https://github.com/sjawhar/legion/issues/1"}, "", "`gh agent-task` sends the token||no command gh's own help lists"},
	}
	// The git gh runs reads the working directory's repository configuration before its command
	// line, and a URL-scoped http.<url>.sslVerify=false there beat the forced http.sslVerify=true
	// (measured with git 2.43: a man-in-the-middle proxy read the credential helper's token). So a
	// repository whose own configuration, or a file it includes, sets an http ssl or proxy key, or a
	// credential helper other than `legion git-credential`, is refused before gh runs, naming the
	// key and never its value. A Legion clone's own helpers and actions/checkout's extraheader pass.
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
		// The git `legion gh` routes a call by runs with gh's own environment
		// (ghroute.ReadGitRemotes), so a caller's GIT_DIR, which gh's git never sees, cannot route
		// the call to another owner's directory than the repository gh then acts on.
		row{issueWorkspace, []string{"GIT_DIR=" + filepath.Join(otherClone, ".git")}, []string{"pr", "view", "1", "--json", "title"}, "acme", ""},
		// An explicit submodule recursion, which no configuration turns off, is refused by name:
		// `pr checkout --recurse-submodules` runs `git submodule update --init --recursive`. A
		// clone's git flags are judged against an allowlist (ghroute's cloneGitFlagTakes): a flag
		// that sets the clone's configuration, in full or abbreviated, its hooks, its submodules or
		// where its objects come from is refused and sends nothing; the flags a fixture clone of
		// scripts/e2e passes reach GitHub with the owner's token.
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
	// R1 of dispatch://INFRA-3399: the marked fork checkout, acme's fork whose upstream is
	// sjawhar's and whose origin carries gh's default marker, `remote.origin.gh-resolved base`, as
	// the issue clone a pod provisions does. gh resolves a command of the groups that read the
	// marker to origin's repository there, gh api naming no repository among them, so it carries
	// acme's token; so it does where the one change to that checkout is a spelling of github.com
	// gh normalizes, an origin push URL naming another owner, which gh reads only where the fetch
	// URL names nothing, or a marker line gh reads as none: an empty value on a remote other than
	// origin, a key set with no value. Every other two-owner checkout is refused as before: a group
	// that never reads the marker, repo set-default reading every remote's network, the marker on
	// upstream or on both, origin's naming sjawhar's repository, origin's URL an ssh one or on a
	// host gh does not normalize to github.com, a second line gh gives origin — a dotted remote's
	// key, the key given twice, an empty value clearing base — and origin's marker gone where
	// upstream's value holds a newline, so git prints a second line, `origin base`, which gh skips.
	markedFork := func(changes ...[]string) string {
		return workspace(append([][]string{
			{"remote", "add", "origin", "https://github.com/acme/widgets.git"},
			{"remote", "add", "upstream", "git@github.com:sjawhar/legion.git"},
			{"config", "remote.origin.gh-resolved", "base"},
		}, changes...))
	}
	marked := markedFork()
	// git config writes no key without a value, so that line is written into the checkout's
	// configuration file itself.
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

	// R4 of dispatch://INFRA-3399: a read naming only owners the bundle holds no directory for,
	// octocat here and other in one row, where no remote of the working directory names a
	// github.com repository for it, runs with GH_CONFIG_DIR's directory rather than being refused:
	// in home, which is no git repository, and in the marked fork checkout, whose remotes the
	// reader reads for no call naming its repository. It sends GitHub, here the proxy, which
	// refuses it, that directory's token on every request, and among them a request whose target
	// is octocat's. The proxy reads a request's target owner from a REST path or a GraphQL `owner`
	// variable alone, so a row whose request names octocat in a search's q or in another GraphQL
	// variable names the path that request reaches instead. The reads run under the stand-in the
	// tests count as the shared check the read rule was proven against (testProvenCheckEnv), which
	// the guard runs alone for a call that writes nothing: the whole guard would first read the
	// repository's visibility, which `legion gh` refuses for an owner it holds no directory for. A
	// GraphQL query, which ghroute.Target.WritesNothing does not count as a read, gets the whole
	// guard, and names no repository whose visibility it would read.
	proven := []string{"PUBLIC_LEAK_CHECK=" + ghCheckAt(t, ghCheckPasses), testProvenCheckEnv + "=" + ghProvenProgramSHA256}
	for _, tc := range []struct {
		dir   string
		env   []string
		args  []string
		owner string
		reach string // what one request names: its target owner as the proxy reads it, or else its path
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
		// Under a GH_CONFIG_DIR naming sjawhar's directory, the same read carries sjawhar's token.
		{home, []string{"GH_CONFIG_DIR=" + ghconfig.Dir(root, "sjawhar")}, []string{"repo", "view", "octocat/hello", "--json", "nameWithOwner"}, "sjawhar", "octocat"},
		// In the marked fork checkout, whose remotes name acme's repository and sjawhar's, the
		// read naming its repository carries acme's token.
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
	// Every other call naming octocat is refused with the OwnerNotServedError refusal, exit 2, and
	// sends nothing, under the same check: a write, a GraphQL mutation or subscription, a query gh
	// would read from a file or fill a placeholder in after `legion gh` read it — {branch}, in a
	// checkout whose branch is named `mutation` — a read naming octocat beside sjawhar, whom the
	// bundle serves, and a read in a clone of octocat's repository, whose remote names it (beside
	// the rows above, `pr list` there).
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

	// repo set-default --view and -v print the default repository the marker names, and gh sends
	// nothing for them, returning before it builds an HTTP client, so each exits 0 against the
	// proxy: the one request is the leak guard's read of acme's repository's visibility, carrying
	// acme's token.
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

	// Every git gh runs gets ghForcedGitConfig, submodule recursion off among it, whatever the
	// command: gh's git client sets no environment of its own (cli/cli v2.104.0 git/client.go), so
	// each git it starts takes gh's, which runGh builds. A git that records its arguments and its
	// GIT_CONFIG_* environment, then runs the real git, is first on gh's PATH, and the proxy
	// answers what each command asks GitHub before its git runs. Each row reads the git that
	// command ran: gist clone, repo clone and repo fork --clone a clone, pr checkout and repo sync a
	// fetch. pr create runs no push: with prompts off, which `legion gh` forces, gh 2.104.0 stops
	// when the branch is on no remote (pkg/cmd/pr/create/create.go:1005-1009), so its row reads that
	// it ran no push.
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
			// Named here rather than read from ghForcedGitConfig, so a change that drops one
			// fails this row instead of changing what it checks.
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

	// A clone's git flags are its own configuration: `-c http.<url>.sslVerify=false` and `-c
	// http.<url>.proxy=<proxy>` after `--` send the clone, and the token gh's credential helper
	// answers, to that proxy, whatever runGh forces, since a URL-scoped key beats a generic one
	// (the second review's reproduction, with real gh 2.98.0 and git 2.47.3). Each clone leaf's
	// call is refused before gh runs, so the proxy, one whose CA nothing trusts, is sent nothing,
	// not even a CONNECT. The proxy answers what each leaf asks GitHub first, so a call this did
	// not refuse would reach its git clone.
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
	// gh's own help, its topics and its version still answer, exit 0, and send nothing.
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

	// The git gh runs itself (a clone, a fork's parent, `pr checkout`) authenticates through the
	// credential helper gh names after its own executable, GH_PATH (quality C). `legion gh` sets
	// GH_PATH to the pane's wrapper (TestLegionGhExecsTheRealGhWithTheOwnersDirectory), so the
	// helper the real gh writes under that GH_PATH is the wrapper's `auth git-credential`, and git,
	// told useHttpPath as `legion gh` tells gh's git, gets the token of the owner in each request's
	// path from it, never GH_CONFIG_DIR's acme token for sjawhar's repository. `legion gh auth
	// setup-git` itself is refused: it writes git's global configuration, which the git `legion gh`
	// runs never reads (GIT_CONFIG_GLOBAL=/dev/null), so git could not write it either.
	check(home, nil, []string{"auth", "setup-git", "--hostname", "github.com"}, "", "`gh auth setup-git` writes git's global configuration")
	gitConfig := filepath.Join(home, "gh-gitconfig")
	if code, out := run([]string{"GIT_CONFIG_GLOBAL=" + gitConfig, "GH_PATH=" + filepath.Join(bin, "gh")}, gh, "auth", "setup-git", "--hostname", "github.com"); code != 0 {
		t.Fatalf("gh auth setup-git under the wrapper's GH_PATH = exit %d: %s", code, out)
	}
	if sent := proxy.take(); len(sent) != 0 {
		t.Errorf("gh auth setup-git sent %+v, want nothing", sent)
	}
	// git escapes each `\` of a value it writes, so the helper is read back through git, as git
	// reads it, rather than from the file's bytes. gh quotes the path it names only when the path
	// holds a space, `$` or `\` (cli/cli gitcredentials.shellQuote), so the helper is compared in
	// that form.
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

	// `gh auth login`, `logout`, `refresh` and `switch` write or swap the token the gh directory
	// holds, which the daemon alone writes: each is refused before gh runs, sends nothing, and
	// leaves acme's hosts.yml as the daemon wrote it. They run last, since a gh that ran them
	// would change the directory every row above reads.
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
