package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/google"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/klauspost/compress/zstd"
	"github.com/sjawhar/envoy/internal/procgroup"
)

const (
	leanWorkSetting     = "EVENT_JOBS_LEAN_WORK"
	leanRegistrySetting = "EVENT_JOBS_LEAN_ENVIRONMENTS"
	leanBuildTimeout    = time.Hour
)

type leanPackagePin struct {
	Dir    string `json:"dir"`
	URL    string `json:"url"`
	Commit string `json:"commit"`
}

type leanPackageSources struct {
	Layer    *string          `json:"layer"`
	Packages []leanPackagePin `json:"packages"`
}

type leanRegistryEntry struct {
	Repository    string             `json:"repository"`
	Toolchain     string             `json:"toolchain"`
	LakefileBlobs []string           `json:"lakefile_blobs"`
	ManifestBlob  string             `json:"manifest_blob"`
	FetchBlob     *string            `json:"fetch_script_blob"`
	Sources       leanPackageSources `json:"package_sources"`
	Image         string             `json:"image"`
	Layer         string             `json:"layer"`
	StartCommit   string             `json:"start_commit"`
	Libraries     []string           `json:"libraries"`
}

type resolvedLeanEnv struct {
	key       leanEnvKey
	entry     *leanRegistryEntry
	toolchain leanToolchain
	reason    string
}

type leanTree struct {
	dir, commit string
	key         leanEnvKey
	options     map[string]leanModuleOptions
	kept        *keptLeanTree
}

type leanEnv struct {
	work, readerSource string
	keptTrees          string
	entries            []leanRegistryEntry
	git                gitFactsJob
	trees              int
	readerSlots        chan struct{}
	readerTimeout      time.Duration
	toolchainFor       func(string) (leanToolchain, bool)
	openLayer          func(context.Context, string, string) (io.ReadCloser, string, error)
	diagnostics        *json.Encoder

	treeMu      sync.Mutex
	treeRepo    string
	treeGroup   int
	activeTrees map[int]*leanTree

	keyMu sync.Mutex
	keys  map[string]leanEnvKey
}

func newLeanEnvFromSettings() (*leanEnv, error) {
	readers, err := leanPositiveSetting("EVENT_JOBS_LEAN_READERS")
	if err != nil {
		return nil, err
	}
	trees, err := leanPositiveSetting("EVENT_JOBS_LEAN_TREES")
	if err != nil {
		return nil, err
	}
	var entries []leanRegistryEntry
	if registry := os.Getenv(leanRegistrySetting); registry != "" {
		data, err := os.ReadFile(registry)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", leanRegistrySetting, err)
		}
		if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
			return nil, fmt.Errorf("%s must contain a JSON array of environments", leanRegistrySetting)
		}
	}
	work, err := filepath.Abs(envOr(leanWorkSetting, os.TempDir()))
	if err != nil {
		return nil, err
	}
	work, err = os.MkdirTemp(work, "merge-proofs-")
	if err != nil {
		return nil, err
	}
	readerSource := filepath.Join(work, "Reader.lean")
	if err := os.WriteFile(readerSource, leanReaderSource, 0o600); err != nil {
		return nil, errors.Join(err, os.RemoveAll(work))
	}
	return &leanEnv{
		work: work, readerSource: readerSource, entries: entries,
		git:   gitFactsJob{git: "git", gitEnv: append(gitEnvironment(work, ""), "GIT_NO_REPLACE_OBJECTS=1")},
		trees: trees, readerSlots: make(chan struct{}, readers), readerTimeout: 20 * time.Minute,
		toolchainFor: leanToolchainFor, openLayer: openLeanLayer,
		activeTrees: map[int]*leanTree{},
	}, nil
}

func newWriterLeanEnvFromSettings(workDir string) (*leanEnv, error) {
	reader, err := newLeanEnvFromSettings()
	if err != nil {
		return nil, err
	}
	reader.keptTrees = filepath.Join(workDir, "merge-proofs-trees")
	return reader, nil
}

func leanPositiveSetting(name string) (int, error) {
	if value := os.Getenv(name); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("%s must be a positive integer", name)
		}
		return n, nil
	}
	return 1, nil
}

