package api

import (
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
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// check_states_ci.go is the check states settler's one read of CI evidence (checkStatesCIAt):
// Dispatch's CI record of each head (cievents.Read through Deps.CIEvidence), which only the CI-lane
// intake writes, and never GitHub. The results routes and the merge bot gate read the same record
// through the same reader and decide by the same selection (ciSelect).

// checkStateHead is one subject the settler reads CI at: a commit (sha) of one repository (repo,
// `owner/name`), the checks to read there, each with the results recorded against it (validCICheck
// reads them), and each pull request of that repository whose head the commit is or was
// (pullRequests). The settler chooses the checks: a check whose `ci_repo` names another repository
// is no check of this subject's CI (R3). ciMap is the version of the CI checks map that the head
// row of repo names (cichecks.ReadHeads), and mapFailed the error of that read, nil where it
// answered.
type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMap        cichecks.Map
	mapFailed    error
}

// checkStatePullRequest is one pull request at a subject's commit. Its branch is the
// current head's applicability branch, even for a former head. Its rowRepo is where
// the pull request is stored: the parent's repository for a pull request learned
// through its fork, otherwise the subject's repository. isFormer is per pull request
// because a commit can be the former head of one and the current head of another.
type checkStatePullRequest struct {
	number   int
	branch   string
	isFormer bool
	rowRepo  string
}

// checkStateCI is the read of one check CI proves at one subject: ci, its `ci` member as the
// results route writes one (ciAnswerOfSelection, ciUnconcluded), and result, the result its runs
// derived, nil unless they passed or failed there. The derived result counts at the subject's
// commit as the results route's does (deriveCIResults), and its role is ciResultRole, so a pass
// is a yes of the role `ci`.
type checkStateCI struct {
	ci     *model.CheckCI
	result *displaymodel.CheckResult
}

// checkStatesCIAt reads the CI of head's checks CI proves from Dispatch's CI record of head, and
// answers each one's read by block id and the read's error. A check CI proves is one validCICheck
// takes (it carries `ci_check`, keeps the rules of such a check and holds no recorded result);
// every other check is an ordinary one, whatever its `ci_check` says, and has no entry. Its name is
// the one its `ci_check` names, trimmed (docs.CheckAttributesOfBlock).
//
// It reads the record of head once (evidence.Read), in head's own repository, and writes nothing.
// A pull request number two rows hold at the commit, each keyed under its own repository
// (checkStatePullRequest.rowRepo), is named once. A head with no such check reads nothing. The
// answers are these:
//
//   - A read of the CI checks maps that failed (mapFailed), or a read of the record that failed,
//     makes each check unread for the case read_failed, and the error is that read's: the settle
//     tries again.
//   - Otherwise the selection decides each check (ciSelect) from the record's runs and suites, as
//     the results routes decide one: a run Dispatch writes itself (dispatch) is no evidence, a name
//     a gap of the record touches reads unread for read_failed, and a head the record holds no row
//     of reads unread at every name. A run of ci-ok's that started at or after
//     contracts.CIOKEvidenceEnd proves nothing; of the runs of ci-ok's that started before it, the
//     selection decides, and with none the check is absent. A failing conclusion the event's cases
//     do not list is the case failure.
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
	// The settler publishes no pull-request body line, so the `ci` lines are written with no
	// words kept (lineWords{} keeps no word that holds punctuation), and the database is not read
	// for them.
	words := lineWords{}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	labels := make([]string, 0, len(head.pullRequests))
	named := make(map[int]bool, len(head.pullRequests))
	current := false
	for _, pr := range head.pullRequests {
		current = current || !pr.isFormer
		if named[pr.number] {
			continue
		}
		named[pr.number] = true
		if len(labels) == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
		labels = append(labels, "#"+strconv.Itoa(pr.number))
	}
	subject := head.repo
	if len(labels) > 0 {
		subject += " " + joinAnd(labels)
	}
	unread := func(detail string) map[string]checkStateCI {
		answers := make(map[string]checkStateCI, len(proved))
		for _, p := range proved {
			answers[p.check.BlockID] = checkStateCI{ci: ciUnconcluded(p.check, p.name, &at, model.CIStateUnread, ciCaseReadFailed,
				text.HeadRunes(detail, ciUnreadDetailRunes), words)}
		}
		return answers
	}
	if head.mapFailed != nil {
		return unread(fmt.Sprintf("Dispatch could not read the CI checks map of %s: %v.", head.repo, head.mapFailed)), head.mapFailed
	}
	recorded, err := evidence.Read(ctx, head.repo, head.sha)
	if err != nil {
		return unread(ciRecordUnreadDetail(subject, head.sha, err)), err
	}
	names := make([]string, 0, len(proved))
	for _, p := range proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	selected, byID := ciSelect(recorded, dispatch, head.ciMap, names, current, at)
	answers := make(map[string]checkStateCI, len(proved))
	for _, p := range proved {
		ci, result := ciAnswerOfSelection(p.check, p.name, at, selected[p.name], byID, words, ciCaseReadFailed)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			// A conclusion the event's cases do not list fails, as the results route reads it,
			// and the event, whose cases are a closed list, names it failure.
			ci.Case = ciCaseFailure
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result}
	}
	return answers, nil
}

// ciSelect decides names at head from recorded, Dispatch's CI record there, as the results routes,
// the settler and the merge bot gate all do: the selection (cichecks.Select) gets the record's runs
// but those Dispatch writes itself (dispatch) and its gaps (cievents.SelectionInput), the CI checks
// map of the head's repository, and current, whether head is an open pull request's current head.
// A name whose only runs there are Dispatch's own reads absent, and its detail says a run Dispatch
// writes proves no check (ciDispatchWritesNoProof). byID holds each run of the record, by id, with
// the parts a derived result is made of (ciAnswerOfSelection).
func ciSelect(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*ciRun) {
	input, writtenOnly := cievents.SelectionInput(recorded, dispatch)
	input.Map, input.OpenCurrent, input.Repo, input.Place = ciMap, current, head.Repo, ciHeadPlace(head)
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

// ciDispatchWritesNoProof is the words a check's detail adds where its only runs at the head are
// ones Dispatch writes itself (cievents.DispatchChecks).
const ciDispatchWritesNoProof = "Its only runs there are ones Dispatch writes itself, and a run Dispatch writes proves no check."

// ciRunOfRecord is run, a run of Dispatch's CI record, with the parts a derived result is made of:
// its output title and summary, cut together to cievidence.OutputRunes as the record keeps them,
// its App, and its completion.
func ciRunOfRecord(run cievidence.CheckRun) *ciRun {
	return &ciRun{
		id: run.ID, name: run.Name, status: string(run.Status), conclusion: string(run.Conclusion),
		completedAt: run.CompletedAt, htmlURL: run.URL, title: run.Output.Title, summary: run.Output.Summary,
		app: ciApp{id: run.AppID, slug: run.AppSlug},
	}
}

// ciRecordUnreadDetail is the detail of a check whose head's CI record Dispatch could not read for
// err: subject names the repository and the pull requests at sha.
func ciRecordUnreadDetail(subject, sha string, err error) string {
	return fmt.Sprintf("Dispatch could not read its CI record of %s at %s: %v.", subject, sha, err)
}

// ciCaseFailure is the case of a run that failed with a conclusion the event's cases do not list,
// one cicase.Ended does not take: GitHub's own failure.
const ciCaseFailure = string(cievidence.ConclusionFailure)
