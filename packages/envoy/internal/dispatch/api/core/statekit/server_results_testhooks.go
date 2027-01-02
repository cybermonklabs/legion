//go:build testhooks

package statekit

import (
	"context"
	"sync/atomic"
)

type ResultsTestHooks struct {
	ResultsPrefetched      func()                                                      `json:"-" dispatch:"private"`
	ResultsReadingThrough  func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	ResultsClaiming        func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	ResultsClaimed         func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	ResultsStored          func(ctx context.Context, repo, sha string)                 `json:"-" dispatch:"private"`
	StoredHeadsReadContext func(ctx context.Context, repo, sha string) context.Context `json:"-" dispatch:"private"`
	ResultsLearningWait    func(ctx context.Context, issue string)                     `json:"-" dispatch:"private"`
}

func (h *ResultsTestHooks) AfterResultsPrefetch() {
	if h.ResultsPrefetched != nil {
		h.ResultsPrefetched()
	}
}

func (h *ResultsTestHooks) BeforeResultsReadThrough(ctx context.Context, repo, sha string) {
	if h.ResultsReadingThrough != nil {
		h.ResultsReadingThrough(ctx, repo, sha)
	}
}

func (h *ResultsTestHooks) BeforeResultsClaim(ctx context.Context, repo, sha string) {
	if h.ResultsClaiming != nil {
		h.ResultsClaiming(ctx, repo, sha)
	}
}

func (h *ResultsTestHooks) AfterResultsClaim(ctx context.Context, repo, sha string) {
	if h.ResultsClaimed != nil {
		h.ResultsClaimed(ctx, repo, sha)
	}
}

func (h *ResultsTestHooks) AfterResultsStore(ctx context.Context, repo, sha string, err error) {
	if err == nil && h.ResultsStored != nil {
		h.ResultsStored(ctx, repo, sha)
	}
}

func (h *ResultsTestHooks) BeforeStoredHeadsRead(ctx context.Context, repo, sha string) context.Context {
	if h.StoredHeadsReadContext == nil {
		return ctx
	}
	return h.StoredHeadsReadContext(ctx, repo, sha)
}

func (h *ResultsTestHooks) BeforeResultsLearningWait(ctx context.Context, issue string) {
	if h.ResultsLearningWait != nil {
		h.ResultsLearningWait(ctx, issue)
	}
}

type resultsReadTestHooks struct {
	Waiting atomic.Pointer[func(context.Context)] `json:"-" dispatch:"private"`
}

func (h *resultsReadTestHooks) beforeTake(ctx context.Context, slots chan struct{}) {
	if observe := h.Waiting.Load(); observe != nil && len(slots) == cap(slots) {
		(*observe)(ctx)
	}
}
