package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/readprofiles"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"google.golang.org/api/iterator"
)

func (b *codegraphBackend) Head(ctx context.Context, source codegraphsched.Source) (string, error) {
	if _, err := b.buckets(source.Test); err != nil {
		return "", err
	}
	owner, name, err := codegraphRepository(source.Repo)
	if err != nil {
		return "", err
	}
	grant, err := b.airlockGrant(ctx, source.Repo)
	if err != nil {
		return "", err
	}
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	read, github, token, err := b.gitHubRead(read, grant, owner, name)
	if err != nil {
		return "", err
	}
	repository, err := github.Repository(read, token, owner, name)
	if err != nil {
		return "", redactCodegraphRead(grant, token, err)
	}
	if source.RepositoryID <= 0 || repository.ID != source.RepositoryID || !strings.EqualFold(repository.FullName, owner+"/"+name) {
		return "", fmt.Errorf("GitHub repository %s (ID %d) does not match source %s (ID %d)", repository.FullName, repository.ID, source.Repo, source.RepositoryID)
	}
	head, err := github.Branch(read, token, owner, name, source.DefaultBranch)
	return head, redactCodegraphRead(grant, token, err)
}

func redactCodegraphRead(grant *brokertokens.Grant, token string, err error) error {
	if err == nil {
		return nil
	}
	if grant == nil {
		grant = &brokertokens.Grant{Placeholder: token}
	}
	return errors.New(grant.Redact(err.Error()))
}

// airlockGrant is the grant a read of repo goes out with, or nil when the scheduler reads with the
// GitHub App and holds no read profiles. With the read profiles every read goes through the
// airlock proxy under the profile of repo's owner, so a refused grant is the read's error and no
// read goes out, and a repository whose owner no profile covers is source-unreadable before any
// call.
func (b *codegraphBackend) airlockGrant(ctx context.Context, repo string) (*brokertokens.Grant, error) {
	if b.airlock == nil {
		return nil, nil
	}
	profile, covered := b.airlock.profiles[readprofiles.Owner(repo)]
	if !covered {
		return nil, fmt.Errorf("%w: no read profile covers the owner of %s", codegraphsched.ErrSourceUnreadable, repo)
	}
	ask, cancel := context.WithTimeout(ctx, codegraphGrantTimeout)
	defer cancel()
	grant, err := b.airlock.broker.Grant(ask, profile)
	if err != nil {
		return nil, fmt.Errorf("read %s through the airlock proxy: %w", repo, err)
	}
	slog.InfoContext(ctx, "dispatch codegraph bases: airlock GitHub grant used", "profile", grant.Profile, "repository", repo, "grant", grant.ID)
	return &grant, nil
}

// gitHubRead is the context, client and token a read of owner/name takes: the grant on the
// context, the airlock client and the grant's placeholder for a granted read, and the App client
// and the repository's installation token for any other.
func (b *codegraphBackend) gitHubRead(read context.Context, grant *brokertokens.Grant, owner, name string) (context.Context, *githubapp.Client, string, error) {
	if grant != nil {
		return brokertokens.WithGrant(read, *grant), b.airlock.github, grant.Placeholder, nil
	}
	token, err := b.repositoryToken(read, owner, name)
	return read, b.github, token, err
}

func (b *codegraphBackend) repositoryToken(ctx context.Context, owner, name string) (string, error) {
	if b.github == nil {
		return "", fmt.Errorf("%w: the scheduler holds no GitHub credential for %s/%s", codegraphsched.ErrSourceUnreadable, owner, name)
	}
	token, err := b.github.RepositoryToken(ctx, owner, name)
	if errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrInstallationSuspended) || errors.Is(err, githubapp.ErrNoLiveToken) {
		return "", fmt.Errorf("%w: %s/%s: %w", codegraphsched.ErrSourceUnreadable, owner, name, err)
	}
	return token, err
}

func codegraphRepository(repo string) (string, string, error) {
	raw, ok := strings.CutPrefix(repo, "github.com/")
	owner, name, found := strings.Cut(raw, "/")
	if !ok || !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", errors.New("expected github.com/owner/repository")
	}
	return owner, name, nil
}

func (b *codegraphBackend) observationBuckets(ctx context.Context, test bool) (codegraphbases.BucketPair, error) {
	buckets, err := b.buckets(test)
	if err != nil {
		return nil, err
	}
	if err := b.verifyObservationBuckets(ctx, test, buckets); err != nil {
		return nil, err
	}
	return buckets, nil
}

