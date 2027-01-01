package builder

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/codegraphbases/sourcetarget"
	"google.golang.org/api/googleapi"
)

const forkReleases = "https://github.com/sjawhar/codegraph/releases/download"
const parentRegionTimeout = 2 * time.Minute
const targetReadTimeout = 30 * time.Second
const targetRecordTimeout = time.Minute

type jobStorage struct {
	store        *codegraphbases.Store
	request      Request
	stderr       io.Writer
	scratch      string
	measurements *measurementReport
	job          *buildJob
}

type preparedBuild struct {
	generation *codegraphbases.PreparedGeneration
	entry      codegraphbases.Entry
	trace      string
	skipped    bool
}

func (b jobStorage) operations(kind jobspec.Kind, generation, jobName, podUID string) jobOperations {
	return jobOperations{
		writeSources: func(ctx context.Context, bucket string) error {
			_, err := b.store.PublishSources(ctx, bucket, b.request.Sources)
			return err
		},
		fetchProbe: b.fetch,
		build: func(ctx context.Context, job *buildJob) (preparedBuild, error) {
			return b.build(ctx, job, generation)
		},
		publish: func(ctx context.Context, bucket string, prepared preparedBuild) (codegraphbases.BucketResult, int64, error) {
			return b.publish(ctx, bucket, jobName, podUID, prepared)
		},
		maintain: func(ctx context.Context, bucket string) error {
			now := time.Now().UTC()
			switch kind {
			case jobspec.InitializeIndex:
				return b.store.InitializeIndex(ctx, bucket, b.request.Repo, b.request.RepositoryID, b.request.Engine)
			case jobspec.Withdraw:
				return b.store.WithdrawFromExistingIndex(ctx, bucket, b.request.Repo, b.request.RepositoryID, b.request.Engine, b.request.WithdrawGeneration)
			case jobspec.BucketGC:
				remaining, err := BucketGC(ctx, b.store, bucket, b.request.Repo, b.request.RepositoryID, b.request.Engine, now)
				if err == nil {
					fmt.Fprintf(b.stderr, "bucket gc %s: %d generation objects remain\n", bucket, remaining)
				}
				return err
			case jobspec.Retire:
				return Retire(ctx, b.store, bucket, b.request.Repo, b.request.RepositoryID, b.request.Engine, now)
			default:
				return nil
			}
		},
	}
}

func (b jobStorage) fetch(ctx context.Context) (int64, error) {
	input := SourceInputs{
		Repo: b.request.Repo, Commit: b.request.Commit, Dir: filepath.Join(b.scratch, "source"), BrokerURL: b.request.BrokerURL,
		BrokerProfile: b.request.BrokerProfile,
		RepositoryID:  b.request.RepositoryID,
	}
	if b.request.Bundle != nil {
		input.BundlePath = filepath.Join(b.scratch, "source.bundle")
		bytes, err := b.stageSourceBundle(ctx, input.BundlePath)
		if err != nil {
			return bytes, err
		}
		return bytes, CheckoutSource(ctx, input)
	}
	targeted := b.job.kind == jobspec.Full || b.job.kind == jobspec.Update
	if targeted {
		if !maps.Equal(b.request.Buckets, b.targetPair()) {
			return 0, &typedReason{reason: "the run's target is read and recorded only with both configured bucket roles verified"}
		}
		recorded, err := b.readTarget(ctx)
		if err != nil {
			return 0, err
		}
		input.Commit = cmp.Or(recorded, input.Commit)
	}
	if err := b.job.phase(ctx, "resolve-source", func() error {
		resolved, err := ResolveSource(ctx, input)
		if err == nil {
			b.job.sourceResolution = &resolved
			input.Repo = resolved.ResolvedName
		}
		return err
	}); err != nil {
		return 0, err
	}
	if !targeted {
		return 0, CheckoutSource(ctx, input)
	}
	return 0, b.recordTarget(ctx, input)
}

