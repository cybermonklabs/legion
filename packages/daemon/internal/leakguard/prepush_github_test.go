package leakguard_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const prepushGURL = "https://github.com/acme/widgets.git"

const prepushGitHubToken = "prepush-harness-installation-token"

type prepushGitHub struct {
	path    string
	bin     string
	env     []string
	sshLog  string
	standIn *fixturegit.GitHubStandIn
}

func (r *prepushRig) serveGitHub(t *testing.T) *prepushGitHub {
	t.Helper()
	g := &prepushGitHub{path: filepath.Join(r.root, "g.git"), bin: filepath.Join(r.root, "github-bin"), sshLog: filepath.Join(r.root, "ssh.log")}
	r.bare(t, g.path)
	r.git(t, g.path, "config", "http.receivepack", "true")
	r.git(t, g.path, "fetch", r.q, "refs/heads/main:refs/heads/main")
	g.standIn = fixturegit.NewGitHubStandIn(t, g.path, false, prepushGitHubToken)
	writePrepushGitHubBin(t, g.bin)
	ssh := filepath.Join(r.root, "prepush-ssh")
	writeExecutable(t, ssh, []byte("#!/bin/sh\n"+
		"# The ssh of the harness's pushes, which GIT_SSH_COMMAND names: git hands it the host and the\n"+
		"# command (GIT_SSH_VARIANT=simple). It appends the command to its log, and for any path on\n"+
		"# github.com runs git-receive-pack on G, as GitHub's ssh host runs it on the repository the path\n"+
		"# names; it runs nothing else.\n"+
		"printf '%s\\n' \"$2\" >>"+shellprefix.Literal(g.sshLog)+"\n"+
		"host=$(printf '%s' \"${1#*@}\" | tr '[:upper:]' '[:lower:]')\n"+
		"[ \"$host\" = github.com ] || { echo \"the harness's ssh reaches github.com alone, not $1\" >&2; exit 255; }\n"+
		"case $2 in\n"+
		"'git-receive-pack '*) exec "+shellprefix.Literal(r.kit.git)+" receive-pack "+shellprefix.Literal(g.path)+" ;;\n"+
		"esac\n"+
		"echo \"the harness's ssh runs git-receive-pack alone, not $2\" >&2\n"+
		"exit 255\n"))
	g.env = slices.Concat(g.standIn.Env, []string{"GIT_SSH_COMMAND=" + shellprefix.Literal(ssh), "GIT_SSH_VARIANT=simple"})
	r.kit.trust(t, prepushGURL)
	return g
}

func writePrepushGitHubBin(t *testing.T, bin string) {
	t.Helper()
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(bin, "gh"), []byte("#!/bin/sh\n"+
		"# The gh of the harness's pushes to github.com: it answers the leak guard's REST read of a\n"+
		"# repository's visibility (leakguard.VisibilityReadWithHeadersArgs) as GitHub answers it for a\n"+
		"# private repository, its status line, a header and the body --jq prints, and fails any other.\n"+
		"if [ \"$1 $2 $3\" = 'api --hostname github.com' ] && [ \"$5 $6 $7\" = '--include --jq .visibility' ]; then\n"+
		"  printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\nprivate\\n'\n"+
		"  exit 0\n"+
		"fi\n"+
		"echo \"gh: the harness's stand-in answers the guard's visibility read alone, not: $*\" >&2\n"+
		"exit 1\n"))
	writeExecutable(t, filepath.Join(bin, "legion"), []byte("#!/bin/sh\n"+
		"# The credential helper the runtime's git settings name for github.com: it answers a get with\n"+
		"# the GitHub stand-in's credential and takes a store or an erase as nothing.\n"+
		"[ \"$1\" = git-credential ] || { echo \"legion: the harness's stand-in is a credential helper alone, not: $*\" >&2; exit 2; }\n"+
		"cat >/dev/null\n"+
		"[ \"$2\" = get ] || exit 0\n"+
		"echo username=x-access-token\n"+
		"printf 'password=%s\\n' "+shellprefix.Literal(prepushGitHubToken)+"\n"))
}

func (g *prepushGitHub) pushing(args []string, env ...string) prepushPush {
	return prepushPush{args: args, env: slices.Concat(g.env, env), path: []string{g.bin}, protocols: "https:ssh"}
}

func (r *prepushRig) gitHubRepo(t *testing.T, g *prepushGitHub, name string, head bool) string {
	t.Helper()
	dir := r.repo(t, name, g.path, head)
	r.jj(t, dir, "git", "remote", "set-url", "origin", prepushGURL)
	return dir
}

