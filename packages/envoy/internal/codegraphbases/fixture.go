package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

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

// PublishFixture publishes a sealed generation to already authorized test buckets. A bucket without an
// index gets one only if it holds no seed receipt of the chain; with a receipt there, the index was lost,
// and that bucket is refused as UNKNOWN and gets nothing. The index is created only if it still does
// not exist: where another writer creates it first, that bucket is refused and its index is left as the
// other writer made it. The other buckets still publish.
func (c Consumer) PublishFixture(ctx context.Context, repo, engineStore, generation string, row *Engine) (FixturePublication, error) {
	if !ValidGeneration(generation) || (repo != "" && !ValidRepo(repo)) {
		return FixturePublication{}, errors.New("invalid test generation or repository")
	}
	if err := ctx.Err(); err != nil {
		return FixturePublication{}, err
	}
	engineStore, err := FixtureEngineRoot(engineStore)
	if err != nil {
		return FixturePublication{}, err
	}
	if repo == "" {
		repos, err := engineRepos(engineStore, true)
		if err != nil {
			return FixturePublication{}, fmt.Errorf("enumerate sealed fixture repositories: %w", err)
		}
		if len(repos) == 0 {
			return FixturePublication{}, fmt.Errorf("UNKNOWN: no repository subtrees enumerated under %s", engineStore)
		}
		var matches []string
		for _, candidate := range repos {
			if err := ctx.Err(); err != nil {
				return FixturePublication{}, err
			}
			bases := filepath.Join(engineStore, candidate, "bases")
			generations, err := generationDirs(bases)
			if err != nil {
				return FixturePublication{}, err
			}
			if slices.Contains(generations, generation) {
				matches = append(matches, candidate)
			}
		}
		if len(matches) != 1 {
			return FixturePublication{}, fmt.Errorf("expected one sealed generation named %s under the engine store, found %d", generation, len(matches))
		}
		repo = matches[0]
	}
	bases, err := marksBaseDir(engineStore, repo)
	if err != nil {
		return FixturePublication{}, err
	}
	dir := filepath.Join(bases, generation)
	if _, err := storeDirectory(dir); err != nil {
		return FixturePublication{}, err
	}
	archive, err := PrepareGeneration(ctx, dir)
	if err != nil {
		return FixturePublication{}, err
	}
	defer archive.Close()
	manifest := archive.manifest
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
	kind := "full"
	if manifest.Parent != nil {
		kind = "update"
	}
	entry := Entry{
		RepositoryID: manifest.RepositoryID,
		Generation:   generation,
		Parent:       manifest.Parent,
		Commit:       manifest.Commit,
		Tree:         manifest.Tree,
		Created:      time.Now().UTC(),
		Run:          "fixture-" + generation,
		RunSequence:  1,
		Kind:         kind,
	}
	var engine Engine
	listed := make(map[string]bool, len(c.Buckets))
	missing := make(map[string]bool, len(c.Buckets))
	for _, region := range c.Buckets.Regions() {
		index, _, err := c.Objects.ReadIndex(ctx, c.Buckets[region], repo, manifest.RepositoryID, hash)
		if errors.Is(err, storage.ErrObjectNotExist) {
			missing[region] = true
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
			listed[region] = listed[region] || earlier.Generation == generation
		}
		for _, retired := range index.Retired {
			if retired.RunSequence >= entry.RunSequence {
				entry.RunSequence = retired.RunSequence + 1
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
	var failures []error
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		recordSeed := func(ctx context.Context) error {
			return c.Objects.writeSeedReceipt(ctx, bucket, repo, entry.RepositoryID, hash, generation)
		}
		result := "upload"
		var err error
		if missing[region] {
			// A seed receipt beside a missing index means the index was lost, and a new index would
			// hide that loss from initialize-index (ruling 104).
			var receipts map[string]string
			receipts, err = c.Objects.ReadSeedReceipts(ctx, bucket, repo, entry.RepositoryID, hash)
			if err == nil && len(receipts) != 0 {
				err = errors.New("UNKNOWN: the index is missing beside a seed receipt")
			}
		} else if listed[region] {
			// The index already lists the generation, so publication appends nothing and runs no hook.
			err = recordSeed(ctx)
		}
		if err == nil {
			// Only a bucket found with neither an index nor a seed receipt gets a new index.
			result, _, err = c.Objects.publishGeneration(ctx, bucket, repo, engine, entry, missing[region], recordSeed, func() (Entry, error) {
				return c.Objects.uploadPrepared(ctx, bucket, repo, engine, entry, archive)
			})
			if errors.Is(err, errIndexCreateLost) {
				err = fmt.Errorf("another writer created the chain's index during this first seed; run the fixture again with a new generation: %w", err)
			}
		}
		publication.Buckets[region] = result
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
		}
	}
	return publication, errors.Join(failures...)
}

// FixtureEngineRoot rejects parent components and trims trailing separators and dot components without filesystem access.
func FixtureEngineRoot(path string) (string, error) {
	const separator = string(filepath.Separator)
	parts := strings.Split(path, separator)
	if slices.Contains(parts, "..") {
		return "", fmt.Errorf("%w: engine store %q contains a parent component", ErrObjectIntegrity, path)
	}
	for len(parts) > 1 {
		last := parts[len(parts)-1]
		if last != "" && last != "." {
			break
		}
		parts = parts[:len(parts)-1]
	}
	root := strings.Join(parts, separator)
	if root == "" && strings.HasPrefix(path, separator) {
		return separator, nil
	}
	return root, nil
}

type seedReceipt struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repositoryId"`
	Engine       string `json:"engine"`
	Generation   string `json:"generation"`
}

