package leakguard

import (
	"context"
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

// heldReadBound limits ls-remote because the hook's context has no deadline. In #3946, seven
// reads of Legion's 5,749 branches and tags from an issue pod took 0.58–0.67 s (median 0.63 s).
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
// read against dir (againstDir), as git read it for the push. A read that cannot run, fails or
// outlasts heldReadBound is an error naming url without its credential, never a destination read
// as holding nothing. A line whose first field is no object id (isObjectID) holds nothing, and so
// does a sha that one cat-file --batch-check in dir, fetching nothing, answers as no commit dir has.
func (g *Guard) advertised(ctx context.Context, dir, url string) (not string, err error) {
	bounded, cancel := context.WithTimeout(ctx, programbound.Of(&heldReadBound))
	defer cancel()
	var stderr strings.Builder
	status, out, err := g.run(bounded, child{
		argv:    gitArgv(slices.Concat(heldReadCredential, []string{"ls-remote", "--heads", "--tags", "--", againstDir(dir, url)})...),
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
		shas.WriteByte('\n')
	}
	if shas.Len() == 0 {
		return "", nil
	}
	types, err := g.gitFed(ctx, child{dir: dir, env: fetchesNothing, stdin: strings.NewReader(shas.String())}, nil, "cat-file", "--batch-check")
	if err != nil {
		return "", err
	}
	var exclusions strings.Builder
	// Git prints "<oid> <type> <size>", or "<input> missing".
	for line := range strings.Lines(types) {
		sha, rest, _ := strings.Cut(line, " ")
		if kind, _, ok := strings.Cut(rest, " "); ok && kind == "commit" {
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

// heldReadCredential passes the pod's GitHub settings on the command line, in sandbox order.
var heldReadCredential = func() []string {
	pairs := workspace.GitHubCredentialPairs()
	args := make([]string, 0, 2*len(pairs))
	for _, pair := range pairs {
		args = append(args, "-c", pair[0]+"="+pair[1])
	}
	return args
}()

// againstDir resolves a relative local path from dir. Git treats a colon before any slash as
// scp syntax. Joining without cleaning preserves how Git resolves .. after a symbolic link.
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

// isObjectID accepts a full SHA-1 or SHA-256 as Git prints it. This prevents cat-file from
// interpreting the destination's output as a local revision name or expression.
func isObjectID(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0123456789abcdef") == ""
}
