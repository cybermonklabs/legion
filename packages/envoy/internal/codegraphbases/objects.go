package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"cloud.google.com/go/storage"
)

// Store accesses CodeGraph bases in regional Cloud Storage buckets. Client must
// come from NewClient: only its transport enforces the response budget of
// LimitStoreRequests, so through another client an object read whose responses
// each end early keeps reopening until the caller's deadline.
type Store struct {
	Client *storage.Client
	Now    func() time.Time
}

const maxObjectJSON = 32 << 20
const indexReadTimeout = 4 * time.Second

// ErrObjectIntegrity means an object's name, version, size, or digest disagrees with the index.
var ErrObjectIntegrity = errors.New("object integrity check failed")

// ErrIndexPartial means a consumer read only part of an index: the read failed
// after the consumer read body bytes, or the read skipped an entry that did not
// parse or validate. Withdrawals that parsed on their own still count.
var ErrIndexPartial = errors.New("index-partial")

// OneLine returns an error whose text is err's text on one line: each line break
// becomes "; ". errors.Is and errors.As still reach err. OneLine(nil) is nil.
func OneLine(err error) error {
	if err == nil {
		return nil
	}
	return &oneLineError{err: err}
}

type oneLineError struct{ err error }

func (e *oneLineError) Error() string { return oneLineText(e.err.Error()) }
func (e *oneLineError) Unwrap() error { return e.err }

var lineBreaks = strings.NewReplacer("\r\n", "; ", "\n", "; ", "\r", "; ")

func oneLineText(text string) string { return lineBreaks.Replace(text) }

type partialIndexRead struct{ err error }

func (e *partialIndexRead) Error() string        { return e.err.Error() }
func (e *partialIndexRead) Unwrap() error        { return e.err }
func (e *partialIndexRead) Is(target error) bool { return target == ErrIndexPartial }

type indexPartialReason struct {
	bucket, object string
	err            error
}

func (e *indexPartialReason) typed() string {
	return ErrIndexPartial.Error() + ": gs://" + e.bucket + "/" + e.object
}
func (e *indexPartialReason) Error() string        { return e.typed() }
func (e *indexPartialReason) Unwrap() error        { return e.err }
func (e *indexPartialReason) Is(target error) bool { return target == ErrIndexPartial }

func partialIndexReason(bucket, object string, read indexRead, err error) *indexPartialReason {
	switch {
	case errors.Is(err, ErrIndexPartial):
		return &indexPartialReason{bucket: bucket, object: object, err: err}
	case err == nil && read.skipped != nil:
		return &indexPartialReason{bucket: bucket, object: object, err: fmt.Errorf("%w: skipped index entries: %w", ErrObjectIntegrity, read.skipped)}
	}
	return nil
}

func (e *indexPartialReason) withCause() error { return errors.Join(e, OneLine(e.err)) }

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
)

type indexRead struct {
	index      Index
	generation int64
	complete   bool
	skipped    error
}

// ReadIndex returns the complete chain index and its Cloud Storage generation.
// Administrative callers use this reader before rewriting the index or deleting objects.
func (s Store) ReadIndex(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string) (Index, int64, error) {
	index, generation, _, err := s.readIndex(ctx, bucket, repo, repositoryID, engineHash, indexAdministrative, "")
	return index, generation, err
}

// ReadParentCandidates reads the index for builder parent selection without a
// version for writes. Invalid entries are skipped. When the read skips an entry or
// reads the index only partly, it returns the entries and withdrawals that parsed and
// an error that matches ErrIndexPartial: its first line is the typed reason naming
// the index object, and its next line is the cause. Call Download to verify a
// candidate's object names, versions, and content before installing it.
func (s Store) ReadParentCandidates(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string) (Index, error) {
	name, err := IndexObjectName(repo, repositoryID, engineHash)
	if err != nil {
		return Index{}, err
	}
	read, err := s.readIndexEntries(ctx, bucket, repo, repositoryID, engineHash, indexConsumer, "")
	if partial := partialIndexReason(bucket, name, read, err); partial != nil {
		return read.index, partial.withCause()
	}
	return read.index, err
}

func (s Store) readIndex(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, mode indexReadMode, requiredGeneration string) (Index, int64, bool, error) {
	read, err := s.readIndexEntries(ctx, bucket, repo, repositoryID, engineHash, mode, requiredGeneration)
	return read.index, read.generation, read.complete, err
}

