package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"time"

	"cloud.google.com/go/storage"
)

// Store accesses CodeGraph bases in regional Cloud Storage buckets.
type Store struct {
	Client *storage.Client
	Now    func() time.Time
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

type indexedEntry struct {
	Entry
	Generation jsontext.Value `json:"generation"`
	Withdrawn  *bool          `json:"withdrawn"`
}

type storedIndex struct {
	Index
	Entries []jsontext.Value `json:"entries"`
}

type indexReadMode uint8

const (
	indexAdministrative indexReadMode = iota
	indexConsumer
	indexParent
)

// ReadIndex returns the complete chain index and its Cloud Storage generation.
// Administrative callers use this reader before rewriting the index or deleting objects.
func (s Store) ReadIndex(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string) (Index, int64, error) {
	index, generation, _, err := s.readIndex(ctx, bucket, repo, repositoryID, engineHash, indexAdministrative, nil)
	return index, generation, err
}

// ReadIndexForEngine reads a strict index and verifies its registered release and settings.
func (s Store) ReadIndexForEngine(ctx context.Context, bucket, repo string, repositoryID int64, engine Engine) (Index, error) {
	index, _, err := s.ReadIndex(ctx, bucket, repo, repositoryID, engine.Hash)
	if err != nil {
		return Index{}, err
	}
	if err := CheckIndexEngine(bucket, index, engine); err != nil {
		return Index{}, err
	}
	return index, nil
}

// CheckIndexEngine reports an index whose release or settings disagree with the registered engine.
func CheckIndexEngine(bucket string, index Index, engine Engine) error {
	if index.Engine.Release != engine.Release || !maps.Equal(index.Engine.Settings, engine.Settings) {
		return fmt.Errorf("%w: index in %s disagrees with the registered engine row", ErrObjectIntegrity, bucket)
	}
	return nil
}

// ReadParentCandidates reads the index for builder parent selection.
// If it skips invalid entries, it returns the remaining entries with ErrObjectIntegrity.
// Call Download to verify a candidate's objects before installing it.
func (s Store) ReadParentCandidates(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string) (Index, error) {
	index, _, complete, err := s.readIndex(ctx, bucket, repo, repositoryID, engineHash, indexParent, nil)
	if err == nil && !complete {
		err = fmt.Errorf("%w: parent index in %s contains invalid entries", ErrObjectIntegrity, bucket)
	}
	return index, err
}

// readCandidateIndex returns whether every listed entry had a valid generation.
func (s Store) readCandidateIndex(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string) (index Index, complete bool, err error) {
	index, _, complete, err = s.readIndex(ctx, bucket, repo, repositoryID, engineHash, indexConsumer, nil)
	return index, complete, err
}

// readIndex reads and checks the index. When body is not nil, it records whether the object
// answered and the bytes it returned, so a caller can salvage withdrawals from a failed read.
func (s Store) readIndex(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, mode indexReadMode, body *indexBody) (Index, int64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, indexReadTimeout)
	defer cancel()
	name, err := IndexObjectName(repo, repositoryID, engineHash)
	if err != nil {
		return Index{}, 0, false, err
	}
	stored, generation, data, answered, err := readStoreJSONBody[storedIndex](ctx, s, bucket, name, 0)
	if body != nil {
		*body = indexBody{data: data, answered: answered}
	}
	if err != nil {
		return Index{}, 0, false, err
	}
	index := stored.Index
	if stored.Entries == nil || index.Withdrawn == nil || index.Retired == nil || index.Engine.Settings == nil {
		return Index{}, 0, false, fmt.Errorf("read gs://%s/%s: %w: index requires entries, withdrawn, retired and engine settings", bucket, name, ErrObjectIntegrity)
	}
	if index.Engine.Hash != engineHash {
		return Index{}, 0, false, fmt.Errorf("read gs://%s/%s: index engine hash is %q, expected %q", bucket, name, index.Engine.Hash, engineHash)
	}
	index.Entries = make([]Entry, 0, len(stored.Entries))
	for i, raw := range stored.Entries {
		var entry indexedEntry
		if err := jsonv2.Unmarshal(raw, &entry); err != nil {
			if mode == indexParent {
				continue
			}
			return Index{}, 0, false, fmt.Errorf("decode gs://%s/%s entry %d: %w", bucket, name, i, err)
		}
		err := jsonv2.Unmarshal(entry.Generation, &entry.Entry.Generation)
		if err != nil || !ValidGeneration(entry.Entry.Generation) {
			if mode != indexAdministrative {
				continue
			}
			return Index{}, 0, false, fmt.Errorf("read gs://%s/%s: %w: entry %d has an invalid generation", bucket, name, ErrObjectIntegrity, i)
		}
		if entry.Withdrawn == nil {
			if mode == indexParent {
				continue
			}
			return Index{}, 0, false, fmt.Errorf("read gs://%s/%s: %w: generation %s requires withdrawn", bucket, name, ErrObjectIntegrity, entry.Entry.Generation)
		}
		entry.Entry.Withdrawn = *entry.Withdrawn
		if err := validateIndexEntry(entry.Entry, repositoryID); err != nil {
			if mode == indexParent {
				continue
			}
			return Index{}, 0, false, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
		}
		index.Entries = append(index.Entries, entry.Entry)
	}
	if err := validateIndexRetirements(index.Retired); err != nil {
		return Index{}, 0, false, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	if mode == indexAdministrative {
		if err := validateIndexObjectNames(repo, repositoryID, index); err != nil {
			return Index{}, 0, false, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
		}
	}
	return index, generation, len(index.Entries) == len(stored.Entries), nil
}

// ReadSources returns the source list and the Cloud Storage generation of the payload it read.
func (s Store) ReadSources(ctx context.Context, bucket string) (Sources, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, indexReadTimeout)
	defer cancel()
	type sourceList struct {
		Sources
		Revision *int64 `json:"revision"`
	}
	stored, generation, err := readStoreJSON[sourceList](ctx, s, bucket, SourcesObjectName)
	if err != nil {
		return Sources{}, 0, err
	}
	if stored.Revision == nil {
		return Sources{}, 0, fmt.Errorf("read gs://%s/%s: source list requires revision", bucket, SourcesObjectName)
	}
	list := stored.Sources
	list.Revision = *stored.Revision
	return list, generation, validateSources(list)
}

