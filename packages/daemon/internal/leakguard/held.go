package leakguard

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// heldReadBound limits ls-remote because the hook's context has no deadline. Seven reads of
// cybermonklabs/legion's 5,749 branches and tags from an issue pod took 0.58–0.67 s (median 0.63 s).
// It also bounds each network read of a fork's parent (the lookup, the parent's ls-remote and
// the fetch), so a push's held reads can take at most 8 min. The parent's ls-remote took
// 0.33–0.42 s for can1357/oh-my-pi and BerriAI/litellm. With no haves, fetching the history of
// can1357/oh-my-pi up to eb5f79eb9c11 took 4 s (45,122 objects, 19.48 MiB), and fetching every tip
// of BerriAI/litellm took 6.39 s.
var heldReadBound = 2 * time.Minute

func init() {
	programbound.Register(&heldReadBound)
}

// ownBound is a guard's bound for one read: own where a test of this package set one for its
// guard (Guard.heldReadBound, Guard.ghReadBound, Guard.lsRemoteBound, Guard.pushReadStallBound),
// else the package's registered bound through programbound, the registered variable itself, so
// that cmd/legion's tests can still give it their deadline.
func ownBound(own time.Duration, registered *time.Duration) time.Duration {
	if own != 0 {
		return own
	}
	return programbound.Of(registered)
}

// fetchesNothing makes object checks report a missing object rather than fetch it from a promisor.
var fetchesNothing = []string{"GIT_NO_LAZY_FETCH=1"}

// untranslated is the locale under which git writes promisorLacked's line untranslated: under the C
// locale gettext reads no other locale variable, LANGUAGE included.
const untranslated = "LC_ALL=C"

// promisorLacked is the line a git dies with where a read needs an object the clone lacks that a
// pack from its promisor remote names, and git fetches nothing for it (promisor-remote.c's
// promisor_remote_get_direct): every git under GIT_NO_LAZY_FETCH in a read that cannot answer
// missing, as rename detection, and every git whose lazy fetch of the object failed. Under
// GIT_NO_LAZY_FETCH, Ubuntu's git 1:2.43.0-1ubuntu7.4, which has v2.43.4's check of that variable,
// dies so in cat-file's batches too, where git 2.45 and later answer "<id> missing"
// (testdata/promisor-answers). The shared leak check reads the same line
// (public_leak_check.py's PROMISOR_NAMED_MISSING_RE).
var promisorLacked = regexp.MustCompile(`(?m)^fatal: could not fetch ([0-9a-f]{40}(?:[0-9a-f]{24})?) from promisor remote$`)

// promisorLackedIn are the objects stderr, a git's standard error, says the git died lacking: the
// id of each promisorLacked line.
func promisorLackedIn(stderr string) []string {
	var ids []string
	for _, match := range promisorLacked.FindAllStringSubmatch(stderr, -1) {
		ids = append(ids, match[1])
	}
	return ids
}

// batchCheck runs git cat-file --batch-check=<format> in dir under env, which turns lazy fetch off
// (fetchesNothing), on lines, each a line of its standard input whose first word is an object id.
// It answers what git 2.45 and later write for them, "<id> missing" for an object the clone lacks
// among them. git 2.43.0 under GIT_NO_LAZY_FETCH dies at the first such object that a pack from
// the promisor names (promisorLacked), having answered each line before it: that object is
// answered missing and the lines after it are asked again, as the shared leak check's
// held_commits asks them. Any other failure is git's.
func (g *Guard) batchCheck(ctx context.Context, dir string, env []string, format string, lines []string) (string, error) {
	env = append(slices.Clip(env), untranslated)
	var answers strings.Builder
	for len(lines) > 0 {
		var stderr strings.Builder
		status, out, err := g.run(ctx, child{
			argv:   gitArgv("cat-file", "--batch-check="+format),
			dir:    dir,
			env:    env,
			stdin:  strings.NewReader(strings.Join(lines, "\n") + "\n"),
			stderr: &stderr,
		})
		if err != nil {
			return "", procgroup.Said(err, gitSaid(stderr.String()))
		}
		answers.WriteString(out)
		if status == 0 {
			break
		}
		answered := strings.Count(out, "\n")
		// Each answer ends with a newline, so output that does not end with one was cut short.
		if status != 128 || answered >= len(lines) || out != "" && !strings.HasSuffix(out, "\n") {
			return "", gitExited("git cat-file", status, stderr.String())
		}
		id, _, _ := strings.Cut(lines[answered], " ")
		if !slices.Equal(promisorLackedIn(stderr.String()), []string{id}) {
			return "", gitExited("git cat-file", status, stderr.String())
		}
		answers.WriteString(id + " missing\n")
		lines = lines[answered+1:]
	}
	return answers.String(), nil
}

