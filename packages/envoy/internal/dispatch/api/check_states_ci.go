//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
}

type checkStatePullRequest struct {
	number   int
	branch   string
	isFormer bool
	rowRepo  string
}

type checkStateCI struct {
	ci     *model.CheckCI
	result *displaymodel.CheckResult
	url    string
}

type ciExpiry struct {
	byPR map[checkStatePRRow]prExpiry
}

type checkStatePRRow struct {
	repo   string
	number int
}

type prExpiry struct {
	earliest, latest   time.Time
	multiKey, isFormer bool
}

func checkStatesCIAt(ctx context.Context, records delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, ciExpiry, error) {
	type provedCheck struct {
		check displaymodel.CheckBlock
		name  string
	}
	var proved []provedCheck
	for _, check := range head.checks {
		if validCICheck(check, len(check.Results) > 0) {
			proved = append(proved, provedCheck{check: check, name: docs.CheckAttributesOfBlock(check).CICheck})
		}
	}
	if len(proved) == 0 {
		return nil, ciExpiry{}, nil
	}
	words := lineWords{}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	owner, name, named := strings.Cut(head.repo, "/")
	var expiry ciExpiry
	type readExpiry struct {
		value prExpiry
		held  bool
	}
	seen := make(map[int]readExpiry, len(head.pullRequests))
	numbers := make([]string, 0, len(head.pullRequests))
	var states []cistore.State
	var failed, overflowed error
	for _, pr := range head.pullRequests {
		deadline, read := seen[pr.number]
		if !read {
			if len(numbers) == 0 || pr.number < at.Number {
				at.Number = pr.number
			}
			number := strconv.Itoa(pr.number)
			numbers = append(numbers, "#"+number)
			if named && records != nil {
				state, held, err := records.Head(ctx, owner, name, number, head.sha)
				var overflow *cistore.OverflowError
				switch {
				case errors.As(err, &overflow):
					deadline = readExpiry{prExpiry{earliest: overflow.ExpiresAt, latest: overflow.LastExpiresAt, multiKey: overflow.MultiKey}, true}
					if overflowed == nil {
						overflowed = err
					}
				case err != nil:
					if failed == nil {
						failed = err
					}
				case held:
					deadline = readExpiry{prExpiry{earliest: state.ExpiresAt, latest: state.LastExpiresAt, multiKey: state.MultiKey}, true}
					states = append(states, state)
				}
			}
			seen[pr.number] = deadline
		}
		if deadline.held {
			if expiry.byPR == nil {
				expiry.byPR = make(map[checkStatePRRow]prExpiry, len(head.pullRequests))
			}
			deadline.value.isFormer = pr.isFormer
			expiry.byPR[checkStatePRRow{repo: pr.rowRepo, number: pr.number}] = deadline.value
		}
	}
	subject := head.repo
	if len(numbers) > 0 {
		subject += " " + joinAnd(numbers)
	}
	unread := func(detail string) map[string]checkStateCI {
		answers := make(map[string]checkStateCI, len(proved))
		for _, p := range proved {
			answers[p.check.BlockID] = checkStateCI{ci: ciUnconcluded(p.check, p.name, &at, model.CIStateUnread, ciCaseReadFailed,
				text.HeadRunes(detail, ciUnreadDetailRunes), words)}
		}
		return answers
	}
	if !named {
		err := fmt.Errorf("the repository %q names no owner", head.repo)
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, err)), expiry, err
	}
	if records == nil {
		return unread(fmt.Sprintf("Dispatch runs with no CI bucket, so it holds no record of %s at %s.", subject, head.sha)), expiry, nil
	}
	switch {
	case failed != nil:
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, failed)), expiry, failed
	case overflowed != nil:
		return unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", subject, head.sha)), expiry, overflowed
	case len(states) == 0:
		return unread(fmt.Sprintf("The listener's CI bucket holds no record of %s at %s.", subject, head.sha)), expiry, nil
	}
	record := cistore.MergeStates(states...)
	answers := make(map[string]checkStateCI, len(proved))
	for _, p := range proved {
		var run *ciRun
		if check, held := record.Checks[contracts.CheckNameKey(p.name)]; held {
			run = &ciRun{id: int64(check.CheckRunID), name: p.name, status: check.Status, conclusion: check.Conclusion, htmlURL: check.URL}
			observed, _ := time.Parse(time.RFC3339, check.ObservedAt)
			if run.status == ciRunCompleted {
				run.completedAt = observed
			}
			run.startedAt = recordedStart(check.StartedAt, observed)
			if before := check.BeforeCIOKEnd; before.CheckRunID > 0 && ciOKProvesNothing(run) {
				completed, _ := time.Parse(time.RFC3339, before.ObservedAt)
				run = &ciRun{id: int64(before.CheckRunID), name: p.name, status: ciRunCompleted, conclusion: before.Conclusion,
					htmlURL: before.URL, startedAt: recordedStart(before.StartedAt, completed), completedAt: completed}
			}
		}
		ci, result := ciAnswerOf(p.check, p.name, at, run, false, words)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			ci.Case = ciCaseFailure
		}
		link := ""
		if run != nil {
			link = run.htmlURL
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result, url: link}
	}
	return answers, expiry, nil
}

const ciCaseFailure = string(cievidence.ConclusionFailure)

func ciReadSettles(err error) bool {
	return err == nil || errors.Is(err, cistore.ErrRecordOverflowed)
}

func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339, started); err == nil {
		return at
	}
	return observed
}
