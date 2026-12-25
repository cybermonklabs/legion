package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// checkStateHead is one subject's head as the settler reads its CI: repo the pull request's
// repository (the row key), headRepo its head commit's, its commit, its applicable checks, its pull
// requests, and the CI checks maps by repository (ciMaps, refs.RepoKey), or the error of their read.
// records holds the CI records one settle has read, by repository and commit, so each is read once
// whatever the number of subjects that take it (nil reads each afresh).
type checkStateHead struct {
	repo, sha    string
	headRepo     string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMaps       map[string]cichecks.Map
	mapFailed    error
	records      map[[2]string]*checkStateRecord
}

// checkStateRecord is one CI record a settle read, or the error of its read.
type checkStateRecord struct {
	recorded cievents.Head
	err      error
}

type checkStatePullRequest struct {
	number   int
	branch   string
	headRef  string
	isFormer bool
	unproven bool
}

type checkStateCI struct {
	ci     *model.CheckCI
	result *displaymodel.CheckResult
}

// newest is head as a CI read takes it: both repositories, the commit, and its lowest number.
func (head checkStateHead) newest() delivery.NewestHead {
	at := delivery.NewestHead{Repo: head.repo, HeadRepo: cmp.Or(head.headRepo, head.repo), HeadSHA: head.sha}
	for _, pr := range head.pullRequests {
		if at.Number == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
	}
	return at
}

// checkStatesCIAt answers each CI check of head from exactly one CI record: the record of the
// check's ci_repo where it names one (ScopedRepo), and else the pull request's where it holds any
// fact of the head, else the head commit's (CIRecordRepo); never both. Each record is read once.
func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkStateHead) (map[string]checkStateCI, error) {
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
		return nil, nil
	}
	words := lineWords{}
	at := head.newest()
	labels := make([]string, 0, len(head.pullRequests))
	named := make(map[int]bool, len(head.pullRequests))
	current := false
	for _, pr := range head.pullRequests {
		current = current || !pr.isFormer
		if named[pr.number] {
			continue
		}
		named[pr.number] = true
		labels = append(labels, "#"+strconv.Itoa(pr.number))
	}
	names := make([]string, 0, len(proved))
	for _, p := range proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	records := head.records
	if records == nil {
		records = map[[2]string]*checkStateRecord{}
	}
	read := func(repo string) *checkStateRecord {
		key := [2]string{refs.RepoKey(repo), head.sha}
		if held, ok := records[key]; ok {
			return held
		}
		r := &checkStateRecord{}
		if head.mapFailed == nil {
			r.recorded, r.err = evidence.Read(ctx, repo, head.sha)
		}
		records[key] = r
		return r
	}
	answers := make(map[string]checkStateCI, len(proved))
	var firstErr error
	for _, p := range proved {
		scope := ciRepoScope(p.check)
		repo := at.ScopedRepo(scope)
		if scope == "" {
			repo = at.CIRecordRepo(func(repo string) (bool, error) {
				r := read(repo)
				return r.recorded.Known, r.err
			})
		}
		subject := repo
		if len(labels) > 0 {
			subject += " " + joinAnd(labels)
		}
		recordHead := at
		recordHead.Repo = repo
		unread := func(detail string) checkStateCI {
			return checkStateCI{ci: ciUnconcluded(p.check, p.name, &recordHead, model.CIStateUnread, ciCaseReadFailed,
				text.HeadRunes(detail, ciUnreadDetailRunes), words)}
		}
		if head.mapFailed != nil {
			answers[p.check.BlockID] = unread(fmt.Sprintf("Dispatch could not read the CI checks map of %s: %v.", repo, head.mapFailed))
			firstErr = cmp.Or(firstErr, head.mapFailed)
			continue
		}
		r := read(repo)
		if r.err != nil {
			answers[p.check.BlockID] = unread(ciRecordUnreadDetail(subject, head.sha, r.err))
			firstErr = cmp.Or(firstErr, r.err)
			continue
		}
		selected, byID := ciSelect(r.recorded, dispatch, head.ciMaps[refs.RepoKey(repo)], names, current, at, repo)
		ci, result := ciAnswerOfSelection(p.check, p.name, recordHead, selected[p.name], byID, words, ciCaseReadFailed)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			ci.Case = ciCaseFailure
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result}
	}
	return answers, firstErr
}

// ciSelect selects each asked check's answer from recorded, the CI record of recordRepo at head.
func ciSelect(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead, recordRepo string) (map[string]cichecks.Answer, map[int64]*ciRun) {
	input, writtenOnly := cievents.SelectionInput(recorded, dispatch)
	input.Map, input.OpenCurrent, input.Repo, input.Place = ciMap, current, recordRepo, ciHeadPlace(head)
	byID := make(map[int64]*ciRun, len(recorded.Runs))
	for _, run := range recorded.Runs {
		byID[run.ID] = ciRunOfRecord(run)
	}
	answers := cichecks.Select(input, names)
	for _, name := range writtenOnly {
		if answer, asked := answers[name]; asked && answer.Case == cichecks.CaseAbsent {
			answer.Detail += " " + ciDispatchWritesNoProof
			answers[name] = answer
		}
	}
	return answers, byID
}

const ciDispatchWritesNoProof = "Its only runs there are ones Dispatch writes itself, and a run Dispatch writes proves no check."

func ciRunOfRecord(run cievidence.CheckRun) *ciRun {
	return &ciRun{
		id: run.ID, name: run.Name, status: string(run.Status), conclusion: string(run.Conclusion),
		completedAt: run.CompletedAt, htmlURL: run.URL, title: run.Output.Title, summary: run.Output.Summary,
		app: ciApp{id: run.AppID, slug: run.AppSlug},
	}
}

func ciRecordUnreadDetail(subject, sha string, err error) string {
	return fmt.Sprintf("Dispatch could not read its CI record of %s at %s: %v.", subject, sha, err)
}

const ciCaseFailure = string(cievidence.ConclusionFailure)