// readsNoConfigFile disables the system and user config files, including the XDG config file.
var readsNoConfigFile = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}

// advertised returns the destination's advertised branch and tag tips (tips), those the clone has
// as rev-list exclusions, including the commit an annotated tag peels to (not), and objects, the
// destination's tag objects, blobs and trees the clone has, which the push need not read again
// (Guard.pushRecords).
func (g *Guard) advertised(ctx context.Context, dir, url string) (tips []string, not string, objects []string, err error) {
	tips, err = g.destinationTips(ctx, dir, url)
	if err != nil {
		return nil, "", nil, err
	}
	not, objects, _, err = g.commitTips(ctx, dir, tips, fetchesNothing)
	return tips, not, objects, err
}

// destinationTips reads url with `git ls-remote --heads --tags`, run in / with no git
// configuration but its own command line (heldReadInherits, readsNoConfigFile, heldReadCredential).
// Git hands the hook a URL the clone's configuration has rewritten once, and a read under that
// configuration can rewrite it again to another repository. A relative local path is read
// against dir (againstDir), as git read it for the push. An empty url names no destination.
// A read that cannot run, fails or outlasts heldReadBound is an error naming url without its
// credential, never a destination read as holding nothing.
//
// Where the guard's environment names the deployment's git origin with a CA bundle
// (workspace.GitOriginFrom over workspace.GitBaseURLVariable and workspace.GitOriginCAFileVariable,
// which every launch of a daemon with `git_base_url` is told), the command line carries one more
// pair, http.<base>/.sslCAInfo=<bundle> (workspace.GitOrigin.CAPair): git applies it to URLs under
// that base alone, so a read of any other host keeps the system's trust, and nothing of it is read
// from a configuration file or an inherited GIT_CONFIG entry. An origin those variables name
// malformed, or a bundle with no base, is an error, so the push is refused rather than read under
// a trust nobody configured. A role sets the environment of the git that runs this hook, so this
// is the deployment's defence and no boundary against the role (workspace.GitOrigin). With neither
// variable the command line is the one it was before the setting existed.
func (g *Guard) destinationTips(ctx context.Context, dir, url string) ([]string, error) {
	if url == "" {
		return nil, errors.New("the hook was handed no URL, so there is no destination to read")
	}
	base := g.base()
	origin, err := workspace.GitOriginFrom(func(name string) (string, bool) { return lookup(base, name) })
	if err != nil {
		return nil, fmt.Errorf("the git origin the destination is read under: %w", err)
	}
	args := heldReadCredential
	if pair, ok := origin.CAPair(); ok {
		args = slices.Concat(heldReadCredential, []string{"-c", pair[0] + "=" + pair[1]})
	}
	bounded, cancel := context.WithTimeout(ctx, ownBound(g.heldReadBound, &heldReadBound))
	defer cancel()
	var stderr strings.Builder
	status, out, err := g.run(bounded, child{
		argv:    gitArgv(slices.Concat(args, []string{"ls-remote", "--heads", "--tags", "--", againstDir(dir, url)})...),
		dir:     "/",
		inherit: heldReadInherits,
		env:     readsNoConfigFile,
		stderr:  &stderr,
	})
	if err != nil {
		return nil, fmt.Errorf("git ls-remote %s: %w", redact.URLCredentials(url), procgroup.Said(err, gitSaid(stderr.String())))
	}
	if status != 0 {
		return nil, fmt.Errorf("git ls-remote %s exited %d: %s", redact.URLCredentials(url), status, gitSaid(stderr.String()))
	}
	ids, _ := advertisedIDs(out)
	return ids, nil
}