func (b *codegraphBackend) verifyObservationBuckets(ctx context.Context, test bool, buckets codegraphbases.BucketPair) error {
	if !test {
		return nil
	}
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	if err := testguard.VerifyMarkers(read, b.store.Client, buckets); err != nil {
		return fmt.Errorf("verify test bucket markers before inventory: %w", err)
	}
	return nil
}

func (b *codegraphBackend) initializerObservationBuckets(ctx context.Context, chain codegraphsched.Chain, request codegraphsched.JobRequest) (codegraphbases.BucketPair, error) {
	buckets, err := b.initializerBucketsForChain(chain, request)
	if err != nil {
		return nil, err
	}
	return buckets, b.verifyObservationBuckets(ctx, request.Test, buckets)
}

func (b *codegraphBackend) initializerBucketsForChain(chain codegraphsched.Chain, request codegraphsched.JobRequest) (codegraphbases.BucketPair, error) {
	if request.ChainID != chain.ID || request.Test != chain.Source.Test ||
		request.Source.Repo != chain.Source.Repo || request.Source.RepositoryID != chain.Source.RepositoryID ||
		request.Engine.Hash != chain.Engine.Hash || request.Engine.Release != chain.Engine.Release ||
		!maps.Equal(request.Engine.Settings, chain.Engine.Settings) {
		return nil, fmt.Errorf("initializer Job %s belongs to another index address", request.Name)
	}
	requireUID := !chain.InitializerReceiptReadback || len(chain.AdditionalInitializerReadbacks) != 0
	return b.sealedInitializerBuckets(request, requireUID)
}

func (b *codegraphBackend) ReadState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	if len(chain.AdditionalInitializerReadbacks) != 0 {
		return b.readGroupedInitializerState(ctx, chain)
	}
	buckets, err := b.chainObservationBuckets(ctx, chain)
	if err != nil {
		return [2]codegraphsched.BucketState{}, err
	}
	return b.readBucketStates(ctx, chain, buckets)
}

func (b *codegraphBackend) chainObservationBuckets(ctx context.Context, chain codegraphsched.Chain) (codegraphbases.BucketPair, error) {
	if chain.InitializerReadback != nil {
		return b.initializerObservationBuckets(ctx, chain, *chain.InitializerReadback)
	}
	return b.observationBuckets(ctx, chain.Source.Test)
}

func (b *codegraphBackend) readBucketStates(ctx context.Context, chain codegraphsched.Chain, buckets codegraphbases.BucketPair) ([2]codegraphsched.BucketState, error) {
	indexes, err := b.readChainIndexes(ctx, chain, buckets)
	if err != nil {
		return [2]codegraphsched.BucketState{}, err
	}
	return b.bucketStates(ctx, chain, buckets, indexes, codegraphWithdrawals{indexes.Withdrawals})
}

// readChainIndexes reads the chain's index once in each bucket of the pair.
func (b *codegraphBackend) readChainIndexes(ctx context.Context, chain codegraphsched.Chain, buckets codegraphbases.BucketPair) (codegraphbases.RepositoryIndexes, error) {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	return b.store.ReadRepositoryIndexes(read, buckets, chain.Source.Repo, chain.Source.RepositoryID, chain.Engine.Hash)
}

// codegraphWithdrawals is the withdrawal set of one chain observation: every withdrawal that
// parsed in every index the observation read, also in an index read only partly (rulings 196,
// 196b and 196c). Selection, currency and lag all follow each bucket's newest generation
// outside this set.
type codegraphWithdrawals []codegraphbases.Withdrawals

func (w codegraphWithdrawals) withdrawn(generation string) bool {
	return slices.ContainsFunc(w, func(set codegraphbases.Withdrawals) bool { return set.Withdrawn(generation) })
}

func (b *codegraphBackend) bucketStates(ctx context.Context, chain codegraphsched.Chain, buckets codegraphbases.BucketPair, indexes codegraphbases.RepositoryIndexes, withdrawals codegraphWithdrawals) ([2]codegraphsched.BucketState, error) {
	var states [2]codegraphsched.BucketState
	var errs []error
	for i, region := range codegraphRegions {
		bucket := buckets[region]
		state, err := b.readBucketState(ctx, bucket, chain, indexes.Buckets[bucket], unreadIndexReason(indexes.Withdrawals, bucket), withdrawals)
		states[i] = state
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", region, err))
		}
	}
	return states, errors.Join(errs...)
}