func (b jobStorage) targetPair() codegraphbases.BucketPair {
	if b.request.Test {
		return b.request.TestBuckets
	}
	return b.request.ProductionBuckets
}

func (b jobStorage) readTarget(ctx context.Context) (string, error) {
	readCtx, cancel := context.WithTimeout(ctx, targetReadTimeout)
	defer cancel()
	record, found, err := sourcetarget.Read(readCtx, b.store, b.targetPair(), b.request.Repo, b.request.RepositoryID, b.request.Engine.Hash, b.request.Run)
	if err != nil {
		return "", &typedReason{reason: "the run's target record could not be read", err: err}
	}
	if !found {
		return "", nil
	}
	b.job.result.TargetCommit = record.Commit
	if record.DefaultBranch != b.request.DefaultBranch {
		return "", otherBranch(b.request, record)
	}
	if b.request.Commit != "" && b.request.Commit != record.Commit {
		return "", fmt.Errorf("the request names commit %s, but run %s recorded target %s", b.request.Commit, b.request.Run, record.Commit)
	}
	return record.Commit, nil
}

func (b jobStorage) recordTarget(ctx context.Context, input SourceInputs) error {
	candidate, fetched := input.Commit, input.Commit == ""
	if fetched {
		tip, err := checkoutBranch(ctx, input, b.request.DefaultBranch)
		if err != nil {
			return err
		}
		candidate = tip
	} else if err := CheckoutSource(ctx, input); err != nil {
		return err
	}
	b.job.result.TargetCommit = candidate
	recordCtx, cancel := context.WithTimeout(ctx, targetRecordTimeout)
	defer cancel()
	held, err := sourcetarget.Record(recordCtx, b.store, b.targetPair(), b.request.Repo, b.request.Engine.Hash, sourcetarget.Target{
		Commit: candidate, DefaultBranch: b.request.DefaultBranch, RepositoryID: b.request.RepositoryID, Run: b.request.Run,
		Job: b.job.result.Job, PodUID: b.job.result.PodUID, RecordedAt: b.job.now().UTC(),
	})
	if held.Commit != "" {
		b.job.result.TargetCommit = held.Commit
	}
	if err != nil {
		reason := "the run's target record could not be written"
		if held.Commit != "" && held.Commit != candidate {
			reason = fmt.Sprintf("run %s recorded target %s, not commit %s that this attempt checked out, and the run's target record could not be written", b.request.Run, held.Commit, candidate)
		}
		return &typedReason{reason: reason, err: err}
	}
	if held.DefaultBranch != b.request.DefaultBranch {
		return otherBranch(b.request, held)
	}
	if held.Commit == candidate {
		return nil
	}
	if !fetched {
		return fmt.Errorf("run %s recorded target %s, not commit %s that this attempt checked out", b.request.Run, held.Commit, candidate)
	}
	fmt.Fprintf(b.stderr, "run %s already recorded target %s; building it, not the fetched tip %s\n", b.request.Run, held.Commit, candidate)
	if err := os.RemoveAll(input.Dir); err != nil {
		return err
	}
	input.Commit = held.Commit
	return CheckoutSource(ctx, input)
}

func otherBranch(req Request, record sourcetarget.Target) error {
	return &typedReason{
		reason: fmt.Sprintf("run %s recorded target %s on another branch than the run's", req.Run, record.Commit),
		err:    fmt.Errorf("run %s recorded target %s on branch %q, not on the run's branch %q", req.Run, record.Commit, record.DefaultBranch, req.DefaultBranch),
	}
}

