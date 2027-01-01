package codegraphbases

import (
	"bufio"
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
)

// ImageIdentity is the engine that a consumer image computes under its proposed environment.
// Release is the release tag of the engine's CLI version (v followed by the descriptor's cli).
// Ready runs the image again with the registered settings in place of the consumer's CODEGRAPH_
// variables, so it accepts only an identity that ImageEngine returned.
type ImageIdentity struct {
	Hash        string
	Release     string
	image       string
	environment []string
}

// ImageEngine returns the engine identity computed by the consumer image with its proposed environment.
func ImageEngine(ctx context.Context, image, envFile string) (ImageIdentity, error) {
	if image == "" || strings.HasPrefix(image, "-") || envFile == "" {
		return ImageIdentity{}, errors.New("an image and an environment file are required")
	}
	environment, err := consumerEnvironment(envFile)
	if err != nil {
		return ImageIdentity{}, err
	}
	identity, err := runImageEngine(ctx, image, envFile)
	if err != nil {
		return ImageIdentity{}, err
	}
	identity.image, identity.environment = image, environment
	return identity, nil
}

func runImageEngine(ctx context.Context, image, envFile string) (ImageIdentity, error) {
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--env-file", envFile, "--entrypoint", "codegraph", image, "base", "engine-id")
	body, err := cmd.Output()
	if err != nil {
		return ImageIdentity{}, fmt.Errorf("compute engine in image %q: %w", image, err)
	}
	var identity EngineID
	if err := decodeStoreRecord(body, &identity); err != nil {
		return ImageIdentity{}, fmt.Errorf("read image engine identity: %w", err)
	}
	if !ValidEngineHash(identity.Hash) || len(identity.Engine) == 0 || identity.Engine[0] != '{' {
		return ImageIdentity{}, errors.New("image returned an invalid engine identity")
	}
	var descriptor struct {
		CLI string `json:"cli"`
	}
	if err := jsonv2.Unmarshal(identity.Engine, &descriptor); err != nil {
		return ImageIdentity{}, fmt.Errorf("read image engine descriptor: %w", err)
	}
	if descriptor.CLI == "" {
		return ImageIdentity{}, errors.New("image engine identity has no CLI version")
	}
	return ImageIdentity{Hash: identity.Hash, Release: "v" + descriptor.CLI}, nil
}

func consumerEnvironment(envFile string) ([]string, error) {
	file, err := os.Open(envFile)
	if err != nil {
		return nil, fmt.Errorf("read consumer environment file: %w", err)
	}
	defer file.Close()
	var kept []string
	scanner := bufio.NewScanner(file)
	for number := 1; scanner.Scan(); number++ {
		raw := scanner.Bytes()
		if !utf8.Valid(raw) {
			return nil, fmt.Errorf("consumer environment file line %d is not valid UTF-8", number)
		}
		if number == 1 {
			raw = bytes.TrimPrefix(raw, []byte("\uFEFF"))
		}
		line := strings.TrimLeftFunc(string(raw), unicode.IsSpace)
		if line == "" || line[0] == '#' {
			continue
		}
		key, _, _ := strings.Cut(line, "=")
		switch {
		case key == "":
			return nil, fmt.Errorf("consumer environment file line %d has no variable name", number)
		case strings.ContainsAny(key, " \t"):
			return nil, fmt.Errorf("consumer environment file line %d: the variable name contains whitespace", number)
		case !strings.HasPrefix(key, "CODEGRAPH_"):
			kept = append(kept, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read consumer environment file: %w", err)
	}
	return kept, nil
}

func (i ImageIdentity) matchRegistration(ctx context.Context, registration engineRegistration) error {
	if i.Release != registration.Release {
		return fmt.Errorf("image engine release %q does not match registration release %q", i.Release, registration.Release)
	}
	if i.image == "" {
		return errors.New("the settings check needs the image identity that ImageEngine returns")
	}
	registered, err := i.engineWithSettings(ctx, registration.Settings)
	if err != nil {
		return fmt.Errorf("run the image with the registered settings: %w", err)
	}
	if registered.Hash != i.Hash || registered.Hash != registration.Hash {
		return fmt.Errorf("the registered settings give engine %s in image %q, but the consumer environment gives %s and the registration names %s",
			registered.Hash, i.image, i.Hash, registration.Hash)
	}
	if registered.Release != registration.Release {
		return fmt.Errorf("image engine release %q under the registered settings does not match registration release %q", registered.Release, registration.Release)
	}
	return nil
}

func (i ImageIdentity) engineWithSettings(ctx context.Context, settings []string) (identity ImageIdentity, err error) {
	dir, err := os.MkdirTemp("", "codegraph-bases-ready-")
	if err != nil {
		return ImageIdentity{}, fmt.Errorf("create the registered environment directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the registered environment directory: %w", removeErr))
		}
	}()
	var content strings.Builder
	content.WriteString("# registered engine settings\n")
	for _, line := range slices.Concat(settings, i.environment) {
		content.WriteString(line)
		if strings.HasSuffix(line, "\r") {
			content.WriteString("\r")
		}
		content.WriteString("\n")
	}
	envFile := filepath.Join(dir, "registered.env")
	if err := os.WriteFile(envFile, []byte(content.String()), 0o600); err != nil {
		return ImageIdentity{}, fmt.Errorf("write the registered environment file: %w", err)
	}
	return runImageEngine(ctx, i.image, envFile)
}

