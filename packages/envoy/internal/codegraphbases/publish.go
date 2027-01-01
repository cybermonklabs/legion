package codegraphbases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/api/googleapi"
)

const storeCASRetries = 5

var publicationCRC = crc32.MakeTable(crc32.Castagnoli)

// ErrIndexCreateLost marks a create-only index write that failed its precondition: another writer
// created the index first. The error that carries it also wraps the HTTP 412, and its text names the
// bucket and index object but holds none of the storage client's error text.
var ErrIndexCreateLost = errors.New("another writer created the index first")

type indexCreateLostError struct {
	bucket, object string
	write          error
}

func (e *indexCreateLostError) Error() string {
	return fmt.Sprintf("another writer created index gs://%s/%s first", e.bucket, e.object)
}

func (e *indexCreateLostError) Unwrap() []error { return []error{ErrIndexCreateLost, e.write} }

// PublishSources writes the source list only if it is newer than the current revision.
func (s Store) PublishSources(ctx context.Context, bucket string, sources Sources) (bool, error) {
	if sources.Sources == nil {
		sources.Sources = []Source{}
	}
	if err := validateSources(sources); err != nil {
		return false, err
	}
	changed := false
	highestRevision := int64(-1)
	err := retryStoreCAS(func(afterWriteConflict bool) (bool, error) {
		current, generation, err := s.ReadSources(ctx, bucket)
		switch {
		case errors.Is(err, storage.ErrObjectNotExist):
			if highestRevision >= 0 {
				return false, fmt.Errorf("%w: source list unavailable after reading revision %d: %v", ErrObjectIntegrity, highestRevision, err)
			}
			if afterWriteConflict {
				return false, fmt.Errorf("%w: source list unavailable after a conditional write: %v", ErrObjectIntegrity, err)
			}
			generation = 0
		case err != nil:
			return false, err
		default:
			highestRevision = max(highestRevision, current.Revision)
			if sources.Revision <= highestRevision {
				return false, nil
			}
		}
		err = s.writeStoreJSON(ctx, bucket, SourcesObjectName, generationCondition(generation), sources)
		changed = err == nil
		return true, err
	})
	return changed, err
}

// WriteIndex compares against the version read by the caller. A match of zero creates a new index.
func (s Store) WriteIndex(ctx context.Context, bucket, repo string, repositoryID int64, index Index, matchGeneration int64) error {
	name, err := IndexObjectName(repo, repositoryID, index.Engine.Hash)
	if err != nil {
		return err
	}
	if matchGeneration < 0 {
		return fmt.Errorf("invalid index object generation %d", matchGeneration)
	}
	if err := validateIndexEntries(index, repositoryID); err != nil {
		return err
	}
	if err := validateIndexObjectNames(repo, repositoryID, index); err != nil {
		return err
	}
	if index.Engine.Settings == nil {
		index.Engine.Settings = map[string]string{}
	}
	if index.Entries == nil {
		index.Entries = []Entry{}
	}
	if index.Withdrawn == nil {
		index.Withdrawn = []string{}
	}
	if index.Retired == nil {
		index.Retired = []RetiredEntry{}
	}
	return s.writeStoreJSON(ctx, bucket, name, generationCondition(matchGeneration), index)
}

// UpdateIndex reapplies edit to a fresh index whenever a conditional write loses a race.
// An absent index is refused with storage.ErrObjectNotExist. An index that is absent on the reread
// after a lost conditional write existed before, so that refusal wraps ErrObjectIntegrity instead
// (ruling 104). The edit can return false to skip the write.
func (s Store) UpdateIndex(ctx context.Context, bucket, repo string, repositoryID int64, engine Engine, edit func(*Index) (bool, error)) error {
	return s.updateIndex(ctx, bucket, repo, repositoryID, engine, false, edit)
}