// unreadIndexReason returns the typed reason that names bucket's index object when that index
// was read only partly or could not be read.
func unreadIndexReason(withdrawals codegraphbases.Withdrawals, bucket string) string {
	for _, reason := range withdrawals.Unread {
		if strings.Contains(reason, ": gs://"+bucket+"/") {
			return reason
		}
	}
	return ""
}

// unreadIndexError is a region's error for an index read only partly or not at all. Its text
// is the typed reason alone: a partial read's own error can quote the index (ruling 196b item
// 2), and an index that cannot be read gives its reason with no other text (rulings 145 and
// 196d item 2). The read's error stays reachable through Unwrap.
type unreadIndexError struct {
	reason string
	err    error
}

func (e *unreadIndexError) Error() string { return e.reason }

func (e *unreadIndexError) Unwrap() error { return e.err }

func (b *codegraphBackend) ReadSeedReceipts(ctx context.Context, chain codegraphsched.Chain) (codegraphsched.SeedReceipts, error) {
	buckets, err := b.chainObservationBuckets(ctx, chain)
	if err != nil {
		return codegraphsched.SeedReceipts{}, err
	}
	var receipts codegraphsched.SeedReceipts
	for i, region := range codegraphRegions {
		read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
		regional, err := b.store.ReadSeedReceipts(read, buckets[region], chain.Source.Repo, chain.Source.RepositoryID, chain.Engine.Hash)
		cancel()
		if err != nil {
			return codegraphsched.SeedReceipts{}, fmt.Errorf("%s: %w", region, err)
		}
		receipts[i] = regional
	}
	return receipts, nil
}

func storedCodegraphEngine(engine codegraphsched.Engine) codegraphbases.Engine {
	return codegraphbases.Engine{Hash: engine.Hash, Release: engine.Release, Settings: engine.Settings}
}

func (b *codegraphBackend) indexObservation(bucket string, source codegraphsched.Source, engine codegraphsched.Engine, index codegraphbases.Index, conflicting bool) *codegraphsched.IndexObservation {
	return &codegraphsched.IndexObservation{
		Bucket: bucket, Entries: index.Entries, Retired: index.Retired, ConflictingSequences: conflicting,
		ReadSeedReceipts: func(ctx context.Context) (map[string]string, error) {
			read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
			defer cancel()
			return b.store.ReadSeedReceipts(read, bucket, source.Repo, source.RepositoryID, engine.Hash)
		},
	}
}

func (b *codegraphBackend) readBucketState(ctx context.Context, bucket string, chain codegraphsched.Chain, indexRead codegraphbases.BucketIndexRead, unread string, withdrawals codegraphWithdrawals) (codegraphsched.BucketState, error) {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	index, readErr := indexRead.Index, indexRead.Err
	if unread != "" {
		return codegraphsched.BucketState{}, &unreadIndexError{reason: unread, err: readErr}
	}
	if !indexRead.Complete && readErr == nil {
		return codegraphsched.BucketState{}, fmt.Errorf("index in %s was read only partly", bucket)
	}
	if readErr != nil && !errors.Is(readErr, storage.ErrObjectNotExist) {
		return codegraphsched.BucketState{}, readErr
	}
	if readErr == nil {
		if err := codegraphbases.CheckIndexEngine(bucket, index, storedCodegraphEngine(chain.Engine)); err != nil {
			return codegraphsched.BucketState{}, err
		}
	}
	state, err := indexSequenceState(index)
	if readErr == nil {
		state.Index = b.indexObservation(bucket, chain.Source, chain.Engine, index, err != nil)
	}
	if err != nil {
		return state, err
	}
	state.Readable = true
	state.IndexMissing = errors.Is(readErr, storage.ErrObjectNotExist)
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		if withdrawals.withdrawn(entry.Generation) {
			continue
		}
		err = b.store.CheckEntry(read, bucket, chain.Source.Repo, chain.Source.RepositoryID, chain.Engine.Hash, entry)
		if errors.Is(err, storage.ErrObjectNotExist) || errors.Is(err, codegraphbases.ErrObjectIntegrity) {
			continue
		}
		if err != nil {
			state.Readable = false
			return state, err
		}
		state.Newest = &codegraphsched.Entry{Generation: entry.Generation, Commit: entry.Commit, RunSequence: entry.RunSequence}
		break
	}
	if !state.IndexMissing && chain.Engine.State == codegraphsched.Retired && len(index.Entries) == 0 {
		prefix, err := codegraphbases.GenerationsPrefix(chain.Source.Repo, chain.Source.RepositoryID, chain.Engine.Hash)
		if err != nil {
			state.Readable = false
			return state, err
		}
		_, err = b.store.Client.Bucket(bucket).Objects(read, &storage.Query{Prefix: prefix}).Next()
		switch {
		case errors.Is(err, iterator.Done):
			state.Empty = true
		case err != nil:
			state.Readable = false
			return state, err
		}
	}
	return state, nil
}

