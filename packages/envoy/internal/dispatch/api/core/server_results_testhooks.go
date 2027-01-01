//go:build testhooks

package core

import (
	"context"
	"sync/atomic"
)

type resultsTestHooks struct {
	ResultsPrefetched      func()                                                      `json:"-" dispatch:"private"`
	ResultsReadingThrough  func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	ResultsClaiming        func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	ResultsClaimed         func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	ResultsStored          func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	StoredHeadsReadContext func(ctx context.Context, repo, sha string) context.Context `json:"-" dispatch:"private"`
	ResultsLearningWait    func(ctx context.Context, issue string)                     `json:"-" dispatch:"private"`
	// NamedBasisHeadsFault injects an error after reading issue heads for a named basis.
	NamedBasisHeadsFault func() error `json:"-" dispatch:"private"`
}

func (h *resultsTestHooks) AfterResultsPrefetch() {
	if h.ResultsPrefetched != nil {
		h.ResultsPrefetched()
	}
}

func (h *resultsTestHooks) BeforeResultsReadThrough(ctx context.Context, repo, sha string) {
	if h.ResultsReadingThrough != nil {
		h.ResultsReadingThrough(ctx, repo, sha)
	}
}

func (h *resultsTestHooks) BeforeResultsClaim(ctx context.Context, repo, sha string) {
	if h.ResultsClaiming != nil {
		h.ResultsClaiming(ctx, repo, sha)
	}
}

func (h *resultsTestHooks) AfterResultsClaim(ctx context.Context, repo, sha string) {
	if h.ResultsClaimed != nil {
		h.ResultsClaimed(ctx, repo, sha)
	}
}

func (h *resultsTestHooks) AfterResultsStore(ctx context.Context, repo, sha string, err error) {
	if err == nil && h.ResultsStored != nil {
		h.ResultsStored(ctx, repo, sha)
	}
}

func (h *resultsTestHooks) BeforeStoredHeadsRead(ctx context.Context, repo, sha string) context.Context {
	if h.StoredHeadsReadContext == nil {
		return ctx
	}
	return h.StoredHeadsReadContext(ctx, repo, sha)
}

func (h *resultsTestHooks) beforeResultsLearningWait(ctx context.Context, issue string) {
	if h.ResultsLearningWait != nil {
		h.ResultsLearningWait(ctx, issue)
	}
}

func (h *resultsTestHooks) AfterNamedBasisHeadsRead(err error) error {
	if err == nil && h.NamedBasisHeadsFault != nil {
		return h.NamedBasisHeadsFault()
	}
	return err
}

type resultsReadTestHooks struct {
	waiting atomic.Pointer[func(context.Context)]
}

func (h *resultsReadTestHooks) beforeTake(ctx context.Context, slots chan struct{}) {
	if observe := h.waiting.Load(); observe != nil && len(slots) == cap(slots) {
		(*observe)(ctx)
	}
}
