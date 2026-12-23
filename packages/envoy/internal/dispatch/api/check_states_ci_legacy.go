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

func legacyCheckStatesCI(ctx context.Context, reader delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, error) {
	var needed bool
	for _, check := range head.checks {
		needed = needed || validCICheck(check, len(check.Results) > 0)
	}
	if !needed {
		return nil, nil
	}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	owner, repo, err := refs.SplitGitHubRepo(head.repo)
	var states []cistore.State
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
			if readErr != nil {
				err = readErr
				break
			}
			if found {
				states = append(states, state)
			}
		}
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
	if errors.Is(err, cistore.ErrRecordOverflowed) {
		err = nil
	}
	return answers, err
}