func (s Store) updateIndex(ctx context.Context, bucket, repo string, repositoryID int64, engine Engine, createIfMissing bool, edit func(*Index) (bool, error)) error {
	name, err := IndexObjectName(repo, repositoryID, engine.Hash)
	if err != nil {
		return err
	}
	return retryStoreCAS(func(afterWriteConflict bool) (bool, error) {
		index, generation, err := s.ReadIndex(ctx, bucket, repo, repositoryID, engine.Hash)
		if afterWriteConflict && errors.Is(err, storage.ErrObjectNotExist) {
			return false, initializedIndexError(err)
		}
		if createIfMissing && errors.Is(err, storage.ErrObjectNotExist) {
			index, generation, err = Index{Engine: engine}, 0, nil
		}
		if err != nil {
			return false, err
		}
		changed, err := edit(&index)
		if err != nil || !changed {
			return false, err
		}
		index.Engine.Hash = engine.Hash
		err = s.WriteIndex(ctx, bucket, repo, repositoryID, index, generation)
		if generation == 0 && storePreconditionFailed(err) {
			return false, &indexCreateLostError{bucket: bucket, object: name, write: err}
		}
		return true, err
	})
}

// InitializeIndex creates a canonical empty index only if the chain has no index or seed history in this bucket.
// Success requires a strict read of the existing or newly created index. When another writer creates the index
// between the first read and the create-only write, InitializeIndex returns an error that wraps ErrIndexCreateLost
// and the precondition failure, and writes nothing more; a rerun then reads that index as an existing one.
func (s Store) InitializeIndex(ctx context.Context, bucket, repo string, repositoryID int64, engine Engine) error {
	name, err := IndexObjectName(repo, repositoryID, engine.Hash)
	if err != nil {
		return err
	}
	_, err = s.ReadIndexForEngine(ctx, bucket, repo, repositoryID, engine)
	if errors.Is(err, storage.ErrObjectNotExist) {
		receipts, receiptErr := s.ReadSeedReceipts(ctx, bucket, repo, repositoryID, engine.Hash)
		if receiptErr != nil {
			return receiptErr
		}
		if len(receipts) != 0 {
			return fmt.Errorf("UNKNOWN: index missing in %s with existing seed receipt %s", bucket, slices.Sorted(maps.Keys(receipts))[0])
		}
		writeErr := s.WriteIndex(ctx, bucket, repo, repositoryID, Index{Engine: engine}, 0)
		if storePreconditionFailed(writeErr) {
			return &indexCreateLostError{bucket: bucket, object: name, write: writeErr}
		}
		if writeErr != nil {
			return writeErr
		}
		_, err = s.ReadIndexForEngine(ctx, bucket, repo, repositoryID, engine)
	}
	return err
}

// WithdrawFromExistingIndex records a generation ID, also one the index never listed, in an existing
// index. It never creates an index: a missing index returns storage.ErrObjectNotExist (spec v32 line 516).
// An index that vanishes after a lost conditional write is UNKNOWN (ruling 104): the error wraps
// ErrObjectIntegrity and not storage.ErrObjectNotExist.
func (s Store) WithdrawFromExistingIndex(ctx context.Context, bucket, repo string, repositoryID int64, engine Engine, generation string) error {
	if !ValidGeneration(generation) {
		return fmt.Errorf("invalid withdrawn generation %q", generation)
	}
	return s.UpdateIndex(ctx, bucket, repo, repositoryID, engine, func(index *Index) (bool, error) {
		changed := false
		if !slices.Contains(index.Withdrawn, generation) {
			index.Withdrawn = append(index.Withdrawn, generation)
			changed = true
		}
		for i := range index.Entries {
			if index.Entries[i].Generation == generation && !index.Entries[i].Withdrawn {
				index.Entries[i].Withdrawn = true
				changed = true
			}
		}
		return changed, nil
	})
}

// WriteRunResult creates the terminal receipt of one pod.
func (s Store) WriteRunResult(ctx context.Context, bucket, repo, engineHash string, result RunResult) error {
	name, err := RunResultObjectName(repo, result.RepositoryID, engineHash, result.Job, result.PodUID)
	if err != nil {
		return err
	}
	if err := validateRunResult(result); err != nil {
		return err
	}
	if result.Buckets == nil {
		result.Buckets = map[string]BucketResult{}
	}
	if result.Phases == nil {
		result.Phases = []RunPhase{}
	}
	return s.WriteReceipt(ctx, bucket, name, result)
}