func indexSequenceState(index codegraphbases.Index) (codegraphsched.BucketState, error) {
	state := codegraphsched.BucketState{
		Withdrawn:    index.Withdrawn,
		RunSequences: make(map[string]int64, len(index.Entries)+len(index.Retired)),
	}
	recordSequence := func(generation string, sequence int64) error {
		if previous := state.RunSequences[generation]; previous != 0 && previous != sequence {
			return fmt.Errorf("%w: generation %s has conflicting index sequences %d and %d", codegraphbases.ErrObjectIntegrity, generation, previous, sequence)
		}
		state.RunSequences[generation] = sequence
		state.HighestRunSequence = max(state.HighestRunSequence, sequence)
		return nil
	}
	for _, entry := range index.Entries {
		if err := recordSequence(entry.Generation, entry.RunSequence); err != nil {
			return codegraphsched.BucketState{}, err
		}
	}
	for _, retired := range index.Retired {
		if err := recordSequence(retired.Generation, retired.RunSequence); err != nil {
			return codegraphsched.BucketState{}, err
		}
	}
	return state, nil
}

type codegraphTerminalReceipt struct {
	name       string
	generation int64
	payload    codegraphbases.RunResult
}

type codegraphReceiptScan struct {
	receipts []codegraphTerminalReceipt
	listing  error
	unread   error
	rejected error
}

func (b *codegraphBackend) receiptObservationBuckets(ctx context.Context, request codegraphsched.JobRequest) (codegraphbases.BucketPair, error) {
	if request.Kind != codegraphsched.KindInitializeIndex || len(request.JobManifest) == 0 {
		return b.observationBuckets(ctx, request.Test)
	}
	buckets, err := b.sealedInitializerBuckets(request, false)
	if err != nil {
		return nil, err
	}
	return buckets, b.verifyObservationBuckets(ctx, request.Test, buckets)
}

