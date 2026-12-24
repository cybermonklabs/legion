package leakguard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var heldReadBound = 2 * time.Minute

func init() {
	programbound.Register(&heldReadBound)
}

func ownBound(own time.Duration, registered *time.Duration) time.Duration {
	if own != 0 {
		return own
	}
	return programbound.Of(registered)
}

var fetchesNothing = []string{"GIT_NO_LAZY_FETCH=1"}

var readsNoConfigFile = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}

func (g *Guard) advertised(ctx context.Context, req PushRequest) (tips []string, fetchable map[string]bool, err error) {
	out, err := g.destinationGit(ctx, req.URL, nil, "ls-remote",
		"ls-remote", "--symref", "--", againstDir(req.Dir, req.URL), "HEAD", "refs/heads/*", "refs/tags/*")
	if err != nil {
		return nil, nil, err
	}
	tips, _ = advertisedIDs(out)
	selected := make(map[string]bool, len(req.Updates)+1)
	for _, update := range req.Updates {
		if !update.deletion() {
			selected[update.RemoteRef] = true
		}
	}
	for line := range strings.Lines(out) {
		first, ref, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if branch, ok := strings.CutPrefix(first, "ref: refs/heads/"); ok && ref == "HEAD" {
			selected["refs/heads/"+branch] = true
			break
		}
	}
	fetchable = make(map[string]bool, len(selected))
	for line := range strings.Lines(out) {
		id, ref, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if selected[ref] && strings.HasPrefix(ref, "refs/heads/") && commitid.Valid(id) {
			fetchable[id] = true
		}
	}
	return tips, fetchable, nil
}

func (g *Guard) destinationGit(ctx context.Context, url string, stdin io.Reader, operation string, command ...string) (string, error) {
	if url == "" {
		return "", errors.New("the hook was handed no URL, so there is no destination to read")
	}
	base := g.base()
	origin, err := workspace.GitOriginFrom(func(name string) (string, bool) { return lookup(base, name) })
	if err != nil {
		return "", fmt.Errorf("the git origin the destination is read under: %w", err)
	}
	args := heldReadCredential
	if pair, ok := origin.CAPair(); ok {
		args = slices.Concat(heldReadCredential, []string{"-c", pair[0] + "=" + pair[1]})
	}
	bounded, cancel := context.WithTimeout(ctx, ownBound(g.heldReadBound, &heldReadBound))
	defer cancel()
	var stderr strings.Builder
	status, out, err := g.run(bounded, child{
		argv:    gitArgv(slices.Concat(args, command)...),
		dir:     "/",
		inherit: heldReadInherits,
		env:     readsNoConfigFile,
		stderr:  &stderr,
		stdin:   stdin,
	})
	if err != nil {
		return "", fmt.Errorf("git %s %s: %w", operation, redact.URLCredentials(url), procgroup.Said(err, gitSaid(stderr.String())))
	}
	if status != 0 {
		return "", fmt.Errorf("git %s %s exited %d: %s", operation, redact.URLCredentials(url), status, gitSaid(stderr.String()))
	}
	return out, nil
}

// Fetch the advertised object IDs, not the current values of the ref names. The
// destination may have moved those refs since it advertised them. A clone's own
// remote-tracking refs cannot prove that any commit has been published there.
func (g *Guard) fetchDestinationHistory(ctx context.Context, req PushRequest, scratch string, ids []string) error {
	url := againstDir(req.Dir, req.URL)
	_, err := g.destinationGit(ctx, req.URL, strings.NewReader(strings.Join(ids, "\n")+"\n"), "fetch",
		"--git-dir="+scratch, "-c", "remote.held.url="+url, "-c", "remote.held.promisor=true",
		"fetch", "--stdin", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--filter=tree:0", "--quiet", "held")
	return err
}

func (g *Guard) missingDestinationHistory(ctx context.Context, req PushRequest, missing []string) (scratch, not string, err error) {
	format, err := g.git(ctx, req.Dir, "rev-parse", "--show-object-format")
	if err != nil {
		return "", "", err
	}
	scratch, err = g.historyScratch(ctx, strings.TrimSpace(format), "legion-leak-destination-")
	if err != nil {
		return scratch, "", err
	}
	if err = g.fetchDestinationHistory(ctx, req, scratch, missing); err != nil {
		return scratch, "", err
	}
	not, _, absent, err := g.commitTips(ctx, req.Dir, missing, g.historyObjects(scratch))
	if err == nil && len(absent) != 0 {
		err = fmt.Errorf("fetched history is still missing %d advertised branch tips", len(absent))
	}
	return scratch, not, err
}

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

// Missing object lookups re-scan the pack directory. In a many-pack clone,
// inventorying objects up front avoids paying that cost for every absent tip.
const inventoryPackThreshold = 8192

// A small relist is cheaper than a second inventory even in a many-pack clone.
const inventoryRelistThreshold = 128

// Direct verification of all advertised IDs took at most 9.1s in the measured
// loose-heavy store, where an inventory took 41–45s even at 8,192 packs.
const directTipsBeforeInventory = 12 * time.Second

type tipVerification struct {
	not     string
	objects []string
	missing []string
	err     error
}

// Give exact direct lookups a short head start in many-pack clones. If the
// attempt expires, discard its results and inventory both sets together.
func (g *Guard) readLocalTips(ctx context.Context, dir string, tips, fork []string, inventory bool) (destination, parent tipVerification, err error) {
	read := func(ctx context.Context, unseen map[string]struct{}) {
		destination = g.verifyLocalTips(ctx, dir, tips, unseen)
		if destination.err == nil {
			parent = g.verifyLocalTips(ctx, dir, fork, unseen)
		}
	}
	if !inventory {
		read(ctx, nil)
		return destination, parent, nil
	}
	bound := g.directTipReadBound
	if bound == 0 {
		bound = directTipsBeforeInventory
	}
	attempt, cancel := context.WithTimeout(ctx, bound)
	read(attempt, nil)
	expired := attempt.Err() == context.DeadlineExceeded
	cancel()
	if !expired || ctx.Err() != nil || (destination.err == nil && parent.err == nil) {
		return destination, parent, nil
	}
	unseen, err := g.missingFromInventory(ctx, dir, tips, fork)
	if err != nil {
		return tipVerification{}, tipVerification{}, err
	}
	parent = tipVerification{}
	read(ctx, unseen)
	return destination, parent, nil
}

func (g *Guard) preferTipInventory(ctx context.Context, dir string) (bool, error) {
	out, err := g.gitFed(ctx, child{dir: dir, env: fetchesNothing}, nil,
		"rev-parse", "--path-format=absolute", "--git-path", "objects")
	if ctx.Err() != nil {
		if err != nil {
			return false, err
		}
		return false, ctx.Err()
	}
	path := strings.TrimSuffix(out, "\n")
	if err != nil || !filepath.IsAbs(path) {
		return false, nil
	}
	// count-objects -v also probes every loose object against the packs.
	// Read only the pack directory, and stop once the threshold is met.
	root, err := os.OpenRoot(filepath.Join(path, "pack"))
	if err != nil {
		return false, nil
	}
	defer root.Close()
	packs, err := root.Open(".")
	if err != nil {
		return false, nil
	}
	defer packs.Close()
	limit := g.tipInventoryPacks
	if limit == 0 {
		limit = inventoryPackThreshold
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		entries, err := packs.ReadDir(256)
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasPrefix(entry.Name(), "pack-") && strings.HasSuffix(entry.Name(), ".idx") {
				limit--
				if limit == 0 {
					return true, nil
				}
			}
		}
		if err != nil {
			return false, nil
		}
	}
}