func (e *leanEnv) close() error { return os.RemoveAll(e.work) }

func (e *leanEnv) resolve(ctx context.Context, read *repoRead, commit string) resolvedLeanEnv {
	key, err := e.commitEnvironmentKey(ctx, read.dir, commit)
	if err != nil {
		slog.WarnContext(ctx, "merge proofs: cannot read the environment key", "commit", commit, "error", err)
		return resolvedLeanEnv{reason: leanEnvironmentUnavailable}
	}
	toolchain, supported := e.toolchainFor(key.Toolchain)
	if !supported {
		return resolvedLeanEnv{reason: leanToolchainUnsupported}
	}
	var found *leanRegistryEntry
	for i := range e.entries {
		entry := &e.entries[i]
		if entry.Repository != read.repo.name || !entry.matches(key) {
			continue
		}
		startKey, err := e.commitEnvironmentKey(ctx, read.dir, entry.StartCommit)
		if err != nil || !startKey.equal(key) {
			continue
		}
		if found != nil {
			slog.WarnContext(ctx, "merge proofs: ambiguous environment for commit", "repository", read.repo.name, "commit", commit)
			return resolvedLeanEnv{reason: leanEnvironmentUnavailable}
		}
		found = entry
	}
	if found == nil {
		return resolvedLeanEnv{reason: leanEnvironmentUnavailable}
	}
	key.PackageSources = found.packageIdentity()
	return resolvedLeanEnv{key: key, entry: found, toolchain: toolchain}
}

func (entry leanRegistryEntry) matches(k leanEnvKey) bool {
	fetch := ""
	if entry.FetchBlob != nil {
		fetch = *entry.FetchBlob
	}
	return k.Toolchain == entry.Toolchain && slices.Equal(k.Lakefiles, entry.LakefileBlobs) &&
		k.Manifest == entry.ManifestBlob && k.FetchScriptBlob == fetch
}

func (entry leanRegistryEntry) packageIdentity() string {
	sources := entry.Sources
	sources.Packages = slices.Clone(sources.Packages)
	slices.SortFunc(sources.Packages, func(a, b leanPackagePin) int { return strings.Compare(a.Dir, b.Dir) })
	pin, _ := json.Marshal(struct {
		Sources leanPackageSources
		Image   string
	}{sources, entry.Image})
	return string(pin)
}

// commitEnvironmentKey reads a commit's environment key once per environment.
// A commit object ID names its tree and first-parent history, so the key of a
// commit never changes; resolve asks again for every registry start commit.
func (e *leanEnv) commitEnvironmentKey(ctx context.Context, dir, commit string) (leanEnvKey, error) {
	id := dir + "\x00" + commit
	e.keyMu.Lock()
	key, ok := e.keys[id]
	e.keyMu.Unlock()
	if ok {
		key.Lakefiles = slices.Clone(key.Lakefiles)
		return key, nil
	}
	key, err := e.readCommitEnvironmentKey(ctx, dir, commit)
	if err != nil {
		return leanEnvKey{}, err
	}
	e.keyMu.Lock()
	if e.keys == nil {
		e.keys = map[string]leanEnvKey{}
	}
	e.keys[id] = key
	e.keyMu.Unlock()
	key.Lakefiles = slices.Clone(key.Lakefiles)
	return key, nil
}

