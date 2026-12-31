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
	"strconv"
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
	partial   *partialReads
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
	if err := ensureStoreRoot(ctx, c.Root); err != nil {
		return Sources{}, err
	}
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
		if err := writeJSONInDirectory(filename, config); err != nil {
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
	dir := filepath.Dir(filename)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	parent := filepath.Dir(dir)
	if err := syncDirectory(parent); err != nil {
		return fmt.Errorf("sync metadata directory parent %s: %w", parent, err)
	}
	return writeJSONInDirectory(filename, value)
}

func writeJSONInDirectory(filename string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return atomicWriteInDirectory(filename, append(body, '\n'), 0600)
}

const atomicWritePrefix = ".writing-"

func atomicWriteInDirectory(name string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(name)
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

func syncDirectoryIfPresent(path string) error {
	present, err := storeDirectory(path)
	if err != nil || !present {
		return err
	}
	return syncDirectory(path)
}

func ensureStoreRoot(ctx context.Context, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return fmt.Errorf("create directory %s: %w", path, err)
	}
	if err := syncDirectory(path); err != nil {
		return fmt.Errorf("sync store root %s: %w", path, err)
	}
	var directory unix.Stat_t
	if err := unix.Stat(path, &directory); err != nil {
		return fmt.Errorf("stat directory %s: %w", path, err)
	}
	for dir := path; ; {
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		var ancestor unix.Stat_t
		if err := unix.Stat(parent, &ancestor); err != nil {
			return fmt.Errorf("stat directory ancestor %s: %w", parent, err)
		}
		if ancestor.Dev != directory.Dev {
			return nil
		}
		if err := unix.Faccessat(unix.AT_FDCWD, parent, unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
			if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EROFS) {
				return nil
			}
			return fmt.Errorf("check directory ancestor %s: %w", parent, err)
		}
		if err := syncDirectory(parent); err != nil {
			return fmt.Errorf("sync store ancestor %s: %w", parent, err)
		}
		dir = parent
	}
}

const engineLocksDirectory = ".engine-locks"

var (
	errRepositoryNamespace  = errors.New("create durable repository namespace")
	errRepositoryParentSync = errors.New("sync repository parent")
)

func (c Consumer) ensureRepositoryDirectory(ctx context.Context, engine, repoPath string) error {
	dir := filepath.Join(c.Root, engine, repoPath)
	if err := c.createRepositoryDirectory(ctx, engine, repoPath); err != nil {
		return fmt.Errorf("%w %s: %w", errRepositoryNamespace, dir, err)
	}
	return nil
}

