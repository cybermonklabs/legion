package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
)

// FixturePublication is a test generation's result in each regional bucket.
type FixturePublication struct {
	Generation string            `json:"generation"`
	Engine     string            `json:"engine"`
	Repo       string            `json:"repo"`
	Buckets    map[string]string `json:"buckets"`
}

// PublishFixture publishes a sealed generation to already authorized test buckets.
func (c Consumer) PublishFixture(ctx context.Context, repo, engineStore, generation string, row *Engine) (FixturePublication, error) {
	if !ValidGeneration(generation) || (repo != "" && !ValidRepo(repo)) {
		return FixturePublication{}, errors.New("invalid test generation or repository")
	}
	if repo == "" {
		matches, err := filepath.Glob(filepath.Join(engineStore, "*", "*", "*", "bases", generation, "manifest.json"))
		if err != nil || len(matches) != 1 {
			return FixturePublication{}, fmt.Errorf("expected one sealed generation named %s under the engine store, found %d", generation, len(matches))
		}
		manifest, err := readJSONFile[Manifest](matches[0])
		if err != nil {
			return FixturePublication{}, err
		}
		repo = manifest.Repo
		if !ValidRepo(repo) {
			return FixturePublication{}, errors.New("invalid repository in sealed generation")
		}
	}
	dir := filepath.Join(engineStore, repo, "bases", generation)
	manifest, entry, err := fixtureEntry(dir, "fixture-"+generation, 1)
	if err != nil {
		return FixturePublication{}, err
	}
	if manifest.Repo != repo || manifest.Generation != generation {
		return FixturePublication{}, errors.New("sealed generation does not match the requested repository and generation")
	}
	hash, err := ManifestEngineHash(manifest.Engine)
	if err != nil {
		return FixturePublication{}, err
	}
	if row != nil && row.Hash != hash {
		return FixturePublication{}, fmt.Errorf("engine row hash %q does not match sealed generation engine %s", row.Hash, hash)
	}
	var engine Engine
	for _, region := range c.Buckets.Regions() {
		index, _, err := c.Objects.ReadIndex(ctx, c.Buckets[region], repo, hash)
		if errors.Is(err, storage.ErrObjectNotExist) {
			continue
		}
		if err != nil {
			return FixturePublication{}, err
		}
		if engine.Hash == "" {
			engine = index.Engine
		} else if engine.Release != index.Engine.Release || !maps.Equal(engine.Settings, index.Engine.Settings) {
			return FixturePublication{}, errors.New("regional indexes disagree on the fixture engine row")
		}
		for _, earlier := range index.Entries {
			if earlier.RunSequence >= entry.RunSequence {
				entry.RunSequence = earlier.RunSequence + 1
			}
		}
	}
	if engine.Hash == "" && row != nil {
		engine = *row
	}
	if engine.Hash == "" {
		return FixturePublication{}, errors.New("the first fixture publication requires --engine-row")
	}
	if engine.Release == "" || engine.Settings == nil {
		return FixturePublication{}, errors.New("fixture engine row requires a release and settings object")
	}
	publication := FixturePublication{Generation: generation, Engine: hash, Repo: repo, Buckets: make(map[string]string, len(c.Buckets))}
	archive, err := PrepareGeneration(ctx, dir)
	if err != nil {
		return publication, err
	}
	defer archive.Close()
	var failures []error
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		result, _, err := c.Objects.PublishPreparedGeneration(ctx, bucket, repo, engine, entry, archive, nil)
		publication.Buckets[region] = result
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
		}
	}
	return publication, errors.Join(failures...)
}

// WithdrawFixture marks a named test generation in each authorized test bucket.
func (c Consumer) WithdrawFixture(ctx context.Context, repo, engine, generation string) error {
	selectedRepo, selectedEngine, err := c.findFixture(ctx, repo, engine, generation)
	if err != nil {
		return err
	}
	var failures []error
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		if err := c.Objects.Withdraw(ctx, bucket, selectedRepo, selectedEngine, generation); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
		}
	}
	return errors.Join(failures...)
}

func (c Consumer) findFixture(ctx context.Context, repo, engine, generation string) (string, Engine, error) {
	if !ValidGeneration(generation) || (repo != "" && !ValidRepo(repo)) || (engine != "" && !ValidEngineHash(engine)) {
		return "", Engine{}, errors.New("invalid generation, repo or engine for withdrawal")
	}
	var foundRepo string
	var found Engine
	var failures []error
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		prefix := "v1/"
		if repo != "" {
			prefix += repo + "/engines/"
		}
		if repo != "" && engine != "" {
			index, _, err := c.Objects.ReadIndex(ctx, bucket, repo, engine)
			if err == nil {
				return repo, index.Engine, nil
			}
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
			continue
		}
		objects := c.Objects.Client.Bucket(bucket).Objects(ctx, &storage.Query{Prefix: prefix, MatchGlob: "v1/*/*/*/engines/*/index.json"})
		for {
			attrs, err := objects.Next()
			if errors.Is(err, iterator.Done) {
				break
			}
			if err != nil {
				return "", Engine{}, err
			}
			parts := strings.Split(attrs.Name, "/")
			if len(parts) != 7 || parts[4] != "engines" || parts[6] != "index.json" || (engine != "" && parts[5] != engine) {
				continue
			}
			candidateRepo := strings.Join(parts[1:4], "/")
			index, _, err := c.Objects.ReadIndex(ctx, bucket, candidateRepo, parts[5])
			if err != nil {
				return "", Engine{}, err
			}
			for _, item := range index.Entries {
				if item.Generation == generation {
					if foundRepo != "" && (foundRepo != candidateRepo || found.Hash != index.Engine.Hash) {
						return "", Engine{}, errors.New("generation matches more than one repository and engine")
					}
					foundRepo, found = candidateRepo, index.Engine
				}
			}
		}
	}
	if foundRepo == "" {
		return "", Engine{}, errors.Join(fmt.Errorf("no index found for generation %s", generation), errors.Join(failures...))
	}
	return foundRepo, found, nil
}
