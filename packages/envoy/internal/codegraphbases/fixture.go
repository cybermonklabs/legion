package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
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
	var sequenceFloor int64
	regions := c.Buckets.Regions()
	published := make(map[string]bool, len(regions))
	listed := make(map[string][]Entry, len(regions))
	var existingSequence int64
	recordPublished := func(region string, sequence int64) error {
		if existingSequence != 0 && existingSequence != sequence {
			return fmt.Errorf("%w: generation %s has conflicting index sequences %d and %d in the fixture inventory", ErrObjectIntegrity, generation, existingSequence, sequence)
		}
		existingSequence = sequence
		published[region] = true
		return nil
	}
	for _, region := range regions {
		index, _, err := c.Objects.ReadIndex(ctx, c.Buckets[region], repo, manifest.RepositoryID, hash)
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
			sequenceFloor = max(sequenceFloor, earlier.RunSequence)
			if earlier.Generation == generation {
				if earlier.Commit != entry.Commit || earlier.Tree != entry.Tree {
					return FixturePublication{}, fmt.Errorf("generation %s has different published contents in %s", generation, region)
				}
				if err := recordPublished(region, earlier.RunSequence); err != nil {
					return FixturePublication{}, err
				}
				listed[region] = append(listed[region], earlier)
			}
		}
		for _, retired := range index.Retired {
			sequenceFloor = max(sequenceFloor, retired.RunSequence)
			if retired.Generation == generation {
				if err := recordPublished(region, retired.RunSequence); err != nil {
					return FixturePublication{}, err
				}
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
	entry.RunSequence = existingSequence
	if entry.RunSequence == 0 {
		if sequenceFloor == math.MaxInt64 {
			return FixturePublication{}, errors.New("fixture run sequence is exhausted")
		}
		entry.RunSequence = sequenceFloor + 1
	}
	publication := FixturePublication{Generation: generation, Engine: hash, Repo: repo, Buckets: make(map[string]string, len(c.Buckets))}
	archive, err := PrepareGeneration(ctx, dir)
	if err != nil {
		return publication, err
	}
	defer archive.Close()
	for _, region := range regions {
		bucket := c.Buckets[region]
		for _, earlier := range listed[region] {
			if err := c.Objects.verifyIndexedFixture(ctx, bucket, earlier, archive); err != nil {
				return publication, fmt.Errorf("verify indexed fixture %s in %s: %w", generation, bucket, err)
			}
		}
	}
	var failures []error
	for _, region := range regions {
		bucket := c.Buckets[region]
		result := "skipped"
		var err error
		recordSeed := func(ctx context.Context) error {
			return c.Objects.writeSeedReceipt(ctx, bucket, repo, entry.RepositoryID, hash, generation)
		}
		if published[region] {
			err = recordSeed(ctx)
			if err != nil {
				result = "upload"
			}
		} else {
			result, _, err = c.Objects.publishGeneration(ctx, bucket, repo, engine, entry, true, recordSeed, func() (Entry, error) {
				return c.Objects.uploadPrepared(ctx, bucket, repo, engine, entry, archive, true)
			})
			if err == nil && result != "ok" {
				err = fmt.Errorf("publication %s without indexing the requested seed generation %s", result, generation)
			}
		}
		publication.Buckets[region] = result
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
		}
	}
	return publication, errors.Join(failures...)
}

func (s Store) readMatchingFixtureObject(ctx context.Context, bucket, name string, expected Digest) (ObjectRef, error) {
	object, err := s.bucketObject(bucket, name)
	if err != nil {
		return ObjectRef{}, err
	}
	attrs, err := object.Attrs(ctx)
	if err != nil {
		return ObjectRef{}, fmt.Errorf("read metadata for fixture gs://%s/%s: %w", bucket, name, err)
	}
	if attrs.Name != name || attrs.Size != expected.Size {
		return ObjectRef{}, fmt.Errorf("%w: fixture gs://%s/%s metadata reports name %q and %d bytes, expected %d bytes", ErrObjectIntegrity, bucket, name, attrs.Name, attrs.Size, expected.Size)
	}
	ref := ObjectRef{Object: name, ObjectGeneration: attrs.Generation, Size: expected.Size, SHA256: expected.SHA256}
	if err := validateObjectRef(ref, name); err != nil {
		return ObjectRef{}, err
	}
	if err := s.verifyFixtureObject(ctx, bucket, ref); err != nil {
		return ObjectRef{}, err
	}
	return ref, nil
}

func (s Store) verifyIndexedFixture(ctx context.Context, bucket string, entry Entry, prepared *PreparedGeneration) error {
	if err := compareDigest("sealed database", entry.Raw, prepared.raw); err != nil {
		return err
	}
	for _, object := range []struct {
		ref    ObjectRef
		digest Digest
	}{
		{entry.Manifest, prepared.manifestFile.digest},
		{entry.Database, prepared.compressed.digest},
	} {
		if err := compareDigest(object.ref.Object, object.ref.digest(), object.digest); err != nil {
			return err
		}
		if err := s.verifyFixtureObject(ctx, bucket, object.ref); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) verifyFixtureObject(ctx context.Context, bucket string, ref ObjectRef) (err error) {
	reader, err := s.exactReader(ctx, bucket, ref)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(reader, ref.Size+1))
	if err != nil {
		return fmt.Errorf("read fixture gs://%s/%s generation %d: %w", bucket, ref.Object, ref.ObjectGeneration, err)
	}
	return compareDigest(ref.Object, ref.digest(), Digest{Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))})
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

// WithdrawFixture marks a named test generation in each authorized test bucket.
func (c Consumer) WithdrawFixture(ctx context.Context, repo, engine, generation string) error {
	chain, err := c.findFixture(ctx, repo, engine, generation)
	if err != nil {
		return err
	}
	var failures []error
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		if err := c.Objects.Withdraw(ctx, bucket, chain.repo, chain.repositoryID, chain.engine, generation); err != nil {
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
