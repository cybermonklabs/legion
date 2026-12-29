package codegraphbases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"cloud.google.com/go/storage"
)

// Store accesses CodeGraph bases in regional Cloud Storage buckets.
type Store struct {
	Client *storage.Client
}

const maxObjectJSON = 32 << 20
const indexReadTimeout = 4 * time.Second

// ErrObjectIntegrity means an object's name, version, size, or digest disagrees with the index.
var ErrObjectIntegrity = errors.New("object integrity check failed")

func (s Store) bucketObject(bucket, name string) (*storage.ObjectHandle, error) {
	if !bucketPattern.MatchString(bucket) {
		return nil, fmt.Errorf("invalid Cloud Storage bucket %q", bucket)
	}
	return s.Client.Bucket(bucket).Object(name), nil
}

// ReadIndex returns the chain index and the Cloud Storage generation of the payload it read.
func (s Store) ReadIndex(ctx context.Context, bucket, repo, engineHash string) (Index, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, indexReadTimeout)
	defer cancel()
	name, err := IndexObjectName(repo, engineHash)
	if err != nil {
		return Index{}, 0, err
	}
	index, generation, err := readStoreJSON[Index](ctx, s, bucket, name)
	if err != nil {
		return Index{}, 0, err
	}
	if index.Engine.Hash != engineHash {
		return Index{}, 0, fmt.Errorf("read gs://%s/%s: index engine hash is %q, expected %q", bucket, name, index.Engine.Hash, engineHash)
	}
	return index, generation, nil
}

// ReadSources returns the source list and the Cloud Storage generation of the payload it read.
func (s Store) ReadSources(ctx context.Context, bucket string) (Sources, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, indexReadTimeout)
	defer cancel()
	return readStoreJSON[Sources](ctx, s, bucket, SourcesObjectName)
}

// ReadRunResult reads a builder result. A missing result remains a Cloud Storage not-found error.
func (s Store) ReadRunResult(ctx context.Context, bucket, repo, engineHash, job string) (RunResult, error) {
	name, err := RunResultObjectName(repo, engineHash, job)
	if err != nil {
		return RunResult{}, err
	}
	result, _, err := s.readRunResultObject(ctx, bucket, name, job)
	return result, err
}

func (s Store) readRunResultObject(ctx context.Context, bucket, name, job string) (RunResult, int64, error) {
	result, generation, err := readStoreJSON[RunResult](ctx, s, bucket, name)
	if err != nil {
		return RunResult{}, 0, err
	}
	if result.Job != job {
		return RunResult{}, 0, fmt.Errorf("read gs://%s/%s: result Job is %q, expected %q", bucket, name, result.Job, job)
	}
	return result, generation, nil
}

func readStoreJSON[T any](ctx context.Context, s Store, bucket, name string) (result T, generation int64, err error) {
	o, err := s.bucketObject(bucket, name)
	if err != nil {
		return result, 0, err
	}
	r, err := o.NewReader(ctx)
	if err != nil {
		return result, 0, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	if r.Attrs.Generation <= 0 {
		return result, 0, fmt.Errorf("read gs://%s/%s: response omitted the object generation", bucket, name)
	}
	body, err := io.ReadAll(io.LimitReader(r, maxObjectJSON+1))
	if err != nil {
		return result, 0, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	if len(body) > maxObjectJSON {
		return result, 0, fmt.Errorf("read gs://%s/%s: exceeds %d JSON bytes", bucket, name, maxObjectJSON)
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return result, 0, fmt.Errorf("decode gs://%s/%s: %w", bucket, name, err)
	}
	return result, r.Attrs.Generation, nil
}

// CheckEntry checks both immutable objects' metadata at their exact named versions.
func (s Store) CheckEntry(ctx context.Context, bucket, repo, engineHash string, entry Entry) error {
	prefix, err := GenerationPrefix(repo, engineHash, entry.Generation)
	if err != nil {
		return fmt.Errorf("check base: %w", err)
	}
	if err := validateObjectRef(entry.Manifest, prefix+"manifest.json"); err != nil {
		return err
	}
	if err := validateObjectRef(entry.Database, prefix+"codegraph.db.zst"); err != nil {
		return err
	}
	for _, ref := range []ObjectRef{entry.Manifest, entry.Database} {
		o, err := s.bucketObject(bucket, ref.Object)
		if err != nil {
			return err
		}
		attrs, err := o.Generation(ref.ObjectGeneration).Attrs(ctx)
		if err != nil {
			return fmt.Errorf("read metadata gs://%s/%s generation %d: %w", bucket, ref.Object, ref.ObjectGeneration, err)
		}
		if attrs.Name != ref.Object || attrs.Generation != ref.ObjectGeneration || attrs.Size != ref.Size {
			return fmt.Errorf("%w: metadata for gs://%s/%s generation %d lists object %q generation %d with %d bytes, expected %d bytes", ErrObjectIntegrity, bucket, ref.Object, ref.ObjectGeneration, attrs.Name, attrs.Generation, attrs.Size, ref.Size)
		}
	}
	return nil
}

func (s Store) exactReader(ctx context.Context, bucket string, ref ObjectRef) (*storage.Reader, error) {
	o, err := s.bucketObject(bucket, ref.Object)
	if err != nil {
		return nil, err
	}
	r, err := o.Generation(ref.ObjectGeneration).NewReader(ctx)
	if err != nil {
		return nil, fmt.Errorf("read gs://%s/%s generation %d: %w", bucket, ref.Object, ref.ObjectGeneration, err)
	}
	if r.Attrs.Generation != ref.ObjectGeneration || r.Attrs.Size != ref.Size {
		mismatch := fmt.Errorf("%w: gs://%s/%s answered with generation %d and %d bytes, expected generation %d and %d bytes", ErrObjectIntegrity, bucket, ref.Object, r.Attrs.Generation, r.Attrs.Size, ref.ObjectGeneration, ref.Size)
		return nil, errors.Join(mismatch, r.Close())
	}
	return r, nil
}

func validateObjectRef(ref ObjectRef, name string) error {
	if ref.Object != name || ref.ObjectGeneration <= 0 {
		return fmt.Errorf("%w: expected a named version of %s, got %q generation %d", ErrObjectIntegrity, name, ref.Object, ref.ObjectGeneration)
	}
	return validateObjectDigest(ref.digest(), name)
}

func (ref ObjectRef) digest() Digest { return Digest{Size: ref.Size, SHA256: ref.SHA256} }

func validateObjectDigest(d Digest, name string) error {
	if d.Size <= 0 || d.Size == math.MaxInt64 || !ValidEngineHash(d.SHA256) {
		return fmt.Errorf("%w: invalid SHA-256 or size for %s", ErrObjectIntegrity, name)
	}
	return nil
}