func (e *leanEnv) readCommitEnvironmentKey(ctx context.Context, dir, commit string) (leanEnvKey, error) {
	var key leanEnvKey
	if !proofObjectID(commit) {
		return key, fmt.Errorf("invalid commit object ID %q", commit)
	}
	out, err := e.git.gitOutput(ctx, dir, "ls-tree", "-z", "--full-tree", commit, "--",
		"lean-toolchain", "lakefile.lean", "lakefile.toml", "lake-manifest.json", "vendor/fetch-packages.sh")
	if err != nil {
		return key, err
	}
	objects := map[string]string{}
	for record := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if record == "" {
			continue
		}
		meta, file, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || fields[1] != "blob" || !strings.HasPrefix(fields[0], "100") || !proofObjectID(fields[2]) {
			return key, fmt.Errorf("environment file %q is not a regular Git blob", file)
		}
		objects[file] = fields[2]
	}
	if object := objects["lean-toolchain"]; object != "" {
		pin, err := e.git.gitOutput(ctx, dir, "cat-file", "blob", object)
		if err != nil {
			return key, err
		}
		key.Toolchain = strings.TrimSpace(string(pin))
	}
	for _, file := range [...]string{"lakefile.lean", "lakefile.toml"} {
		if id := objects[file]; id != "" {
			key.Lakefiles = append(key.Lakefiles, id)
		}
	}
	key.Manifest = objects["lake-manifest.json"]
	key.FetchScriptBlob = objects["vendor/fetch-packages.sh"]
	root, err := e.git.gitOutput(ctx, dir, "rev-list", "--first-parent", "--max-parents=0", commit)
	if err != nil {
		return key, err
	}
	key.HistoryRoot = strings.TrimSpace(string(root))
	if !proofObjectID(key.HistoryRoot) {
		return key, fmt.Errorf("cannot identify the first-parent root of %s", commit)
	}
	return key, nil
}

func (e *leanEnv) treeAt(ctx context.Context, read *repoRead, c commitRead, resolved resolvedLeanEnv) (*leanTree, error) {
	group, slot := c.Tree/e.trees, c.Tree%e.trees
	repo := read.dir + "\x00" + read.repo.name
	if e.treeRepo != repo || e.treeGroup != group {
		for i, tree := range e.activeTrees {
			if tree.kept == nil {
				if err := os.RemoveAll(tree.dir); err != nil {
					return nil, err
				}
			}
			delete(e.activeTrees, i)
		}
		e.treeRepo, e.treeGroup = repo, group
	}
	if tree := e.activeTrees[slot]; tree != nil && tree.kept == nil {
		if tree.key.equal(resolved.key) {
			if err := e.checkoutTreeForRead(ctx, tree, c.Commit, resolved.entry.Sources.Packages); err == nil {
				return tree, nil
			} else {
				delete(e.activeTrees, slot)
				return nil, errors.Join(err, os.RemoveAll(tree.dir))
			}
		}
		if err := os.RemoveAll(tree.dir); err != nil {
			return nil, err
		}
		delete(e.activeTrees, slot)
	}
	entry := resolved.entry
	commitHash, err := e.leanCommand(ctx, e.work, resolved.toolchain, "lean", nil, "--githash")
	if err != nil {
		return nil, err
	}
	got := strings.TrimSpace(string(commitHash))
	versionHash := resolved.toolchain.Pin[strings.LastIndex(resolved.toolchain.Pin, "-")+1:]
	if !proofObjectID(got) || !strings.HasPrefix(got, versionHash) {
		return nil, fmt.Errorf("installed Lean githash %q does not match %s", got, resolved.toolchain.Pin)
	}
	if err := entry.validatePackages(); err != nil {
		return nil, err
	}
	if len(entry.Libraries) == 0 {
		return nil, errors.New("environment registry lists no root libraries")
	}
	kept := e.keptTree(read, resolved, slot)
	tree, err := kept.load(ctx, e, resolved.key)
	if err != nil {
		return nil, err
	}
	if tree != nil {
		if err := e.checkoutTreeForRead(ctx, tree, c.Commit, entry.Sources.Packages); err != nil {
			return nil, err
		}
		return tree, nil
	}
	if entry.Layer != "" {
		tree, err = e.prepareTree(ctx, read, c, resolved, kept, true)
		if err != nil {
			if ctx.Err() != nil || leanDiskError(err) || errors.Is(err, errLeanPackages) {
				return nil, err
			}
			slog.WarnContext(ctx, "merge proofs: restored Lake tree rejected", "repository", read.repo.name, "commit", c.Commit, "error", err)
		}
	}
	if tree == nil {
		tree, err = e.prepareTree(ctx, read, c, resolved, kept, false)
		if err != nil {
			return nil, err
		}
	}
	if kept == nil {
		e.activeTrees[slot] = tree
	}
	return tree, nil
}

func (e *leanEnv) checkoutTreeForRead(ctx context.Context, tree *leanTree, commit string, packages []leanPackagePin) error {
	if err := tree.invalidateReady(); err != nil {
		return err
	}
	return e.checkoutLean(ctx, tree, commit, packages)
}

