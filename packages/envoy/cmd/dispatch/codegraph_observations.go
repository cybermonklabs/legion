package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"google.golang.org/api/iterator"
)

func (b *codegraphBackend) Head(ctx context.Context, source codegraphsched.Source) (string, error) {
	if _, err := b.buckets(source.Test); err != nil {
		return "", err
	}
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	owner, name, err := codegraphRepository(source.Repo)
	if err != nil {
		return "", err
	}
	token, err := b.repositoryToken(read, owner, name)
	if err != nil {
		return "", err
	}
	return b.github.Branch(read, token, owner, name, source.DefaultBranch)
}

func (b *codegraphBackend) repositoryToken(ctx context.Context, owner, name string) (string, error) {
	if b.github == nil {
		return "", nil
	}
	token, err := b.github.RepositoryToken(ctx, owner, name)
	if errors.Is(err, githubapp.ErrNoInstallation) {
		return "", nil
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

func (b *codegraphBackend) ReadState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	var states [2]codegraphsched.BucketState
	buckets, err := b.buckets(chain.Source.Test)
	if err != nil {
		return states, err
	}
	var errs []error
	for i, region := range codegraphRegions {
		state, err := b.readBucketState(ctx, buckets[region], chain)
		states[i] = state
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", region, err))
		}
	}
	return states, errors.Join(errs...)
}

func (b *codegraphBackend) readBucketState(ctx context.Context, bucket string, chain codegraphsched.Chain) (codegraphsched.BucketState, error) {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	var state codegraphsched.BucketState
	index, _, err := b.store.ReadIndex(read, bucket, chain.Source.Repo, chain.Engine.Hash)
	if err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
		return state, err
	}
	state.Readable = true
	state.Withdrawn = index.Withdrawn
	for _, entry := range index.Entries {
		state.HighestRunSequence = max(state.HighestRunSequence, entry.RunSequence)
		state.Generations = append(state.Generations, entry.Generation)
	}
	for _, retired := range index.Retired {
		state.Generations = append(state.Generations, retired.Generation)
	}
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		if codegraphbases.EntryWithdrawn(index, entry) {
			continue
		}
		err = b.store.CheckEntry(read, bucket, chain.Source.Repo, chain.Engine.Hash, entry)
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
	if chain.Engine.State == codegraphsched.Retired && len(index.Entries) == 0 {
		prefix, err := codegraphbases.GenerationsPrefix(chain.Source.Repo, chain.Engine.Hash)
		if err != nil {
			return state, err
		}
		_, err = b.store.Client.Bucket(bucket).Objects(read, &storage.Query{Prefix: prefix}).Next()
		switch {
		case errors.Is(err, iterator.Done):
			state.Empty = true
		case err != nil:
			return state, err
		}
	}
	return state, nil
}

func (b *codegraphBackend) RunResult(ctx context.Context, request codegraphsched.JobRequest) (*codegraphsched.Result, error) {
	buckets, err := b.buckets(request.Test)
	if err != nil {
		return nil, err
	}
	resultScope := request.Engine.Hash
	if request.Kind == codegraphsched.KindFetchProbe {
		resultScope = "fetch-probe"
	}
	var problems []error
	var selected, wrongWorker *codegraphsched.Result
	var pods []string
	for _, region := range codegraphRegions {
		read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
		result, err := b.store.ReadRunResult(read, buckets[region], request.Source.Repo, resultScope, request.Name)
		cancel()
		switch {
		case errors.Is(err, storage.ErrObjectNotExist):
			continue
		case err != nil:
			problems = append(problems, fmt.Errorf("%s: %w", region, err))
			continue
		}
		if result.Attempt != request.Attempt || result.Cluster == "" || result.KubernetesServiceAccount != b.config.namespace+"/"+b.config.serviceAccount || result.GoogleAccount != b.config.googleAccount {
			problems = append(problems, fmt.Errorf("%s: result for %s does not name the expected attempt and builder identity", region, request.Name))
			continue
		}
		observation := codegraphJobResult(result)
		for _, pod := range observation.Pods {
			if !slices.Contains(pods, pod) {
				pods = append(pods, pod)
			}
		}
		if request.Kind == codegraphsched.KindFetchProbe && request.ExpectedCluster != "" && result.Cluster != request.ExpectedCluster {
			observation.Outcome = "source"
			observation.Reason = fmt.Sprintf("probe ran on cluster %q, expected %q", result.Cluster, request.ExpectedCluster)
			wrongWorker = observation
		}
		// A replacement's completed receipt can appear in only one bucket.
		if selected == nil || (selected.Outcome == "preempted" && observation.Outcome != "preempted") {
			selected = observation
		}
	}
	if wrongWorker != nil {
		selected = wrongWorker
	}
	if selected == nil || (selected.Outcome == "preempted" && len(problems) > 0) {
		return nil, errors.Join(problems...)
	}
	slices.Sort(pods)
	selected.Pods = pods
	return selected, nil
}

func codegraphJobResult(result codegraphbases.RunResult) *codegraphsched.Result {
	out := &codegraphsched.Result{
		Outcome: result.Outcome, Pods: result.Pods, Cluster: result.Cluster, Reason: result.Reason,
		KubernetesServiceAccount: result.KubernetesServiceAccount, GoogleAccount: result.GoogleAccount,
		Buckets: make(map[string]codegraphsched.BucketResult, len(result.Buckets)),
	}
	for bucket, value := range result.Buckets {
		out.Buckets[bucket] = codegraphsched.BucketResult(value)
	}
	if result.Parent != nil {
		out.Parent, out.ParentBucket = result.Parent.Generation, result.Parent.Bucket
	}
	return out
}
