package main

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

// A direct-route first attempt sends no commit; its result names the commit its Job's source record
// names, and a record of another run, repository or branch fails closed (ruling 213 item 2).
func TestCodegraphDirectRouteResultNamesTheCommitItsSourceRecordNames(t *testing.T) {
	direct := func() codegraphsched.JobRequest {
		request := receiptRequest()
		request.Target = ""
		request.Source.DefaultBranch = "main"
		return request
	}
	recorded := codegraphSourceTarget{Commit: receiptCommit, DefaultBranch: "main", RepositoryID: receiptRepoID, Run: receiptRun}
	type read struct {
		repo, engine, run string
		repositoryID      int64
	}
	reader := func(record codegraphSourceTarget, found bool, err error, reads *[]read) codegraphSourceTargetReader {
		return func(_ context.Context, _ *codegraphbases.Store, _ codegraphbases.BucketPair, repo string, repositoryID int64, engineHash, run string) (codegraphSourceTarget, bool, error) {
			*reads = append(*reads, read{repo: repo, engine: engineHash, run: run, repositoryID: repositoryID})
			return record, found, err
		}
	}

	t.Run("recorded", func(t *testing.T) {
		f := newReceiptStorage(t)
		var reads []read
		f.backend.readSourceTarget = reader(recorded, true, nil, &reads)
		result, err := f.backend.RunResult(t.Context(), direct())
		if err != nil || result == nil || result.Target != receiptCommit || len(result.Receipts) != 2 {
			t.Fatalf("direct-route result = %+v, %v; want target %s and both receipts", result, err, receiptCommit)
		}
		if want := (read{repo: receiptRepo, engine: receiptEngine, run: receiptRun, repositoryID: receiptRepoID}); len(reads) != 1 || reads[0] != want {
			t.Fatalf("source record reads = %+v, want one read %+v", reads, want)
		}
	})

	t.Run("sealed-target", func(t *testing.T) {
		f := newReceiptStorage(t)
		var reads []read
		f.backend.readSourceTarget = reader(recorded, true, nil, &reads)
		result, err := f.backend.RunResult(t.Context(), receiptRequest())
		if err != nil || result == nil || result.Target != "" || len(reads) != 0 {
			t.Fatalf("a sealed target read the source record or changed the result: result=%+v reads=%d error=%v", result, len(reads), err)
		}
	})

	t.Run("no-record", func(t *testing.T) {
		f := newReceiptStorage(t)
		var reads []read
		f.backend.readSourceTarget = reader(codegraphSourceTarget{}, false, nil, &reads)
		request, err := f.backend.recordedCodegraphTarget(t.Context(), direct())
		if err != nil || request.Target != "" || len(reads) != 1 {
			t.Fatalf("no record = target %q, %d reads, %v; want no target and no error", request.Target, len(reads), err)
		}
	})

	t.Run("unlinked", func(t *testing.T) {
		f := newReceiptStorage(t)
		f.backend.readSourceTarget = nil
		result, err := f.backend.RunResult(t.Context(), direct())
		if result != nil || !errors.Is(err, errCodegraphSourceTargetUnlinked) {
			t.Fatalf("unlinked reader = %+v, %v; want a closed failure", result, err)
		}
	})

	readErr := errors.New("Central source record read denied")
	t.Run("read-error", func(t *testing.T) {
		f := newReceiptStorage(t)
		var reads []read
		f.backend.readSourceTarget = reader(codegraphSourceTarget{}, false, readErr, &reads)
		result, err := f.backend.RunResult(t.Context(), direct())
		if result != nil || !errors.Is(err, readErr) || errors.Is(err, codegraphsched.ErrJobRefused) {
			t.Fatalf("read error = %+v, %v; want the read error, not a refusal", result, err)
		}
	})

	for _, row := range []struct {
		name   string
		change func(*codegraphSourceTarget)
	}{
		{"another-run", func(r *codegraphSourceTarget) { r.Run = "another-run" }},
		{"another-repository", func(r *codegraphSourceTarget) { r.RepositoryID++ }},
		{"another-branch", func(r *codegraphSourceTarget) { r.DefaultBranch = "release" }},
		{"short-commit", func(r *codegraphSourceTarget) { r.Commit = receiptCommit[:12] }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			record := recorded
			row.change(&record)
			var reads []read
			f.backend.readSourceTarget = reader(record, true, nil, &reads)
			result, err := f.backend.RunResult(t.Context(), direct())
			if result != nil || !errors.Is(err, codegraphsched.ErrJobRefused) {
				t.Fatalf("mismatched source record %+v = %+v, %v; want a refusal", record, result, err)
			}
		})
	}
}