func (s Store) readIndexEntries(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, mode indexReadMode, requiredGeneration string) (indexRead, error) {
	ctx, cancel := context.WithTimeout(ctx, indexReadTimeout)
	defer cancel()
	name, err := IndexObjectName(repo, repositoryID, engineHash)
	if err != nil {
		return indexRead{}, err
	}
	stored, generation, body, err := readStoreJSONBody[storedIndex](ctx, s, bucket, name, 0)
	fail := func(err error) (indexRead, error) {
		if mode != indexConsumer || len(body) == 0 {
			return indexRead{}, err
		}
		return indexRead{index: Index{Withdrawn: salvageWithdrawals(body, repositoryID)}}, &partialIndexRead{err: err}
	}
	if err != nil {
		return fail(err)
	}
	index := stored.Index
	if stored.Entries == nil || index.Withdrawn == nil || index.Retired == nil || index.Engine.Settings == nil {
		return fail(fmt.Errorf("read gs://%s/%s: %w: index requires entries, withdrawn, retired and engine settings", bucket, name, ErrObjectIntegrity))
	}
	if index.Engine.Hash != engineHash {
		return fail(fmt.Errorf("read gs://%s/%s: %w: index lists another engine hash", bucket, name, ErrObjectIntegrity))
	}
	index.Entries = make([]Entry, 0, len(stored.Entries))
	complete := true
	var skipped error
	skip := func(reason error) {
		complete = false
		if skipped == nil {
			skipped = reason
		}
	}
	omit := func(generation string, reason error) {
		if requiredGeneration == "" || generation == requiredGeneration {
			skip(reason)
		} else if skipped == nil {
			skipped = reason
		}
	}
	if mode == indexConsumer {
		listed := index.Withdrawn
		index.Withdrawn = make([]string, 0, len(listed))
		for i, id := range listed {
			if !ValidGeneration(id) {
				omit("", fmt.Errorf("read gs://%s/%s: %w: withdrawn item %d is not a valid generation", bucket, name, ErrObjectIntegrity, i))
				continue
			}
			index.Withdrawn = append(index.Withdrawn, id)
		}
	}
	for i, raw := range stored.Entries {
		var entry indexedEntry
		if err := decodeStoreRecord(raw, &entry); err != nil {
			decodeErr := fmt.Errorf("decode gs://%s/%s %s: %w", bucket, name, indexEntryLabel(raw, i), err)
			if mode != indexConsumer {
				return indexRead{}, decodeErr
			}
			if id := indexEntryGeneration(raw); id == "" {
				skip(decodeErr)
			} else {
				omit(id, decodeErr)
			}
			if id := canonicalWithdrawal(raw, repositoryID); id != "" {
				index.Withdrawn = append(index.Withdrawn, id)
			}
			continue
		}
		err := decodeStoreRecord(entry.Generation, &entry.Entry.Generation)
		if err != nil || !ValidGeneration(entry.Entry.Generation) {
			generationErr := fmt.Errorf("read gs://%s/%s: %w: entry %d has an invalid generation", bucket, name, ErrObjectIntegrity, i)
			if mode != indexConsumer {
				return indexRead{}, generationErr
			}
			omit("", generationErr)
			continue
		}
		if entry.Withdrawn == nil {
			withdrawnErr := fmt.Errorf("read gs://%s/%s: %w: generation %s requires withdrawn", bucket, name, ErrObjectIntegrity, entry.Entry.Generation)
			if mode != indexConsumer {
				return indexRead{}, withdrawnErr
			}
			omit(entry.Entry.Generation, withdrawnErr)
			continue
		}
		entry.Entry.Withdrawn = *entry.Withdrawn
		validationErr := validateIndexEntry(entry.Entry, repositoryID)
		if mode == indexConsumer && validationErr == nil && !entry.Entry.Withdrawn {
			validationErr = validateObjectDigest(entry.Entry.Raw, "raw database")
		}
		if validationErr != nil {
			validationErr = fmt.Errorf("read gs://%s/%s: %w", bucket, name, validationErr)
			if mode != indexConsumer {
				return indexRead{}, validationErr
			}
			omit(entry.Entry.Generation, validationErr)
			if entry.Entry.Withdrawn && entry.Entry.RepositoryID == repositoryID {
				index.Withdrawn = append(index.Withdrawn, entry.Entry.Generation)
			}
			continue
		}
		index.Entries = append(index.Entries, entry.Entry)
	}
	if err := validateIndexRetirements(index.Retired); err != nil {
		return fail(fmt.Errorf("read gs://%s/%s: %w", bucket, name, err))
	}
	if mode == indexAdministrative {
		if err := validateIndexObjectNames(repo, repositoryID, index); err != nil {
			return indexRead{}, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
		}
	}
	return indexRead{index: index, generation: generation, complete: complete, skipped: skipped}, nil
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
		return Sources{}, 0, fmt.Errorf("read gs://%s/%s: %w: source list requires revision", bucket, SourcesObjectName, ErrObjectIntegrity)
	}
	list := stored.Sources
	list.Revision = *stored.Revision
	if err := validateSources(list); err != nil {
		return Sources{}, 0, fmt.Errorf("read gs://%s/%s: %w: %w", bucket, SourcesObjectName, ErrObjectIntegrity, err)
	}
	return list, generation, nil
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
		key := repositoryMatchKey(source.Repo)
		if source.DefaultBranch == "" || seen[key] || ids[source.RepositoryID] {
			return fmt.Errorf("invalid or duplicate source %s/%d", source.Repo, source.RepositoryID)
		}
		seen[key] = true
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
	if !ValidGeneration(entry.Generation) {
		return fmt.Errorf("%w: invalid generation", ErrObjectIntegrity)
	}
	if entry.RunSequence <= 0 {
		return fmt.Errorf("%w: generation %s has an invalid run sequence", ErrObjectIntegrity, entry.Generation)
	}
	if entry.RepositoryID <= 0 {
		return fmt.Errorf("%w: generation %s has an invalid repository ID", ErrObjectIntegrity, entry.Generation)
	}
	if entry.RepositoryID != repositoryID {
		return fmt.Errorf("%w: generation %s has repository ID %d, expected %d", ErrObjectIntegrity, entry.Generation, entry.RepositoryID, repositoryID)
	}
	if entry.PublishedAt.IsZero() || entry.PublishedAt.Location() != time.UTC {
		return fmt.Errorf("%w: generation %s requires publishedAt in UTC", ErrObjectIntegrity, entry.Generation)
	}
	return nil
}