type readySource struct {
	branch       string
	repositoryID int64
	revision     int64
	conflict     bool
}

// Ready reports whether a live registration matches the image's engine identity and
// each repository listed in either bucket has a matching, up-to-date base in both.
func Ready(ctx context.Context, store Store, buckets BucketPair, image ImageIdentity, client *lag.Client, out io.Writer) error {
	regions := buckets.Regions()
	if len(regions) != 2 || buckets[regions[0]] == "" || buckets[regions[1]] == "" || buckets[regions[0]] == buckets[regions[1]] {
		return errors.New("readiness requires two distinct buckets")
	}
	if !ValidEngineHash(image.Hash) {
		return errors.New("readiness requires a valid engine hash")
	}
	if store.Client == nil || out == nil {
		return errors.New("readiness requires an object store and a result writer")
	}
	registration, err := readEngineRegistration(ctx, buckets, image.Hash)
	if err != nil {
		return fmt.Errorf("engine registration: %w", err)
	}
	if err := image.matchRegistration(ctx, registration); err != nil {
		return fmt.Errorf("engine registration: %w", err)
	}
	var failures []error
	sources := make(map[string]readySource)
	sourceErrors := make(map[string]error)
	for _, region := range regions {
		bucket := buckets[region]
		list, _, err := store.ReadSources(ctx, bucket)
		if err != nil {
			failure := fmt.Errorf("read sources in %s: %w", bucket, OneLine(err))
			failures = append(failures, failure)
			sourceErrors[bucket] = failure
			continue
		}
		for _, source := range list.Sources {
			prior, seen := sources[source.Repo]
			switch {
			case !seen || list.Revision > prior.revision:
				sources[source.Repo] = readySource{branch: source.DefaultBranch, repositoryID: source.RepositoryID, revision: list.Revision}
			case list.Revision == prior.revision && (source.DefaultBranch != prior.branch || source.RepositoryID != prior.repositoryID):
				prior.conflict = true
				sources[source.Repo] = prior
			}
		}
	}
	if len(sources) == 0 {
		return errors.Join(append(failures, errors.New("no listed repository for which to verify the engine"))...)
	}
	asOf := time.Now()
	for _, repo := range slices.Sorted(maps.Keys(sources)) {
		source := sources[repo]
		indexes, err := store.ReadRepositoryIndexes(ctx, buckets, repo, source.repositoryID, registration.Hash)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: read indexes: %w", repo, OneLine(err)))
		}
		for _, reason := range indexes.Withdrawals.Unread {
			failures = append(failures, errors.New(reason))
		}
		for _, region := range regions {
			bucket := buckets[region]
			var entry Entry
			var duration time.Duration
			err := sourceErrors[bucket]
			if err == nil && source.conflict {
				err = fmt.Errorf("source lists disagree about the repository ID or default branch at revision %d", source.revision)
			}
			if err == nil {
				entry, duration, err = readyBase(ctx, store, bucket, repo, source, registration, client, asOf, indexes)
			}
			if err != nil {
				err = OneLine(err)
				failures = append(failures, fmt.Errorf("%s in %s: %w", repo, bucket, err))
				_, err = fmt.Fprintf(out, "repo=%s bucket=%s status=not-ready reason=%q\n", repo, bucket, err.Error())
			} else {
				_, err = fmt.Fprintf(out, "repo=%s bucket=%s status=ready generation=%s lag=%s\n", repo, bucket, entry.Generation, duration)
			}
			if err != nil {
				return errors.Join(append(failures, fmt.Errorf("write readiness result: %w", err))...)
			}
		}
	}
	return errors.Join(failures...)
}