func (b jobStorage) newestNamesTarget(ctx context.Context, target string) bool {
	regions := b.request.Buckets.Regions()
	if len(regions) == 0 {
		return false
	}
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	indexes, err := b.store.ReadRepositoryIndexes(readCtx, b.targetPair(), b.request.Repo, b.request.RepositoryID, b.request.Engine.Hash)
	if err != nil {
		b.job.indexReasons = append(b.job.indexReasons, "skip check: the repository's indexes could not be named")
		return false
	}
	if len(indexes.Withdrawals.Unread) != 0 {
		for _, unread := range indexes.Withdrawals.Unread {
			b.job.indexReasons = append(b.job.indexReasons, "skip check: "+unread)
		}
		return false
	}
	for _, region := range regions {
		entry, err := b.store.NewestUsable(readCtx, b.request.Buckets[region], b.request.Repo, b.request.RepositoryID, indexes)
		if err != nil || entry.Commit != target {
			return false
		}
	}
	return true
}

type parentCandidate struct {
	region string
	entry  codegraphbases.Entry
}

type parentStore interface {
	ReadParentCandidates(context.Context, string, string, int64, string) (codegraphbases.Index, error)
	Download(context.Context, string, string, int64, string, codegraphbases.Entry, string) (int64, error)
}

type typedReason struct {
	reason string
	err    error
}

func (e *typedReason) Error() string { return e.reason }
func (e *typedReason) Unwrap() error { return e.err }

func withheldIntegrity(prefix string, err error) error {
	if !errors.Is(err, codegraphbases.ErrObjectIntegrity) {
		return err
	}
	return &typedReason{reason: prefix + "the index or an object it lists failed verification", err: err}
}

func withheldDownload(region, generation string, err error) error {
	class := "parent download failed"
	var local *os.PathError
	var status *googleapi.Error
	switch {
	case errors.Is(err, codegraphbases.ErrObjectIntegrity):
		class = "parent objects failed verification"
	case errors.Is(err, storage.ErrObjectNotExist):
		class = "parent object missing"
	case errors.Is(err, context.DeadlineExceeded):
		class = "parent download timed out"
	case errors.As(err, &local):
		class = localFailure("parent staging", err)
	case errors.As(err, &status):
		class = fmt.Sprintf("parent download failed with HTTP %d", status.Code)
	}
	return &typedReason{reason: fmt.Sprintf("%s parent %s: %s", region, generation, class), err: err}
}

func localFailure(step string, err error) string {
	class := step + " failed"
	var errno syscall.Errno
	if errors.As(err, &errno) {
		class += ": " + errno.Error()
	}
	return class
}

func withheldLocal(region, generation, step string, err error) error {
	return &typedReason{reason: fmt.Sprintf("%s parent %s: %s", region, generation, localFailure(step, err)), err: err}
}