func (b *codegraphBackend) RunResult(ctx context.Context, request codegraphsched.JobRequest) (*codegraphsched.Result, error) {
	// A direct-route first attempt sends no commit: its Job's source record names the commit its
	// fetch found, and its receipts are verified against that commit (ruling 213 item 2).
	sealed := request.Target
	request, err := b.recordedCodegraphTarget(ctx, request)
	if err != nil {
		return nil, err
	}
	buckets, err := b.receiptObservationBuckets(ctx, request)
	if err != nil {
		return nil, err
	}
	prefix, key, err := codegraphReceiptLocation(request)
	if err != nil {
		return nil, err
	}
	scans := make([]codegraphReceiptScan, len(codegraphRegions))
	var listings sync.WaitGroup
	for i, region := range codegraphRegions {
		listings.Go(func() { scans[i] = b.readTerminalReceipts(ctx, buckets[region], request, prefix, key) })
	}
	listings.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pods := make(map[string]codegraphTerminalReceipt)
	conflicts := make(map[string]bool)
	var problems []error
	var scanErr error
	for i, scan := range scans {
		if err := errors.Join(scan.listing, scan.unread); err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("%s: %w", codegraphRegions[i], err))
		}
		if scan.rejected != nil {
			problems = append(problems, fmt.Errorf("%s: %w", codegraphRegions[i], scan.rejected))
		}
		for _, receipt := range scan.receipts {
			pod := receipt.payload.PodUID
			if old, ok := pods[pod]; ok && !reflect.DeepEqual(old.payload, receipt.payload) {
				conflicts[pod] = true
				problems = append(problems, fmt.Errorf("terminal receipts for Pod %s disagree", pod))
				continue
			}
			if _, ok := pods[pod]; !ok {
				pods[pod] = receipt
			}
		}
	}
	result := &codegraphsched.Result{
		Buckets:  make(map[string]codegraphsched.BucketResult, len(codegraphRegions)),
		Receipts: make(map[string]int64),
	}
	if sealed == "" {
		result.Target = request.Target
	}
	for pod := range pods {
		if !conflicts[pod] {
			result.Pods = append(result.Pods, pod)
		}
	}
	maintenance := request.Kind == codegraphsched.KindInitializeIndex || request.Kind == codegraphsched.KindRetire
	if len(result.Pods) == 0 || maintenance && len(problems) != 0 {
		return nil, errors.Join(errors.Join(problems...), scanErr)
	}
	partialMaintenance := maintenance && scanErr != nil
	slices.Sort(result.Pods)
	for _, scan := range scans {
		for _, receipt := range scan.receipts {
			if !conflicts[receipt.payload.PodUID] {
				result.Receipts[receipt.name] = receipt.generation
			}
		}
	}
	var selected, failure, wrongWorker codegraphbases.RunResult
	for _, pod := range result.Pods {
		receipt := pods[pod].payload
		if request.Kind == codegraphsched.KindFetchProbe && receipt.Cluster != request.ExpectedCluster {
			wrongWorker = receipt
		}
		if selected.PodUID == "" || (selected.Outcome != "" && receipt.Outcome == "") {
			selected = receipt
		}
		switch receipt.Outcome {
		case "source", "invariant", "engine-mismatch", "parent-missing":
			if failure.PodUID == "" || failure.Outcome == "preempted" {
				failure = receipt
			}
		case "preempted":
			if failure.PodUID == "" {
				failure = receipt
			}
		}
	}
	successes := 0
	pendingMaintenanceSuccess := false
	indexes := b.receiptIndexes(ctx, request, buckets)
	for i, region := range codegraphRegions {
		var regional codegraphsched.BucketResult
		regionErr := errors.Join(scans[i].listing, scans[i].unread)
		if regionErr != nil {
			regional = codegraphsched.BucketResult{Result: "unresolved", Reason: regionErr.Error()}
		} else {
			regional = b.joinReceiptRegion(ctx, buckets[region], region, request, result.Pods, pods, indexes)
		}
		if codegraphReceiptSuccess(regional.Result) {
			successes++
			selected = pods[regionalReceiptPod(regional.Receipt, prefix)].payload
		}
		if maintenance && regional.Result == "unresolved" && regionErr == nil {
			for _, pod := range result.Pods {
				receipt := pods[pod]
				status := receipt.payload.Buckets[region]
				if status.Result != "ok" || (request.Kind == codegraphsched.KindInitializeIndex && status.Entry != "") {
					continue
				}
				pendingMaintenanceSuccess = true
				if request.Kind == codegraphsched.KindInitializeIndex {
					regional.InitializerReportedOK = true
					regional.Receipt = receipt.name
				}
				break
			}
		}
		result.Buckets[region] = regional
	}
	switch {
	case wrongWorker.PodUID != "":
		selected = wrongWorker
		result.Outcome = "source"
		selected.Reason = fmt.Sprintf("probe ran on cluster %q, expected %q", wrongWorker.Cluster, request.ExpectedCluster)
	case !partialMaintenance && !pendingMaintenanceSuccess && successes < len(codegraphRegions) && failure.PodUID != "":
		if failure.Outcome == "preempted" && (successes != 0 || len(problems) != 0 || scanErr != nil) {
			break
		}
		selected = failure
		result.Outcome = failure.Outcome
	}
	result.Cluster = selected.Cluster
	result.KubernetesServiceAccount = selected.KubernetesServiceAccount
	result.GoogleAccount = selected.GoogleAccount
	result.Reason = selected.Reason
	if selected.Parent != nil {
		result.Parent, result.ParentBucket = selected.Parent.Generation, selected.Parent.Bucket
	}
	if partialMaintenance {
		return result, errors.Join(scanErr, ctx.Err())
	}
	return result, ctx.Err()
}

func codegraphReceiptLocation(request codegraphsched.JobRequest) (string, func(string) (string, error), error) {
	if request.Kind == codegraphsched.KindList {
		if request.Source.Repo != "" || request.Source.RepositoryID != 0 || request.Engine.Hash != "" {
			return "", nil, errors.New("list Job carries a repository or engine identity")
		}
		prefix, err := codegraphbases.ListRunResultsPrefix(request.RunID, request.Name)
		key := func(pod string) (string, error) {
			return codegraphbases.ListRunResultObjectName(request.RunID, request.Name, pod)
		}
		return prefix, key, err
	}
	const firstPodUID = "00000000-0000-4000-8000-000000000000"
	key := func(pod string) (string, error) {
		return codegraphbases.RunResultObjectName(request.Source.Repo, request.Source.RepositoryID, request.Engine.Hash, request.Name, pod)
	}
	firstKey, err := key(firstPodUID)
	return strings.TrimSuffix(firstKey, firstPodUID+".json"), key, err
}