func (e *leanEnv) checkoutLean(ctx context.Context, tree *leanTree, commit string, packages []leanPackagePin) error {
	if tree.commit == commit {
		return nil
	}
	if err := e.checkLeanPackagePaths(ctx, tree.dir, commit, packages); err != nil {
		return err
	}
	if _, err := e.git.gitOutput(ctx, tree.dir, "-c", "core.hooksPath="+os.DevNull, "checkout", "--quiet", "--detach", "--force", commit, "--"); err != nil {
		return err
	}
	tree.commit = commit
	return nil
}

func (e *leanEnv) checkLeanPackagePaths(ctx context.Context, dir, commit string, packages []leanPackagePin) error {
	if len(packages) == 0 {
		return nil
	}
	pinned := make(map[string]bool, len(packages))
	paths := make(map[string]bool)
	for _, pkg := range packages {
		pinned[pkg.Dir] = true
		for p := pkg.Dir; p != "."; p = path.Dir(p) {
			paths[p] = true
		}
	}
	args := []string{"--literal-pathspecs", "ls-tree", "-tz", "--full-tree", commit, "--"}
	for p := range paths {
		args = append(args, p)
	}
	out, err := e.git.gitOutput(ctx, dir, args...)
	if err != nil {
		return errors.Join(errLeanPackages, err)
	}
	for record := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if record == "" {
			continue
		}
		meta, name, ok := strings.Cut(record, "\t")
		if !ok {
			return fmt.Errorf("%w: unreadable Git tree entry", errLeanPackages)
		}
		if pinned[name] || (paths[name] && !strings.HasPrefix(meta, "040000 tree ")) {
			return fmt.Errorf("%w: commit tracks %q at or above a pinned package path", errLeanPackages, name)
		}
	}
	return nil
}

var errLeanPackages = errors.New("Lake package sources unavailable")

