package leakguard

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// heldReadBound limits ls-remote because the hook's context has no deadline. Seven reads of
// cybermonklabs/legion's 5,749 branches and tags from an issue pod took 0.58–0.67 s (median 0.63 s).
var heldReadBound = 2 * time.Minute

func init() {
	programbound.Register(&heldReadBound)
}

// fetchesNothing makes object checks report a missing object rather than fetch it from a promisor.
var fetchesNothing = []string{"GIT_NO_LAZY_FETCH=1"}

// readsNoConfigFile disables the system and user config files, including the XDG config file.
var readsNoConfigFile = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}

// advertised returns what the destination holds as rev-list's exclusions, one ^<sha> line per
// commit. It keeps the advertised branch and tag tips that dir has, including the commit an
// annotated tag peels to. It reads url with `git ls-remote --heads --tags`, run in
// / with no git configuration but its own command line (heldReadInherits, readsNoConfigFile,
// heldReadCredential): git hands the hook a URL dir's configuration has rewritten once, and a read
// under that configuration can rewrite it again to another repository. A relative local path is
// read against dir (againstDir), as git read it for the push. An empty url names no destination,
// and a read that cannot run, fails or outlasts heldReadBound is an error naming url without its
// credential, never a destination read as holding nothing. A line whose first field is no object
// id (isObjectID) holds nothing. One cat-file --batch-check in dir, fetching nothing, is handed
// each remaining sha as "<sha> <sha>" and prints the object it resolves to, then the asked sha;
// a sha holds only where git resolved it to itself as a commit. A sha dir lacks prints
// "<sha> missing", and a full-length id of the other hash resolves to another id, so neither
// holds: git reads 64 digits in a SHA-1 repository as a ref name, and 40 digits in a SHA-256
// repository as a ref name or an abbreviated id.
func (g *Guard) advertised(ctx context.Context, dir, url string) (not string, err error) {
	if url == "" {
		return "", errors.New("the hook was handed no URL, so there is no destination to read")
	}
	bounded, cancel := context.WithTimeout(ctx, programbound.Of(&heldReadBound))
	defer cancel()
	var stderr strings.Builder
	status, out, err := g.run(bounded, child{
		argv:    gitArgv(slices.Concat(g.heldReadCredential(), []string{"ls-remote", "--heads", "--tags", "--", againstDir(dir, url)})...),
		dir:     "/",
		inherit: heldReadInherits,
		env:     readsNoConfigFile,
		stderr:  &stderr,
	})
	if err != nil {
		return "", fmt.Errorf("git ls-remote %s: %w", redact.URLCredentials(url), procgroup.Said(err, gitSaid(stderr.String())))
	}
	if status != 0 {
		return "", fmt.Errorf("git ls-remote %s exited %d: %s", redact.URLCredentials(url), status, gitSaid(stderr.String()))
	}
	var shas strings.Builder
	seen := map[string]bool{}
	for line := range strings.Lines(out) {
		sha, _, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if !isObjectID(sha) || seen[sha] {
			continue
		}
		seen[sha] = true
		shas.WriteString(sha)
		shas.WriteByte(' ')
		shas.WriteString(sha)
		shas.WriteByte('\n')
	}
	if shas.Len() == 0 {
		return "", nil
	}
	types, err := g.gitFed(ctx, child{dir: dir, env: fetchesNothing, stdin: strings.NewReader(shas.String())}, nil, "cat-file", "--batch-check=%(objectname) %(objecttype) %(rest)")
	if err != nil {
		return "", err
	}
	var exclusions strings.Builder
	// Git prints "<objectname> <objecttype> <rest>", or "<sha> missing".
	for line := range strings.Lines(types) {
		sha, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if kind, asked, _ := strings.Cut(rest, " "); kind == "commit" && asked == sha {
			exclusions.WriteByte('^')
			exclusions.WriteString(sha)
			exclusions.WriteByte('\n')
		}
	}
	return exclusions.String(), nil
}

// heldReadInherits drops GIT_DIR, which Git passes to a hook when run with --git-dir, and every
// GIT_CONFIG entry, which could set an insteadOf rewrite. Transport settings such as SSH keys,
// proxy variables and TLS certificates still reach the read through the environment.
func heldReadInherits(_ []string) func(name, value string) bool {
	return func(name, _ string) bool {
		return name != "GIT_DIR" && !strings.HasPrefix(name, "GIT_CONFIG")
	}
}

// heldReadCredential passes the pod's GitHub settings on the command line, in sandbox order, for
// the GitHub base the guard's base environment names (workspace.GitHubURLVar, read as
// workspace.GitHubURLOrDefault reads it): the base the role's own git pushed to, whose remote is
// the destination read here.
func (g *Guard) heldReadCredential() []string {
	pairs := workspace.GitHubCredentialPairs(workspace.GitHubURLOrDefault(func(name string) string { return value(g.base(), name) }))
	args := make([]string, 0, 2*len(pairs))
	for _, pair := range pairs {
		args = append(args, "-c", pair[0]+"="+pair[1])
	}
	return args
}

// againstDir resolves a relative local path from dir; advertised refuses an empty URL before it
// gets here. Git treats a colon before any slash as scp syntax. Joining without cleaning preserves
// how Git resolves .. after a symbolic link.
func againstDir(dir, url string) string {
	if strings.Contains(url, "://") || filepath.IsAbs(url) {
		return url
	}
	if colon := strings.IndexByte(url, ':'); colon >= 0 {
		if slash := strings.IndexByte(url, '/'); slash < 0 || slash > colon {
			return url
		}
	}
	return dir + string(filepath.Separator) + url
}

// isObjectID accepts 40 or 64 lower-case hex digits, a full SHA-1 or SHA-256 as Git prints it, so
// a revision name, a revision expression, a sha in capitals and a sha shorter than 40 digits hold
// nothing. It cannot tell the two hashes apart, and cat-file reads a full-length id of the other
// hash as something else: 64 digits in a SHA-1 repository as a ref name, and 40 digits in a
// SHA-256 repository as a ref name or an abbreviated id. advertised's echo comparison keeps both
// out.
func isObjectID(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0123456789abcdef") == ""
}