func newGitHubRig(t *testing.T, kit *prepushKit) (r *prepushRig, g *prepushGitHub, repo string) {
	t.Helper()
	r = newPrepushRig(t, kit)
	g = r.serveGitHub(t)
	return r, g, r.gitHubRepo(t, g, "repo", true)
}

type prepushRoute struct {
	cached       string
	cache        *fixturegit.HTTPOrigin
	file, helper string
	bin          string
	env          []string
}

const prepushRouteHelper = "#!/bin/sh\n" +
	"[ \"$1\" = get ] || { cat >/dev/null; exit 0; }\n" +
	"path=\n" +
	"while IFS= read -r line && [ -n \"$line\" ]; do\n" +
	"  case $line in path=*) path=${line#path=} ;; esac\n" +
	"done\n" +
	"[ -n \"$path\" ] || exit 1\n" +
	"printf 'protocol=https\\nhost=github.com\\npath=%s\\n\\n' \"$path\" | git credential fill | grep -E '^(username|password)='\n"

func (r *prepushRig) serveRoute(t *testing.T, g *prepushGitHub, helper bool) *prepushRoute {
	t.Helper()
	route := &prepushRoute{
		cached: filepath.Join(r.root, "cache.git"), file: filepath.Join(r.root, "route.gitconfig"),
		helper: filepath.Join(r.root, "route-credential"), bin: filepath.Join(r.root, "role-bin"),
	}
	r.bare(t, route.cached)
	r.git(t, route.cached, "fetch", g.path, "refs/heads/main:refs/heads/main")
	r.git(t, route.cached, "update-ref", "refs/heads/cached-only", r.main[1])
	route.cache = fixturegit.NewHTTPOrigin(t, route.cached, "acme/widgets.git", prepushGitHubToken)
	writeExecutable(t, route.helper, []byte(prepushRouteHelper))
	route.writeRoute(t, helper)
	if err := os.Mkdir(route.bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"legion": r.kit.legion, "gh": filepath.Join(g.bin, "gh")} {
		if err := os.Symlink(target, filepath.Join(route.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	owners := filepath.Join(r.root, "owners")
	if _, err := ghconfig.Write(ghconfig.Dir(owners, "acme"), ghconfig.Render(prepushGitHubToken, "implement", time.Time{}), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	githubCA, _ := prepushLookup(g.env, "GIT_SSL_CAINFO")
	trusted, err := os.ReadFile(githubCA)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(r.root, "route-ca.pem")
	if err := os.WriteFile(ca, slices.Concat(trusted, route.cache.CA), 0o600); err != nil {
		t.Fatal(err)
	}
	var launch []string
	for _, setting := range sandbox.GitConfigEnv() {
		launch = append(launch, setting.Name+"="+setting.Value)
	}
	container := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + route.file}
	role, err := workspace.RoleGitEnvironment(container, launch)
	if err != nil {
		t.Fatal(err)
	}
	route.env = slices.Concat(role, []string{"GIT_SSL_CAINFO=" + ca, "no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1", "LEGION_GH_OWNERS_DIR=" + owners})
	return route
}

func (route *prepushRoute) writeRoute(t *testing.T, helper bool) {
	t.Helper()
	body := "[url \"" + route.cache.Base + "/\"]\n\tinsteadOf = https://github.com/\n" +
		"[credential \"" + route.cache.Base + "\"]\n\tuseHttpPath = true\n"
	if helper {
		command := "!" + shellprefix.Literal(route.helper)
		body += "\thelper = \"" + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(command) + "\"\n"
	}
	if err := os.WriteFile(route.file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (route *prepushRoute) pushing(g *prepushGitHub, args []string, env ...string) prepushPush {
	return prepushPush{args: args, env: slices.Concat(g.env, route.env, env), path: []string{route.bin}, protocols: "https"}
}

func (c prepushClient) fetch() []string {
	if c == gitClient {
		return []string{"git", "fetch", "origin"}
	}
	return []string{"jj", "git", "fetch"}
}

func (r *prepushRig) remoteRef(t *testing.T, repo, name string) string {
	t.Helper()
	out, err := r.runner(t).Try(repo, r.kit.git, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+name)
	var exited *exec.ExitError
	switch {
	case err == nil:
		return strings.TrimSpace(out)
	case errors.As(err, &exited) && exited.ExitCode() == 1:
		return ""
	default:
		t.Fatalf("git rev-parse -q --verify refs/remotes/origin/%s in %s: %v\n%s", name, repo, err, out)
		return ""
	}
}

func (r *prepushRig) sawNoRoute(t *testing.T, res prepushResult) {
	t.Helper()
	for _, run := range res.runs {
		count, err := strconv.Atoi(run.env["GIT_CONFIG_COUNT"])
		if err != nil {
			t.Errorf("the run of %s saw GIT_CONFIG_COUNT=%q: %v", run.head, run.env["GIT_CONFIG_COUNT"], err)
			continue
		}
		pairs := make([][2]string, 0, max(count, 0))
		for i := range count {
			index := strconv.Itoa(i)
			pairs = append(pairs, [2]string{run.env["GIT_CONFIG_KEY_"+index], run.env["GIT_CONFIG_VALUE_"+index]})
		}
		if !slices.Equal(pairs, r.pairs) {
			t.Errorf("the run of %s saw the git settings %q, want the runtime's %q alone", run.head, pairs, r.pairs)
		}
	}
}

func (g *prepushGitHub) sshCommands(t *testing.T) []string {
	t.Helper()
	read, err := os.ReadFile(g.sshLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(read), "\n"), "\n")
}

type prepushDestination struct {
	label          string
	bare, repo     string
	target, remote string
	env            []string
	protocols      string

	trust string
}

func (d prepushDestination) push(client prepushClient, refs ...string) []string {
	if client == gitClient {
		return append([]string{"git", "push", d.target}, refs...)
	}
	args := []string{"jj", "git", "push", "--remote", d.remote}
	for _, ref := range refs {
		args = append(args, "-b", ref)
	}
	return args
}

func (d prepushDestination) tracking(client prepushClient) string {
	if client == gitClient && d.target != d.remote {
		return ""
	}
	return d.remote
}

var untrustedPrepushDestinations = []struct {
	name  string
	setup func(*prepushRig, *testing.T, prepushClient) prepushDestination
}{
	{"a local bare repository by path", (*prepushRig).untrustedLocal},
	{"G's name under another owner", func(r *prepushRig, t *testing.T, client prepushClient) prepushDestination {
		return r.untrustedHost(t, client, "owner", "github.com", "other-owner/widgets.git")
	}},
	{"G's name on a look-alike host", func(r *prepushRig, t *testing.T, client prepushClient) prepushDestination {
		return r.untrustedHost(t, client, "lookalike", "github.com.example.test", "acme/widgets.git")
	}},
	{"the pushurl of a remote whose URL is G's", func(r *prepushRig, t *testing.T, client prepushClient) prepushDestination {
		return r.untrustedMirror(t, client, "pushurl", "origin")
	}},
	{"the repository an insteadOf makes of G's URL", func(r *prepushRig, t *testing.T, client prepushClient) prepushDestination {
		return r.untrustedMirror(t, client, "insteadof", "mirror")
	}},
	{"a served repository the role lists itself", (*prepushRig).untrustedSelfListed},
}

func (r *prepushRig) untrustedRepo(t *testing.T, client prepushClient, name string) string {
	t.Helper()
	if client == jjClient {
		return r.repo(t, name, r.qURL, false)
	}
	dir := filepath.Join(r.root, name)
	r.git(t, r.root, fixturegit.InitWorkTree(dir, "main")[1:]...)
	r.pinMaintenance(t, dir)
	r.git(t, dir, "remote", "add", "origin", r.qURL)
	r.git(t, dir, "fetch", r.q, "refs/heads/main:refs/remotes/origin/main")
	return dir
}

func (r *prepushRig) addDestinationRemote(t *testing.T, client prepushClient, repo, remote, url string) {
	t.Helper()
	if client == jjClient {
		r.jj(t, repo, "git", "remote", "add", remote, url)
		return
	}
	r.git(t, repo, "remote", "add", remote, url)
}

func (r *prepushRig) untrustedLocal(t *testing.T, client prepushClient) prepushDestination {
	t.Helper()
	local := filepath.Join(r.root, "local.git")
	r.bare(t, local)
	repo := r.untrustedRepo(t, client, "by-path")
	r.addDestinationRemote(t, client, repo, "local", local)
	return prepushDestination{label: "local", bare: local, repo: repo, target: local, remote: "local", protocols: "git:file"}
}

func (r *prepushRig) untrustedHost(t *testing.T, client prepushClient, label, host, path string) prepushDestination {
	t.Helper()
	served := fixturegit.ServeGitHost(t, r.kit.git, host)
	bare, url := served.Bare(r.setup, path, "main")
	r.pinMaintenance(t, bare)
	repo := r.untrustedRepo(t, client, label)
	r.addDestinationRemote(t, client, repo, "dest", url)
	ca, _ := prepushLookup(served.Env, "GIT_SSL_CAINFO")
	bin := standInBin(t, filepath.Join(r.root, label+"-bin"), map[string]func(string) string{"git": func(real string) string {
		return "#!/bin/sh\n" +
			"if [ -z \"${GIT_SSL_CAINFO:-}\" ]; then\n" +
			"  GIT_SSL_CAINFO=" + shellprefix.Literal(ca) + "\n" +
			"  export GIT_SSL_CAINFO\n" +
			"fi\n" +
			"exec " + shellprefix.Literal(real) + " \"$@\"\n"
	}})
	return prepushDestination{label: label, bare: bare, repo: repo, target: "dest", remote: "dest", env: served.Env, trust: bin, protocols: "https"}
}

func (r *prepushRig) untrustedMirror(t *testing.T, client prepushClient, label, remote string) prepushDestination {
	t.Helper()
	bare, url := r.daemon.Bare(r.setup, string(client)+"-"+label+".git", "main")
	r.pinMaintenance(t, bare)
	repo := r.untrustedRepo(t, client, label)
	r.git(t, repo, "remote", "set-url", "origin", prepushGURL)
	r.git(t, repo, "remote", "set-url", "--push", "origin", url)
	r.git(t, repo, "config", "url."+url+".insteadOf", prepushGURL)
	r.git(t, repo, "remote", "add", "mirror", prepushGURL)
	return prepushDestination{label: label, bare: bare, repo: repo, target: remote, remote: remote, protocols: "git"}
}

func (r *prepushRig) untrustedSelfListed(t *testing.T, client prepushClient) prepushDestination {
	t.Helper()
	bare, url := r.daemon.Bare(r.setup, string(client)+"-self-listed.git", "main")
	r.pinMaintenance(t, bare)
	repo := r.untrustedRepo(t, client, "self-listed")
	r.addDestinationRemote(t, client, repo, "dest", url)
	ghDir := filepath.Join(r.root, "role-gh")
	lists := []string{
		filepath.Join(r.home, ".config", "legion", ghconfig.PrepushRepositoriesFile),
		filepath.Join(r.home, ".config", "gh", ghconfig.PrepushRepositoriesFile),
		filepath.Join(ghDir, ghconfig.PrepushRepositoriesFile),
	}
	for _, list := range lists {
		if err := os.MkdirAll(filepath.Dir(list), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(list, []byte(url+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.git(t, repo, "config", "legion.prepushRepositories", url)
	return prepushDestination{
		label: "self-listed", bare: bare, repo: repo, target: "dest", remote: "dest",
		env:       []string{"GH_CONFIG_DIR=" + ghDir, "LEGION_PREPUSH_REPOSITORIES=" + lists[0], "PREPUSH_REPOSITORIES=" + url},
		protocols: "git",
	}
}

func (r *prepushRig) setDestinationBranches(t *testing.T, client prepushClient, repo string, branches map[string]string) {
	t.Helper()
	if client == jjClient {
		r.branches(t, repo, branches)
		return
	}
	for name, commit := range branches {
		r.git(t, repo, "update-ref", "refs/heads/"+name, commit)
	}
}

func (r *prepushRig) unpush(t *testing.T, client prepushClient, repo, dest, remote string, branches map[string]string) {
	t.Helper()
	for name := range branches {
		r.git(t, dest, "update-ref", "-d", "refs/heads/"+name)
		if remote != "" {
			r.git(t, repo, "update-ref", "-d", "refs/remotes/"+remote+"/"+name)
		}
	}
	if client == jjClient {
		r.jj(t, repo, "git", "import")
		r.branches(t, repo, branches)
	}
}

func withoutVisibilityReads(programs []prepushExec) []prepushExec {
	return slices.DeleteFunc(slices.Clone(programs), func(program prepushExec) bool {
		if filepath.Base(program.argv[0]) != "gh" || len(program.argv) < 6 {
			return false
		}
		return slices.Equal(program.argv[2:], leakguard.VisibilityReadWithHeadersArgs(strings.TrimPrefix(program.argv[5], "repos/")))
	})
}