func (e *leanEnv) prepareTree(ctx context.Context, read *repoRead, c commitRead, resolved resolvedLeanEnv, kept *keptLeanTree, restore bool) (_ *leanTree, err error) {
	entry := resolved.entry
	var dir string
	if kept == nil {
		dir, err = os.MkdirTemp(e.work, "tree-")
	} else {
		dir, err = kept.create(syncProofDirectory)
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	tree := &leanTree{dir: dir, key: resolved.key, kept: kept}
	if _, err := e.git.gitOutput(ctx, e.work, "clone", "--quiet", "--shared", "--no-checkout", "--", read.dir, dir); err != nil {
		return nil, err
	}
	start := c.Commit
	if restore {
		start = entry.StartCommit
	}
	if err := e.checkoutLean(ctx, tree, start, entry.Sources.Packages); err != nil {
		return nil, err
	}
	if err := e.materializeLeanPackages(ctx, dir, entry, restore); err != nil {
		return nil, errors.Join(errLeanPackages, err)
	}
	if restore {
		if err := e.restoreLeanLayer(ctx, dir, entry.Image, entry.Layer, nil); err != nil {
			return nil, err
		}
		if err := e.checkRestoredLean(ctx, read, tree, c.Commit, resolved); err != nil {
			return nil, err
		}
		if err := e.checkoutLean(ctx, tree, c.Commit, entry.Sources.Packages); err != nil {
			return nil, err
		}
	} else {
		tree.options, err = e.leanOptions(ctx, dir, resolved.toolchain, c.Files)
		if err != nil {
			return nil, err
		}
		if _, err := e.lakeBuild(ctx, dir, resolved.toolchain, entry.Libraries...); err != nil {
			var exited *exec.ExitError
			if ctx.Err() != nil || leanDiskError(err) || !errors.As(err, &exited) || exited.ExitCode() <= 0 {
				return nil, err
			}
			slog.WarnContext(ctx, "merge proofs: cold library build failed; checking file targets",
				"repository", read.repo.name, "commit", c.Commit, "error", err)
		}
	}
	return tree, nil
}

func (entry leanRegistryEntry) validatePackages() error {
	var dirs []string
	for _, pkg := range entry.Sources.Packages {
		if !safeLeanArchivePath(pkg.Dir) || pkg.URL == "" || !proofObjectID(pkg.Commit) {
			return fmt.Errorf("invalid pinned Lake package %q", pkg.Dir)
		}
		for _, dir := range dirs {
			if dir == pkg.Dir || strings.HasPrefix(dir, pkg.Dir+"/") || strings.HasPrefix(pkg.Dir, dir+"/") {
				return fmt.Errorf("overlapping pinned Lake package directories %q and %q", pkg.Dir, dir)
			}
		}
		dirs = append(dirs, pkg.Dir)
	}
	if entry.Sources.Layer != nil && len(dirs) == 0 {
		return errors.New("a Lake source layer has no pinned package directories")
	}
	return nil
}

func (e *leanEnv) materializeLeanPackages(ctx context.Context, checkout string, entry *leanRegistryEntry, restore bool) error {
	if restore && entry.Sources.Layer != nil {
		dirs := make([]string, 0, len(entry.Sources.Packages))
		for _, pkg := range entry.Sources.Packages {
			dirs = append(dirs, pkg.Dir)
		}
		if err := e.restoreLeanLayer(ctx, checkout, entry.Image, *entry.Sources.Layer, dirs); err != nil {
			return err
		}
	} else {
		for _, pkg := range entry.Sources.Packages {
			if err := e.fetchLeanPackage(ctx, checkout, pkg); err != nil {
				return fmt.Errorf("materialize %s at %s: %w", pkg.Dir, pkg.Commit, err)
			}
		}
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, pkg := range entry.Sources.Packages {
		if info, err := root.Lstat(pkg.Dir); err != nil || !info.IsDir() {
			return fmt.Errorf("pinned Lake package directory %q unavailable", pkg.Dir)
		}
	}
	return nil
}

func (e *leanEnv) fetchLeanPackage(ctx context.Context, checkout string, pkg leanPackagePin) (err error) {
	dir, err := os.MkdirTemp(e.work, "package-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	format := "sha1"
	if len(pkg.Commit) == 64 {
		format = "sha256"
	}
	if _, err := e.git.gitOutput(ctx, dir, "init", "--bare", "--quiet", "--object-format="+format); err != nil {
		return err
	}
	if _, err := e.git.gitOutput(ctx, dir, "fetch", "--quiet", "--no-tags", "--depth", "1", "--", pkg.URL, pkg.Commit); err != nil {
		return err
	}
	fetched, err := e.git.gitOutput(ctx, dir, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(string(fetched)), pkg.Commit) {
		return errors.New("Git FETCH_HEAD differs from the pinned package commit")
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := makeLeanDirectories(root, path.Dir(pkg.Dir)); err != nil {
		return err
	}
	if err := root.Mkdir(pkg.Dir, 0o755); err != nil {
		return err
	}
	packageRoot, err := root.OpenRoot(pkg.Dir)
	if err != nil {
		return err
	}
	defer packageRoot.Close()
	cmd := e.git.gitCommand(ctx, dir, "archive", "--format=tar", pkg.Commit)
	procgroup.Prepare(cmd)
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err = extractLeanArchive(stream, packageRoot, func(string, bool) (bool, string) { return true, "." })
	if err == nil {
		_, err = io.Copy(io.Discard, stream)
	}
	return errors.Join(err, stream.Close(), cmd.Wait())
}

func openLeanLayer(ctx context.Context, image, layer string) (io.ReadCloser, string, error) {
	ref, err := name.NewDigest(image, name.StrictValidation)
	if err != nil {
		return nil, "", err
	}
	digest, err := v1.NewHash(layer)
	if err != nil {
		return nil, "", err
	}
	manifest, err := remote.Image(ref, remote.WithContext(ctx), remote.WithAuthFromKeychain(google.Keychain),
		remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
	if err != nil {
		return nil, "", err
	}
	config, err := manifest.ConfigFile()
	if err != nil {
		return nil, "", err
	}
	if config.OS != "linux" || config.Architecture != "amd64" {
		return nil, "", fmt.Errorf("image is %s/%s, need linux/amd64", config.OS, config.Architecture)
	}
	metadata, err := manifest.Manifest()
	if err != nil {
		return nil, "", err
	}
	for _, descriptor := range metadata.Layers {
		if descriptor.Digest != digest {
			continue
		}
		blob, err := manifest.LayerByDigest(digest)
		if err != nil {
			return nil, "", err
		}
		stream, err := blob.Compressed()
		return stream, string(descriptor.MediaType), err
	}
	return nil, "", fmt.Errorf("layer %s is absent from the pinned linux/amd64 manifest", layer)
}

func (e *leanEnv) restoreLeanLayer(ctx context.Context, checkout, image, digest string, packageDirs []string) (err error) {
	if _, err := name.NewDigest(image, name.StrictValidation); err != nil || !leanSHA256Digest(digest) {
		return errors.New("Lake restore requires a pinned image and SHA-256 layer")
	}
	checkoutParent := filepath.Dir(checkout)
	stage, err := os.MkdirTemp(checkoutParent, "layer-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer root.Close()
	compressed, mediaType, err := e.openLayer(ctx, image, digest)
	if err != nil {
		return err
	}
	defer compressed.Close()
	hash := sha256.New()
	source := io.TeeReader(compressed, hash)
	reader, closeReader, err := leanLayerReader(source, types.MediaType(mediaType))
	if err != nil {
		return err
	}
	defer closeReader()
	selected := map[string]map[string]bool{}
	wanted := func(file string, regular bool) (bool, string) {
		if len(packageDirs) == 0 {
			parts := strings.Split(file, "/")
			i := slices.Index(parts, ".lake")
			if i < 0 || strings.HasSuffix(file, ".setup.json") {
				return false, ""
			}
			addLeanLayerPath(selected, ".lake", strings.Join(parts[:i+1], "/"), regular)
			return true, ""
		}
		for _, dir := range packageDirs {
			before, _, found := strings.Cut("/"+file+"/", "/"+dir+"/")
			if found {
				base := path.Join(strings.TrimPrefix(before, "/"), dir)
				addLeanLayerPath(selected, dir, base, regular)
				return true, base
			}
		}
		return false, ""
	}
	if err := extractLeanArchive(reader, root, wanted); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, source); err != nil {
		return err
	}
	if fmt.Sprintf("sha256:%x", hash.Sum(nil)) != digest {
		return errors.New("compressed Lake layer differs from its pinned digest")
	}
	return installLeanLayer(checkoutParent, stage, checkout, selected, packageDirs)
}

func leanSHA256Digest(digest string) bool {
	parsed, err := v1.NewHash(digest)
	return err == nil && parsed.Algorithm == "sha256" && len(parsed.Hex) == 64
}

func leanLayerReader(source io.Reader, media types.MediaType) (io.Reader, func(), error) {
	switch media {
	case types.OCILayer, types.OCIRestrictedLayer, types.DockerLayer, types.DockerForeignLayer:
		reader, err := gzip.NewReader(source)
		if err != nil {
			return nil, nil, err
		}
		return reader, func() { _ = reader.Close() }, nil
	case types.OCILayerZStd, "application/vnd.oci.image.layer.nondistributable.v1.tar+zstd":
		reader, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, nil, err
		}
		return reader, reader.Close, nil
	case types.OCIUncompressedLayer, types.OCIUncompressedRestrictedLayer, types.DockerUncompressedLayer:
		return source, func() {}, nil
	default:
		return nil, nil, fmt.Errorf("unsupported Lake layer media type %q", media)
	}
}

func addLeanLayerPath(selected map[string]map[string]bool, key, path string, regular bool) {
	if selected[key] == nil {
		selected[key] = map[string]bool{}
	}
	selected[key][path] = selected[key][path] || regular
}

func installLeanLayer(checkoutParent, stage, checkout string, selected map[string]map[string]bool, packageDirs []string) error {
	root, err := os.OpenRoot(checkoutParent)
	if err != nil {
		return err
	}
	defer root.Close()
	dirs := packageDirs
	if len(dirs) == 0 {
		dirs = []string{".lake"}
	}
	var imageRoot string
	for i, dir := range dirs {
		candidates := selected[dir]
		if len(candidates) == 0 {
			return fmt.Errorf("layer does not contain %q", dir)
		}
		var first string
		for candidate := range candidates {
			if first == "" || len(candidate) < len(first) {
				first = candidate
			}
		}
		if !candidates[first] {
			return fmt.Errorf("layer directory %q has no files", first)
		}
		prefix := strings.TrimSuffix(first, dir)
		if i > 0 && prefix != imageRoot {
			return errors.New("Lake package directories have different image roots")
		}
		imageRoot = prefix
		for candidate := range candidates {
			if candidate != first && (dir != ".lake" || !strings.HasPrefix(candidate, prefix)) {
				return fmt.Errorf("ambiguous layer directory %q", dir)
			}
		}
		for candidate := range candidates {
			dest := filepath.Join(filepath.Base(checkout), strings.TrimPrefix(candidate, prefix))
			if err := makeLeanDirectories(root, filepath.Dir(dest)); err != nil {
				return err
			}
			if _, err := root.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("layer directory would overwrite %q in the checkout", dest)
			}
			if err := root.Rename(filepath.Join(filepath.Base(stage), candidate), dest); err != nil {
				return err
			}
		}
	}
	return nil
}

func makeLeanDirectories(root *os.Root, dir string) error {
	if dir == "." {
		return nil
	}
	current := ""
	for part := range strings.SplitSeq(filepath.ToSlash(dir), "/") {
		current = path.Join(current, part)
		info, err := root.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(current, 0o755); err != nil {
				return err
			}
		} else if err != nil || !info.IsDir() {
			return fmt.Errorf("%q is not a directory inside the checkout", current)
		}
	}
	return nil
}

func safeLeanArchivePath(file string) bool {
	if file == "." || !filepath.IsLocal(file) || path.Clean(file) != file {
		return false
	}
	for part := range strings.SplitSeq(file, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	return !strings.Contains(file, "\\")
}

func extractLeanArchive(reader io.Reader, root *os.Root, wanted func(string, bool) (bool, string)) error {
	archive := tar.NewReader(reader)
	type link struct{ file, target, packageDir string }
	var links []link
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		file := strings.TrimSuffix(strings.TrimPrefix(header.Name, "./"), "/")
		if header.Typeflag == tar.TypeDir && (file == "." || file == "") {
			continue
		}
		if !safeLeanArchivePath(file) {
			return fmt.Errorf("unsafe path in Lake archive: %q", header.Name)
		}
		regular := header.Typeflag == tar.TypeReg
		keep, packageDir := wanted(file, regular)
		if !keep {
			continue
		}
		if header.Typeflag == tar.TypeDir {
			if err := root.MkdirAll(file, 0o755); err != nil {
				return err
			}
			continue
		}
		if header.Typeflag == tar.TypeSymlink && packageDir != "" && file != packageDir {
			links = append(links, link{file, header.Linkname, packageDir})
			continue
		}
		if !regular {
			return fmt.Errorf("unsupported archive entry %q of type %d", file, header.Typeflag)
		}
		if err := root.MkdirAll(path.Dir(file), 0o755); err != nil {
			return err
		}
		out, err := root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(header.Mode)&0o777)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, archive)
		if err := errors.Join(err, out.Close()); err != nil {
			return err
		}
	}
	for _, l := range links {
		if err := makeLeanDirectories(root, path.Dir(l.file)); err != nil {
			return err
		}
		if err := root.Symlink(l.target, l.file); err != nil {
			return err
		}
	}
	for _, l := range links {
		if err := checkLeanPackageLink(root, l.file, l.target, l.packageDir); err != nil {
			return err
		}
	}
	return nil
}

func checkLeanPackageLink(root *os.Root, file, target, packageDir string) error {
	name, err := filepath.Rel(packageDir, file)
	if err != nil {
		return err
	}
	dest := path.Join(path.Dir(name), target)
	if path.IsAbs(target) || (dest != "." && !safeLeanArchivePath(dest)) {
		return fmt.Errorf("symlink %q leaves its Lake package", file)
	}
	packageRoot, err := root.OpenRoot(packageDir)
	if err != nil {
		return err
	}
	defer packageRoot.Close()
	if _, err := packageRoot.Stat(name); err != nil {
		return fmt.Errorf("cannot resolve symlink %q within its Lake package: %w", file, err)
	}
	return nil
}

func leanDiskError(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || errors.Is(err, syscall.EIO)
}