func validateIndexRetirements(retirements []RetiredEntry) error {
	for i, retired := range retirements {
		if !ValidGeneration(retired.Generation) || retired.RunSequence <= 0 || retired.LeftAt.IsZero() {
			return fmt.Errorf("%w: retirement %d is incomplete", ErrObjectIntegrity, i)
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
	result, generation, _, err := readStoreJSONBody[T](ctx, s, bucket, name, objectGeneration)
	return result, generation, err
}

func readStoreJSONBody[T any](ctx context.Context, s Store, bucket, name string, objectGeneration int64) (result T, generation int64, body []byte, err error) {
	o, err := s.bucketObject(bucket, name)
	if err != nil {
		return result, 0, nil, err
	}
	if objectGeneration > 0 {
		o = o.Generation(objectGeneration)
	}
	r, err := o.NewReader(LimitStoreRequests(ctx))
	if err != nil {
		return result, 0, nil, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	defer func() { err = finishStoreRead(r, bucket, name, err) }()
	if r.Attrs.Generation <= 0 {
		return result, 0, nil, fmt.Errorf("read gs://%s/%s: %w: response omitted the object generation", bucket, name, ErrObjectIntegrity)
	}
	if objectGeneration > 0 && r.Attrs.Generation != objectGeneration {
		return result, 0, nil, fmt.Errorf("%w: gs://%s/%s returned generation %d, expected %d", ErrObjectIntegrity, bucket, name, r.Attrs.Generation, objectGeneration)
	}
	body, err = io.ReadAll(io.LimitReader(r, maxObjectJSON+1))
	if err != nil {
		return result, 0, body, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	if len(body) > maxObjectJSON {
		return result, 0, body, fmt.Errorf("read gs://%s/%s: %w: exceeds %d JSON bytes", bucket, name, ErrObjectIntegrity, maxObjectJSON)
	}
	if err := decodeStoreRecord(body, &result); err != nil {
		return result, 0, body, fmt.Errorf("decode gs://%s/%s: %w", bucket, name, err)
	}
	return result, r.Attrs.Generation, body, nil
}

func finishStoreRead(r *storage.Reader, bucket, name string, err error) error {
	if closeErr := r.Close(); closeErr != nil && !errors.Is(err, closeErr) {
		err = errors.Join(err, closeErr)
	}
	if errors.Is(err, storage.ErrObjectNotExist) {
		return fmt.Errorf("%w: interrupted read of gs://%s/%s generation %d: %v", ErrObjectIntegrity, bucket, name, r.Attrs.Generation, err)
	}
	return err
}

func initializedIndexError(err error) error {
	if errors.Is(err, storage.ErrObjectNotExist) {
		return fmt.Errorf("%w: initialized index unavailable: %v", ErrObjectIntegrity, err)
	}
	return err
}

// CheckEntry checks both immutable objects' metadata at their exact named versions.
func (s Store) CheckEntry(ctx context.Context, bucket, repo string, repositoryID int64, engineHash string, entry Entry) error {
	if entry.RepositoryID != repositoryID {
		return fmt.Errorf("%w: base belongs to repository ID %d, expected %d", ErrObjectIntegrity, entry.RepositoryID, repositoryID)
	}
	if !ValidGeneration(entry.Generation) {
		return fmt.Errorf("%w: invalid generation", ErrObjectIntegrity)
	}
	if err := validateEntryObjects(repo, repositoryID, engineHash, entry); err != nil {
		return err
	}
	for _, ref := range []ObjectRef{entry.Manifest, entry.Database} {
		o, err := s.bucketObject(bucket, ref.Object)
		if err != nil {
			return err
		}
		attrs, err := o.Generation(ref.ObjectGeneration).Retryer(storage.WithMaxAttempts(MaxStoreRequests)).Attrs(LimitStoreRequests(ctx))
		if err != nil {
			return fmt.Errorf("read metadata gs://%s/%s generation %d: %w", bucket, ref.Object, ref.ObjectGeneration, err)
		}
		if attrs.Name != ref.Object || attrs.Generation != ref.ObjectGeneration || attrs.Size != ref.Size {
			return fmt.Errorf("%w: metadata for gs://%s/%s generation %d lists object %q generation %d with %d bytes, expected %d bytes", ErrObjectIntegrity, bucket, ref.Object, ref.ObjectGeneration, attrs.Name, attrs.Generation, attrs.Size, ref.Size)
		}
	}
	return nil
}

func validateEntryObjects(repo string, repositoryID int64, engineHash string, entry Entry) error {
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
	return validateObjectDigest(entry.Raw, "raw database")
}

func canonicalWithdrawal(raw jsontext.Value, repositoryID int64) string {
	var mark struct {
		RepositoryID int64  `json:"repositoryId"`
		Generation   string `json:"generation"`
		Withdrawn    bool   `json:"withdrawn"`
	}
	if err := decodeStoreRecord(raw, &mark); err != nil || !mark.Withdrawn ||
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

func indexEntryLabel(raw jsontext.Value, row int) string {
	if generation := indexEntryGeneration(raw); generation != "" {
		return "generation " + generation
	}
	return fmt.Sprintf("entry %d", row)
}

func indexEntryGeneration(raw jsontext.Value) string {
	var members map[string]jsontext.Value
	if jsonv2.Unmarshal(raw, &members) == nil {
		var generation string
		if jsonv2.Unmarshal(members["generation"], &generation) == nil && ValidGeneration(generation) {
			return generation
		}
	}
	return ""
}

func (s Store) exactReader(ctx context.Context, bucket string, ref ObjectRef) (*storage.Reader, error) {
	o, err := s.bucketObject(bucket, ref.Object)
	if err != nil {
		return nil, err
	}
	r, err := o.Generation(ref.ObjectGeneration).Retryer(storage.WithMaxAttempts(MaxStoreRequests)).NewReader(LimitStoreRequests(ctx))
	if err != nil {
		return nil, fmt.Errorf("read gs://%s/%s generation %d: %w", bucket, ref.Object, ref.ObjectGeneration, err)
	}
	if r.Attrs.Generation != ref.ObjectGeneration || r.Attrs.Size != ref.Size {
		mismatch := fmt.Errorf("%w: gs://%s/%s answered with generation %d and %d bytes, expected generation %d and %d bytes", ErrObjectIntegrity, bucket, ref.Object, r.Attrs.Generation, r.Attrs.Size, ref.ObjectGeneration, ref.Size)
		return nil, finishStoreRead(r, bucket, ref.Object, mismatch)
	}
	return r, nil
}

func validateObjectRef(ref ObjectRef, name string) error {
	if ref.Object != name || ref.ObjectGeneration <= 0 {
		return fmt.Errorf("%w: expected a named version of %s", ErrObjectIntegrity, name)
	}
	return validateObjectDigest(ref.digest(), name)
}

func (ref ObjectRef) digest() Digest { return Digest{Size: ref.Size, SHA256: ref.SHA256} }

func validateObjectDigest(d Digest, name string) error {
	if d.Size <= 0 || d.Size == math.MaxInt64 {
		return fmt.Errorf("%w: invalid size for %s", ErrObjectIntegrity, name)
	}
	if !ValidEngineHash(d.SHA256) {
		return fmt.Errorf("%w: invalid SHA-256 for %s", ErrObjectIntegrity, name)
	}
	return nil
}