func (c Consumer) createRepositoryDirectory(ctx context.Context, engine, repoPath string) error {
	// Different repositories can share an engine, host, or owner directory.
	lockDir := filepath.Join(c.Root, engineLocksDirectory)
	lock, err := lockFile(ctx, filepath.Join(lockDir, "namespace.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()

	parent := c.Root
	relative := ""
	for _, component := range append([]string{engine}, strings.Split(repoPath, "/")...) {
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
	if err := ensureStoreRoot(ctx, c.Root); err != nil {
		return nil, err
	}
	return lockPath(ctx, c.engineLockPath(engine), unix.LOCK_SH, true)
}

func (c Consumer) engineLockPath(engine string) string {
	return filepath.Join(c.Root, engineLocksDirectory, engine)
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

func checkoutOrigins(ctx context.Context, checkout string) ([2]string, error) {
	var repos [2]string
	effective, err := gitCommand(ctx, checkout, "remote", "get-url", "origin").Output()
	if err != nil && !exitCode(err, 2) {
		return repos, fmt.Errorf("git effective origin at %q: %w", checkout, err)
	}
	configured, err := gitCommand(ctx, checkout, "config", "--null", "--get-all", "remote.origin.url").Output()
	if err != nil && !exitCode(err, 1) {
		return repos, fmt.Errorf("git configured origin at %q: %w", checkout, err)
	}
	firstConfigured, _, _ := strings.Cut(string(configured), "\x00")
	firstEffective := strings.TrimSuffix(strings.TrimSuffix(string(effective), "\n"), "\r")
	var refused error
	for i, origin := range [2]string{firstEffective, firstConfigured} {
		repo := repositoryFromOrigin(origin)
		if err := originHostRefusal(origin, repo); err != nil {
			if refused == nil {
				refused = err
			}
			continue
		}
		if ValidRepo(repo) {
			repos[i] = repo
		}
	}
	if repos == ([2]string{}) && refused != nil {
		return repos, refused
	}
	return repos, nil
}

func originHostRefusal(origin, repo string) error {
	host, curl := gitTransportHost(origin)
	if lower := strings.ToLower(host); isEngineStoreEntryHost(strings.TrimSuffix(lower, ".")) {
		return fmt.Errorf("%w: reserved repository host %q", ErrUnlisted, lower)
	}
	repoHost, _, _ := strings.Cut(repo, "/")
	if curl && (!plainHostName(host) || !strings.EqualFold(host, repoHost)) {
		return fmt.Errorf("%w: origin names no repository at its transport host %q", ErrUnlisted, host)
	}
	return nil
}

func plainHostName(host string) bool {
	return strings.Trim(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-") == ""
}

func checkoutSource(repos [2]string, sources Sources) (Source, error) {
	// Git's fetch URL can point at a cache while the configured URL names the listed repository.
	var firstOrigin string
	for _, repo := range repos {
		if repo == "" || repo == firstOrigin {
			continue
		}
		if firstOrigin == "" {
			firstOrigin = repo
		}
		key := repositoryMatchKey(repo)
		if i := slices.IndexFunc(sources.Sources, func(source Source) bool {
			return repositoryMatchKey(source.Repo) == key
		}); i >= 0 {
			return sources.Sources[i], nil
		}
	}
	if firstOrigin != "" {
		return Source{}, fmt.Errorf("%w: %s", ErrUnlisted, firstOrigin)
	}
	return Source{}, ErrUnlisted
}

func repositoryFromOrigin(origin string) string {
	var host, pathname string
	if strings.Contains(origin, "://") {
		locator, err := url.Parse(origin)
		if err != nil {
			return ""
		}
		switch locator.Scheme {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
		default:
			return ""
		}
		host, pathname = locator.Hostname(), locator.EscapedPath()
	} else {
		var found bool
		host, pathname, found = strings.Cut(origin, ":")
		if !found || strings.ContainsRune(host, '/') {
			return ""
		}
		user, after, hasUser := strings.Cut(host, "@")
		if hasUser {
			if user == "" {
				return ""
			}
			host = after
		}
		bracketed := strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]")
		if !hasUser && !bracketed && strings.HasPrefix(pathname, ":") {
			return ""
		}
	}
	pathname = strings.TrimLeft(pathname, "/")
	return host + "/" + strings.TrimSuffix(strings.TrimSuffix(pathname, "/"), ".git")
}

func gitTransportHost(origin string) (string, bool) {
	scheme := urlSchemeLength(origin)
	if rest, helper := strings.CutPrefix(origin[scheme:], "::"); helper {
		switch strings.ToLower(origin[:scheme]) {
		case "http", "https", "ftp", "ftps":
			return curlHost(rest), true
		}
		if strings.Contains(rest, "://") {
			host, _ := gitTransportHost(rest)
			return host, false
		}
		return "", false
	}
	if name, rest, found := strings.Cut(origin, "://"); found {
		switch strings.ToLower(name) {
		case "ssh", "git", "git+ssh", "ssh+git":
			return sshDestinationHost(percentDecoded(rest), '/'), false
		case "http", "https", "ftp", "ftps":
			return curlHost(origin), true
		}
		return "", false
	}
	colon, slash := strings.IndexByte(origin, ':'), strings.IndexByte(origin, '/')
	if colon < 0 || 0 <= slash && slash < colon {
		return "", false
	}
	return sshDestinationHost(origin, ':'), false
}

func urlSchemeLength(s string) int {
	length := 0
	for length < len(s) && isURLSchemeChar(length == 0, s[length]) {
		length++
	}
	return length
}

func isURLSchemeChar(first bool, c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || !first && (c == '+' || c == '-' || c == '.')
}

func sshDestinationHost(s string, separator byte) string {
	open, end := -1, 0
	if at := strings.Index(s, "@["); at >= 0 {
		open = at + 1
	} else if strings.HasPrefix(s, "[") {
		open = 0
	}
	if open >= 0 {
		if closing := strings.IndexByte(s[open+1:], ']'); closing >= 0 {
			end = open + 1 + closing
		} else {
			open = -1
		}
	}
	if path := strings.IndexByte(s[end:], separator); path >= 0 {
		s = s[:end+path]
	}
	host, tail := s, s
	if open >= 0 {
		host, tail = s[:open]+s[open+1:end], s[end+1:]
	}
	port := false
	if colon := strings.IndexByte(tail, ':'); colon >= 0 {
		port = gitPort(tail[colon+1:])
		if open < 0 && (port || colon == len(tail)-1) {
			host = host[:colon]
		}
	}
	if colon := strings.IndexByte(host, ':'); !port && colon >= 0 && gitPort(host[colon+1:]) {
		host = host[:colon]
	}
	return host[strings.LastIndexByte(host, '@')+1:]
}

func gitPort(s string) bool {
	digits := strings.TrimLeft(s, " \t\n\v\f\r")
	negative := strings.HasPrefix(digits, "-")
	if negative || strings.HasPrefix(digits, "+") {
		digits = digits[1:]
	}
	port, err := strconv.ParseUint(digits, 10, 16)
	return err == nil && (!negative || port == 0)
}

func curlHost(address string) string {
	authority := address
	if scheme := urlSchemeLength(address); scheme > 0 && strings.HasPrefix(address[scheme:], ":/") {
		authority = strings.TrimLeft(address[scheme+1:], "/")
		if len(address)-scheme-1-len(authority) > 3 {
			return ""
		}
	}
	if end := strings.IndexAny(authority, "/?#"); end >= 0 {
		authority = authority[:end]
	}
	host, _, _ := strings.Cut(authority[strings.IndexByte(authority, '@')+1:], ":")
	return percentDecoded(host)
}

func percentDecoded(s string) string {
	var decoded strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if b, err := hex.DecodeString(s[i+1 : i+3]); err == nil && b[0] != 0 {
				decoded.WriteByte(b[0])
				i += 2
				continue
			}
		}
		decoded.WriteByte(s[i])
	}
	return decoded.String()
}
