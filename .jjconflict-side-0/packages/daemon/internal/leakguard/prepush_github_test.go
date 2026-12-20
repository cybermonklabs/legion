package leakguard_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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
	standIn := fixturegit.NewGitHubStandIn(t, g.path, false, prepushGitHubToken)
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
	g.env = slices.Concat(standIn.Env, []string{"GIT_SSH_COMMAND=" + shellprefix.Literal(ssh), "GIT_SSH_VARIANT=simple"})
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