func (g *Guard) missingFromInventory(ctx context.Context, dir string, groups ...[]string) (map[string]struct{}, error) {
	size := 0
	for _, ids := range groups {
		size += len(ids)
	}
	if size == 0 {
		return nil, nil
	}
	unseen := make(map[string]struct{}, size)
	for _, ids := range groups {
		for _, id := range ids {
			unseen[id] = struct{}{}
		}
	}
	_, err := g.gitFed(ctx, child{dir: dir, env: fetchesNothing}, func(out io.Reader) error {
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			delete(unseen, lines.Text())
		}
		return lines.Err()
	}, "cat-file", "--batch-all-objects", "--unordered", "--batch-check=%(objectname)")
	return unseen, err
}

// The inventory can rule out a candidate but cannot establish an exclusion:
// commitTips still verifies each candidate's actual type.
func (g *Guard) verifyLocalTips(ctx context.Context, dir string, ids []string, unseen map[string]struct{}) tipVerification {
	if len(unseen) == 0 {
		not, objects, missing, err := g.commitTips(ctx, dir, ids, fetchesNothing)
		return tipVerification{not, objects, missing, err}
	}
	var present, absent []string
	for _, id := range ids {
		if _, ok := unseen[id]; ok {
			absent = append(absent, id)
		} else {
			present = append(present, id)
		}
	}
	not, objects, missing, err := g.commitTips(ctx, dir, present, fetchesNothing)
	return tipVerification{not, objects, append(absent, missing...), err}
}

func (g *Guard) commitTips(ctx context.Context, dir string, ids, env []string) (not string, objects, missing []string, err error) {
	if len(ids) == 0 {
		return "", nil, nil, nil
	}
	var shas strings.Builder
	for _, sha := range ids {
		shas.WriteString(sha)
		shas.WriteByte(' ')
		shas.WriteString(sha)
		shas.WriteByte('\n')
	}
	types, err := g.gitFed(ctx, child{dir: dir, env: env, stdin: strings.NewReader(shas.String())}, nil, "cat-file", "--batch-check=%(objectname) %(objecttype) %(rest)")
	if err != nil {
		return "", nil, nil, err
	}
	var exclusions strings.Builder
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

func heldReadInherits(base []string) func(name, value string) bool {
	transport := TokenChildKeeps(base, DirectoryToken, "")
	return func(name, val string) bool {
		if name == "GIT_DIR" || strings.HasPrefix(name, "GIT_CONFIG") {
			return false
		}
		switch name {
		case "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_NAMESPACE", "GIT_OBJECT_DIRECTORY", "GIT_SHALLOW_FILE", "GIT_WORK_TREE",
			"GIT_QUARANTINE_PATH":
			return false
		case "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy",
			"ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE",
			"GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "GIT_SSL_NO_VERIFY", "SSLKEYLOGFILE":
			return transport(name, val)
		}
		return true
	}
}

var heldReadCredential = func() []string {
	pairs := workspace.GitHubCredentialPairs()
	args := make([]string, 0, 2*len(pairs))
	for _, pair := range pairs {
		args = append(args, "-c", pair[0]+"="+pair[1])
	}
	return args
}()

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