// WriteListRunResult creates the terminal receipt for one pod of a tenant-wide list Job.
func (s Store) WriteListRunResult(ctx context.Context, bucket, run string, listRevision int64, result RunResult) error {
	name, err := ListRunResultObjectName(run, result.Job, result.PodUID)
	if err != nil {
		return err
	}
	if result.RepositoryID != 0 || result.Generation != "" || result.Parent != nil {
		return errors.New("list pod receipt cannot carry a repository identity or base generation")
	}
	receipt := ListRunResult{
		Run: run, ListRevision: listRevision, Job: result.Job, Attempt: result.Attempt,
		Cluster: result.Cluster, KubernetesServiceAccount: result.KubernetesServiceAccount,
		GoogleAccount: result.GoogleAccount, PodUID: result.PodUID, Buckets: result.Buckets,
		Outcome: result.Outcome, Phases: result.Phases, Bytes: result.Bytes, Reason: result.Reason,
	}
	if err := validateListRunResult(receipt); err != nil {
		return err
	}
	if receipt.Buckets == nil {
		receipt.Buckets = map[string]BucketResult{}
	}
	if receipt.Phases == nil {
		receipt.Phases = []RunPhase{}
	}
	return s.WriteReceipt(ctx, bucket, name, receipt)
}

// WriteReceipt creates a JSON object at a run receipt key and returns any duplicate error.
func (s Store) WriteReceipt(ctx context.Context, bucket, name string, receipt any) error {
	if !strings.HasPrefix(name, "runs/v1/") || !strings.HasSuffix(name, ".json") {
		return fmt.Errorf("invalid JSON receipt key %q", name)
	}
	return s.writeStoreJSON(ctx, bucket, name, generationCondition(0), receipt)
}

func retryStoreCAS(apply func(afterWriteConflict bool) (attemptedWrite bool, err error)) error {
	for attempt := 0; ; attempt++ {
		attemptedWrite, err := apply(attempt > 0)
		if !attemptedWrite || !storePreconditionFailed(err) || attempt == storeCASRetries {
			return err
		}
	}
}

func storePreconditionFailed(err error) bool {
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed
}

func generationCondition(generation int64) storage.Conditions {
	if generation == 0 {
		return storage.Conditions{DoesNotExist: true}
	}
	return storage.Conditions{GenerationMatch: generation}
}

func (s Store) writeStoreJSON(ctx context.Context, bucket, name string, condition storage.Conditions, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode gs://%s/%s: %w", bucket, name, err)
	}
	if len(body) > maxObjectJSON {
		return fmt.Errorf("write gs://%s/%s: exceeds %d JSON bytes", bucket, name, maxObjectJSON)
	}
	_, err = s.uploadObject(ctx, bucket, name, condition, "application/json", bytes.NewReader(body), int64(len(body)), crc32.Checksum(body, publicationCRC))
	return err
}

func (s Store) uploadObject(ctx context.Context, bucket, name string, condition storage.Conditions, contentType string, body io.Reader, size int64, crc uint32) (int64, error) {
	o, err := s.bucketObject(bucket, name)
	if err != nil {
		return 0, err
	}
	if condition != (storage.Conditions{}) {
		o = o.If(condition)
	}
	writing, cancel := context.WithCancel(ctx)
	defer cancel()
	w := o.NewWriter(writing)
	w.ChunkSize = 0
	w.ContentType = contentType
	w.CRC32C = crc
	w.SendCRC32C = true
	if _, err := io.Copy(w, body); err != nil {
		cancel()
		return 0, fmt.Errorf("write gs://%s/%s: %w", bucket, name, errors.Join(err, w.Close()))
	}
	if err := w.Close(); err != nil {
		return 0, fmt.Errorf("write gs://%s/%s: %w", bucket, name, err)
	}
	attrs := w.Attrs()
	if attrs.Name != name || attrs.Generation <= 0 || attrs.Size != size || attrs.CRC32C != crc {
		return 0, fmt.Errorf("%w: upload gs://%s/%s returned object %q generation %d, size %d and CRC32C %08x, expected size %d and CRC32C %08x", ErrObjectIntegrity, bucket, name, attrs.Name, attrs.Generation, attrs.Size, attrs.CRC32C, size, crc)
	}
	return attrs.Generation, nil
}