// advertisedIDs takes distinct full object ids from ls-remote, in the order Git printed them.
// A line whose first field is no whole object id (commitid.Valid) holds nothing. byBranch marks
// whether at least one branch (a ref under refs/heads/) names each id, even if a tag also names it.
func advertisedIDs(out string) (ids []string, byBranch map[string]bool) {
	byBranch = map[string]bool{}
	for line := range strings.Lines(out) {
		sha, ref, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if !commitid.Valid(sha) {
			continue
		}
		branch, seen := byBranch[sha]
		if !seen {
			ids = append(ids, sha)
		}
		if !branch {
			byBranch[sha] = strings.HasPrefix(ref, "refs/heads/")
		}
	}
	return ids, byBranch
}

// commitTips reads ids with cat-file --batch-check in dir with env, which fetches nothing
// (Guard.batchCheck). It hands git each id as "<sha> <sha>". Git prints the object it resolves
// to, then the asked sha; a sha holds only where git resolved it to itself as a commit. A sha git
// resolves to itself as a tag, a blob or a tree is returned in objects: an annotated tag's own line
// names a tag object, and a peeled ^{} line, which names what a tag peels to, can name a blob or a
// tree. A sha dir lacks is answered "<sha> missing" and is returned as missing. A full-length id of
// the other hash can resolve to another id: git reads 64 digits in a SHA-1 repository as a ref
// name, and 40 digits in a SHA-256 repository as a ref name or an abbreviated id. Neither holds.
func (g *Guard) commitTips(ctx context.Context, dir string, ids, env []string) (not string, objects, missing []string, err error) {
	if len(ids) == 0 {
		return "", nil, nil, nil
	}
	shas := make([]string, len(ids))
	for i, sha := range ids {
		shas[i] = sha + " " + sha
	}
	types, err := g.batchCheck(ctx, dir, env, "%(objectname) %(objecttype) %(rest)", shas)
	if err != nil {
		return "", nil, nil, err
	}
	var exclusions strings.Builder
	// Git prints "<objectname> <objecttype> <rest>", or "<sha> missing".
	for line := range strings.Lines(types) {
		sha, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		switch kind, asked, _ := strings.Cut(rest, " "); {
		case kind == "commit" && asked == sha:
			exclusions.WriteByte('^')
			exclusions.WriteString(sha)
			exclusions.WriteByte('\n')
		case (kind == "tag" || kind == "blob" || kind == "tree") && asked == sha:
			objects = append(objects, sha)
		case kind == "missing" && commitid.Valid(sha):
			missing = append(missing, sha)
		}
	}
	return exclusions.String(), objects, missing, nil
}

// heldReadInherits filters transport for heldReadCredential's directory helper, even under caller
// GH_TOKEN or GITHUB_TOKEN variables. It applies TokenChildKeeps with DirectoryToken and an empty
// token without reading the directory token. See TokenChildKeeps for the transport policy.
// It excludes GIT_DIR and every GIT_CONFIG* name. All other variables are unchanged.
func heldReadInherits(base []string) func(name, value string) bool {
	transport := TokenChildKeeps(base, DirectoryToken, "")
	return func(name, val string) bool {
		if name == "GIT_DIR" || strings.HasPrefix(name, "GIT_CONFIG") {
			return false
		}
		switch name {
		case "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy",
			"ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE",
			"GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "GIT_SSL_NO_VERIFY", "SSLKEYLOGFILE":
			return transport(name, val)
		}
		return true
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
