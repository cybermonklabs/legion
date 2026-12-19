package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

const gitCredentialUsage = "usage: legion git-credential get|store|erase  (git's credential helper for a shared clone; git runs it, never a person)"

// gitCredentialOperationUsage is each operation's own usage, which its --help prints.
var gitCredentialOperationUsage = map[string]string{
	"get":   "usage: legion git-credential get  (reads git's request on stdin; answers the token of the owner its path names, or, for a fork whose owner has no gh directory, the token of its parent's owner or else its source's owner; else nothing, exit 1)",
	"store": "usage: legion git-credential store  (reads git's request on stdin and writes nothing: the daemon is the one writer of the gh files)",
	"erase": "usage: legion git-credential erase  (reads git's request on stdin and erases nothing: the daemon is the one writer of the gh files)",
}

// gitCredentialStdin is where `legion git-credential` reads git's credential request: the
// process's stdin, which a test replaces.
var gitCredentialStdin io.Reader = os.Stdin

// runGitCredential is every shared clone's credential helper (workspace.GitHubCredentialHelper),
// which git runs with its operation and the request on stdin. `get` answers a request for
// https://github.com with the installation-token username and the token of the gh directory that
// answers for the repository the request's path names (credential.useHttpPath, which every
// shared clone sets): its first two segments are that repository, and the directory is the one
// the bundle under LEGION_GH_OWNERS_DIR holds for it (ghroute.DirFor), or, for a fork of a
// served repository, the one below; it is never a directory outside the bundle. A role's
// bundle holds at most one directory per owner of a repository of the role's claim that the
// role's App is installed on, and the lease in it names the claim's repositories of that owner, so
// the owner's own directory answers for every repository of that owner but one a configured rename
// moved to another owner: that one is answered from the directory of the owner it moved to, which
// the bundle's pairs file names, and the path's second segment is what tells the two apart. A
// repository the claim's list does not hold is answered all the same, with a line on stderr that
// names it and how a repository joins the claim (ghroute.ClaimNote): GitHub refuses that token a
// write there, and a read unless the repository is public.
//
// A path whose owner the bundle holds no directory for, an owner no repository of the claim is of
// or that the role's App is not installed on, may still name a fork of a repository the bundle serves: an outside author's fork that holds
// the head of a pull request to it. For such a path `get` reads the repository from GitHub once,
// with GH_CONFIG_DIR's token and within forkReadBound and ctx (forkUpstreamDir). Where the bundle
// holds a directory for the owner of the fork's parent, `get` answers what a request for the
// parent would get; otherwise, where it holds one for the owner of the fork's source, what a
// request for the source would get; in every other case nothing (ghroute.ForkDir). GitHub then
// decides what an answered token may push to the fork. So an upstream whose owner has no
// directory is passed over even where a configured rename would move it to an owner that has
// one, and the upstream that answers gets nothing where a rename moved it to an owner with none,
// as a request for it does; a parent that gets nothing leaves the source untried. A repository of
// such an owner that is no fork of a served repository, or that the read cannot tell is one,
// answers nothing. A pairs file that cannot be read makes no read, since neither the fork's
// parent nor its source could be routed by it either. Where the directory the fork routed to
// holds a hosts.yml that cannot be read or names no token, it answers nothing on a line that
// names the fork, that directory and whether the fork's parent or its source routed there
// (forkUpstreamDir's route), since the token read's own error names the directory alone.
//
// Any other host or protocol, a request with no path, a path whose owner is no GitHub login, a
// pair whose `to` owner has no directory, an unset LEGION_GH_OWNERS_DIR, and a hosts.yml with no
// token answer nothing too, exit 1, naming why on stderr, and git, which every shared clone tells
// credential.interactive=false, then fails rather than prompts. `store` and `erase` change
// nothing: the daemon is the one writer of the gh files.
func runGitCredential(ctx context.Context, args []string, stdout, stderr io.Writer) (status int) {
	if len(args) == 1 && helpRequested(args[0]) {
		fmt.Fprintln(stderr, gitCredentialUsage)
		return 0
	}
	if len(args) == 2 && helpRequested(args[1]) {
		if usage, ok := gitCredentialOperationUsage[args[0]]; ok {
			fmt.Fprintln(stderr, usage)
			return 0
		}
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, gitCredentialUsage)
		return 2
	}
	switch args[0] {
	case "store", "erase":
		_, _ = io.Copy(io.Discard, gitCredentialStdin)
		return 0
	case "get":
	default:
		fmt.Fprintln(stderr, gitCredentialUsage)
		return 2
	}
	request := readCredentialRequest(gitCredentialStdin)
	if request["protocol"] != "https" {
		fmt.Fprintf(stderr, "legion git-credential: protocol %q is not https; answering nothing\n", request["protocol"])
		return 1
	}
	if request["host"] != "github.com" {
		fmt.Fprintf(stderr, "legion git-credential: host %q is not github.com; answering nothing\n", request["host"])
		return 1
	}
	ownersDir := os.Getenv("LEGION_GH_OWNERS_DIR")
	if ownersDir == "" {
		fmt.Fprintln(stderr, "legion git-credential: LEGION_GH_OWNERS_DIR is unset; answering nothing")
		return 1
	}
	if request["path"] == "" {
		fmt.Fprintln(stderr, "legion git-credential: git sent no path (credential.useHttpPath is off), so the request names no owner; answering nothing")
		return 1
	}
	path := strings.TrimPrefix(request["path"], "/")
	segment, rest, _ := strings.Cut(path, "/")
	owner := strings.ToLower(segment)
	if !ghconfig.IsOwner(owner) {
		fmt.Fprintf(stderr, "legion git-credential: the path %s names the owner %q, which is no GitHub login; answering nothing\n", request["path"], segment)
		return 1
	}
	// The second segment is the repository, which is what tells a repository a configured rename
	// moved from every other repository of its owner; a path with none names the owner alone. It is
	// keyed once, as the bundle keys a repository, for both the routing and the fork read.
	second, _, _ := strings.Cut(rest, "/")
	name := ghconfig.RepositoryName(second)
	dir, err := ghroute.DirFor(ownersDir, owner, name)
	// route is how the fork read reached dir (forkUpstreamDir), and "" where the request's own path
	// routed it.
	route := ""
	var unserved *leakguard.OwnerNotServedError
	if errors.As(err, &unserved) {
		if repo, ok := ghroute.ForkRepository(ownersDir, owner, name); ok {
			// A shared clone's !legion helper has no enclosing runGh record. Give its fork
			// read the same hook without duplicating a wrapped helper's line.
			call := ghForkReadRecord(ctx)
			if call == nil {
				call = newGhCall(environmentOf(ghRoutedEnviron(os.Environ())), stderr)
				call.kind, call.command = ghKindCredential, "git-credential"
				defer func() { call.end(status) }()
			}
			dir, route, err = forkUpstreamDir(ctx, call, ownersDir, repo, err)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "legion git-credential: %v; answering nothing\n", err)
		return 1
	}
	token, err := ghconfig.DirToken(dir)
	if err != nil {
		if route != "" {
			err = fmt.Errorf("%s, and %w", route, err)
		}
		fmt.Fprintf(stderr, "legion git-credential: %v; answering nothing\n", err)
		return 1
	}
	// A repository the request's own path routed, that the claim's list does not hold, is still
	// answered, since a public one reads with any token and GitHub decides what the token reaches;
	// git shows what this says on stderr beside GitHub's own refusal (ghroute.ClaimNote).
	if route == "" {
		if note, err := ghroute.ClaimNote(ownersDir, owner, name); err != nil {
			fmt.Fprintf(stderr, "legion git-credential: the claim's repositories could not be read: %v\n", err)
		} else if note != "" {
			fmt.Fprintf(stderr, "legion git-credential: %s\n", note)
		}
	}
	fmt.Fprintf(stdout, "username=%s\npassword=%s\n", ghconfig.GitUser, token)
	return 0
}

// readCredentialRequest reads git's credential protocol: `key=value` lines up to a blank line or
// the end of input, the last value of a key winning.
func readCredentialRequest(r io.Reader) map[string]string {
	request := map[string]string{}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			break
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			request[key] = value
		}
	}
	return request
}