// PublishGeneration compresses a sealed generation if eligible and publishes it to one bucket.
func (s Store) PublishGeneration(ctx context.Context, bucket, repo string, engine Engine, entry Entry, sealedDir string) (string, Entry, error) {
	return s.publishGeneration(ctx, bucket, repo, engine, entry, false, nil, func() (published Entry, err error) {
		prepared, err := PrepareGeneration(ctx, sealedDir)
		if err != nil {
			return Entry{}, err
		}
		defer func() { err = errors.Join(err, prepared.Close()) }()
		return s.uploadPrepared(ctx, bucket, repo, engine, entry, prepared)
	})
}

// PublishPreparedGeneration uses previously compressed bytes. BeforeAppend runs once after
// both objects are uploaded and before the first index append attempt, if the entry qualifies.
func (s Store) PublishPreparedGeneration(ctx context.Context, bucket, repo string, engine Engine, entry Entry, prepared *PreparedGeneration, beforeAppend func(context.Context) error) (string, Entry, error) {
	return s.publishGeneration(ctx, bucket, repo, engine, entry, false, beforeAppend, func() (Entry, error) {
		return s.uploadPrepared(ctx, bucket, repo, engine, entry, prepared)
	})
}

func (s Store) publishGeneration(ctx context.Context, bucket, repo string, engine Engine, entry Entry, createIfMissing bool, beforeAppend func(context.Context) error, upload func() (Entry, error)) (string, Entry, error) {
	if _, err := GenerationPrefix(repo, entry.RepositoryID, engine.Hash, entry.Generation); err != nil {
		return "upload", Entry{}, err
	}
	if !jobPattern.MatchString(entry.Run) || entry.RunSequence <= 0 || entry.Created.IsZero() ||
		(entry.Kind != "full" && entry.Kind != "update") || (entry.Kind == "full") != (entry.Parent == nil) {
		return "upload", Entry{}, fmt.Errorf("invalid publication metadata for generation %s", entry.Generation)
	}
	if entry.Parent != nil && !ValidGeneration(*entry.Parent) {
		return "upload", Entry{}, fmt.Errorf("invalid parent generation %q", *entry.Parent)
	}
	var result string
	var published Entry
	err := s.updateIndex(ctx, bucket, repo, entry.RepositoryID, engine, createIfMissing, func(index *Index) (bool, error) {
		var err error
		result, err = s.publicationDecision(ctx, bucket, repo, *index, entry)
		if err != nil || result != "ok" {
			return false, err
		}
		if published.Generation == "" {
			published, err = upload()
			if err != nil {
				return false, err
			}
			if beforeAppend != nil {
				if err := beforeAppend(ctx); err != nil {
					return false, err
				}
			}
		}
		index.Engine = engine
		published.Withdrawn = EntryWithdrawn(*index, entry)
		now := s.Now
		if now == nil {
			now = time.Now
		}
		published.PublishedAt = now().UTC()
		index.Entries = append(index.Entries, published)
		return true, nil
	})
	if err != nil {
		return "upload", Entry{}, err
	}
	if result != "ok" {
		return result, Entry{}, nil
	}
	return result, published, nil
}

