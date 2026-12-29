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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
	Objects         Store
	Root            string
	Buckets         BucketPair
	CodeGraph       string
	Log             io.Writer
	installBoundary func(staging, base string, renamed bool)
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
	if err := json.Unmarshal(body, &identity); err != nil {
		return EngineID{}, fmt.Errorf("read codegraph engine identity: %w", err)
	}
	if !ValidEngineHash(identity.Hash) || len(identity.Engine) == 0 {
		return EngineID{}, errors.New("codegraph returned an invalid engine identity")
	}
	return identity, nil
}

func (c Consumer) bucketOrder(ctx context.Context) []string {
	var order []string
	zoneCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	zone, _ := metadata.ZoneWithContext(zoneCtx)
	region, _, _ := strings.Cut(zone, "/")
	if region != zone {
		region = filepath.Base(zone)
	}
	if split := strings.LastIndexByte(region, '-'); split >= 0 {
		region = region[:split]
	}
	primary := c.Buckets[region]
	if primary != "" {
		order = append(order, primary)
	}
	for _, key := range c.Buckets.Regions() {
		if bucket := c.Buckets[key]; bucket != primary {
			order = append(order, bucket)
		}
	}
	return order
}

type sharedConfig struct {
	Store        string   `json:"store"`
	Repositories []Source `json:"repositories"`
	ListRevision int64    `json:"listRevision"`
}

// Sources reads the regional list and optionally writes the shared configuration.
func (c Consumer) Sources(ctx context.Context, printOnly bool) (Sources, error) {
	order := c.bucketOrder(ctx)
	if printOnly {
		sources, _, err := c.readSources(ctx, order)
		return sources, err
	}
	identity, err := c.Engine(ctx)
	if err != nil {
		return Sources{}, err
	}
	return c.refreshSources(ctx, identity.Hash, order)
}

func (c Consumer) readSources(ctx context.Context, order []string) (Sources, bool, error) {
	var failures []error
	for i, bucket := range order {
		sources, _, err := c.Objects.ReadSources(ctx, bucket)
		if err == nil {
			return sources, i == 0, nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
	}
	return Sources{}, false, fmt.Errorf("read sources: %w", errors.Join(failures...))
}

func (c Consumer) refreshSources(ctx context.Context, engine string, order []string) (Sources, error) {
	lock, err := lockFile(ctx, filepath.Join(c.Root, "sources.lock"))
	if err != nil {
		return Sources{}, err
	}
	defer lock.Close()
	sources, primary, readErr := c.readSources(ctx, order)
	filename := filepath.Join(c.Root, "shared.json")
	held, heldErr := c.heldSources()
	if readErr != nil && heldErr != nil {
		return Sources{}, readErr
	}
	if !primary && heldErr == nil && (readErr != nil || held.Revision > sources.Revision) {
		sources = held
	}
	if primary && heldErr == nil && held.Revision > sources.Revision {
		if err := writeJSONFile(filepath.Join(c.Root, "last-sources.json"), held); err != nil {
			return Sources{}, err
		}
	}
	config := sharedConfig{Store: filepath.Join(c.Root, engine), Repositories: sources.Sources, ListRevision: sources.Revision}
	if err := writeJSONFile(filename, config); err != nil {
		return Sources{}, fmt.Errorf("write shared configuration: %w", err)
	}
	return sources, readErr
}

func (c Consumer) heldSources() (Sources, error) {
	paths := []string{filepath.Join(c.Root, "last-sources.json")}
	image := os.Getenv("CODEGRAPH_BASES_IMAGE_LIST")
	if image == "" {
		image = "/etc/codegraph-bases/sources.json"
	}
	paths = append(paths, image)
	config, readErr := readJSONFile[sharedConfig](filepath.Join(c.Root, "shared.json"))
	result := Sources{Sources: config.Repositories, Revision: config.ListRevision}
	for _, filename := range paths {
		list, err := readJSONFile[Sources](filename)
		if err == nil && (readErr != nil || list.Revision > result.Revision) {
			result, readErr = list, nil
		}
	}
	return result, readErr
}

func readJSONFile[T any](filename string) (T, error) {
	var value T
	body, err := os.ReadFile(filename)
	if err != nil {
		return value, err
	}
	err = json.Unmarshal(body, &value)
	return value, err
}

func writeJSONFile(filename string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return atomicWrite(filename, append(body, '\n'), 0600)
}

func atomicWrite(name string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".writing-*")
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

func syncDirectory(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func lockFile(ctx context.Context, name string) (*os.File, error) {
	return lockPath(ctx, name, unix.LOCK_EX, true)
}

func lockPath(ctx context.Context, name string, mode int, wait bool) (*os.File, error) {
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
		err = unix.Flock(int(file.Fd()), mode|unix.LOCK_NB)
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
		if err := unix.Flock(int(file.Fd()), mode|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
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
