package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

// codegraphSourceTarget mirrors the builder's source record (package sourcetarget, Target): the
// commit a direct-route builder Job's fetch of the default branch found, written once per run
// before the Job builds (ruling 213 item 2).
type codegraphSourceTarget struct {
	Commit        string
	DefaultBranch string
	RepositoryID  int64
	Run           string
	Job           string
	PodUID        string
	RecordedAt    time.Time
}

// codegraphSourceTargetReader has the signature of the builder's sourcetarget.Read: found is false
// only when both buckets answer not-found; a read error, differing records, or a record of another
// run or repository is an error.
type codegraphSourceTargetReader func(ctx context.Context, store *codegraphbases.Store, buckets codegraphbases.BucketPair, repo string, repositoryID int64, engineHash, run string) (codegraphSourceTarget, bool, error)

// errCodegraphSourceTargetUnlinked fails a read closed until the builder's reader is linked.
var errCodegraphSourceTargetUnlinked = errors.New("UNKNOWN: the builder's source-target reader is not linked")

// ReadSourceTarget reads the source record of the request's run.
func (b *codegraphBackend) ReadSourceTarget(ctx context.Context, request codegraphsched.JobRequest) (codegraphsched.SourceTarget, bool, error) {
	buckets, err := b.buckets(request.Source.Test)
	if err != nil {
		return codegraphsched.SourceTarget{}, false, err
	}
	if b.readSourceTarget == nil {
		return codegraphsched.SourceTarget{}, false, errCodegraphSourceTargetUnlinked
	}
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	record, found, err := b.readSourceTarget(read, &b.store, buckets, request.Source.Repo, request.Source.RepositoryID, request.Engine.Hash, request.RunID)
	if err != nil || !found {
		return codegraphsched.SourceTarget{}, found, err
	}
	return codegraphsched.SourceTarget{Commit: record.Commit, DefaultBranch: record.DefaultBranch, RepositoryID: record.RepositoryID, Run: record.Run}, true, nil
}

// recordedCodegraphTarget gives a direct-route build with no target the commit its Job's source
// record names, so its receipts are verified against that commit and its result names it. No
// record leaves the request without a target. A record of another run, repository or branch fails
// closed.
func (b *codegraphBackend) recordedCodegraphTarget(ctx context.Context, request codegraphsched.JobRequest) (codegraphsched.JobRequest, error) {
	if request.Target != "" || request.Bundle != nil || (request.Kind != codegraphsched.KindFull && request.Kind != codegraphsched.KindUpdate) {
		return request, nil
	}
	record, found, err := b.ReadSourceTarget(ctx, request)
	if err != nil {
		return request, fmt.Errorf("read the source record of run %s: %w", request.RunID, err)
	}
	if !found {
		return request, nil
	}
	if record.Run != request.RunID || record.RepositoryID != request.Source.RepositoryID || record.DefaultBranch != request.Source.DefaultBranch ||
		!codegraphSourceCommit.MatchString(record.Commit) {
		return request, fmt.Errorf("%w: the source record of run %s names run %s, repository %d, branch %q and commit %q; the run builds repository %d at %q",
			codegraphsched.ErrJobRefused, request.RunID, record.Run, record.RepositoryID, record.DefaultBranch, record.Commit, request.Source.RepositoryID, request.Source.DefaultBranch)
	}
	request.Target = record.Commit
	return request, nil
}