func readyBase(ctx context.Context, store Store, bucket, repo string, source readySource, registration engineRegistration, client *lag.Client, asOf time.Time, indexes RepositoryIndexes) (Entry, time.Duration, error) {
	index, err := indexes.usableIndex(bucket, repo, source.repositoryID)
	if err != nil {
		return Entry{}, 0, err
	}
	if err := registration.checkIndex(index.Engine); err != nil {
		return Entry{}, 0, err
	}
	entry, err := store.newestUsable(ctx, bucket, repo, source.repositoryID, index, indexes.Withdrawals)
	if err != nil {
		return Entry{}, 0, err
	}
	duration, err := client.Behind(ctx, repo, source.repositoryID, source.branch, entry.Commit, asOf)
	if err != nil {
		return Entry{}, 0, fmt.Errorf("read lag for generation %s: %w", entry.Generation, err)
	}
	if duration >= lag.Window {
		return Entry{}, 0, fmt.Errorf("generation %s has branch lag %s", entry.Generation, duration)
	}
	return entry, duration, nil
}

// Withdrawals is the withdrawal set of one repository that a consumer reading every
// bucket's index honours. Unread holds one typed reason for each index object that
// was read only partly or could not be read.
type Withdrawals struct {
	listed map[string][]string
	Unread []string
}

// Withdrawn reports whether a parsed withdrawal in any index read lists the generation.
func (w Withdrawals) Withdrawn(generation string) bool {
	return len(w.listed[generation]) != 0
}

// ListedBy returns the sorted gs:// names of the index objects whose parsed
// withdrawals list the generation.
func (w Withdrawals) ListedBy(generation string) []string {
	by := slices.Clone(w.listed[generation])
	slices.Sort(by)
	return by
}

// BucketIndexRead is one consumer read of a bucket's index. Index holds the entries
// and withdrawals that parsed, Complete reports that no listed entry was skipped, and
// Err is the read failure. ErrIndexPartial matches Err when the read failed after the
// consumer read body bytes; the withdrawals that parsed then still count. A read that
// skipped an entry has Complete false and may have a nil Err.
type BucketIndexRead struct {
	Index    Index
	Complete bool
	Err      error
	skipped  error
}

// RepositoryIndexes is one consumer read of a repository's index in each bucket,
// keyed by bucket name, and the withdrawal set that those reads give.
type RepositoryIndexes struct {
	Buckets     map[string]BucketIndexRead
	Withdrawals Withdrawals
}

