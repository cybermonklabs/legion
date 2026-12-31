package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

func (b *codegraphBackend) readGroupedInitializerState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	var states [2]codegraphsched.BucketState
	if chain.InitializerReadback == nil {
		return states, errors.New("grouped initializer readback has no first saved initializer Job")
	}
	requests := append([]codegraphsched.JobRequest{*chain.InitializerReadback}, chain.AdditionalInitializerReadbacks...)
	var pairs []codegraphbases.BucketPair
	seen := make(map[[2]string]bool, len(requests))
	var errs []error
	for _, request := range requests {
		buckets, err := b.initializerBucketsForChain(chain, request)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		key := [2]string{buckets[codegraphRegions[0]], buckets[codegraphRegions[1]]}
		if !seen[key] {
			seen[key] = true
			pairs = append(pairs, buckets)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return states, err
	}
	for _, buckets := range pairs {
		if err := b.verifyObservationBuckets(ctx, chain.Source.Test, buckets); err != nil {
			return states, err
		}
	}
	// One withdrawal set covers every index this observation reads, in every sealed pair.
	reads := make([]codegraphbases.RepositoryIndexes, len(pairs))
	readErrs := make([]error, len(pairs))
	var withdrawals codegraphWithdrawals
	for n, buckets := range pairs {
		reads[n], readErrs[n] = b.readChainIndexes(ctx, chain, buckets)
		withdrawals = append(withdrawals, reads[n].Withdrawals)
	}
	var histories [2][]*codegraphsched.IndexObservation
	for n, buckets := range pairs {
		var observed [2]codegraphsched.BucketState
		err := readErrs[n]
		if err == nil {
			observed, err = b.bucketStates(ctx, chain, buckets, reads[n], withdrawals)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("sealed pair %s=%s, %s=%s: %w",
				codegraphRegions[0], buckets[codegraphRegions[0]], codegraphRegions[1], buckets[codegraphRegions[1]], err))
		}
		for i := range states {
			if observed[i].Index != nil {
				histories[i] = append(histories[i], observed[i].Index)
			}
			if n == 0 || initializerReadbackStrength(observed[i]) < initializerReadbackStrength(states[i]) {
				states[i] = observed[i]
			}
		}
	}
	for i := range states {
		states[i].ObservedIndexes = histories[i]
	}
	return states, errors.Join(errs...)
}

func initializerReadbackStrength(state codegraphsched.BucketState) int {
	switch {
	case !state.Readable:
		return 0
	case state.IndexMissing:
		return 1
	default:
		return 2
	}
}
