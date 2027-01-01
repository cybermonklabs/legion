// Package sourcetarget records the commit that a build run builds on the direct source route.
// The first attempt of a run records the branch tip its fetch found, and each later attempt of
// the run reads that record and builds the same commit.
package sourcetarget

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"google.golang.org/api/googleapi"
)

const maxRecordBytes = 4 << 10

var (
	commitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)
	runPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	castagnoli    = crc32.MakeTable(crc32.Castagnoli)
)

// Target is the commit of one build run, as the attempt that recorded it found it.
type Target struct {
	Commit        string    `json:"commit"`
	DefaultBranch string    `json:"defaultBranch"`
	RepositoryID  int64     `json:"repositoryId"`
	Run           string    `json:"run"`
	Job           string    `json:"job"`
	PodUID        string    `json:"podUID"`
	RecordedAt    time.Time `json:"recordedAt"`
}

// ObjectName returns the key of a run's target record: one object per run, under the
// repository's run prefix and the engine hash, beside the pod receipts of the run's Jobs.
func ObjectName(repo string, repositoryID int64, engineHash, run string) (string, error) {
	prefix, err := codegraphbases.RepositoryObjectPrefix("runs", repo, repositoryID)
	if err != nil {
		return "", err
	}
	if !codegraphbases.ValidEngineHash(engineHash) {
		return "", fmt.Errorf("invalid run engine hash %q", engineHash)
	}
	if !runPattern.MatchString(run) {
		return "", fmt.Errorf("invalid run name %q", run)
	}
	return prefix + engineHash + "/" + run + ".target.json", nil
}

// Read returns the run's target record from the two buckets of the pair. found is false only
// when both buckets answer that the record does not exist. Any other read error, records in
// the two buckets that name different commits or branches, or a record of another run or
// repository ID is an error. The caller compares DefaultBranch with the run's branch.
func Read(ctx context.Context, store *codegraphbases.Store, buckets codegraphbases.BucketPair, repo string, repositoryID int64, engineHash, run string) (Target, bool, error) {
	name, err := ObjectName(repo, repositoryID, engineHash, run)
	if err != nil {
		return Target{}, false, err
	}
	regions := buckets.Regions()
	if len(regions) != 2 || buckets[regions[0]] == "" || buckets[regions[1]] == "" || buckets[regions[0]] == buckets[regions[1]] {
		return Target{}, false, errors.New("a run target read needs two distinct buckets")
	}
	type answer struct {
		target Target
		found  bool
		err    error
	}
	answers := make([]answer, len(regions))
	var reads sync.WaitGroup
	for i, region := range regions {
		reads.Go(func() {
			answers[i].target, answers[i].found, answers[i].err = readRecord(ctx, store, buckets[region], name, repositoryID, run)
		})
	}
	reads.Wait()
	var errs []error
	var found []Target
	for i, a := range answers {
		switch {
		case a.err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", regions[i], a.err))
		case a.found:
			found = append(found, a.target)
		}
	}
	if len(errs) != 0 {
		return Target{}, false, errors.Join(errs...)
	}
	if len(found) == 0 {
		return Target{}, false, nil
	}
	if len(found) == 2 && !sameTarget(found[0], found[1]) {
		return Target{}, false, fmt.Errorf("%w: run %s records commit %s on branch %q in %s and commit %s on branch %q in %s",
			codegraphbases.ErrObjectIntegrity, run, found[0].Commit, found[0].DefaultBranch, regions[0], found[1].Commit, found[1].DefaultBranch, regions[1])
	}
	return found[0], true, nil
}

// Record creates the run's target record in the two buckets of the pair and returns the record
// that holds. The bucket of the pair's first region, in lexical order, decides the run: Record
// creates the record there first, and a create refused because a record exists means another
// attempt recorded first, so Record reads that record and holds it. Only then does Record create
// the held record in the other bucket, so that bucket holds no record or the same one, and a
// later attempt's Record writes a record it lacks. Record returns an error and no commit when the
// first bucket neither creates nor returns a record, or when a read-back there after a refused
// create fails or finds no record that decodes. Once the first bucket holds a record, Record
// returns that record in every case, with an error when a read-back in the other bucket after a
// refused create fails or finds no record that decodes, and when the other bucket holds another
// commit or branch. When the other bucket refuses the create for another reason, the held record
// stands with no error.
func Record(ctx context.Context, store *codegraphbases.Store, buckets codegraphbases.BucketPair, repo, engineHash string, target Target) (Target, error) {
	name, err := ObjectName(repo, target.RepositoryID, engineHash, target.Run)
	if err != nil {
		return Target{}, err
	}
	if !commitPattern.MatchString(target.Commit) || target.DefaultBranch == "" {
		return Target{}, errors.New("a run target needs a full commit and a default branch")
	}
	regions := buckets.Regions()
	if len(regions) != 2 || buckets[regions[0]] == "" || buckets[regions[1]] == "" || buckets[regions[0]] == buckets[regions[1]] {
		return Target{}, errors.New("a run target record needs two distinct buckets")
	}
	held, _, err := claim(ctx, store, buckets[regions[0]], name, target)
	if err != nil {
		return Target{}, fmt.Errorf("%s: %w", regions[0], err)
	}
	recorded, lost, err := claim(ctx, store, buckets[regions[1]], name, held)
	switch {
	case lost && err != nil:
		return held, fmt.Errorf("%s: %w", regions[1], err)
	case lost && !sameTarget(held, recorded):
		return held, fmt.Errorf("%w: run %s records commit %s on branch %q in %s and commit %s on branch %q in %s",
			codegraphbases.ErrObjectIntegrity, target.Run, held.Commit, held.DefaultBranch, regions[0], recorded.Commit, recorded.DefaultBranch, regions[1])
	}
	return held, nil
}

