//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type legacyHeadExpiry struct {
	earliest, latest time.Time
	multiKey         bool
}

// legacyCheckStatesCI answers each CI check of head from exactly one listener record (review
// blocker 7): the record of the check's ci_repo where it names one (ScopedRepo), and else the pull
// request's where the listener holds a state of the head there, else the head commit's
// (CIRecordRepo); never both. Each repository's record is read once.
func legacyCheckStatesCI(ctx context.Context, reader delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, map[int]legacyHeadExpiry, error) {
	var needed bool
	for _, check := range head.checks {
		needed = needed || validCICheck(check, len(check.Results) > 0)
	}
	if !needed {
		return nil, nil, nil
	}
	at := head.newest()
	var expiries map[int]legacyHeadExpiry
	noteExpiry := func(number int, expiry legacyHeadExpiry) {
		if !expiry.earliest.IsZero() || !expiry.latest.IsZero() {
			if expiries == nil {
				expiries = make(map[int]legacyHeadExpiry)
			}
			expiries[number] = expiry
		}
	}
	type listenerRecord struct {
		states []cistore.State
		err    error
	}
	records := map[string]*listenerRecord{}
	read := func(repoFull string) *listenerRecord {
		key := refs.RepoKey(repoFull)
		if held, ok := records[key]; ok {
			return held
		}
		r := &listenerRecord{}
		records[key] = r
		owner, repo, err := refs.SplitGitHubRepo(repoFull)
		if err != nil || reader == nil {
			r.err = err
			return r
		}
		seen := make(map[int]bool, len(head.pullRequests))
		for _, pr := range head.pullRequests {
			if seen[pr.number] {
				continue
			}
			seen[pr.number] = true
			state, found, readErr := reader.Head(ctx, owner, repo, strconv.Itoa(pr.number), head.sha)
			var overflow *cistore.OverflowError
			switch {
			case errors.As(readErr, &overflow):
				noteExpiry(pr.number, legacyHeadExpiry{overflow.ExpiresAt, overflow.LastExpiresAt, overflow.MultiKey})
				if r.err == nil {
					r.err = readErr
				}
			case readErr != nil:
				r.err = readErr
			case found:
				noteExpiry(pr.number, legacyHeadExpiry{state.ExpiresAt, state.LastExpiresAt, state.MultiKey})
				r.states = append(r.states, state)
			}
		}
		return r
	}
	answers := map[string]checkStateCI{}
	var err error
	for _, check := range head.checks {
		if !validCICheck(check, len(check.Results) > 0) {
			continue
		}
		scope := ciRepoScope(check)
		repoFull := at.ScopedRepo(scope)
		if scope == "" {
			repoFull = at.CIRecordRepo(func(repo string) (bool, error) {
				r := read(repo)
				return len(r.states) > 0, r.err
			})
		}
		r := read(repoFull)
		if r.err != nil && !errors.Is(r.err, cistore.ErrRecordOverflowed) {
			err = cmp.Or(err, r.err)
		}
		recordHead := at
		recordHead.Repo = repoFull
		record := cistore.MergeStates(r.states...)
		name := docs.CheckAttributesOfBlock(check).CICheck
		key := contracts.CheckNameKey(name)
		run, found := record.Checks[key]
		switch {
		case r.err != nil || len(r.states) == 0:
			answers[check.BlockID] = checkStateCI{ci: ciUnconcluded(check, name, &recordHead, model.CIStateUnread, ciCaseReadFailed,
				fmt.Sprintf("Dispatch has no readable listener CI record of %s at %s.", repoFull, head.sha), lineWords{})}
		case !found:
			answers[check.BlockID] = checkStateCI{ci: ciUnconcluded(check, name, &recordHead, model.CIStateNoResult, ciCaseAbsent,
				fmt.Sprintf("No CI run named %s is on %s.", name, ciHeadPlace(recordHead)), lineWords{})}
		default:
			run := &ciRun{id: int64(run.CheckRunID), name: name, status: run.Status, conclusion: run.Conclusion, htmlURL: run.URL,
				completedAt: legacyObserved(run.ObservedAt)}
			listed := record.Checks[key]
			started, _ := time.Parse(time.RFC3339Nano, listed.StartedAt)
			if started.IsZero() {
				started = legacyObserved(listed.ObservedAt)
			}
			if contracts.NamesCIOK(name) && !contracts.CIOKRunProves(started) {
				before := listed.BeforeCIOKEnd
				if before.CheckRunID == 0 {
					answers[check.BlockID] = checkStateCI{ci: ciUnconcluded(check, name, &recordHead, model.CIStateNoResult, ciCaseAbsent,
						"This ci-ok run proves no check.", lineWords{})}
					continue
				}
				run.id, run.status, run.conclusion, run.htmlURL = int64(before.CheckRunID), ciRunCompleted, before.Conclusion, before.URL
				run.completedAt = legacyObserved(before.ObservedAt)
			}
			if run.status != ciRunCompleted {
				run.completedAt = time.Time{}
			}
			ci, result := ciAnswerOf(check, name, recordHead, run, false, lineWords{})
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answers[check.BlockID] = checkStateCI{ci: ci, result: result}
		}
	}
	return answers, expiries, err
}

func legacyObserved(at string) time.Time {
	observed, _ := time.Parse(time.RFC3339Nano, at)
	return observed
}

func (c *checkStatesSettler) recordLegacyCIExpiry(ctx context.Context, computed *checkStatesComputed, head checkStateHead, expiries map[int]legacyHeadExpiry) error {
	for _, pr := range head.pullRequests {
		expiry := expiries[pr.number]
		givenUp := false
		if !pr.isFormer && !expiry.latest.IsZero() {
			rows, err := c.pool.Query(ctx, `
				update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $3::timestamptz)
				where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $4 and state = 'open'
				returning coalesce(ci_gave_up_sha = head_sha, false)`, head.repo, pr.number, expiry.latest, head.sha)
			if err != nil {
				return err
			}
			for rows.Next() {
				var refused bool
				if err := rows.Scan(&refused); err != nil {
					rows.Close()
					return err
				}
				givenUp = givenUp || refused
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		if (pr.isFormer || expiry.multiKey || givenUp || c.currentHeadExpiry) && !expiry.earliest.IsZero() &&
			(computed.expiresAt.IsZero() || expiry.earliest.Before(computed.expiresAt)) {
			computed.expiresAt = expiry.earliest
		}
	}
	return nil
}