func installParent(ctx context.Context, store parentStore, req Request, scratch, engineStore string) (*codegraphbases.RunParent, []string, int64, error) {
	indexName, err := codegraphbases.IndexObjectName(req.Repo, req.RepositoryID, req.Engine.Hash)
	if err != nil {
		return nil, nil, 0, err
	}
	regions := req.Buckets.Regions()
	indexes := make([]codegraphbases.Index, len(regions))
	errs := make([]error, len(regions))
	var reads sync.WaitGroup
	for i, region := range regions {
		reads.Go(func() {
			readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			indexes[i], errs[i] = store.ReadParentCandidates(readCtx, req.Buckets[region], req.Repo, req.RepositoryID, req.Engine.Hash)
		})
	}
	reads.Wait()
	var roles, unread, failed, missing []error
	var reasons []string
	if !req.Test {
		for _, region := range req.ProductionBuckets.Regions() {
			if req.Buckets[region] == "" {
				roles = append(roles, fmt.Errorf("%s parent index skipped because the bucket role is unverified", region))
			}
		}
	}
	withdrawn := make(map[string]bool)
	for _, index := range indexes {
		addWithdrawals(withdrawn, index)
	}
	var candidates []parentCandidate
	for i, index := range indexes {
		if errs[i] != nil {
			read := &typedReason{reason: "index-unreadable: gs://" + req.Buckets[regions[i]] + "/" + indexName, err: errs[i]}
			if errors.Is(errs[i], codegraphbases.ErrIndexPartial) {
				read.reason = "index-partial: gs://" + req.Buckets[regions[i]] + "/" + indexName
			}
			unread = append(unread, read)
			reasons = append(reasons, read.reason)
		}
		for _, entry := range index.Entries {
			if !withdrawn[entry.Generation] {
				candidates = append(candidates, parentCandidate{region: regions[i], entry: entry})
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, reasons, 0, err
	}
	slices.SortStableFunc(candidates, func(a, b parentCandidate) int {
		if (a.entry.Generation == req.Predecessor) != (b.entry.Generation == req.Predecessor) {
			if a.entry.Generation == req.Predecessor {
				return -1
			}
			return 1
		}
		if sequence := cmp.Compare(b.entry.RunSequence, a.entry.RunSequence); sequence != 0 {
			return sequence
		}
		return b.entry.PublishedAt.Compare(a.entry.PublishedAt)
	})
	transfers := make(map[string]context.Context, len(regions))
	for _, candidate := range candidates {
		transfer, ok := transfers[candidate.region]
		if !ok {
			var cancel context.CancelFunc
			transfer, cancel = context.WithTimeout(ctx, parentRegionTimeout)
			defer cancel()
			transfers[candidate.region] = transfer
		}
		if ctx.Err() != nil {
			return nil, reasons, 0, ctx.Err()
		}
		if err := transfer.Err(); err != nil {
			failed = append(failed, fmt.Errorf("%s parent %s download skipped: %w", candidate.region, candidate.entry.Generation, err))
			continue
		}
		stage, err := os.MkdirTemp(scratch, "parent-")
		if err != nil {
			return nil, reasons, 0, withheldLocal(candidate.region, candidate.entry.Generation, "parent staging", err)
		}
		bucket := req.Buckets[candidate.region]
		bytes, err := store.Download(transfer, bucket, req.Repo, req.RepositoryID, req.Engine.Hash, candidate.entry, stage)
		if err != nil {
			cause := withheldDownload(candidate.region, candidate.entry.Generation, err)
			if clear := os.RemoveAll(stage); clear != nil {
				return nil, reasons, 0, errors.Join(cause, withheldLocal(candidate.region, candidate.entry.Generation, "parent staging cleanup", clear))
			}
			if ctx.Err() != nil {
				return nil, reasons, 0, ctx.Err()
			}
			var local *os.PathError
			if errors.As(err, &local) {
				return nil, reasons, 0, cause
			}
			if errors.Is(err, storage.ErrObjectNotExist) && transfer.Err() == nil {
				missing = append(missing, cause)
			} else {
				failed = append(failed, cause)
			}
			continue
		}
		base := filepath.Join(engineStore, filepath.FromSlash(req.Repo), "bases", candidate.entry.Generation)
		if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
			return nil, reasons, 0, withheldLocal(candidate.region, candidate.entry.Generation, "parent install", err)
		}
		if err := os.Rename(stage, base); err != nil {
			return nil, reasons, 0, withheldLocal(candidate.region, candidate.entry.Generation, "parent install", err)
		}
		return &codegraphbases.RunParent{Generation: candidate.entry.Generation, Bucket: candidate.region}, reasons, bytes, nil
	}
	causes := slices.Concat(roles, unread, failed, missing)
	if len(roles)+len(failed) != 0 || slices.ContainsFunc(unread, func(read error) bool { return !errors.Is(read, codegraphbases.ErrIndexPartial) }) {
		return nil, nil, 0, errors.Join(append([]error{errors.New("could not verify parent absence")}, causes...)...)
	}
	return nil, nil, 0, &stageFailure{outcome: "parent-missing", err: errors.Join(append([]error{errors.New("no usable parent in either bucket")}, causes...)...)}
}

func addWithdrawals(withdrawn map[string]bool, index codegraphbases.Index) {
	for _, generation := range index.Withdrawn {
		withdrawn[generation] = true
	}
	for _, entry := range index.Entries {
		if entry.Withdrawn {
			withdrawn[entry.Generation] = true
		}
	}
}

func (b jobStorage) build(ctx context.Context, j *buildJob, generation string) (preparedBuild, error) {
	var engine *Codegraph
	if err := j.phase(ctx, "engine", func() error {
		var err error
		engine, err = PrepareEngine(ctx, EngineInputs{
			ReleaseBaseURL: cmp.Or(b.request.ReleaseBaseURL, forkReleases), Release: b.request.Engine.Release,
			ArchiveSHA256: b.request.ArchiveSHA256,
			EngineHash:    b.request.Engine.Hash, WorkDir: b.scratch, Settings: b.request.Engine.Settings,
		})
		return err
	}); err != nil {
		if errors.Is(err, ErrEngineMismatch) {
			err = &stageFailure{outcome: "engine-mismatch", err: err}
		}
		return preparedBuild{}, err
	}
	var tree, target string
	if err := j.phase(ctx, "fetch", func() error {
		bytes, err := b.fetch(ctx)
		j.result.Bytes += bytes
		if err != nil {
			return err
		}
		target = cmp.Or(j.result.TargetCommit, b.request.Commit)
		j.result.TargetCommit = target
		tree, err = sourceTree(ctx, filepath.Join(b.scratch, "source"), target)
		return err
	}); err != nil {
		return preparedBuild{}, err
	}
	if b.request.Bundle == nil {
		skip := false
		if err := j.phase(ctx, "index", func() error {
			skip = b.newestNamesTarget(ctx, target)
			return nil
		}); err != nil {
			return preparedBuild{}, err
		}
		if skip {
			fmt.Fprintf(b.stderr, "the newest usable entry in each bucket names target %s: skipped\n", target)
			return preparedBuild{skipped: true}, nil
		}
	}

	input := BuildInputs{
		Store: filepath.Join(b.scratch, "store"), Repo: b.request.Repo, Branch: b.request.DefaultBranch,
		SourceClone: filepath.Join(b.scratch, "source"), Commit: target, Generation: generation,
		RepositoryID: b.request.RepositoryID, observePhase: j.recordEnginePhase,
		observeMemoryBound: func(bound memoryBound) {
			fmt.Fprintln(b.stderr, bound)
			if b.measurements != nil {
				b.measurements.recordMemoryBound(bound)
			}
		},
	}
	if j.kind == jobspec.Update {
		if err := j.phase(ctx, "parent", func() error {
			parent, reasons, bytes, err := installParent(ctx, b.store, b.request, b.scratch, input.Store)
			j.result.Parent = parent
			j.indexReasons = append(j.indexReasons, reasons...)
			j.result.Bytes += bytes
			return err
		}); err != nil {
			return preparedBuild{}, err
		}
		input.Parent = j.result.Parent.Generation
		input.TracePath = filepath.Join(b.scratch, "parse-trace")
	}
	if j.kind == jobspec.Full && b.request.Predecessor != "" {
		fmt.Fprintf(b.stderr, "full build predecessor: %s\n", b.request.Predecessor)
	}
	var output BuildOutput
	if err := j.phase(ctx, string(j.kind), func() error {
		var err error
		output, err = engine.Build(ctx, input)
		if err != nil {
			var invariant *InvariantError
			if errors.As(err, &invariant) {
				return &stageFailure{outcome: "invariant", err: err}
			}
			return err
		}
		if j.fault.kind == "invariant" {
			return &stageFailure{outcome: "invariant", err: errors.New("injected invariant failure")}
		}
		return nil
	}); err != nil {
		return preparedBuild{}, err
	}
	fmt.Fprintf(b.stderr, "codegraph peak RSS: %d bytes\n", output.PeakRSSBytes)
	if b.measurements != nil {
		b.measurements.ProcessPeakRSSBytes = output.PeakRSSBytes
	}
	if output.WriteBytes != nil {
		fmt.Fprintf(b.stderr, "codegraph update wrote %d bytes\n", *output.WriteBytes)
	}
	return b.compress(ctx, j, output, input.TracePath, tree)
}

func (b jobStorage) compress(ctx context.Context, j *buildJob, output BuildOutput, tracePath, tree string) (preparedBuild, error) {
	var prepared preparedBuild
	err := j.phase(ctx, "compress", func() error {
		if tracePath != "" {
			target := tracePath + ".zst"
			if err := compressParseTrace(ctx, tracePath, target); err != nil {
				return fmt.Errorf("UNKNOWN: package codegraph parser trace: %w", err)
			}
			prepared.trace = target
		}
		var err error
		prepared.generation, err = codegraphbases.PrepareGenerationWithCompressor(ctx, filepath.Dir(output.ManifestPath), CompressDatabaseStream)
		if errors.Is(err, codegraphbases.ErrObjectIntegrity) {
			return fmt.Errorf("read sealed generation for publication: %w", ErrEngineOutputMalformed)
		}
		if err != nil {
			return err
		}
		manifest := prepared.generation.Manifest()
		if manifest.Tree != tree {
			return errors.New("sealed generation manifest names a tree other than the requested commit's tree")
		}
		prepared.entry = codegraphbases.Entry{
			RepositoryID: manifest.RepositoryID,
			Generation:   manifest.Generation, Parent: manifest.Parent, Commit: manifest.Commit, Tree: manifest.Tree,
			Created: j.now().UTC(), Run: b.request.Run, RunSequence: b.request.RunSequence, Kind: string(j.kind),
		}
		return nil
	})
	if err == nil && b.measurements != nil {
		err = j.phase(ctx, "measure-compression", func() error {
			measurements, err := MeasureCompression(ctx, output.DatabasePath, b.scratch)
			if err != nil {
				return err
			}
			b.measurements.addCompression(measurements)
			return nil
		})
	}
	return prepared, err
}

func (b jobStorage) publish(ctx context.Context, bucket, jobName, podUID string, prepared preparedBuild) (codegraphbases.BucketResult, int64, error) {
	var bytes int64
	var traceWritten bool
	var trace func(context.Context) error
	if prepared.trace != "" {
		trace = func(ctx context.Context) error {
			object, err := codegraphbases.ParseTraceObjectName(b.request.Repo, b.request.RepositoryID, b.request.Engine.Hash, jobName, podUID)
			if err != nil {
				return err
			}
			bytes, err = b.uploadTrace(ctx, bucket, object, prepared.trace)
			traceWritten = err == nil
			return err
		}
	}
	status, entry, err := b.store.PublishPreparedGeneration(ctx, bucket, b.request.Repo, b.request.Engine, prepared.entry, prepared.generation, trace)
	if err != nil {
		return codegraphbases.BucketResult{}, bytes, err
	}
	if trace != nil && !traceWritten {
		if err := trace(ctx); err != nil {
			return codegraphbases.BucketResult{}, bytes, err
		}
	}
	if status == "ok" {
		bytes += entry.Manifest.Size + entry.Database.Size
		retentionCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := Prune(retentionCtx, b.store, bucket, b.request.Repo, b.request.RepositoryID, b.request.Engine, time.Now().UTC()); err != nil {
			fmt.Fprintf(b.stderr, "prune %s after publication: %v\n", bucket, withheldIntegrity("", err))
		}
	}
	return codegraphbases.BucketResult{Result: status, Entry: entry.Generation}, bytes, nil
}

func (b jobStorage) uploadTrace(ctx context.Context, bucket, object, path string) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	writer := b.store.Client.Bucket(bucket).Object(object).If(storage.Conditions{DoesNotExist: true}).NewWriter(ctx)
	writer.ContentType = "application/zstd"
	bytes, err := io.Copy(writer, file)
	if err != nil {
		_ = writer.CloseWithError(err)
		return bytes, err
	}
	return bytes, writer.Close()
}