func claim(ctx context.Context, store *codegraphbases.Store, bucket, name string, want Target) (Target, bool, error) {
	err := create(ctx, store, bucket, name, want)
	if err == nil {
		return want, false, nil
	}
	if !preconditionFailed(err) {
		return Target{}, false, err
	}
	recorded, found, err := readRecord(ctx, store, bucket, name, want.RepositoryID, want.Run)
	if err == nil && !found {
		err = errors.New("the create found a record that the read did not find")
	}
	if err != nil {
		return Target{}, true, err
	}
	return recorded, true, nil
}

func sameTarget(a, b Target) bool {
	return a.Commit == b.Commit && a.DefaultBranch == b.DefaultBranch
}

func readRecord(ctx context.Context, store *codegraphbases.Store, bucket, name string, repositoryID int64, run string) (Target, bool, error) {
	r, err := store.Client.Bucket(bucket).Object(name).NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return Target{}, false, nil
	}
	if err != nil {
		return Target{}, false, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	body, err := io.ReadAll(io.LimitReader(r, maxRecordBytes+1))
	if err = errors.Join(err, r.Close()); err != nil {
		return Target{}, false, fmt.Errorf("read gs://%s/%s: %w", bucket, name, err)
	}
	if len(body) > maxRecordBytes {
		return Target{}, false, fmt.Errorf("%w: gs://%s/%s exceeds %d bytes", codegraphbases.ErrObjectIntegrity, bucket, name, maxRecordBytes)
	}
	var target Target
	if err := jsonv2.Unmarshal(body, &target, jsonv2.RejectUnknownMembers(true)); err != nil {
		return Target{}, false, fmt.Errorf("%w: decode gs://%s/%s: %v", codegraphbases.ErrObjectIntegrity, bucket, name, err)
	}
	if target.Run != run || target.RepositoryID != repositoryID {
		return Target{}, false, fmt.Errorf("%w: gs://%s/%s records run %q of repository ID %d, expected run %q of repository ID %d",
			codegraphbases.ErrObjectIntegrity, bucket, name, target.Run, target.RepositoryID, run, repositoryID)
	}
	if !commitPattern.MatchString(target.Commit) || target.DefaultBranch == "" {
		return Target{}, false, fmt.Errorf("%w: gs://%s/%s records no full commit and default branch", codegraphbases.ErrObjectIntegrity, bucket, name)
	}
	return target, true, nil
}

func create(ctx context.Context, store *codegraphbases.Store, bucket, name string, target Target) error {
	body, err := json.Marshal(target)
	if err != nil {
		return err
	}
	writing, cancel := context.WithCancel(ctx)
	defer cancel()
	w := store.Client.Bucket(bucket).Object(name).If(storage.Conditions{DoesNotExist: true}).NewWriter(writing)
	w.ChunkSize = 0
	w.ContentType = "application/json"
	w.CRC32C = crc32.Checksum(body, castagnoli)
	w.SendCRC32C = true
	if _, err := w.Write(body); err != nil {
		cancel()
		return fmt.Errorf("write gs://%s/%s: %w", bucket, name, errors.Join(err, w.Close()))
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("write gs://%s/%s: %w", bucket, name, err)
	}
	if attrs := w.Attrs(); attrs == nil || attrs.Name != name || attrs.Generation <= 0 || attrs.Size != int64(len(body)) {
		return fmt.Errorf("%w: upload gs://%s/%s returned other object attributes", codegraphbases.ErrObjectIntegrity, bucket, name)
	}
	return nil
}

func preconditionFailed(err error) bool {
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed
}
