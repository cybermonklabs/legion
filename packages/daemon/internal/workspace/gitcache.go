package workspace

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/stockgit"
)

// The variables a virtual-mode issue pod's workspace-init reads the git cache from (INFRA-4651):
// the repository's https address on the cache, and the file of the CA the cache's certificate
// chains to. internal/runtime/sandbox writes both for such a pod alone, and no repository cache's
// variable beside them.
const (
	GitCacheURLVariable    = "LEGION_GIT_CACHE_URL"
	GitCacheCAFileVariable = "LEGION_GIT_CACHE_CA_FILE"
)

// GitCache is the stock git cache an issue pod reads its repository from
// (ForIssuePodFromGitCache): URL, the repository's https address on it (GitCacheURLVariable), and
// CAFile, the absolute path of the CA bundle its certificate chains to.
type GitCache struct {
	URL    string
	CAFile string
}

// CheckGitCacheCA refuses ca unless it holds one PEM CA certificate and nothing else: the form of
// ca.crt of the git cache's git-cache-client ConfigMap, which the runtime copies to the pod and
// workspace-init reads.
func CheckGitCacheCA(ca []byte) error {
	block, rest := pem.Decode(ca)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("the git cache's CA is not one PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("the git cache's CA: %w", err)
	}
	if !cert.IsCA {
		return errors.New("the git cache's CA certificate is no CA")
	}
	return nil
}

// gitCacheFill is what fillFromGitCache added to a clone, and how long its fetch took.
type gitCacheFill struct {
	bytes int64
	took  time.Duration
}

// fillFromGitCache is the git cache's part of an issue pod's fill: the default branch, defaultRef,
// fetched whole from the cache into gitDir as origin's row of it, in step git-cache-fetch, so the
// delta from GitHub that follows sends only what the cache does not hold. The fill checks out every
// file of the branch, so the fetch takes every object, as the repository cache's stream does.
func fillFromGitCache(ctx context.Context, run Runner, source issuePodSource, steps Steps, gitDir, defaultRef string) (gitCacheFill, error) {
	steps.Begin("git-cache-fetch")
	before, err := objectsSize(gitDir)
	if err != nil {
		return gitCacheFill{}, err
	}
	started := source.clock.Now()
	bound := FetchRequest{Bound: source.bound}.bound()
	if err := fetchFromGitCache(ctx, run, source.gitCache, source.token, gitDir, bound, nil, "+refs/heads/"+defaultRef+":refs/remotes/origin/"+defaultRef); err != nil {
		return gitCacheFill{}, err
	}
	after, err := objectsSize(gitDir)
	if err != nil {
		return gitCacheFill{}, err
	}
	return gitCacheFill{bytes: after - before, took: source.clock.Now().Sub(started)}, nil
}

// fetchFromGitCache fetches refspecs from cache into gitDir with options, within timeout, sending
// the provisioning token as it stands now (token, which the daemon keeps fresh) as stockgit sends
// it, for the cache's URL alone, and following no redirect. No prompt and no askpass run, so a
// refusal fails the fetch at once. A fetch the cache refused, with 401 or 403, is a
// *cacheRefusal (gitRefusedTheToken).
func fetchFromGitCache(ctx context.Context, run Runner, cache GitCache, token func() (string, error), gitDir string, timeout time.Duration, options []string, refspecs ...string) error {
	read, err := token()
	if err != nil {
		return OutsideVolume(fmt.Errorf("read the provisioning token: %w", err))
	}
	remote := stockgit.Remote{URL: cache.URL, Token: read, CAFile: cache.CAFile}
	env, err := remote.Env(slices.Concat(isolatedGitConfig, []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="}))
	if err != nil {
		return err
	}
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir}, remote.FetchArgs(append([]string{"--no-tags", "--quiet"}, options...), refspecs...))
	result, err := runCommandTimeout(ctx, run, argv, env, filepath.Dir(gitDir), timeout)
	if _, err := checkedResult(argv, result, err); err != nil {
		if gitRefusedTheToken(result.Stderr) {
			return &cacheRefusal{err}
		}
		return err
	}
	return nil
}

// gitRefusedTheToken reads a fetch's stderr for the cache's refusal of the pod's token, as git
// 2.56.1 writes each of the two answers under GIT_TERMINAL_PROMPT=0 and an empty GIT_ASKPASS
// (TestTheRefusalOfEachAnswerTheCacheGives):
//   - 403, which the cache answers for a token GitHub knows and does not admit:
//     `fatal: unable to access '<url>': The requested URL returned error: 403`;
//   - 401, which it passes through from GitHub for a token GitHub does not know: git takes the
//     401 and its WWW-Authenticate as a request for a credential, and with no prompt and no
//     askpass to ask, it writes `fatal: could not read Username for '<url>': terminal prompts
//     disabled`, naming no status at all.
func gitRefusedTheToken(stderr string) bool {
	return strings.Contains(stderr, "The requested URL returned error: 401") ||
		strings.Contains(stderr, "The requested URL returned error: 403") ||
		strings.Contains(stderr, "terminal prompts disabled")
}
