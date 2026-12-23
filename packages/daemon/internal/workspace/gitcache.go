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

type gitCacheFill struct {
	bytes int64
	took  time.Duration
}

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

func gitRefusedTheToken(stderr string) bool {
	return strings.Contains(stderr, "The requested URL returned error: 401") ||
		strings.Contains(stderr, "The requested URL returned error: 403") ||
		strings.Contains(stderr, "terminal prompts disabled")
}
