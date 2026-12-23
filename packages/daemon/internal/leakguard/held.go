package leakguard

import (
	"context"
	"errors"
	"fmt"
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

func (g *Guard) advertised(ctx context.Context, dir, url string) (tips []string, not string, objects []string, err error) {
	tips, err = g.destinationTips(ctx, dir, url)
	if err != nil {
		return nil, "", nil, err
	}
	not, objects, _, err = g.commitTips(ctx, dir, tips, fetchesNothing)
	return tips, not, objects, err
}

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
