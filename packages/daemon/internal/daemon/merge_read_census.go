package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type CensusIssue struct {
	Key           string
	Repo          string
	DefaultBranch string
	Class         record.MergeHistoryClass
	Evidence      record.MergeEvidence
}

type CensusProgress struct {
	Passes        int                                 `json:"passes"`
	Gets          int                                 `json:"gets"`
	Retries       int                                 `json:"retries"`
	TokenRequests int                                 `json:"tokenRequests"`
	Issues        map[string]record.MergeReadProgress `json:"issues"`
}

type CensusRead struct {
	Dispatch  dispatch.Client
	Tokens    appauth.Tokens
	GitHubAPI string
	Pool      *store.Pool
	Engine    *workflow.Engine
	Now       func() time.Time
	MaxGets   int
	Save      func(CensusProgress) error
}

type CensusOutcome struct {
	Answering, Unread, Stopped bool
}

func ReadMergeCandidates(ctx context.Context, read CensusRead, issues []CensusIssue, progress CensusProgress) (CensusProgress, map[string]CensusOutcome, error) {
	if progress.Issues == nil {
		progress.Issues = map[string]record.MergeReadProgress{}
	}
	limit := read.MaxGets
	if limit <= 0 || limit > MergeReadPassGETs {
		limit = MergeReadPassGETs
	}
	progress.Passes++
	reader := mergeReader{dispatch: read.Dispatch, github: func(ctx context.Context, repository ghrepo.Repository) (githubrest.Client, error) {
		progress.TokenRequests++
		return implementClient(ctx, read.Tokens, read.GitHubAPI, repository)
	}}
	sent := 0
	var runErr error
	outcomes := make(map[string]CensusOutcome, len(issues))
	for _, issue := range issues {
		if runErr != nil {
			break
		}
		recorded, err := ghrepo.Parse("the issue's repository", issue.Repo)
		if err != nil {
			return progress, nil, fmt.Errorf("read the repository of %s: %w", issue.Key, err)
		}
		state := progress.Issues[issue.Key]
		if state.Reserved {
			state = mergeReadFailed(state, errors.New("a request whose answer was never saved: the census stopped after it was reserved"), read.Now().UTC(), true)
			progress.Issues[issue.Key] = state
			if err := read.Save(progress); err != nil {
				return progress, nil, err
			}
		}
		for {
			request, merge, done := nextMergeRequest(issue.Key, recorded, issue.Evidence, &state)
			progress.Issues[issue.Key] = state
			outcomes[issue.Key] = CensusOutcome{Answering: done && merge.Merged(), Unread: state.State == mergeStateUnread,
				Stopped: state.State == mergeStateStopped}
			if done || !state.RetryAt.IsZero() && state.RetryAt.After(read.Now().UTC()) {
				break
			}
			if sent == limit || ctx.Err() != nil {
				runErr = ctx.Err()
				break
			}
			slot, err := takeCensusSlot(ctx, read.Pool)
			if err != nil {
				runErr = err
				break
			}
			if state.Failures > 0 {
				progress.Retries++
			}
			state.Attempts++
			state.Reserved = true
			progress.Gets++
			progress.Issues[issue.Key] = state
			if err := read.Save(progress); err != nil {
				slot.Release(ctx)
				return progress, nil, err
			}
			sent++
			sending, cancel := context.WithTimeout(ctx, mergeReadStageBound)
			answer, sendErr := reader.send(sending, issue.Key, state, request)
			cancel()
			slot.Release(ctx)
			state.Reserved = false
			if sendErr != nil {
				state = mergeReadFailed(state, sendErr, read.Now().UTC(), false)
			} else {
				state = applyMergeAnswer(issue.Key, recorded, state, request, answer)
				if err := judgeCandidateBase(ctx, read.Pool, read.Engine, issue.Key, issue.DefaultBranch, &state, request); err != nil {
					return progress, nil, fmt.Errorf("judge the base of a merge candidate of %s: %w", issue.Key, err)
				}
			}
			progress.Issues[issue.Key] = state
			if err := read.Save(progress); err != nil {
				return progress, nil, err
			}
		}
	}
	if err := read.Save(progress); err != nil {
		return progress, nil, err
	}
	return progress, outcomes, runErr
}

func takeCensusSlot(ctx context.Context, pool *store.Pool) (*store.MergeReadSlot, error) {
	for {
		slot, taken, err := pool.TakeMergeReadSlot(ctx)
		if err != nil || taken {
			return slot, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(MergeReadSlotWait):
		}
	}
}