func regionalReceiptPod(name, prefix string) string {
	_, object, _ := strings.Cut(strings.TrimPrefix(name, "gs://"), "/")
	return strings.TrimSuffix(strings.TrimPrefix(object, prefix), ".json")
}

func (b *codegraphBackend) readTerminalReceipts(ctx context.Context, bucket string, request codegraphsched.JobRequest, prefix string, key func(string) (string, error)) codegraphReceiptScan {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	objects := b.store.Client.Bucket(bucket).Objects(read, &storage.Query{Prefix: prefix})
	var scan codegraphReceiptScan
	for {
		attrs, err := objects.Next()
		if errors.Is(err, iterator.Done) {
			return scan
		}
		if err != nil {
			scan.listing = err
			return scan
		}
		leaf, underPrefix := strings.CutPrefix(attrs.Name, prefix)
		pod, jsonSuffix := strings.CutSuffix(leaf, ".json")
		if !underPrefix || !jsonSuffix || !codegraphbases.ValidGeneration(pod) {
			continue
		}
		canonical, err := key(pod)
		if err != nil || canonical != attrs.Name {
			continue
		}
		name := "gs://" + bucket + "/" + canonical
		if attrs.Generation <= 0 {
			scan.unread = errors.Join(scan.unread, fmt.Errorf("%s has no object generation", name))
			continue
		}
		payload, err := b.readTerminalPayload(read, bucket, request, pod, attrs.Generation)
		if err != nil {
			scan.unread = errors.Join(scan.unread, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if payload.Job != request.Name || payload.Attempt != request.Attempt || payload.RepositoryID != request.Source.RepositoryID ||
			payload.PodUID != pod || payload.Cluster == "" ||
			(request.Kind != codegraphsched.KindList && !codegraphbases.ValidGeneration(payload.Generation)) ||
			payload.KubernetesServiceAccount != b.config.namespace+"/"+b.config.serviceAccount || payload.GoogleAccount != b.config.googleAccount {
			scan.rejected = errors.Join(scan.rejected, fmt.Errorf("%s does not name the expected attempt and builder identity", name))
			continue
		}
		scan.receipts = append(scan.receipts, codegraphTerminalReceipt{name: name, generation: attrs.Generation, payload: payload})
	}
}

func (b *codegraphBackend) readTerminalPayload(ctx context.Context, bucket string, request codegraphsched.JobRequest, pod string, generation int64) (codegraphbases.RunResult, error) {
	if request.Kind != codegraphsched.KindList {
		return b.store.ReadRunResultVersion(ctx, bucket, request.Source.Repo, request.Source.RepositoryID, request.Engine.Hash, request.Name, pod, generation)
	}
	list, err := b.store.ReadListRunResult(ctx, bucket, request.RunID, request.Name, pod, generation)
	if err != nil {
		return codegraphbases.RunResult{}, err
	}
	if list.Run != request.RunID || list.ListRevision != request.List.Revision {
		return codegraphbases.RunResult{}, fmt.Errorf("list receipt run %q revision %d differs from sealed run %q revision %d",
			list.Run, list.ListRevision, request.RunID, request.List.Revision)
	}
	return codegraphbases.RunResult{
		Job: list.Job, Attempt: list.Attempt, PodUID: list.PodUID, Cluster: list.Cluster,
		KubernetesServiceAccount: list.KubernetesServiceAccount, GoogleAccount: list.GoogleAccount,
		Outcome: list.Outcome, Reason: list.Reason, Buckets: list.Buckets, Phases: list.Phases, Bytes: list.Bytes,
	}, nil
}

func codegraphReceiptSuccess(outcome string) bool {
	return outcome == "ok" || outcome == "skipped" || outcome == "superseded"
}

func (b *codegraphBackend) joinReceiptRegion(ctx context.Context, bucket, region string, request codegraphsched.JobRequest, orderedPods []string, pods map[string]codegraphTerminalReceipt, indexes func() (codegraphbases.RepositoryIndexes, error)) codegraphsched.BucketResult {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	fallback := codegraphsched.BucketResult{Result: "unresolved"}
	var observation *codegraphsched.IndexObservation
	var problems []error
	for _, pod := range orderedPods {
		receipt := pods[pod]
		status := receipt.payload.Buckets[region]
		joined := codegraphsched.BucketResult{Result: status.Result, Entry: status.Entry, Receipt: receipt.name}
		switch status.Result {
		case "held", "upload":
			if fallback.Receipt == "" || fallback.Result == "held" {
				fallback = joined
			}
		case "ok", "skipped", "superseded":
			if request.Kind == codegraphsched.KindList {
				verified, err := b.verifyReceiptList(read, bucket, request.List)
				if err == nil {
					joined.Result = verified
					return joined
				}
				problems = append(problems, fmt.Errorf("%s: %w", receipt.name, err))
				continue
			}
			entry, observed, err := b.verifyTerminalRegion(read, bucket, request, receipt.payload, status, indexes)
			if observation == nil {
				observation = observed
			} else if observed != nil {
				observation.Entries = append(observation.Entries, observed.Entries...)
				observation.Retired = append(observation.Retired, observed.Retired...)
				observation.ConflictingSequences = observation.ConflictingSequences || observed.ConflictingSequences
			}
			if err == nil {
				joined.Entry = entry
				joined.ObservedIndex = observation
				if status.Result != "ok" {
					pair, _ := indexes()
					joined.Reason = strings.Join(pair.Withdrawals.Unread, "\n")
				}
				return joined
			}
			problems = append(problems, fmt.Errorf("%s: %w", receipt.name, err))
		}
	}
	if err := errors.Join(problems...); err != nil {
		return codegraphsched.BucketResult{Result: "unresolved", Reason: err.Error(), ObservedIndex: observation}
	}
	fallback.ObservedIndex = observation
	return fallback
}

func (b *codegraphBackend) verifyTerminalRegion(ctx context.Context, bucket string, request codegraphsched.JobRequest, receipt codegraphbases.RunResult, status codegraphbases.BucketResult, indexes func() (codegraphbases.RepositoryIndexes, error)) (string, *codegraphsched.IndexObservation, error) {
	switch request.Kind {
	case codegraphsched.KindFetchProbe:
		if status.Result != "ok" || receipt.Cluster != request.ExpectedCluster {
			return "", nil, errors.New("receipt did not prove a fetch on the pinned cluster")
		}
		return "", nil, nil
	case codegraphsched.KindInitializeIndex:
		if status.Result != "ok" || status.Entry != "" {
			return "", nil, errors.New("initializer receipt must report ok without a published generation")
		}
		_, observation, err := b.readReceiptIndex(ctx, bucket, request)
		return "", observation, err
	case codegraphsched.KindWithdraw, codegraphsched.KindBucketGC:
		if status.Result != "ok" {
			return "", nil, fmt.Errorf("unexpected %s outcome %q", request.Kind, status.Result)
		}
		return "", nil, nil
	case codegraphsched.KindRetire:
		if status.Result != "ok" {
			return "", nil, fmt.Errorf("unexpected retirement outcome %q", status.Result)
		}
		index, observation, err := b.readReceiptIndex(ctx, bucket, request)
		if err != nil {
			return "", observation, err
		}
		if len(index.Entries) == 0 {
			return "", observation, nil
		}
		return "", observation, errors.New("retirement left listed generations")
	case codegraphsched.KindUpdate, codegraphsched.KindFull:
		return b.verifyReceiptPublication(ctx, bucket, request, receipt, status, indexes)
	default:
		return "", nil, fmt.Errorf("unknown terminal Job kind %q", request.Kind)
	}
}

func (b *codegraphBackend) readReceiptIndex(ctx context.Context, bucket string, request codegraphsched.JobRequest) (codegraphbases.Index, *codegraphsched.IndexObservation, error) {
	index, err := b.store.ReadIndexForEngine(ctx, bucket, request.Source.Repo, request.Source.RepositoryID, storedCodegraphEngine(request.Engine))
	if err != nil {
		return index, nil, err
	}
	_, err = indexSequenceState(index)
	return index, b.indexObservation(bucket, request.Source, request.Engine, index, err != nil), err
}

func (b *codegraphBackend) receiptIndexes(ctx context.Context, request codegraphsched.JobRequest, buckets codegraphbases.BucketPair) func() (codegraphbases.RepositoryIndexes, error) {
	return sync.OnceValues(func() (codegraphbases.RepositoryIndexes, error) {
		read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
		defer cancel()
		return b.store.ReadRepositoryIndexes(read, buckets, request.Source.Repo, request.Source.RepositoryID, request.Engine.Hash)
	})
}

func (b *codegraphBackend) receiptBucketIndex(bucket string, request codegraphsched.JobRequest, indexes codegraphbases.RepositoryIndexes) (codegraphbases.Index, *codegraphsched.IndexObservation, error) {
	read := indexes.Buckets[bucket]
	if reason := unreadIndexReason(indexes.Withdrawals, bucket); reason != "" {
		return codegraphbases.Index{}, nil, &unreadIndexError{reason: reason, err: read.Err}
	}
	if read.Err != nil {
		return codegraphbases.Index{}, nil, read.Err
	}
	if err := codegraphbases.CheckIndexEngine(bucket, read.Index, storedCodegraphEngine(request.Engine)); err != nil {
		return codegraphbases.Index{}, nil, err
	}
	_, err := indexSequenceState(read.Index)
	return read.Index, b.indexObservation(bucket, request.Source, request.Engine, read.Index, err != nil), err
}

func (b *codegraphBackend) verifyReceiptPublication(ctx context.Context, bucket string, request codegraphsched.JobRequest, receipt codegraphbases.RunResult, status codegraphbases.BucketResult, indexes func() (codegraphbases.RepositoryIndexes, error)) (string, *codegraphsched.IndexObservation, error) {
	if status.Result == "ok" && status.Entry != receipt.Generation {
		return "", nil, fmt.Errorf("published generation %q differs from Pod generation %q", status.Entry, receipt.Generation)
	}
	pair, err := indexes()
	if err != nil {
		return "", nil, err
	}
	index, observation, err := b.receiptBucketIndex(bucket, request, pair)
	if err != nil {
		return "", observation, err
	}
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		withdrawn := codegraphbases.EntryWithdrawn(index, entry) || status.Result != "ok" && pair.Withdrawals.Withdrawn(entry.Generation)
		if withdrawn || (status.Entry != "" && entry.Generation != status.Entry) {
			continue
		}
		if status.Result == "superseded" && entry.RunSequence <= request.RunSequence {
			continue
		}
		err := b.store.CheckEntry(ctx, bucket, request.Source.Repo, request.Source.RepositoryID, request.Engine.Hash, entry)
		if errors.Is(err, storage.ErrObjectNotExist) || errors.Is(err, codegraphbases.ErrObjectIntegrity) {
			continue
		}
		if err != nil {
			return "", observation, err
		}
		if status.Result != "superseded" && entry.Commit != request.Target {
			return "", observation, fmt.Errorf("indexed generation %s is for %s, expected %s", entry.Generation, entry.Commit, request.Target)
		}
		if status.Result == "ok" && (entry.Run != request.RunID || entry.RunSequence != request.RunSequence || entry.Kind != string(request.Kind)) {
			return "", observation, fmt.Errorf("indexed generation %s does not match the publishing run", entry.Generation)
		}
		return entry.Generation, observation, nil
	}
	return "", observation, fmt.Errorf("no usable indexed generation proves %s for Job %s", status.Result, request.Name)
}

func (b *codegraphBackend) verifyReceiptList(ctx context.Context, bucket string, expected codegraphsched.SourceList) (string, error) {
	published, _, err := b.store.ReadSources(ctx, bucket)
	if err != nil {
		return "", err
	}
	if published.Sources == nil {
		return "", fmt.Errorf("source list revision %d omitted its sources", published.Revision)
	}
	found := make(map[int64]codegraphbases.Source, len(published.Sources))
	for _, source := range published.Sources {
		if _, duplicate := found[source.RepositoryID]; duplicate || source.RepositoryID <= 0 ||
			!codegraphbases.ValidRepo(source.Repo) || source.DefaultBranch == "" {
			return "", fmt.Errorf("invalid repository %q ID %d at source list revision %d", source.Repo, source.RepositoryID, published.Revision)
		}
		found[source.RepositoryID] = source
	}
	switch {
	case published.Revision > expected.Revision:
		return "superseded", nil
	case published.Revision < expected.Revision || len(found) != len(expected.Sources):
		return "", fmt.Errorf("source list revision %d or its contents does not match sealed revision %d", published.Revision, expected.Revision)
	}
	for _, source := range expected.Sources {
		if found[source.RepositoryID] != (codegraphbases.Source{Repo: source.Repo, RepositoryID: source.RepositoryID, DefaultBranch: source.DefaultBranch}) {
			return "", fmt.Errorf("source list revision %d differs for repository %s ID %d", published.Revision, source.Repo, source.RepositoryID)
		}
	}
	return "ok", nil
}