func seedReceiptPrefix(repo string, repositoryID int64, engine string) (string, error) {
	prefix, err := engineObjectPrefix(repo, repositoryID, engine)
	if err != nil {
		return "", err
	}
	return prefix + "seed-receipts/", nil
}

// writeSeedReceipt records, create-only, that a fixture seeded generation into the chain in bucket.
// An existing receipt must carry the same identity.
func (s Store) writeSeedReceipt(ctx context.Context, bucket, repo string, repositoryID int64, engine, generation string) error {
	prefix, err := seedReceiptPrefix(repo, repositoryID, engine)
	if err != nil {
		return err
	}
	name := prefix + generation + ".json"
	want := seedReceipt{Repo: repo, RepositoryID: repositoryID, Engine: engine, Generation: generation}
	err = s.writeStoreJSON(ctx, bucket, name, generationCondition(0), want)
	if !storePreconditionFailed(err) {
		return err
	}
	existing, _, err := readStoreJSON[seedReceipt](ctx, s, bucket, name)
	if err != nil {
		return err
	}
	if existing != want {
		return fmt.Errorf("%w: seed receipt gs://%s/%s has a different identity", ErrObjectIntegrity, bucket, name)
	}
	return nil
}

// ReadSeedReceipts returns the generation named by each durable fixture receipt.
func (s Store) ReadSeedReceipts(ctx context.Context, bucket, repo string, repositoryID int64, engine string) (map[string]string, error) {
	prefix, err := seedReceiptPrefix(repo, repositoryID, engine)
	if err != nil {
		return nil, err
	}
	receipts := make(map[string]string)
	objects := s.Client.Bucket(bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	for {
		attrs, err := objects.Next()
		if errors.Is(err, iterator.Done) {
			return receipts, nil
		}
		if err != nil {
			return nil, fmt.Errorf("list seed receipts under gs://%s/%s: %w", bucket, prefix, err)
		}
		name := "gs://" + bucket + "/" + attrs.Name
		leaf, underPrefix := strings.CutPrefix(attrs.Name, prefix)
		generation, jsonFile := strings.CutSuffix(leaf, ".json")
		if !underPrefix || !jsonFile || !ValidGeneration(generation) || attrs.Generation <= 0 {
			return nil, fmt.Errorf("%w: invalid seed receipt key or version for %s", ErrObjectIntegrity, name)
		}
		receipt, _, err := readStoreJSONVersion[seedReceipt](ctx, s, bucket, attrs.Name, attrs.Generation)
		if err != nil {
			return nil, err
		}
		want := seedReceipt{Repo: repo, RepositoryID: repositoryID, Engine: engine, Generation: generation}
		if receipt != want {
			return nil, fmt.Errorf("%w: seed receipt %s has a different identity", ErrObjectIntegrity, name)
		}
		receipts[name] = generation
	}
}

// WithdrawFixture marks a named test generation in each authorized test bucket. A bucket without an
// index gets none and fails with storage.ErrObjectNotExist; the other buckets still record the withdrawal.
func (c Consumer) WithdrawFixture(ctx context.Context, repo, engine, generation string) error {
	chain, err := c.findFixture(ctx, repo, engine, generation)
	if err != nil {
		return err
	}
	var failures []error
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		if err := c.Objects.WithdrawFromExistingIndex(ctx, bucket, chain.repo, chain.repositoryID, chain.engine, generation); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
		}
	}
	return errors.Join(failures...)
}

