package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"golang.org/x/sys/unix"
)

// BucketPair identifies the buckets by region.
type BucketPair map[string]string

// ParseBucketPair decodes a comma-separated region=bucket pair.
func ParseBucketPair(text string) (BucketPair, error) {
	pair := make(BucketPair, 2)
	seen := make(map[string]bool, 2)
	for _, part := range strings.Split(text, ",") {
		region, bucket, ok := strings.Cut(part, "=")
		if !ok || region == "" || bucket == "" || strings.ContainsAny(part, " /\\\r\n\t") || pair[region] != "" || seen[bucket] {
			return nil, errors.New("buckets must be a pair of distinct region=bucket values")
		}
		pair[region] = bucket
		seen[bucket] = true
	}
	if len(pair) != 2 {
		return nil, errors.New("buckets must be a pair of distinct region=bucket values")
	}
	return pair, nil
}

// Regions returns the pair's regions in lexical order.
func (p BucketPair) Regions() []string {
	regions := make([]string, 0, len(p))
	for region := range p {
		regions = append(regions, region)
	}
	sort.Strings(regions)
	return regions
}

// Consumer is a local store and the regional buckets it downloads from.
type Consumer struct {
	Objects   Store
	Root      string
	Buckets   BucketPair
	CodeGraph string
	Log       io.Writer
}

// EngineID identifies the engine selected by the installed CLI and its environment.
type EngineID struct {
	Engine json.RawMessage `json:"engine"`
	Hash   string          `json:"hash"`
}

func (c Consumer) command(ctx context.Context, args ...string) *exec.Cmd {
	program := c.CodeGraph
	if program == "" {
		program = "codegraph"
	}
	return exec.CommandContext(ctx, program, args...)
}

func (c Consumer) log(format string, args ...any) {
	if c.Log != nil {
		fmt.Fprintf(c.Log, format+"\n", args...)
	}
}

// Engine runs the installed CLI to compute its current engine identity.
func (c Consumer) Engine(ctx context.Context) (EngineID, error) {
	cmd := c.command(ctx, "base", "engine-id")
	cmd.Stderr = c.Log
	body, err := cmd.Output()
	if err != nil {
		return EngineID{}, fmt.Errorf("codegraph base engine-id: %w", err)
	}
	var identity EngineID
	if err := decodeStoreRecord(body, &identity); err != nil {
		return EngineID{}, fmt.Errorf("read codegraph engine identity: %w", err)
	}
	if !ValidEngineHash(identity.Hash) || len(identity.Engine) == 0 {
		return EngineID{}, errors.New("codegraph returned an invalid engine identity")
	}
	return identity, nil
}

func (c Consumer) bucketOrder(ctx context.Context) (order []string, preferred string) {
	if len(c.Buckets) <= 1 {
		for _, bucket := range c.Buckets {
			return []string{bucket}, bucket
		}
		return nil, ""
	}
	zoneCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if zone, err := metadata.ZoneWithContext(zoneCtx); err == nil {
		region := filepath.Base(zone)
		if split := strings.LastIndexByte(region, '-'); split >= 0 {
			region = region[:split]
			preferred = c.Buckets[region]
		}
	}
	if preferred != "" {
		order = append(order, preferred)
	}
	for _, key := range c.Buckets.Regions() {
		if bucket := c.Buckets[key]; bucket != preferred {
			order = append(order, bucket)
		}
	}
	return order, preferred
}

type sharedConfig struct {
	Store        string     `json:"store"`
	Repositories []Source   `json:"repositories"`
	ListRevision int64      `json:"listRevision"`
	Buckets      BucketPair `json:"buckets"`
}

type imageSources struct {
	Revision *int64     `json:"revision"`
	Sources  []Source   `json:"sources"`
	Buckets  BucketPair `json:"buckets"`
}

