package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases/buildersettings"
	"github.com/sjawhar/envoy/internal/codegraphbases/readprofiles"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/procgroup"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

const (
	codegraphBundleTimeout     = 5 * time.Minute
	codegraphBundleContentType = "application/x-git-bundle"
	codegraphBundleRef         = "refs/heads/codegraph-source"
)

var (
	codegraphSourceCommit = regexp.MustCompile(`^[a-f0-9]{40}$`)
	codegraphBundleCRC    = crc32.MakeTable(crc32.Castagnoli)
)

func (c codegraphConfig) validateSourceBundleBucket() error {
	return buildersettings.SourceBundleBucketRefusal(c.sourceBundleBucket, c.testOnly, c.production, c.test)
}

func (b *codegraphBackend) BundleBucket(request codegraphsched.JobRequest) string {
	if b.config.testOnly || !request.Source.Enabled || request.Source.Test != request.Test ||
		!slices.Contains(b.config.privateSources, request.Source.Repo) || !slices.Contains(b.config.sourceBundleFallback, request.Source.Repo) {
		return ""
	}
	switch request.Kind {
	case codegraphsched.KindFull, codegraphsched.KindUpdate:
		return b.config.sourceBundleBucket
	case codegraphsched.KindFetchProbe:
		if request.Test && b.config.matchesProbeWorker(request) {
			return b.config.sourceBundleBucket
		}
	}
	return ""
}

func (b *codegraphBackend) validateSourceBundle(request codegraphsched.JobRequest) error {
	if b.BundleBucket(request) == "" {
		return fmt.Errorf("%w: source bundle must match the opted-in repository and pinned attempt", codegraphsched.ErrJobRefused)
	}
	return b.validateSourceBundleAddress(request)
}

func (b *codegraphBackend) validateSourceBundleAddress(request codegraphsched.JobRequest) error {
	if request.Target == "" && request.Bundle != nil && request.Bundle.Object == "" {
		// The run's first fetch takes the default branch; the commit it gets names the object.
		if b.config.validateSourceBundleBucket() != nil || request.Bundle.Bucket != b.config.sourceBundleBucket ||
			!readprofiles.ValidSource(request.Source.Repo) || !codegraphsched.ValidBranch(request.Source.DefaultBranch) {
			return fmt.Errorf("%w: source bundle fetch must match the dedicated bucket, the repository and its default branch", codegraphsched.ErrJobRefused)
		}
		return nil
	}
	object := codegraphsched.SourceBundleObjectName(request)
	if request.Bundle == nil || b.config.validateSourceBundleBucket() != nil ||
		request.Bundle.Bucket != b.config.sourceBundleBucket ||
		object == "" || request.Bundle.Object != object ||
		!readprofiles.ValidSource(request.Source.Repo) || !codegraphSourceCommit.MatchString(request.Target) {
		return fmt.Errorf("%w: source bundle must match the dedicated bucket and pinned attempt", codegraphsched.ErrJobRefused)
	}
	return nil
}

