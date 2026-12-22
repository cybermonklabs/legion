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

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// prepushGURL is G, the repository of github.com that the trusted list names beside Q for every
// case that pushes to it (serveGitHub).
const prepushGURL = "https://github.com/acme/widgets.git"

// prepushGitHubToken is the credential the GitHub stand-in takes (fixturegit.GitHubStandIn).
const prepushGitHubToken = "prepush-harness-installation-token"

// prepushGitHub is G as a rig serves it, and what a push to it carries.
type prepushGitHub struct {
	// path is G's bare repository: its main is Q's, and it takes a push over HTTPS
	// (http.receivepack), which the stand-in's http-backend refuses an anonymous user by default.
	path string
	// bin is the directory a push's PATH holds first: the stand-in gh and legion (serveGitHub).
	bin string
	// env is what a push carries to reach G: the stand-in's proxy and certificate, and the ssh
	// program (GIT_SSH_COMMAND), of git's simple variant, so git hands it the host and the command
	// alone.
	env []string
	// sshLog is the file the ssh program appends each command it is handed to.
	sshLog string
	// standIn is the GitHub stand-in, whose Presented says which requests reached G.
	standIn *fixturegit.GitHubStandIn
}

// serveGitHub serves G for the rig and puts it on the kit's trusted list beside Q until the test
// ends. A push reaches G as https://github.com/acme/widgets.git through the GitHub stand-in, and in
// any ssh spelling through the ssh program, which runs git-receive-pack on G for any path on
// github.com. The stand-in gh of bin answers the leak guard's read of a repository's visibility as
// GitHub answers it for a private one, so the guard reads nothing more of GitHub (Guard.Push reads
// no refs and no fork parent of a private destination); the stand-in legion of bin is the
// credential helper the runtime's git settings name for github.com (`!legion git-credential`,
// sandbox.GitConfigPairs), and answers with the stand-in's token, as `legion git-credential`
// answers with the role's.
func (r *prepushRig) serveGitHub(t *testing.T) *prepushGitHub {
	t.Helper()
	g := &prepushGitHub{path: filepath.Join(r.root, "g.git"), bin: filepath.Join(r.root, "github-bin"), sshLog: filepath.Join(r.root, "ssh.log")}
	r.bare(t, g.path)
	r.git(t, g.path, "config", "http.receivepack", "true")
	r.git(t, g.path, "fetch", r.q, "refs/heads/main:refs/heads/main")
	g.standIn = fixturegit.NewGitHubStandIn(t, g.path, false, prepushGitHubToken)
	if err := os.Mkdir(g.bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(g.bin, "gh"), []byte("#!/bin/sh\n"+
		"# The gh of the harness's pushes to github.com: it answers the leak guard's REST read of a\n"+
		"# repository's visibility (leakguard.VisibilityReadWithHeadersArgs) as GitHub answers it for a\n"+
		"# private repository, its status line, a header and the body --jq prints, and fails any other.\n"+
		"if [ \"$1 $2 $3\" = 'api --hostname github.com' ] && [ \"$5 $6 $7\" = '--include --jq .visibility' ]; then\n"+
		"  printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\nprivate\\n'\n"+
		"  exit 0\n"+
		"fi\n"+
		"echo \"gh: the harness's stand-in answers the guard's visibility read alone, not: $*\" >&2\n"+
		"exit 1\n"))
	writeExecutable(t, filepath.Join(g.bin, "legion"), []byte("#!/bin/sh\n"+
		"# The credential helper the runtime's git settings name for github.com: it answers a get with\n"+
		"# the GitHub stand-in's credential and takes a store or an erase as nothing.\n"+
		"[ \"$1\" = git-credential ] || { echo \"legion: the harness's stand-in is a credential helper alone, not: $*\" >&2; exit 2; }\n"+
		"cat >/dev/null\n"+
		"[ \"$2\" = get ] || exit 0\n"+
		"echo username=x-access-token\n"+
		"printf 'password=%s\\n' "+shellprefix.Literal(prepushGitHubToken)+"\n"))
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

// pushing is a push of args to G, which also carries env: G's environment, the stand-ins of bin
// first on its PATH, and the transports of its URLs.
func (g *prepushGitHub) pushing(args []string, env ...string) prepushPush {
	return prepushPush{args: args, env: slices.Concat(g.env, env), path: []string{g.bin}, protocols: "https:ssh"}
}

// gitHubRepo is a new repository (repo) whose remote origin is G by its URL, fetched from G's own
// path first, so it holds G's main and, with head, refs/remotes/origin/HEAD naming it.
func (r *prepushRig) gitHubRepo(t *testing.T, g *prepushGitHub, name string, head bool) string {
	t.Helper()
	dir := r.repo(t, name, g.path, head)
	r.jj(t, dir, "git", "remote", "set-url", "origin", prepushGURL)
	return dir
}

// newGitHubRig is a rig that serves G (serveGitHub) and its repository repo, whose remote origin
// is G and whose refs/remotes/origin/HEAD names G's main (gitHubRepo): the setup of every case that
// pushes one repository to G.
func newGitHubRig(t *testing.T, kit *prepushKit) (r *prepushRig, g *prepushGitHub, repo string) {
	t.Helper()
	r = newPrepushRig(t, kit)
	g = r.serveGitHub(t)
	return r, g, r.gitHubRepo(t, g, "repo", true)
}

// prepushRoute is an operator's route of github.com to a cache of G, as admission gives a pod's
// container: one numbered Git configuration pair that names an include file. The role's Git
// environment is the launcher's (workspace.RoleGitEnvironment) of that pair and the runtime's own
// pairs (sandbox.GitConfigEnv), and the role's GitHub credential is the kit's `legion
// git-credential`, which reads the token from the owner's hosts.yml in the role's bundle.
type prepushRoute struct {
	// cached is the cache's bare repository: G's main, and refs/heads/cached-only, which G lacks,
	// so a fetch that wrote that ref was served by the cache. It takes no push: git http-backend
	// refuses receive-pack where the CGI request names no user, and Go's CGI handler names none.
	cached string
	cache  *fixturegit.HTTPOrigin
	// file is the include file the container's pair names, and helper the route's credential
	// helper (prepushRouteHelper).
	file, helper string
	// bin holds the kit's legion and G's gh, and no other program: the runtime's helper names
	// legion by its name alone, and the stand-in legion of G's bin must answer no credential.
	bin string
	// env is what a push carries after G's environment: the role's Git environment, a certificate
	// file that trusts G and the cache, no proxy for the cache, whose address G's proxy would
	// tunnel to G, and the role's bundle.
	env []string
}

// prepushRouteHelper is the route's credential helper. The cache takes the role's GitHub token,
// so the helper asks git for github.com's credential for the same path, which the role's own
// helpers answer. Only the username and the password go back: any other attribute a helper prints
// replaces the request's, and the credential must stay the cache's.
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

// A fixture path may have spaces, so the helper must stay one shell word.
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
	out, err := r.setup.Try(repo, r.kit.git, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+name)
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

// A user-defined push step may run Git again. It must not reload the fetch route.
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

// sshCommands is each command the ssh program was handed so far.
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

// prepushDestination is a destination off the trusted list (untrustedDestinations): its bare
// repository, the repository a case pushes to it from, what git push names for it (target: a
// remote's name, or a path) and the remote jj pushes to, which is also the remote whose
// remote-tracking refs a push writes, and what a push to it carries.
type prepushDestination struct {
	name, label    string
	bare, repo     string
	target, remote string
	env            []string
	protocols      string

	// trust is the directory of the host's system-trust-store stand-in for the guard's ref read,
	// which takes no trust store from the environment.
	trust string
}

// push is the command line of a push of refs to d through client.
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

// tracking is the remote whose remote-tracking refs a push to d through client writes, "" for
// git's push by path.
func (d prepushDestination) tracking(client prepushClient) string {
	if client == gitClient && d.target != d.remote {
		return ""
	}
	return d.remote
}

// untrustedDestinations is the destinations off the trusted list that
// TestPushStepTrustsNoUnlistedDestination pushes to, each with a repository of its own whose
// commits fork from Q's main.
func (r *prepushRig) untrustedDestinations(t *testing.T) []prepushDestination {
	t.Helper()
	local := filepath.Join(r.root, "local.git")
	r.bare(t, local)
	byPath := r.repo(t, "by-path", r.qURL, false)
	r.jj(t, byPath, "git", "remote", "add", "local", local)
	dests := []prepushDestination{{
		name: "a local bare repository by path", label: "local",
		bare: local, repo: byPath, target: local, remote: "local", protocols: "git:file",
	}}
	for _, host := range []struct{ name, label, host, path string }{
		{"G's name under another owner", "owner", "github.com", "other-owner/widgets.git"},
		{"G's name on a look-alike host", "lookalike", "github.com.example.test", "acme/widgets.git"},
	} {
		served := fixturegit.ServeGitHost(t, r.kit.git, host.host)
		bare, url := served.Bare(r.setup, host.path, "main")
		r.pinMaintenance(t, bare)
		repo := r.repo(t, host.label, r.qURL, false)
		r.jj(t, repo, "git", "remote", "add", "dest", url)
		ca, _ := prepushLookup(served.Env, "GIT_SSL_CAINFO")
		// The guard's ref read inherits no trust store from the environment, so git supplies the
		// fixture's CA as the system's.
		bin := standInBin(t, filepath.Join(r.root, host.label+"-bin"), map[string]func(string) string{"git": func(real string) string {
			return "#!/bin/sh\n" +
				"if [ -z \"${GIT_SSL_CAINFO:-}\" ]; then\n" +
				"  GIT_SSL_CAINFO=" + shellprefix.Literal(ca) + "\n" +
				"  export GIT_SSL_CAINFO\n" +
				"fi\n" +
				"exec " + shellprefix.Literal(real) + " \"$@\"\n"
		}})
		dests = append(dests, prepushDestination{name: host.name, label: host.label, bare: bare, repo: repo, target: "dest", remote: "dest", env: served.Env, trust: bin, protocols: "https"})
	}
	mirroredBare, mirroredURL := r.daemon.Bare(r.setup, "mirrored.git", "main")
	r.pinMaintenance(t, mirroredBare)
	mirrored := r.repo(t, "mirrored", r.qURL, false)
	r.git(t, mirrored, "remote", "set-url", "origin", prepushGURL)
	r.git(t, mirrored, "remote", "set-url", "--push", "origin", mirroredURL)
	r.git(t, mirrored, "config", "url."+mirroredURL+".insteadOf", prepushGURL)
	r.git(t, mirrored, "remote", "add", "mirror", prepushGURL)
	dests = append(dests,
		prepushDestination{name: "the pushurl of a remote whose URL is G's", label: "pushurl", bare: mirroredBare, repo: mirrored, target: "origin", remote: "origin", protocols: "git"},
		prepushDestination{name: "the repository an insteadOf makes of G's URL", label: "insteadof", bare: mirroredBare, repo: mirrored, target: "mirror", remote: "mirror", protocols: "git"},
	)
	selfListedBare, selfListedURL := r.daemon.Bare(r.setup, "self-listed.git", "main")
	r.pinMaintenance(t, selfListedBare)
	selfListed := r.repo(t, "self-listed", r.qURL, false)
	r.jj(t, selfListed, "git", "remote", "add", "dest", selfListedURL)
	// The role's own lists, each naming that repository: in its config home, beside its gh
	// configuration (the default one and one GH_CONFIG_DIR names), by a variable naming one of them
	// and a variable naming the URL, and in its git configuration.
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
		if err := os.WriteFile(list, []byte(selfListedURL+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.git(t, selfListed, "config", "legion.prepushRepositories", selfListedURL)
	dests = append(dests, prepushDestination{
		name: "a served repository the role lists itself", label: "self-listed", bare: selfListedBare, repo: selfListed, target: "dest", remote: "dest",
		env:       []string{"GH_CONFIG_DIR=" + ghDir, "LEGION_PREPUSH_REPOSITORIES=" + lists[0], "PREPUSH_REPOSITORIES=" + selfListedURL},
		protocols: "git",
	})
	return dests
}

// unpush takes the push of branches back for its next run: each branch out of the bare repository
// dest, and out of repo the ref of remote (none where remote is empty) the push wrote, which jj
// then reads as the remote bookmark deleted and deletes the bookmark it tracked with it; each
// branch is then made again at its commit, so the same push again pushes the same refs, new.
func (r *prepushRig) unpush(t *testing.T, repo, dest, remote string, branches map[string]string) {
	t.Helper()
	for name := range branches {
		r.git(t, dest, "update-ref", "-d", "refs/heads/"+name)
		if remote != "" {
			r.git(t, repo, "update-ref", "-d", "refs/remotes/"+remote+"/"+name)
		}
	}
	r.jj(t, repo, "git", "import")
	for name, commit := range branches {
		r.branch(t, repo, name, commit)
	}
}

// withoutVisibilityReads is programs less the leak guard's own reads of a repository's visibility
// through gh (leakguard.VisibilityReadWithHeadersArgs): the guard keeps a private answer in the
// kit's role state and reads it there in place of gh for a while after, so which of two pushes to
// one destination runs that gh says which came first, not what the step did.
func withoutVisibilityReads(programs []prepushExec) []prepushExec {
	return slices.DeleteFunc(slices.Clone(programs), func(program prepushExec) bool {
		if filepath.Base(program.argv[0]) != "gh" || len(program.argv) < 6 {
			return false
		}
		return slices.Equal(program.argv[2:], leakguard.VisibilityReadWithHeadersArgs(strings.TrimPrefix(program.argv[5], "repos/")))
	})
}
