//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
		needed = needed || validCICheck(check, hasOrdinaryResult(check.Results))
	}
	if !needed {
		return nil, nil, nil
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
	if err == nil && reader != nil {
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
	record := cistore.MergeStates(states...)
	answers := map[string]checkStateCI{}
	for _, check := range head.checks {
		if !validCICheck(check, hasOrdinaryResult(check.Results)) {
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
	if errors.Is(err, cistore.ErrRecordOverflowed) {
		err = nil
	}
	return answers, expiries, err
}

func legacyCheckStatesWithBridge(ctx context.Context, reader delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, map[int]legacyHeadExpiry, error) {
	if !slices.ContainsFunc(head.checks, head.usesBridge) {
		return legacyCheckStatesCI(ctx, reader, head)
	}
	if reader != nil {
		reader = &legacyCIHeadReads{reader: reader, reads: make(map[string]legacyCIHeadRead, len(head.pullRequests))}
	}
	answers, _, err := legacyCheckStatesCI(ctx, reader, head)
	if answers == nil {
		answers = make(map[string]checkStateCI)
	}
	bucket := readHeadCIRecords(ctx, reader, head)
	if bucket.err != nil && !errors.Is(bucket.err, cistore.ErrRecordOverflowed) && err == nil {
		err = bucket.err
	}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	for _, pr := range head.pullRequests {
		if at.Number == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
	}
	for _, check := range head.checks {
		if !head.usesBridge(check) {
			continue
		}
		name := docs.CheckAttributesOfBlock(check).CICheck
		answer, readErr := bridgeCIAnswer(ctx, head.resultStore, bucket, check, name, at, head.keepExpired, true, lineWords{})
		if readErr != nil {
			err = errors.Join(err, readErr)
		} else {
			answer = checkStatesBridgeAnswer(answer, hasCIAbsenceAt(&check, head.repo, head.sha), check, name, at, lineWords{})
		}
		answers[check.BlockID] = answer
	}
	return answers, bucket.expiry, err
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

type legacyCIHeadRead struct {
	state cistore.State
	held  bool
	err   error
}

type legacyCIHeadReads struct {
	reader delivery.CIRecords
	reads  map[string]legacyCIHeadRead
}

func (r *legacyCIHeadReads) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	read, found := r.reads[number]
	if !found {
		read.state, read.held, read.err = r.reader.Head(ctx, owner, repo, number, sha)
		r.reads[number] = read
	}
	return read.state, read.held, read.err
}

type headCIRecords struct {
	states   []cistore.State
	expiry   map[int]legacyHeadExpiry
	err      error
	retained *cistore.State
	problem  string
	settled  bool
	expired  bool
}

func readHeadCIRecords(ctx context.Context, records delivery.CIRecords, head checkStateHead) headCIRecords {
	owner, repo, err := refs.SplitGitHubRepo(head.repo)
	if err != nil {
		return headCIRecords{problem: err.Error(), err: err}
	}
	if records == nil {
		return headCIRecords{problem: "Dispatch runs with no CI bucket, so it holds no verified listener record"}
	}
	if len(head.pullRequests) == 0 {
		return headCIRecords{problem: "Dispatch knows no pull request at this head"}
	}
	bucket := headCIRecords{settled: true}
	seen := make(map[int]bool, len(head.pullRequests))
	numbers := make([]string, 0, len(head.pullRequests))
	var overflowed error
	noteExpiry := func(number int, earliest, latest time.Time, multiKey bool) {
		if !earliest.IsZero() || !latest.IsZero() {
			if bucket.expiry == nil {
				bucket.expiry = make(map[int]legacyHeadExpiry, len(head.pullRequests))
			}
			bucket.expiry[number] = legacyHeadExpiry{earliest: earliest, latest: latest, multiKey: multiKey}
		}
	}
	for _, pr := range head.pullRequests {
		if seen[pr.number] {
			continue
		}
		seen[pr.number] = true
		number := strconv.Itoa(pr.number)
		numbers = append(numbers, "#"+number)
		state, held, err := records.Head(ctx, owner, repo, number, head.sha)
		var overflow *cistore.OverflowError
		switch {
		case errors.As(err, &overflow):
			noteExpiry(pr.number, overflow.ExpiresAt, overflow.LastExpiresAt, overflow.MultiKey)
			if overflowed == nil {
				overflowed = err
			}
		case err != nil:
			if bucket.err == nil {
				bucket.err = err
			}
		case !held:
			bucket.settled = false
		default:
			noteExpiry(pr.number, state.ExpiresAt, state.LastExpiresAt, state.MultiKey)
			bucket.states = append(bucket.states, state)
			if len(state.HeadRecords) == 0 {
				bucket.settled = bucket.settled && verifiedCIRecord(&state)
			} else {
				for i := range state.HeadRecords {
					bucket.settled = bucket.settled && verifiedCIRecord(&state.HeadRecords[i])
				}
			}
		}
	}
	subject := head.repo + " " + joinAnd(numbers)
	switch {
	case bucket.err != nil:
		bucket.problem = fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, bucket.err)
	case overflowed != nil:
		bucket.err = overflowed
		bucket.problem = fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", subject, head.sha)
	case len(bucket.states) == 0:
		bucket.problem = fmt.Sprintf("The listener's CI bucket holds no record of %s at %s.", subject, head.sha)
		bucket.expired = true
	}
	return bucket
}

func verifiedCIRecord(state *cistore.State) bool {
	return !state.Overflowed && state.SettledHash != "" && state.SettledHash == state.Hash()
}

type listenerCIJob struct {
	run     *ciRun
	problem string
}

func (b headCIRecords) job(name string, ignoreRun bool) listenerCIJob {
	if b.problem != "" {
		return listenerCIJob{problem: b.problem}
	}
	var result listenerCIJob
	if !b.settled {
		result.problem = "not every pull request's listener record has a verified settlement for this commit"
	}
	if ignoreRun {
		return result
	}
	var latest cistore.Check
	key := contracts.CheckNameKey(name)
	check := func(state *cistore.State) string {
		held, ok := state.Checks[key]
		if !ok {
			return ""
		}
		if held.AppID != contracts.GithubActionsAppID {
			return "the listener's record does not identify the named run as GitHub Actions; a same-named run may hide its result"
		}
		if held.Status == ciRunCompleted && held.Conclusion == "skipped" {
			if held.Concluded.CheckRunID > 0 {
				return "the listener records an earlier non-skipped run but does not identify its App"
			}
			return ""
		}
		if held.CheckRunID == latest.CheckRunID && latest.CheckRunID > 0 &&
			(held.Status != latest.Status || held.Conclusion != latest.Conclusion) {
			return "the listener's copies disagree on the named run's result"
		}
		if latest.Status == "" || held.CheckRunID > latest.CheckRunID {
			latest = held
		}
		return ""
	}
	for i := range b.states {
		state := &b.states[i]
		if len(state.HeadRecords) == 0 {
			if detail := check(state); detail != "" {
				return listenerCIJob{problem: detail}
			}
		} else {
			for j := range state.HeadRecords {
				if detail := check(&state.HeadRecords[j]); detail != "" {
					return listenerCIJob{problem: detail}
				}
			}
		}
	}
	if latest.Status != "" {
		result.run = ciRunFromRecord(name, latest)
	}
	return result
}

func (b headCIRecords) verifiesSkip(name string, id uint64) bool {
	if id == 0 || !b.settled || b.problem != "" {
		return false
	}
	key := contracts.CheckNameKey(name)
	matches := func(state *cistore.State) bool {
		run := state.Checks[key]
		return uint64(run.CheckRunID) == id && run.AppID == contracts.GithubActionsAppID &&
			run.Status == ciRunCompleted && run.Conclusion == "skipped" && run.Concluded.CheckRunID == 0
	}
	for i := range b.states {
		state := &b.states[i]
		if len(state.HeadRecords) == 0 {
			if matches(state) {
				return true
			}
			continue
		}
		for j := range state.HeadRecords {
			if matches(&state.HeadRecords[j]) {
				return true
			}
		}
	}
	return false
}

func ciRunFromRecord(name string, check cistore.Check) *ciRun {
	run := &ciRun{id: int64(check.CheckRunID), name: name, status: check.Status, conclusion: check.Conclusion, htmlURL: check.URL}
	observed, _ := time.Parse(time.RFC3339Nano, check.ObservedAt)
	if run.status == ciRunCompleted {
		run.completedAt = observed
	}
	run.startedAt = recordedStart(check.StartedAt, observed)
	if before := check.BeforeCIOKEnd; before.CheckRunID > 0 && ciOKProvesNothing(run) {
		completed, _ := time.Parse(time.RFC3339Nano, before.ObservedAt)
		return &ciRun{id: int64(before.CheckRunID), name: name, status: ciRunCompleted, conclusion: before.Conclusion,
			htmlURL: before.URL, startedAt: recordedStart(before.StartedAt, completed), completedAt: completed}
	}
	return run
}