// Sources reads the regional list and optionally writes the shared configuration.
func (c Consumer) Sources(ctx context.Context, printOnly bool) (Sources, error) {
	order, _ := c.bucketOrder(ctx)
	if printOnly {
		sources, err := c.readSources(ctx, order)
		return sources, err
	}
	identity, err := c.Engine(ctx)
	if err != nil {
		return Sources{}, err
	}
	return c.refreshSources(ctx, identity.Hash, order)
}

func (c Consumer) readSources(ctx context.Context, order []string) (Sources, error) {
	var failures []error
	for _, bucket := range order {
		sources, _, err := c.Objects.ReadSources(ctx, bucket)
		if err == nil {
			return sources, nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
		if errors.Is(err, ErrObjectIntegrity) {
			break
		}
	}
	return Sources{}, fmt.Errorf("read sources: %w", errors.Join(failures...))
}

func (c Consumer) refreshSources(ctx context.Context, engine string, order []string) (Sources, error) {
	fetched, readErr := c.readSources(ctx, order)
	lock, err := lockFile(ctx, filepath.Join(c.Root, "sources.lock"))
	if err != nil {
		return Sources{}, err
	}
	defer lock.Close()
	filename := filepath.Join(c.Root, "shared.json")
	installed, store, installedErr := c.installedSources()
	image, imageErr := c.imageSources()
	if installedErr != nil || imageErr != nil || errors.Is(readErr, ErrObjectIntegrity) {
		return Sources{}, errors.Join(installedErr, imageErr, readErr)
	}
	sources, conflict := latestSources(installed, image, fetched)
	if conflict != nil {
		return installed, conflict
	}
	if sources.Sources == nil {
		return Sources{}, readErr
	}
	engineStore := filepath.Join(c.Root, engine)
	if sources.Revision != installed.Revision || installed.Sources == nil || store != engineStore {
		config := sharedConfig{Store: engineStore, Repositories: sources.Sources, ListRevision: sources.Revision, Buckets: c.Buckets}
		if err := writeJSONFile(filename, config); err != nil {
			return Sources{}, fmt.Errorf("write shared configuration: %w", err)
		}
	} else if err := syncFileAndDirectory(filename); err != nil {
		return Sources{}, fmt.Errorf("sync shared configuration: %w", err)
	}
	if readErr != nil {
		c.log("refresh sources: %v", readErr)
	}
	return sources, nil
}

func (c Consumer) installedSources() (Sources, string, error) {
	filename := filepath.Join(c.Root, "shared.json")
	type installedConfig struct {
		Store        string     `json:"store"`
		Repositories []Source   `json:"repositories"`
		ListRevision *int64     `json:"listRevision"`
		Buckets      BucketPair `json:"buckets"`
	}
	config, err := readJSONFile[installedConfig](filename)
	if errors.Is(err, os.ErrNotExist) {
		return Sources{}, "", nil
	}
	if err != nil {
		return Sources{}, "", fmt.Errorf("read %q: %w", filename, err)
	}
	if config.ListRevision == nil {
		return Sources{}, "", fmt.Errorf("read %q: source list requires listRevision", filename)
	}
	list := Sources{Sources: config.Repositories, Revision: *config.ListRevision}
	if err := validateLocalSources(list, config.Buckets); err != nil {
		return Sources{}, "", fmt.Errorf("read %q: %w", filename, err)
	}
	if !maps.Equal(config.Buckets, c.Buckets) {
		return Sources{}, "", nil
	}
	return list, config.Store, nil
}

func (c Consumer) imageSources() (Sources, error) {
	filename := os.Getenv("CODEGRAPH_BASES_IMAGE_LIST")
	if filename == "" {
		filename = "/etc/codegraph-bases/sources.json"
	}
	image, err := readJSONFile[imageSources](filename)
	if errors.Is(err, os.ErrNotExist) {
		return Sources{}, nil
	}
	if err != nil {
		return Sources{}, fmt.Errorf("read %q: %w", filename, err)
	}
	if image.Revision == nil {
		return Sources{}, fmt.Errorf("read %q: source list requires revision", filename)
	}
	list := Sources{Sources: image.Sources, Revision: *image.Revision}
	if err := validateLocalSources(list, image.Buckets); err != nil {
		return Sources{}, fmt.Errorf("read %q: %w", filename, err)
	}
	if !maps.Equal(image.Buckets, c.Buckets) {
		return Sources{}, nil
	}
	return list, nil
}

func validateLocalSources(list Sources, buckets BucketPair) error {
	if err := validateSources(list); err != nil {
		return err
	}
	if len(buckets) == 0 || len(buckets) > 2 {
		return errors.New("invalid source bucket pair")
	}
	seen := make(map[string]bool, len(buckets))
	for region, bucket := range buckets {
		if region == "" || strings.ContainsAny(region, "=, /\\\r\n\t") || !bucketPattern.MatchString(bucket) || seen[bucket] {
			return fmt.Errorf("invalid source bucket pair entry %q=%q", region, bucket)
		}
		seen[bucket] = true
	}
	return nil
}

var errSourceConflict = errors.New("conflicting source lists")

func latestSources(lists ...Sources) (Sources, error) {
	var newest Sources
	var conflict error
	for _, list := range lists {
		if list.Sources == nil {
			continue
		}
		if newest.Sources == nil || list.Revision > newest.Revision {
			newest, conflict = list, nil
		} else if list.Revision == newest.Revision && !slices.Equal(list.Sources, newest.Sources) {
			conflict = fmt.Errorf("%w at revision %d", errSourceConflict, list.Revision)
		}
	}
	return newest, conflict
}

func sourceByRepo(sources Sources, repo string) (Source, bool) {
	i := slices.IndexFunc(sources.Sources, func(source Source) bool { return source.Repo == repo })
	if i < 0 {
		return Source{}, false
	}
	return sources.Sources[i], true
}

func readJSONFile[T any](filename string) (T, error) {
	var value T
	body, err := os.ReadFile(filename)
	if err != nil {
		return value, err
	}
	err = decodeStoreRecord(body, &value)
	return value, err
}

func writeJSONFile(filename string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return atomicWrite(filename, append(body, '\n'), 0600)
}

const atomicWritePrefix = ".writing-"

func atomicWrite(name string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, atomicWritePrefix+"*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(mode); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), name); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncFileAndDirectory(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func syncDirectory(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(syncDirectoryFile(file), file.Close())
}

var (
	errRepositoryNamespace  = errors.New("create durable repository namespace")
	errRepositoryParentSync = errors.New("sync repository parent")
)

func (c Consumer) ensureRepositoryDirectory(ctx context.Context, engine, repo string) error {
	repoDir := filepath.Join(c.Root, engine, repo)
	if err := c.createRepositoryDirectory(ctx, engine, repo); err != nil {
		return fmt.Errorf("%w %s: %w", errRepositoryNamespace, repoDir, err)
	}
	return nil
}

func (c Consumer) createRepositoryDirectory(ctx context.Context, engine, repo string) error {
	// Different repositories can share an engine, host, or owner directory.
	lockDir := filepath.Join(c.Root, "engine-locks")
	lock, err := lockFile(ctx, filepath.Join(lockDir, "namespace.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()

	parent := c.Root
	relative := ""
	for _, component := range append([]string{engine}, strings.Split(repo, "/")...) {
		relative = filepath.Join(relative, component)
		child := filepath.Join(c.Root, relative)
		exists, err := storeDirectory(child)
		if err != nil {
			return err
		}
		// Publish the intent before mkdir so another process can retry the
		// parent sync even if this process stops while the child is visible.
		digest := sha256.Sum256([]byte(relative))
		pending := filepath.Join(lockDir, "namespace-pending-"+hex.EncodeToString(digest[:]))
		_, err = os.Lstat(pending)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if exists {
				parent = child
				continue
			}
			marker, err := os.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			if err := marker.Close(); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		if !exists {
			if err := os.Mkdir(child, 0700); err != nil {
				return err
			}
		}
		if err := syncDirectory(parent); err != nil {
			return fmt.Errorf("%w %s: %w", errRepositoryParentSync, parent, err)
		}
		if err := os.Remove(pending); err != nil {
			return err
		}
		parent = child
	}
	return nil
}

func lockFile(ctx context.Context, name string) (*os.File, error) {
	return lockPath(ctx, name, unix.LOCK_EX, true)
}

func lockPath(ctx context.Context, name string, mode int, wait bool) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if wait {
		err = awaitLockMode(ctx, file, mode)
	} else {
		err = tryLockMode(ctx, file, mode)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func (c Consumer) engineReadLock(ctx context.Context, engine string) (*os.File, error) {
	return lockPath(ctx, c.engineLockPath(engine), unix.LOCK_SH, true)
}

func (c Consumer) engineLockPath(engine string) string {
	return filepath.Join(c.Root, "engine-locks", engine)
}

func awaitLock(ctx context.Context, file *os.File) error {
	return awaitLockMode(ctx, file, unix.LOCK_EX)
}

func awaitLockMode(ctx context.Context, file *os.File, mode int) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := tryLockMode(ctx, file, mode); !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func tryLockMode(ctx context.Context, file *os.File, mode int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd := int(file.Fd())
	err := unix.Flock(fd, mode|unix.LOCK_NB)
	if canceled := ctx.Err(); canceled != nil {
		if err == nil {
			if unlockErr := unix.Flock(fd, unix.LOCK_UN); unlockErr != nil {
				return errors.Join(canceled, unlockErr)
			}
		}
		return canceled
	}
	return err
}

func lockRepo(ctx context.Context, root, repo string) (*os.File, error) {
	return lockFile(ctx, filepath.Join(root, repo, "fetch.lock"))
}

func gitCommand(ctx context.Context, checkout string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "git", append([]string{"--no-lazy-fetch", "--no-optional-locks", "-C", checkout}, args...)...)
}

func checkoutRoot(ctx context.Context, checkout string) (string, error) {
	body, err := gitCommand(ctx, checkout, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("git checkout root at %q: %w", checkout, err)
	}
	return filepath.EvalSymlinks(strings.TrimSuffix(string(body), "\n"))
}

func checkoutHash(checkout string) string {
	sum := sha256.Sum256([]byte(checkout))
	return hex.EncodeToString(sum[:])
}

func checkoutOrigin(ctx context.Context, checkout string) (string, error) {
	body, err := gitCommand(ctx, checkout, "config", "--null", "--get-all", "remote.origin.url").Output()
	if err != nil {
		if exitCode(err, 1) {
			return "", ErrUnlisted
		}
		return "", fmt.Errorf("git origin at %q: %w", checkout, err)
	}
	values := strings.Split(string(body), "\x00")
	if len(values) != 2 || values[0] == "" {
		return "", ErrUnlisted
	}
	origin := values[0]
	var host, pathname string
	if strings.Contains(origin, "://") {
		locator, err := url.Parse(origin)
		if err != nil {
			return "", ErrUnlisted
		}
		switch locator.Scheme {
		case "https", "http", "ssh", "git":
		default:
			return "", ErrUnlisted
		}
		host, pathname = locator.Hostname(), strings.TrimPrefix(locator.EscapedPath(), "/")
	} else {
		host, pathname, _ = strings.Cut(origin, ":")
		if _, after, ok := strings.Cut(host, "@"); ok {
			host = after
		}
		if strings.HasPrefix(pathname, "/") {
			return "", ErrUnlisted
		}
	}
	repo := strings.ToLower(host) + "/" + strings.TrimSuffix(strings.TrimSuffix(pathname, "/"), ".git")
	if !ValidRepo(repo) {
		return "", ErrUnlisted
	}
	return repo, nil
}