type fixtureChain struct {
	repo         string
	repositoryID int64
	engine       Engine
}

func (c Consumer) findFixture(ctx context.Context, repo, engine, generation string) (fixtureChain, error) {
	if !ValidGeneration(generation) || (repo != "" && !ValidRepo(repo)) || (engine != "" && !ValidEngineHash(engine)) {
		return fixtureChain{}, errors.New("invalid generation, repo or engine for withdrawal")
	}
	var repositoryID int64
	prefix := "v1/"
	if repo != "" {
		var err error
		repositoryID, err = c.fixtureRepositoryID(ctx, repo)
		if err != nil {
			return fixtureChain{}, err
		}
		prefix, err = RepositoryObjectPrefix("", repo, repositoryID)
		if err != nil {
			return fixtureChain{}, err
		}
		prefix += "engines/"
	}
	var found fixtureChain
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		if repo != "" && engine != "" {
			index, _, err := c.Objects.ReadIndex(ctx, bucket, repo, repositoryID, engine)
			if errors.Is(err, storage.ErrObjectNotExist) {
				continue
			}
			if err != nil {
				return fixtureChain{}, err
			}
			return fixtureChain{repo, repositoryID, index.Engine}, nil
		}
		objects := c.Objects.Client.Bucket(bucket).Objects(ctx, &storage.Query{
			Prefix: prefix, MatchGlob: "v1/*/*/*/repositories/*/engines/*/index.json",
		})
		for {
			attrs, err := objects.Next()
			if errors.Is(err, iterator.Done) {
				break
			}
			if err != nil {
				return fixtureChain{}, fmt.Errorf("list fixture indexes in %s: %w", bucket, err)
			}
			candidateRepo, candidateID, candidateEngine, ok := fixtureIndexIdentity(attrs.Name)
			if !ok || !strings.HasPrefix(attrs.Name, prefix) || (engine != "" && engine != candidateEngine) {
				continue
			}
			index, _, err := c.Objects.ReadIndex(ctx, bucket, candidateRepo, candidateID, candidateEngine)
			if err != nil {
				return fixtureChain{}, err
			}
			if !slices.ContainsFunc(index.Entries, func(entry Entry) bool { return entry.Generation == generation }) {
				continue
			}
			if found.repo != "" {
				if found.repo != candidateRepo || found.repositoryID != candidateID || found.engine.Hash != candidateEngine {
					return fixtureChain{}, errors.New("generation matches more than one repository and engine")
				}
				if found.engine.Release != index.Engine.Release || !maps.Equal(found.engine.Settings, index.Engine.Settings) {
					return fixtureChain{}, errors.New("regional indexes disagree on the fixture engine row")
				}
			}
			found = fixtureChain{candidateRepo, candidateID, index.Engine}
		}
	}
	if found.repo == "" {
		return fixtureChain{}, fmt.Errorf("no index found for generation %s", generation)
	}
	return found, nil
}

func (c Consumer) fixtureRepositoryID(ctx context.Context, repo string) (int64, error) {
	var id int64
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		list, _, err := c.Objects.ReadSources(ctx, bucket)
		if errors.Is(err, storage.ErrObjectNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		source, listed := sourceByRepo(list, repo)
		if !listed {
			continue
		}
		if id != 0 && id != source.RepositoryID {
			return 0, fmt.Errorf("regional test source lists disagree on the repository ID for %s", repo)
		}
		id = source.RepositoryID
	}
	if id == 0 {
		return 0, fmt.Errorf("%s is not in the test source list", repo)
	}
	return id, nil
}

func fixtureIndexIdentity(name string) (repo string, id int64, engine string, ok bool) {
	parts := strings.Split(name, "/")
	if len(parts) != 9 {
		return "", 0, "", false
	}
	id, err := strconv.ParseInt(parts[5], 10, 64)
	if err != nil {
		return "", 0, "", false
	}
	repo, engine = strings.Join(parts[1:4], "/"), parts[7]
	canonical, err := IndexObjectName(repo, id, engine)
	return repo, id, engine, err == nil && name == canonical
}