func (s Store) publicationDecision(ctx context.Context, bucket, repo string, index Index, entry Entry) (string, error) {
	last := len(index.Entries) - 1
	for i := last; i >= 0; i-- {
		prior := index.Entries[i]
		if EntryWithdrawn(index, prior) {
			continue
		}
		err := s.CheckEntry(ctx, bucket, repo, entry.RepositoryID, index.Engine.Hash, prior)
		if errors.Is(err, storage.ErrObjectNotExist) && !errors.Is(err, ErrObjectIntegrity) {
			continue
		}
		if err != nil {
			return "", err
		}
		if prior.Commit == entry.Commit {
			return "skipped", nil
		}
		if prior.RunSequence > entry.RunSequence {
			return "superseded", nil
		}
		break
	}
	if last >= 0 && entry.RunSequence <= index.Entries[last].RunSequence {
		return "", fmt.Errorf("run sequence %d cannot append after listed sequence %d without a usable newer base", entry.RunSequence, index.Entries[last].RunSequence)
	}
	if slices.ContainsFunc(index.Entries, func(prior Entry) bool { return prior.Generation == entry.Generation }) {
		return "", fmt.Errorf("generation %s is already listed", entry.Generation)
	}
	return "ok", nil
}

func (s Store) uploadPrepared(ctx context.Context, bucket, repo string, engine Engine, entry Entry, prepared *PreparedGeneration) (Entry, error) {
	if err := matchManifest(prepared.manifest, repo, engine.Hash, entry); err != nil {
		return Entry{}, err
	}
	prefix, err := GenerationPrefix(repo, entry.RepositoryID, engine.Hash, entry.Generation)
	if err != nil {
		return Entry{}, err
	}
	entry.Manifest, err = s.uploadPublicationFile(ctx, bucket, prefix+"manifest.json", "application/json", prepared.manifestFile)
	if err != nil {
		return Entry{}, err
	}
	entry.Database, err = s.uploadPublicationFile(ctx, bucket, prefix+"codegraph.db.zst", "application/zstd", prepared.compressed)
	if err != nil {
		return Entry{}, err
	}
	entry.Raw = prepared.raw
	return entry, nil
}

func (s Store) uploadPublicationFile(ctx context.Context, bucket, name, contentType string, file publicationFile) (ObjectRef, error) {
	generation, err := s.uploadObject(ctx, bucket, name, generationCondition(0), contentType, io.NewSectionReader(file.file, 0, file.digest.Size), file.digest.Size, file.crc)
	if err != nil {
		return ObjectRef{}, err
	}
	return ObjectRef{Object: name, ObjectGeneration: generation, Size: file.digest.Size, SHA256: file.digest.SHA256}, nil
}

// PreparedGeneration holds the manifest and compressed database for one or more bucket uploads.
// Close releases the files and removes the temporary compressed copy after publication.
type PreparedGeneration struct {
	manifest     Manifest
	manifestFile publicationFile
	compressed   publicationFile
	raw          Digest
}

type publicationFile struct {
	file   *os.File
	digest Digest
	crc    uint32
}

// Manifest returns the parsed engine-owned manifest. Treat it as read-only.
func (p *PreparedGeneration) Manifest() Manifest { return p.manifest }

// Raw returns the raw database's byte count and SHA-256.
func (p *PreparedGeneration) Raw() Digest { return p.raw }

// Compressed returns the compressed database's byte count and SHA-256.
func (p *PreparedGeneration) Compressed() Digest { return p.compressed.digest }

// Close releases the prepared files and removes the compressed copy.
func (p *PreparedGeneration) Close() error {
	return errors.Join(p.manifestFile.file.Close(), p.compressed.file.Close(), os.Remove(p.compressed.file.Name()))
}

// PrepareGeneration compresses the sealed database once so regional writes can reuse it.
func PrepareGeneration(ctx context.Context, sealedDir string) (*PreparedGeneration, error) {
	return PrepareGenerationWithCompressor(ctx, sealedDir, func(_ context.Context, raw io.Reader, compressed io.Writer) error {
		encoder, err := zstd.NewWriter(compressed, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(9)), zstd.WithEncoderConcurrency(4))
		if err != nil {
			return err
		}
		_, err = io.Copy(encoder, raw)
		return errors.Join(err, encoder.Close())
	})
}