func (b *codegraphBackend) PrepareBundle(ctx context.Context, request codegraphsched.JobRequest, record codegraphsched.TargetRecorder) (func(context.Context) error, error) {
	if err := b.validateSourceBundle(request); err != nil {
		return nil, err
	}
	if request.Test {
		if err := testguard.ValidateTargets(b.config.test, b.config.test, b.config.production); err != nil {
			return nil, fmt.Errorf("verify test scope before staging %s: %w", request.Name, err)
		}
		check, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
		err := testguard.VerifyMarkers(check, b.store.Client, b.config.test)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("verify test buckets before staging %s: %w", request.Name, err)
		}
	}
	owner, repo, err := codegraphRepository(request.Source.Repo)
	if err != nil {
		return nil, err
	}
	grant, err := b.airlockGrant(ctx, request.Source.Repo)
	if err != nil {
		return nil, err
	}
	if grant != nil {
		read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
		defer cancel()
		repository, err := b.airlock.github.Repository(brokertokens.WithGrant(read, *grant), grant.Placeholder, owner, repo)
		if err != nil {
			return nil, fmt.Errorf("read the repository ID of %s through the airlock proxy: %w", request.Source.Repo, redactCodegraphRead(grant, "", err))
		}
		if repository.ID != request.Source.RepositoryID {
			return nil, fmt.Errorf("%w: GitHub names repository ID %d, expected %d", codegraphsched.ErrJobRefused, repository.ID, request.Source.RepositoryID)
		}
		return func(ctx context.Context) error {
			grant, err := b.airlockGrant(ctx, request.Source.Repo)
			if err != nil {
				return err
			}
			return b.stageBundle(ctx, request, record, "", grant)
		}, nil
	}
	if b.github == nil {
		return nil, fmt.Errorf("%w: the scheduler holds no GitHub credential for %s", codegraphsched.ErrSourceUnreadable, request.Source.Repo)
	}
	mint, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	token, repositoryID, err := b.github.RepositoryContentsAccess(mint, owner, repo)
	if err != nil || token == "" {
		if mint.Err() != nil {
			return nil, mint.Err()
		}
		if errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrInstallationSuspended) || errors.Is(err, githubapp.ErrNoLiveToken) {
			return nil, fmt.Errorf("%w: %s: %w", codegraphsched.ErrSourceUnreadable, request.Source.Repo, err)
		}
		if err != nil {
			return nil, fmt.Errorf("could not mint a scoped GitHub App contents token for the source: %w", err)
		}
		return nil, errors.New("could not mint a scoped GitHub App contents token for the source")
	}
	if repositoryID != request.Source.RepositoryID {
		return nil, fmt.Errorf("%w: GitHub App access names repository ID %d, expected %d", codegraphsched.ErrJobRefused, repositoryID, request.Source.RepositoryID)
	}
	return func(ctx context.Context) error {
		return b.stageBundle(ctx, request, record, token, nil)
	}, nil
}

func (b *codegraphBackend) stageBundle(ctx context.Context, request codegraphsched.JobRequest, record codegraphsched.TargetRecorder, token string, airlock *brokertokens.Grant) error {
	stage, cancel := context.WithTimeout(ctx, codegraphBundleTimeout)
	defer cancel()
	var work string
	defer func() {
		if work != "" {
			_ = os.RemoveAll(work)
		}
	}()
	if request.Target == "" {
		// The run's first fetch: the default branch at depth one. Its commit is the run's target,
		// recorded before the bundle is written; later attempts fetch that commit (ruling 213).
		var err error
		if work, err = os.MkdirTemp("", "codegraph-source-"); err != nil {
			return fmt.Errorf("create source workspace: %w", err)
		}
		repository, commit, err := fetchCodegraphSource(stage, work, request.Source.Repo, "refs/heads/"+request.Source.DefaultBranch, token, airlock)
		if err != nil {
			return err
		}
		if record == nil {
			return fmt.Errorf("%w: no recorder for the run's target", codegraphsched.ErrJobRefused)
		}
		sealed, err := record(stage, commit)
		if err != nil {
			return err
		}
		if err := b.validateSourceBundleAddress(sealed); err != nil || sealed.Target != commit {
			return errors.Join(fmt.Errorf("%w: the recorded attempt does not name the fetched commit", codegraphsched.ErrJobRefused), err)
		}
		return b.ensureSourceBundle(stage, sealed, func(ctx context.Context) (string, error) {
			return bundleCodegraphSource(ctx, work, repository)
		})
	}
	return b.ensureSourceBundle(stage, request, func(ctx context.Context) (string, error) {
		var err error
		work, err = os.MkdirTemp("", "codegraph-source-")
		if err != nil {
			return "", fmt.Errorf("create source workspace: %w", err)
		}
		return writeCodegraphBundle(ctx, work, request.Source.Repo, request.Target, token, airlock)
	})
}

func writeCodegraphSourceBundle(ctx context.Context, work, repo, commit, token string) (string, error) {
	return writeCodegraphBundle(ctx, work, repo, commit, token, nil)
}