// ReadRunResult reads the terminal receipt of the exact pod named by Kubernetes.
func (s Store) ReadRunResult(ctx context.Context, bucket, repo string, repositoryID int64, engineHash, job, podUID string) (RunResult, error) {
	return s.readRunResult(ctx, bucket, repo, repositoryID, engineHash, job, podUID, 0)
}

// ReadRunResultVersion reads a terminal receipt at the Cloud Storage version the caller listed.
func (s Store) ReadRunResultVersion(ctx context.Context, bucket, repo string, repositoryID int64, engineHash, job, podUID string, objectGeneration int64) (RunResult, error) {
	if objectGeneration <= 0 {
		return RunResult{}, errors.New("pod receipt read requires a positive object generation")
	}
	return s.readRunResult(ctx, bucket, repo, repositoryID, engineHash, job, podUID, objectGeneration)
}

func (s Store) readRunResult(ctx context.Context, bucket, repo string, repositoryID int64, engineHash, job, podUID string, objectGeneration int64) (RunResult, error) {
	name, err := RunResultObjectName(repo, repositoryID, engineHash, job, podUID)
	if err != nil {
		return RunResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, indexReadTimeout)
	defer cancel()
	result, _, err := readStoreJSONVersion[RunResult](ctx, s, bucket, name, objectGeneration)
	if err != nil {
		return RunResult{}, err
	}
	if result.Job != job || result.PodUID != podUID || result.RepositoryID != repositoryID {
		return RunResult{}, fmt.Errorf("read gs://%s/%s: result identity does not match repository, Job and pod in its key", bucket, name)
	}
	if err := validateRunResult(result); err != nil {
		return RunResult{}, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	return result, nil
}

func validateRunResult(result RunResult) error {
	if !ValidGeneration(result.Generation) || result.Attempt <= 0 {
		return errors.New("pod receipt requires a generation UUID and positive attempt")
	}
	return nil
}

// ReadListRunResult reads a tenant-wide terminal list receipt at the version the caller listed.
func (s Store) ReadListRunResult(ctx context.Context, bucket, run, job, podUID string, objectGeneration int64) (ListRunResult, error) {
	if objectGeneration <= 0 {
		return ListRunResult{}, errors.New("list pod receipt read requires a positive object generation")
	}
	name, err := ListRunResultObjectName(run, job, podUID)
	if err != nil {
		return ListRunResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, indexReadTimeout)
	defer cancel()
	result, _, err := readStoreJSONVersion[ListRunResult](ctx, s, bucket, name, objectGeneration)
	if err != nil {
		return ListRunResult{}, err
	}
	if result.Run != run || result.Job != job || result.PodUID != podUID {
		return ListRunResult{}, fmt.Errorf("read gs://%s/%s: result identity does not match run, Job and pod in its key", bucket, name)
	}
	if err := validateListRunResult(result); err != nil {
		return ListRunResult{}, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	return result, nil
}

func validateListRunResult(result ListRunResult) error {
	if result.ListRevision < 0 || result.Attempt <= 0 || result.Bytes < 0 {
		return errors.New("list pod receipt requires a nonnegative revision and byte count and a positive attempt")
	}
	for region, outcome := range result.Buckets {
		if outcome.Entry != "" {
			return fmt.Errorf("list pod receipt for region %q cannot name a base entry", region)
		}
		switch outcome.Result {
		case "ok", "skipped", "superseded", "upload", "held":
		default:
			return fmt.Errorf("invalid list pod receipt result %q for region %q", outcome.Result, region)
		}
	}
	return nil
}

func validateSources(list Sources) error {
	if list.Revision < 0 || list.Sources == nil {
		return errors.New("invalid source list revision or missing sources")
	}
	seen := make(map[string]bool, len(list.Sources))
	ids := make(map[int64]bool, len(list.Sources))
	for _, source := range list.Sources {
		if _, err := RepositoryObjectPrefix("", source.Repo, source.RepositoryID); err != nil {
			return err
		}
		if source.DefaultBranch == "" || seen[source.Repo] || ids[source.RepositoryID] {
			return fmt.Errorf("invalid or duplicate source %s/%d", source.Repo, source.RepositoryID)
		}
		seen[source.Repo] = true
		ids[source.RepositoryID] = true
	}
	return nil
}

func validateIndexEntries(index Index, repositoryID int64) error {
	for _, entry := range index.Entries {
		if err := validateIndexEntry(entry, repositoryID); err != nil {
			return err
		}
	}
	return validateIndexRetirements(index.Retired)
}

func validateIndexEntry(entry Entry, repositoryID int64) error {
	if !ValidGeneration(entry.Generation) || entry.RunSequence <= 0 {
		return fmt.Errorf("%w: invalid generation %q or run sequence %d", ErrObjectIntegrity, entry.Generation, entry.RunSequence)
	}
	if entry.RepositoryID <= 0 || entry.RepositoryID != repositoryID {
		return fmt.Errorf("%w: generation %s has repository ID %d, expected %d", ErrObjectIntegrity, entry.Generation, entry.RepositoryID, repositoryID)
	}
	if entry.PublishedAt.IsZero() || entry.PublishedAt.Location() != time.UTC {
		return fmt.Errorf("%w: generation %s requires publishedAt in UTC", ErrObjectIntegrity, entry.Generation)
	}
	return nil
}

func validateIndexRetirements(retirements []RetiredEntry) error {
	for _, retired := range retirements {
		if !ValidGeneration(retired.Generation) || retired.RunSequence <= 0 || retired.LeftAt.IsZero() {
			return fmt.Errorf("%w: incomplete retirement %q", ErrObjectIntegrity, retired.Generation)
		}
	}
	return nil
}

func validateIndexObjectNames(repo string, repositoryID int64, index Index) error {
	for _, entry := range index.Entries {
		prefix, err := GenerationPrefix(repo, repositoryID, index.Engine.Hash, entry.Generation)
		if err != nil {
			return err
		}
		if entry.Manifest.Object != prefix+"manifest.json" || entry.Database.Object != prefix+"codegraph.db.zst" {
			return fmt.Errorf("%w: manifest or database object name does not match generation %s", ErrObjectIntegrity, entry.Generation)
		}
	}
	return nil
}

func readStoreJSON[T any](ctx context.Context, s Store, bucket, name string) (result T, generation int64, err error) {
	return readStoreJSONVersion[T](ctx, s, bucket, name, 0)
}

func readStoreJSONVersion[T any](ctx context.Context, s Store, bucket, name string, objectGeneration int64) (T, int64, error) {
	result, generation, _, _, err := readStoreJSONBody[T](ctx, s, bucket, name, objectGeneration)
	return result, generation, err
}

// readStoreJSONBody also returns the bytes it read and whether the object answered.
func readStoreJSONBody[T any](ctx context.Context, s Store, bucket, name string, objectGeneration int64) (result T, generation int64, body []byte, answered bool, err error) {
	o, err := s.bucketObject(bucket, name)
	if err != nil {
		return result, 0, nil, false, err
	}
	if objectGeneration > 0 {
		o = o.Generation(objectGeneration)
	}
	r, err := o.NewReader(ctx)
	if err != nil {
		return result, 0, nil, false, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	if r.Attrs.Generation <= 0 {
		return result, 0, nil, true, fmt.Errorf("read gs://%s/%s: response omitted the object generation", bucket, name)
	}
	if objectGeneration > 0 && r.Attrs.Generation != objectGeneration {
		return result, 0, nil, true, fmt.Errorf("%w: gs://%s/%s returned generation %d, expected %d", ErrObjectIntegrity, bucket, name, r.Attrs.Generation, objectGeneration)
	}
	body, err = io.ReadAll(io.LimitReader(r, maxObjectJSON+1))
	if err != nil {
		return result, 0, body, true, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	if len(body) > maxObjectJSON {
		return result, 0, body, true, fmt.Errorf("read gs://%s/%s: exceeds %d JSON bytes", bucket, name, maxObjectJSON)
	}
	if err := jsonv2.Unmarshal(body, &result); err != nil {
		return result, 0, body, true, fmt.Errorf("decode gs://%s/%s: %w", bucket, name, err)
	}
	return result, r.Attrs.Generation, body, true, nil
}

// CheckEntry checks both immutable objects' metadata at their exact named versions.
func (s Store) CheckEntry(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, entry Entry) error {
	if entry.RepositoryID != repositoryID {
		return fmt.Errorf("%w: base belongs to repository ID %d, expected %d", ErrObjectIntegrity, entry.RepositoryID, repositoryID)
	}
	if !ValidGeneration(entry.Generation) {
		return fmt.Errorf("%w: invalid generation %q", ErrObjectIntegrity, entry.Generation)
	}
	prefix, err := GenerationPrefix(repo, repositoryID, engineHash, entry.Generation)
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

// The declarations from here to the end of the file stand in for s2's store API, which this
// branch does not contain yet: ErrIndexPartial and the withdrawal salvage (s2 4657d0c4bed3),
// Withdrawals (s2 db7f2d793058) and ReadRepositoryIndexes (announced by S2Lead-9). Drop them
// when s2 lands, together with indexBody and the body parameter of readIndex.

// ErrIndexPartial means a consumer read only part of an index: the read failed
// after the object answered, or entries were skipped. Withdrawals that parsed on
// their own still count.
var ErrIndexPartial = errors.New("index-partial")

type partialIndexRead struct{ err error }

func (e *partialIndexRead) Error() string        { return e.err.Error() }
func (e *partialIndexRead) Unwrap() error        { return e.err }
func (e *partialIndexRead) Is(target error) bool { return target == ErrIndexPartial }

// indexBody is what an index read received: whether the object answered and its bytes.
type indexBody struct {
	data     []byte
	answered bool
}

// Withdrawals is the withdrawal set of one repository that a consumer reading every
// bucket's index honours. Unread holds one typed reason for each index object that
// was read only partly or could not be read.
type Withdrawals struct {
	listed map[string][]string
	Unread []string
}

// Withdrawn reports whether an index that was read, also only partly, withdraws generation.
func (w Withdrawals) Withdrawn(generation string) bool { return len(w.listed[generation]) != 0 }

// ListedBy returns the sorted gs:// names of the index objects that withdraw generation.
func (w Withdrawals) ListedBy(generation string) []string { return slices.Clone(w.listed[generation]) }

// BucketIndexRead is one read of a bucket's index. Complete is false when the read failed.
// After a partial read, Index holds only the withdrawals that parsed and Err wraps ErrIndexPartial.
type BucketIndexRead struct {
	Index    Index
	Complete bool
	Err      error
}

// RepositoryIndexes holds one read of the repository's index in each bucket, keyed by bucket
// name, and every withdrawal that parsed in them.
type RepositoryIndexes struct {
	Buckets     map[string]BucketIndexRead
	Withdrawals Withdrawals
}

// ReadRepositoryIndexes reads the repository's index once in each bucket. A withdrawal that
// parsed counts, also from an index read only partly, and an entry that did not parse counts
// for nothing. A missing index withdraws nothing and gives no reason.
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
		object := "gs://" + bucket + "/" + name
		var body indexBody
		index, _, _, err := s.readIndex(ctx, bucket, repo, repositoryID, hash, indexAdministrative, &body)
		read := BucketIndexRead{Index: index, Complete: err == nil, Err: err}
		switch {
		case err == nil, errors.Is(err, storage.ErrObjectNotExist):
		case body.answered:
			read.Index, read.Err = Index{Withdrawn: salvageWithdrawals(body.data, repositoryID)}, &partialIndexRead{err: err}
			indexes.Withdrawals.Unread = append(indexes.Withdrawals.Unread, ErrIndexPartial.Error()+": "+object)
		default:
			indexes.Withdrawals.Unread = append(indexes.Withdrawals.Unread, "index-unreadable: "+object)
		}
		indexes.Buckets[bucket] = read
		listed := make(map[string]bool)
		for _, id := range read.Index.Withdrawn {
			listed[id] = true
		}
		for _, entry := range read.Index.Entries {
			if entry.Withdrawn {
				listed[entry.Generation] = true
			}
		}
		for id := range listed {
			indexes.Withdrawals.listed[id] = append(indexes.Withdrawals.listed[id], object)
		}
	}
	for _, by := range indexes.Withdrawals.listed {
		slices.Sort(by)
	}
	return indexes, nil
}

func canonicalWithdrawal(raw jsontext.Value, repositoryID int64) string {
	var mark struct {
		RepositoryID int64  `json:"repositoryId"`
		Generation   string `json:"generation"`
		Withdrawn    bool   `json:"withdrawn"`
	}
	if err := jsonv2.Unmarshal(raw, &mark); err != nil || !mark.Withdrawn ||
		mark.RepositoryID != repositoryID || !ValidGeneration(mark.Generation) {
		return ""
	}
	return mark.Generation
}

func salvageWithdrawals(body []byte, repositoryID int64) []string {
	var withdrawn []string
	decoder := jsontext.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.ReadToken(); err != nil || token.Kind() != '{' {
		return nil
	}
	for decoder.PeekKind() == '"' {
		name, err := decoder.ReadToken()
		if err != nil {
			break
		}
		member := name.String()
		if (member != "withdrawn" && member != "entries") || decoder.PeekKind() != '[' {
			if decoder.SkipValue() != nil {
				break
			}
			continue
		}
		if _, err := decoder.ReadToken(); err != nil {
			break
		}
		for decoder.PeekKind() != ']' {
			value, err := decoder.ReadValue()
			if err != nil {
				return withdrawn
			}
			if id := salvagedWithdrawal(member, value, repositoryID); id != "" {
				withdrawn = append(withdrawn, id)
			}
		}
		if _, err := decoder.ReadToken(); err != nil {
			break
		}
	}
	return withdrawn
}

func salvagedWithdrawal(member string, value jsontext.Value, repositoryID int64) string {
	if member == "entries" {
		return canonicalWithdrawal(value, repositoryID)
	}
	var id string
	if value.Kind() != '"' || jsonv2.Unmarshal(value, &id) != nil || !ValidGeneration(id) {
		return ""
	}
	return id
}
