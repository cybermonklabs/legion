package statekit

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

type ServerResultsState struct {
	SpecReads           specresults.Reads                                               `json:"-" dispatch:"private"`
	ProcessLiveWindow   time.Duration                                                   `json:"-" dispatch:"private"`
	ResultsClock        func() time.Time                                                `json:"-" dispatch:"private"`
	CiReadHold          func(ctx context.Context) (context.Context, context.CancelFunc) `json:"-" dispatch:"private"`
	Branches            delivery.Branches                                               `json:"-" dispatch:"private"`
	CommitPulls         delivery.CommitPullReads                                        `json:"-" dispatch:"private"`
	CheckStatesSchedule CheckStatesSchedule                                             `json:"-" dispatch:"private"`
	CheckStatesHooks    CheckStatesHooks                                                `json:"-" dispatch:"private"`
	ResultsReads        ResultsReadLimit                                                `json:"-" dispatch:"private"`
	CheckReads          ResultsReadLimit                                                `json:"-" dispatch:"private"`
	ResultsLearningMu   sync.Mutex                                                      `json:"-" dispatch:"private"`
	ResultsLearning     map[string]chan struct{}                                        `json:"-" dispatch:"private"`
}

const resultsComputationConcurrency = 8

type ResultsReadLimit struct {
	once  sync.Once
	Slots chan struct{}        `json:"-" dispatch:"private"`
	Hooks resultsReadTestHooks `json:"-" dispatch:"private"`
}

func (l *ResultsReadLimit) Take(ctx context.Context) (func(), error) {
	l.once.Do(func() {
		l.Slots = make(chan struct{}, resultsComputationConcurrency)
	})
	release := func() { <-l.Slots }
	l.Hooks.beforeTake(ctx, l.Slots)
	select {
	case l.Slots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