// ReadRepositoryIndexes reads the repository's index once in each bucket, as prepare's
// selection does, and keeps each withdrawal that parsed, also from an index read only
// partly. The withdrawals and the entries of each index come from the same read.
func (s Store) ReadRepositoryIndexes(ctx context.Context, buckets BucketPair, repo string, repositoryID int64, hash string) (RepositoryIndexes, error) {
	name, err := IndexObjectName(repo, repositoryID, hash)
	if err != nil {
		return RepositoryIndexes{}, err
	}
	indexes := RepositoryIndexes{
		Buckets:     make(map[string]BucketIndexRead, len(buckets)),
		Withdrawals: Withdrawals{listed: make(map[string][]string)},
	}
	for _, region := range buckets.Regions() {
		bucket := buckets[region]
		if _, read := indexes.Buckets[bucket]; read {
			continue
		}
		read, err := s.readIndexEntries(ctx, bucket, repo, repositoryID, hash, indexConsumer, "")
		indexes.Buckets[bucket] = BucketIndexRead{Index: read.index, Complete: read.complete, Err: err, skipped: read.skipped}
		object := "gs://" + bucket + "/" + name
		switch {
		case errors.Is(err, ErrIndexPartial) || err == nil && !read.complete:
			reason := indexPartialReason{bucket: bucket, object: name}
			indexes.Withdrawals.Unread = append(indexes.Withdrawals.Unread, reason.typed())
		case errors.Is(err, storage.ErrObjectNotExist):
			continue
		case err != nil:
			indexes.Withdrawals.Unread = append(indexes.Withdrawals.Unread, "index-unreadable: "+object)
			continue
		}
		listed := make(map[string]bool)
		addIndexWithdrawals(listed, read.index)
		for id := range listed {
			indexes.Withdrawals.listed[id] = append(indexes.Withdrawals.listed[id], object)
		}
	}
	return indexes, nil
}

// NewestUsable finds the newest listed generation of the bucket's index read with both
// of its named object versions present and no parsed withdrawal in any index read.
func (s Store) NewestUsable(ctx context.Context, bucket, repo string, repositoryID int64, indexes RepositoryIndexes) (Entry, error) {
	index, err := indexes.usableIndex(bucket, repo, repositoryID)
	if err != nil {
		return Entry{}, err
	}
	return s.newestUsable(ctx, bucket, repo, repositoryID, index, indexes.Withdrawals)
}

func (r RepositoryIndexes) usableIndex(bucket, repo string, repositoryID int64) (Index, error) {
	read, found := r.Buckets[bucket]
	if !found {
		return Index{}, fmt.Errorf("read index: no read of the index in %s", bucket)
	}
	if read.Err != nil {
		return Index{}, fmt.Errorf("read index: %w", read.Err)
	}
	if !read.Complete {
		unknown := fmt.Errorf("read index: %w: index lists an entry that cannot be read, so the newest usable generation is UNKNOWN", ErrObjectIntegrity)
		if read.skipped != nil {
			unknown = fmt.Errorf("%w: %w", unknown, read.skipped)
		}
		return Index{}, unknown
	}
	name, err := IndexObjectName(repo, repositoryID, read.Index.Engine.Hash)
	if err != nil {
		return Index{}, fmt.Errorf("read index: %w", err)
	}
	for _, entry := range read.Index.Entries {
		if err := validateEntryObjects(repo, repositoryID, read.Index.Engine.Hash, entry); err != nil {
			return Index{}, fmt.Errorf("read index: read gs://%s/%s generation %s: %w", bucket, name, entry.Generation, err)
		}
	}
	return read.Index, nil
}

func (s Store) newestUsable(ctx context.Context, bucket, repo string, repositoryID int64, index Index, withdrawals Withdrawals) (Entry, error) {
	name, err := IndexObjectName(repo, repositoryID, index.Engine.Hash)
	if err != nil {
		return Entry{}, err
	}
	own := "gs://" + bucket + "/" + name
	var unusable []error
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		if withdrawals.Withdrawn(entry.Generation) || EntryWithdrawn(index, entry) {
			by := withdrawals.ListedBy(entry.Generation)
			if EntryWithdrawn(index, entry) && !slices.Contains(by, own) {
				by = append(by, own)
				slices.Sort(by)
			}
			unusable = append(unusable, fmt.Errorf("generation %s withdrawn by %s", entry.Generation, strings.Join(by, ", ")))
			continue
		}
		if err := s.CheckEntry(ctx, bucket, repo, repositoryID, index.Engine.Hash, entry); err != nil {
			if errors.Is(err, ErrObjectIntegrity) || !errors.Is(err, storage.ErrObjectNotExist) {
				return Entry{}, fmt.Errorf("check generation %s: %w", entry.Generation, err)
			}
			unusable = append(unusable, fmt.Errorf("generation %s: %w", entry.Generation, err))
			continue
		}
		return entry, nil
	}
	return Entry{}, errors.Join(append([]error{errors.New("no usable generation")}, unusable...)...)
}
