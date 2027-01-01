// Package sourcetarget records the commit that a build run builds on the direct source route.
// The first attempt of a run records the branch tip its fetch found, and each later attempt of
// the run reads that record and builds the same commit.
package sourcetarget

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

var errNotBuilt = errors.New("run target records are not built yet")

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

// ObjectName returns the key of a run's target record.
func ObjectName(repo string, repositoryID int64, engineHash, run string) (string, error) {
	return "", errNotBuilt
}

// Read returns the run's target record from the two buckets of the pair.
func Read(ctx context.Context, store *codegraphbases.Store, buckets codegraphbases.BucketPair, repo string, repositoryID int64, engineHash, run string) (Target, bool, error) {
	return Target{}, false, errNotBuilt
}

// Record creates the run's target record in each bucket of the pair and returns the record that holds.
func Record(ctx context.Context, store *codegraphbases.Store, buckets codegraphbases.BucketPair, repo, engineHash string, target Target) (Target, error) {
	return Target{}, errNotBuilt
}