// PrepareGenerationWithCompressor lets the builder select its compressor while the store
// computes the same digests and Cloud Storage checksum used for every publication.
func PrepareGenerationWithCompressor(ctx context.Context, sealedDir string, compress func(context.Context, io.Reader, io.Writer) error) (_ *PreparedGeneration, err error) {
	manifestFile, err := os.Open(filepath.Join(sealedDir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, manifestFile.Close())
		}
	}()
	manifestHash := sha256.New()
	manifestCRC := crc32.New(publicationCRC)
	manifest, err := readSealedObjectManifest(io.TeeReader(publicationReader{ctx, manifestFile}, io.MultiWriter(manifestHash, manifestCRC)))
	if err != nil {
		return nil, err
	}
	manifestSize, err := manifestFile.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	compressed, err := os.CreateTemp(filepath.Dir(sealedDir), ".codegraph-db-*.zst")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, compressed.Close(), os.Remove(compressed.Name()))
		}
	}()
	compressedHash := sha256.New()
	compressedCRC := crc32.New(publicationCRC)
	raw, err := readSealedDatabase(ctx, sealedDir, func(input io.Reader) error {
		return compress(ctx, input, io.MultiWriter(compressed, compressedHash, compressedCRC))
	})
	if err != nil {
		return nil, err
	}
	compressedSize, err := compressed.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	compressedDigest := Digest{Size: compressedSize, SHA256: hex.EncodeToString(compressedHash.Sum(nil))}
	if err := validateObjectDigest(compressedDigest, "compressed database"); err != nil {
		return nil, err
	}
	return &PreparedGeneration{
		manifest:     manifest,
		manifestFile: publicationFile{manifestFile, Digest{Size: manifestSize, SHA256: hex.EncodeToString(manifestHash.Sum(nil))}, manifestCRC.Sum32()},
		compressed:   publicationFile{compressed, compressedDigest, compressedCRC.Sum32()},
		raw:          raw,
	}, nil
}

// ReadSealedGeneration extracts the manifest and raw database digest from a local generation.
func ReadSealedGeneration(sealedDir string) (_ Manifest, _ Digest, err error) {
	f, err := os.Open(filepath.Join(sealedDir, "manifest.json"))
	if err != nil {
		return Manifest{}, Digest{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	manifest, err := readSealedObjectManifest(f)
	if err != nil {
		return Manifest{}, Digest{}, err
	}
	raw, err := readSealedDatabase(context.Background(), sealedDir, func(input io.Reader) error {
		_, err := io.Copy(io.Discard, input)
		return err
	})
	return manifest, raw, err
}

func readSealedObjectManifest(r io.Reader) (Manifest, error) {
	manifest, err := decodeObjectManifest(r)
	if err != nil {
		return Manifest{}, fmt.Errorf("read sealed manifest: %w", err)
	}
	if !ValidRepo(manifest.Repo) || !validRepositoryID(manifest.RepositoryID) || !ValidGeneration(manifest.Generation) ||
		manifest.Commit == "" || manifest.Tree == "" || (manifest.Parent != nil && !ValidGeneration(*manifest.Parent)) {
		return Manifest{}, fmt.Errorf("invalid sealed base manifest identity")
	}
	if _, err := ManifestEngineHash(manifest.Engine); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func readSealedDatabase(ctx context.Context, dir string, consume func(io.Reader) error) (_ Digest, err error) {
	f, err := os.Open(filepath.Join(dir, "codegraph.db"))
	if err != nil {
		return Digest{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	h := sha256.New()
	raw := io.TeeReader(publicationReader{ctx, f}, h)
	if err := consume(raw); err != nil {
		return Digest{}, fmt.Errorf("read sealed database: %w", err)
	}
	if err := checkStreamEnd(raw, "sealed database after reading"); err != nil {
		return Digest{}, err
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return Digest{}, err
	}
	digest := Digest{Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}
	return digest, validateObjectDigest(digest, "sealed database")
}

type publicationReader struct {
	ctx context.Context
	r   io.Reader
}

func (r publicationReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(data)
}