// writeCodegraphBundle fetches commit of repo at depth one into work and bundles it: with token,
// or, given a grant, through the airlock proxy with the grant's placeholder in token's place. The
// proxy's authority goes into a file in work, and the fetch names the repository with its .git
// suffix, the path the proxy's allow list holds.
func writeCodegraphBundle(ctx context.Context, work, repo, commit, token string, airlock *brokertokens.Grant) (string, error) {
	if !codegraphSourceCommit.MatchString(commit) {
		return "", errors.New("source bundle requires an absolute workspace, normalized GitHub repository, full commit and scoped token")
	}
	repository, _, err := fetchCodegraphSource(ctx, work, repo, commit, token, airlock)
	if err != nil {
		return "", err
	}
	return bundleCodegraphSource(ctx, work, repository)
}

// fetchCodegraphSource fetches ref of repo at depth one into a bare repository in work and returns
// the repository with the one commit it got. ref is a full commit, or refs/heads/<branch> for a
// run's first fetch, whose commit becomes the run's target.
func fetchCodegraphSource(ctx context.Context, work, repo, ref, token string, airlock *brokertokens.Grant) (string, string, error) {
	if airlock != nil {
		token = airlock.Placeholder
	}
	branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
	if !filepath.IsAbs(work) || !readprofiles.ValidSource(repo) || token == "" ||
		!(codegraphSourceCommit.MatchString(ref) || isBranch && codegraphsched.ValidBranch(branch)) {
		return "", "", errors.New("source bundle requires an absolute workspace, normalized GitHub repository, full commit or branch and scoped token")
	}
	command, env := codegraphGit(ctx), codegraphGitEnv(work)
	repository := filepath.Join(work, "repository")
	if _, err := command(work, env, "init", "--quiet", "--bare", "--template=", "--object-format=sha1", repository); err != nil {
		return "", "", err
	}
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	fetchEnv := append(slices.Clone(env), "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_1=http.https://github.com/.extraHeader", "GIT_CONFIG_VALUE_1=Authorization: Basic "+auth)
	remote := "https://" + repo
	if airlock != nil {
		authority := filepath.Join(work, "airlock-ca.pem")
		if err := os.WriteFile(authority, airlock.CAPEM(), 0o600); err != nil {
			return "", "", errors.New("source bundle could not write the airlock proxy's authority into its workspace")
		}
		fetchEnv = append(fetchEnv, "HTTPS_PROXY="+airlock.ProxyURL(), "GIT_SSL_CAINFO="+authority, "GIT_HTTP_PROXY_AUTHMETHOD=basic")
		remote += ".git"
	}
	if _, err := command(repository, fetchEnv, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--no-auto-maintenance", "--depth=1", "--", remote, ref+":"+codegraphBundleRef); err != nil {
		return "", "", err
	}
	commits, err := command(repository, env, "rev-list", "--max-count=2", codegraphBundleRef)
	if err != nil {
		return "", "", err
	}
	if isBranch && !codegraphSourceCommit.MatchString(commits) {
		return "", "", errors.New("source bundle fetch of the default branch did not yield exactly one commit at depth one")
	}
	if !isBranch && commits != ref {
		return "", "", errors.New("source bundle fetch did not yield exactly the pinned commit at depth one")
	}
	return repository, commits, nil
}

func bundleCodegraphSource(ctx context.Context, work, repository string) (string, error) {
	path := filepath.Join(work, "source.bundle")
	if _, err := codegraphGit(ctx)(repository, codegraphGitEnv(work), "bundle", "create", path, codegraphBundleRef); err != nil {
		return "", err
	}
	return path, nil
}

func codegraphGit(ctx context.Context) func(dir string, env []string, args ...string) (string, error) {
	return func(dir string, env []string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		procgroup.Prepare(cmd)
		cmd.WaitDelay = time.Second
		cmd.Env, cmd.Dir = env, dir
		var stderr codegraphGitStderr
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			if class := codegraphGitRefusal(stderr.Bytes()); class != "" {
				return "", fmt.Errorf("source bundle git %s: %w: %s", args[0], err, class)
			}
			return "", fmt.Errorf("source bundle git %s: %w", args[0], err)
		}
		return strings.TrimSpace(string(out)), nil
	}
}

func codegraphGitEnv(work string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + work, "XDG_CONFIG_HOME=" + work, "LC_ALL=C",
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.followRedirects", "GIT_CONFIG_VALUE_0=false",
	}
}

