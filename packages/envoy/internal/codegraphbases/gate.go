package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
)

// ImageEngine returns the engine hash computed by the consumer image with its proposed environment.
func ImageEngine(ctx context.Context, image, envFile string) (string, error) {
	if image == "" || strings.HasPrefix(image, "-") || envFile == "" {
		return "", errors.New("an image and an environment file are required")
	}
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--env-file", envFile, "--entrypoint", "codegraph", image, "base", "engine-id")
	body, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("compute engine in image %q: %w", image, err)
	}
	var identity EngineID
	if err := decodeStoreRecord(body, &identity); err != nil {
		return "", fmt.Errorf("read image engine identity: %w", err)
	}
	if !ValidEngineHash(identity.Hash) || len(identity.Engine) == 0 || identity.Engine[0] != '{' {
		return "", errors.New("image returned an invalid engine identity")
	}
	return identity.Hash, nil
}

type readySource struct {
	branch       string
	repositoryID int64
	revision     int64
	conflict     bool
}

// Ready reports whether a live registration matches the requested engine and
// each repository listed in either bucket has a matching, up-to-date base in both.
func Ready(ctx context.Context, store Store, buckets BucketPair, engineHash string, client *lag.Client, out io.Writer) error {
	regions := buckets.Regions()
	if len(regions) != 2 || buckets[regions[0]] == "" || buckets[regions[1]] == "" || buckets[regions[0]] == buckets[regions[1]] {
		return errors.New("readiness requires two distinct buckets")
	}
	if !ValidEngineHash(engineHash) {
		return errors.New("readiness requires a valid engine hash")
	}
	if store.Client == nil || out == nil {
		return errors.New("readiness requires an object store and a result writer")
	}
	registration, err := readEngineRegistration(ctx, buckets, engineHash)
	if err != nil {
		return fmt.Errorf("engine registration: %w", err)
	}
	var failures []error
	sources := make(map[string]readySource)
	sourceErrors := make(map[string]error)
	for _, region := range regions {
		bucket := buckets[region]
		list, _, err := store.ReadSources(ctx, bucket)
		if err != nil {
			failure := fmt.Errorf("read sources in %s: %w", bucket, err)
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
		for _, region := range regions {
			bucket := buckets[region]
			var entry Entry
			var duration time.Duration
			err := sourceErrors[bucket]
			if err == nil && source.conflict {
				err = fmt.Errorf("source lists disagree about the repository ID or default branch at revision %d", source.revision)
			}
			if err == nil {
				entry, duration, err = readyBase(ctx, store, bucket, repo, source, registration, client, asOf)
			}
			if err != nil {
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

func readyBase(ctx context.Context, store Store, bucket, repo string, source readySource, registration engineRegistration, client *lag.Client, asOf time.Time) (Entry, time.Duration, error) {
	index, _, _, err := store.readIndex(ctx, bucket, repo, source.repositoryID, registration.Hash, indexReporting, "")
	if err != nil {
		return Entry{}, 0, fmt.Errorf("read index: %w", err)
	}
	if err := registration.checkIndexEngine(index.Engine); err != nil {
		return Entry{}, 0, err
	}
	entry, err := store.newestUsable(ctx, bucket, repo, source.repositoryID, index)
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

// NewestUsable reads the index and finds the newest listed generation in the bucket
// with both of its named object versions present and no withdrawal mark.
func (s Store) NewestUsable(ctx context.Context, bucket, repo string, repositoryID int64, hash string) (Entry, error) {
	index, _, _, err := s.readIndex(ctx, bucket, repo, repositoryID, hash, indexReporting, "")
	if err != nil {
		return Entry{}, fmt.Errorf("read index: %w", err)
	}
	return s.newestUsable(ctx, bucket, repo, repositoryID, index)
}

func (s Store) newestUsable(ctx context.Context, bucket, repo string, repositoryID int64, index Index) (Entry, error) {
	var unusable []error
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		if EntryWithdrawn(index, entry) {
			unusable = append(unusable, fmt.Errorf("generation %s withdrawn", entry.Generation))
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
