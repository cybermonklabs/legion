//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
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

func legacyCheckStatesCI(ctx context.Context, reader delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, map[int]legacyHeadExpiry, error) {
	var needed bool
	for _, check := range head.checks {
		needed = needed || validCICheck(check, len(check.Results) > 0)
	}
	if !needed {
		return nil, nil, nil
	}
	if reader == nil {
		return nil, nil, fmt.Errorf("read the listener CI record of %s at %s: no reader", head.repo, head.sha)
	}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	owner, repo, err := refs.SplitGitHubRepo(head.repo)
	var states []cistore.State
	var expiries map[int]legacyHeadExpiry
	noteExpiry := func(number int, expiry legacyHeadExpiry) {
		if !expiry.earliest.IsZero() || !expiry.latest.IsZero() {
			if expiries == nil {
				expiries = make(map[int]legacyHeadExpiry)
			}
			expiries[number] = expiry
		}
	}
	if err == nil {
		seen := make(map[int]bool, len(head.pullRequests))
		for _, pr := range head.pullRequests {
			if seen[pr.number] {
				continue
			}
			seen[pr.number] = true
			if at.Number == 0 || pr.number < at.Number {
				at.Number = pr.number
			}
			state, found, readErr := reader.Head(ctx, owner, repo, strconv.Itoa(pr.number), head.sha)
			var overflow *cistore.OverflowError
			switch {
			case errors.As(readErr, &overflow):
				noteExpiry(pr.number, legacyHeadExpiry{overflow.ExpiresAt, overflow.LastExpiresAt, overflow.MultiKey})
				if err == nil {
					err = readErr
				}
			case readErr != nil:
				err = readErr
			case found:
				noteExpiry(pr.number, legacyHeadExpiry{state.ExpiresAt, state.LastExpiresAt, state.MultiKey})
				states = append(states, state)
			}
		}
	}
	if err != nil && !errors.Is(err, cistore.ErrRecordOverflowed) {
		return nil, expiries, fmt.Errorf("read the listener CI record of %s at %s: %w", head.repo, head.sha, err)
	}
	record := cistore.MergeStates(states...)
	answers := map[string]checkStateCI{}
	for _, check := range head.checks {
		if !validCICheck(check, len(check.Results) > 0) {
			continue
		}
		name := docs.CheckAttributesOfBlock(check).CICheck
		key := contracts.CheckNameKey(name)
		run, found := record.Checks[key]
		switch {
		case err != nil || len(states) == 0:
			answers[check.BlockID] = checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateUnread, ciCaseReadFailed,
				fmt.Sprintf("Dispatch has no readable listener CI record of %s at %s.", head.repo, head.sha), lineWords{})}
		case !found:
			answers[check.BlockID] = checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateNoResult, ciCaseAbsent,
				fmt.Sprintf("No CI run named %s is on %s.", name, ciHeadPlace(at)), lineWords{})}
		default:
			read := &ciRun{id: int64(run.CheckRunID), name: name, status: run.Status, conclusion: run.Conclusion, htmlURL: run.URL}
			observed, _ := time.Parse(time.RFC3339Nano, run.ObservedAt)
			started, _ := time.Parse(time.RFC3339Nano, run.StartedAt)
			if started.IsZero() {
				started = observed
			}
			if contracts.NamesCIOK(name) && !contracts.CIOKRunProves(started) {
				before := run.BeforeCIOKEnd
				if before.CheckRunID == 0 {
					answers[check.BlockID] = checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateNoResult, ciCaseAbsent,
						"This ci-ok run proves no check.", lineWords{})}
					continue
				}
				read.id, read.status, read.conclusion, read.htmlURL = int64(before.CheckRunID), ciRunCompleted, before.Conclusion, before.URL
				observed, _ = time.Parse(time.RFC3339Nano, before.ObservedAt)
			}
			if read.status == ciRunCompleted {
				read.completedAt = observed
			}
			ci, result := ciAnswerOf(check, name, at, read, false, lineWords{})
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answers[check.BlockID] = checkStateCI{ci: ci, result: result}
		}
	}
	return answers, expiries, nil
}

func (c *checkStatesSettler) recordLegacyCIExpiry(ctx context.Context, computed *checkStatesComputed, head checkStateHead, expiries map[int]legacyHeadExpiry) error {
	for _, pr := range head.pullRequests {
		expiry := expiries[pr.number]
		givenUp := false
		if !pr.isFormer && !expiry.latest.IsZero() {
			rows, err := c.pool.Query(ctx, `
				update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $3::timestamptz)
				where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $4 and state = 'open'
				returning coalesce(ci_gave_up_sha = head_sha, false)`, pr.rowRepo, pr.number, expiry.latest, head.sha)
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