const codegraphGitStderrLimit = 64 << 10

type codegraphGitStderr struct{ bytes.Buffer }

func (s *codegraphGitStderr) Write(p []byte) (int, error) {
	if room := codegraphGitStderrLimit - s.Len(); room > 0 {
		s.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

var codegraphGitRefusals = []struct {
	pattern *regexp.Regexp
	class   string
}{
	{regexp.MustCompile(`CONNECT tunnel failed, response ([0-9]{3})|Received HTTP code ([0-9]{3}) from proxy after CONNECT`), "the proxy refused the tunnel with HTTP"},
	{regexp.MustCompile(`The requested URL returned error: ([0-9]{3})`), "the fetch was answered with HTTP"},
	{regexp.MustCompile(`Could(?: not|n't) connect to server|Connection refused`), "could not connect"},
	{regexp.MustCompile(`Could(?: not|n't) resolve (?:host|proxy)`), "could not resolve the host"},
	{regexp.MustCompile(`Timeout was reached|Operation timed out|Connection timed out`), "timed out"},
}

func codegraphGitRefusal(stderr []byte) string {
	for _, refusal := range codegraphGitRefusals {
		match := refusal.pattern.FindSubmatch(stderr)
		if match == nil {
			continue
		}
		for _, status := range match[1:] {
			if len(status) > 0 {
				return refusal.class + " " + string(status)
			}
		}
		return refusal.class
	}
	return ""
}

func (b *codegraphBackend) ensureSourceBundle(ctx context.Context, request codegraphsched.JobRequest, prepare func(context.Context) (string, error)) error {
	bundle := *request.Bundle
	attrs, err := b.findSourceBundle(ctx, bundle)
	if err != nil {
		return fmt.Errorf("locate staged source bundle: %w", err)
	}
	if attrs != nil {
		return verifyStagedSourceBundle(attrs, request)
	}
	path, err := prepare(ctx)
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := crc32.New(codegraphBundleCRC)
	size, err := io.Copy(hash, file)
	if err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	crc := hash.Sum32()
	attrs, writeErr := b.createSourceBundle(ctx, request, file, size, crc)
	if writeErr != nil {
		attrs, err = b.findSourceBundle(ctx, bundle)
		if err != nil {
			return fmt.Errorf("confirm created source bundle: %w", errors.Join(codegraphsched.ErrSourceBundleWriteUnconfirmed, writeErr, err))
		}
		if attrs == nil {
			if !sourceBundleCreateRejected(writeErr) {
				writeErr = errors.Join(codegraphsched.ErrSourceBundleWriteUnconfirmed, writeErr)
			}
			return fmt.Errorf("create source bundle: %w", writeErr)
		}
	}
	if err := verifyStagedSourceBundle(attrs, request); err != nil {
		return err
	}
	if attrs.Size != size || attrs.CRC32C != crc {
		return errors.New("staged source bundle size or checksum differs from the uploaded bundle")
	}
	return nil
}

func sourceBundleCreateRejected(err error) bool {
	var response *googleapi.Error
	if !errors.As(err, &response) {
		return false
	}
	switch response.Code {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	default:
		return false
	}
}

func (b *codegraphBackend) createSourceBundle(ctx context.Context, request codegraphsched.JobRequest, body io.Reader, size int64, crc uint32) (*storage.ObjectAttrs, error) {
	bundle := request.Bundle
	object := b.store.Client.Bucket(bundle.Bucket).Object(bundle.Object).If(storage.Conditions{DoesNotExist: true})
	write, cancel := context.WithCancel(ctx)
	defer cancel()
	writer := object.NewWriter(write)
	writer.ChunkSize = 0
	writer.ContentType = codegraphBundleContentType
	writer.Metadata = map[string]string{
		"repo": request.Source.Repo, "commit": request.Target,
		"repository-id": strconv.FormatInt(request.Source.RepositoryID, 10),
		"size":          strconv.FormatInt(size, 10), "crc32c": strconv.FormatUint(uint64(crc), 10),
	}
	writer.CRC32C, writer.SendCRC32C = crc, true
	if _, err := io.Copy(writer, body); err != nil {
		cancel()
		return nil, errors.Join(err, writer.Close())
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return writer.Attrs(), nil
}

func verifyStagedSourceBundle(attrs *storage.ObjectAttrs, request codegraphsched.JobRequest) error {
	if attrs == nil || attrs.Bucket != request.Bundle.Bucket || attrs.Name != request.Bundle.Object ||
		attrs.Generation <= 0 || attrs.Size <= 0 || attrs.ContentType != codegraphBundleContentType ||
		attrs.Metadata["repo"] != request.Source.Repo || attrs.Metadata["commit"] != request.Target ||
		attrs.Metadata["repository-id"] != strconv.FormatInt(request.Source.RepositoryID, 10) {
		return errors.New("staged source bundle does not match the pinned repository and commit")
	}
	if attrs.Metadata["size"] != strconv.FormatInt(attrs.Size, 10) ||
		attrs.Metadata["crc32c"] != strconv.FormatUint(uint64(attrs.CRC32C), 10) {
		return errors.New("staged source bundle size or checksum differs from its upload metadata")
	}
	return nil
}

func (b *codegraphBackend) InspectBundle(ctx context.Context, request codegraphsched.JobRequest) (codegraphsched.BundleEvidence, error) {
	if err := b.validateSourceBundleAddress(request); err != nil {
		return codegraphsched.BundleEvidence{}, err
	}
	attrs, err := b.findSourceBundle(ctx, *request.Bundle)
	if err != nil || attrs == nil {
		return codegraphsched.BundleEvidence{}, err
	}
	if err := verifyStagedSourceBundle(attrs, request); err != nil {
		if attrs.Bucket == request.Bundle.Bucket && attrs.Name == request.Bundle.Object && attrs.Generation > 0 {
			return codegraphsched.BundleEvidence{}, fmt.Errorf("%w: %w", codegraphsched.ErrSourceBundleInvalid, err)
		}
		return codegraphsched.BundleEvidence{}, err
	}
	return codegraphsched.BundleEvidence{Generation: attrs.Generation, Size: attrs.Size, CRC32C: attrs.CRC32C}, nil
}

func (b *codegraphBackend) findSourceBundle(ctx context.Context, bundle codegraphsched.SourceBundle) (*storage.ObjectAttrs, error) {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	objects := b.store.Client.Bucket(bundle.Bucket).Objects(read, &storage.Query{Prefix: bundle.Object})
	for {
		attrs, err := objects.Next()
		if errors.Is(err, iterator.Done) {
			return nil, nil
		}
		if err != nil || attrs.Name == bundle.Object {
			return attrs, err
		}
	}
}

func (b *codegraphBackend) ListBundles(ctx context.Context) ([]codegraphsched.BundleObject, error) {
	if err := b.config.validateSourceBundleBucket(); err != nil {
		return nil, err
	}
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	bucket := b.config.sourceBundleBucket
	items := b.store.Client.Bucket(bucket).Objects(read, &storage.Query{Prefix: codegraphsched.SourceBundlePrefix})
	var objects []codegraphsched.BundleObject
	for {
		attrs, err := items.Next()
		if errors.Is(err, iterator.Done) {
			return objects, nil
		}
		if err != nil {
			return nil, err
		}
		objects = append(objects, codegraphsched.BundleObject{
			SourceBundle: codegraphsched.SourceBundle{Bucket: bucket, Object: attrs.Name},
			Generation:   attrs.Generation, Created: attrs.Created,
		})
	}
}

func (b *codegraphBackend) DeleteBundle(ctx context.Context, bundle codegraphsched.SourceBundle, generation int64) error {
	if bundle.Bucket != b.config.sourceBundleBucket || !codegraphsched.ValidSourceBundleObject(bundle.Object) || generation <= 0 {
		return errors.New("source bundle cleanup requires a repository-bound key and a verified generation")
	}
	if err := b.config.validateSourceBundleBucket(); err != nil {
		return err
	}
	remove, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	err := b.store.Client.Bucket(bundle.Bucket).Object(bundle.Object).If(storage.Conditions{GenerationMatch: generation}).Delete(remove)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil
	}
	return err
}
