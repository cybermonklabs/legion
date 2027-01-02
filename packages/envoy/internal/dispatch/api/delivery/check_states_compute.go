package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type headStates struct {
	repo, head          string
	pullRequests        []int
	checks              []string
	states              []checkStateAt
	pullChecks          []workflowstore.PullCheckScope
	revisionChecks      []workflowstore.RevisionCheckScope
	verificationVersion int
}

type checkStateAt struct {
	check, state, reason, ciCase  string
	ciResult, ciLogURL, ciJobName string
	version                       int
	roles, results                []string
	sources                       []contracts.DispatchCheckResultSource
	failedCIRunIDs                []int64
	deferred                      bool
}

type checkStatesComputed struct {
	artifact          *string
	basisOwed         *string
	parentBasisOwed   *string
	pullScopeOwed     []string
	legacySerialMoved bool
	heads             []headStates
	ordinary          *ordinaryCheckInputs
	retry             bool
	recheckJoined     bool
	ciReadErr         error
	expiries          []checkStateExpiry
	wholeReads        []checkStateWholeReads
	expiresAt         time.Time
	offCI             *checksVersion
}

type ordinaryCheckInputs struct {
	issue               string
	doc                 checkapply.Doc
	ownRepo             string
	checks              []displaymodel.CheckBlock
	verificationVersion int
}

type checkStateWholeReads struct {
	repo, head string
	reads      ciWholeReads
}

type checkStateExpiry struct {
	repo, head string
	byPR       map[checkStatePRRow]prExpiry
}

func (c *checkStatesSettler) compute(ctx context.Context, issue string) (checkStatesComputed, error) {
	var computed checkStatesComputed
	artifact, held, err := verificationOf(ctx, c.pool, issue)
	if err != nil {
		return computed, err
	}
	var checks []displaymodel.CheckBlock
	var doc checkapply.Doc
	var read checksVersion
	if held {
		computed.artifact = &artifact.ID
		read.artifact = artifact.ID
		// An edit during computation cannot make this projection current
		// for the newly stored version.
		if err := c.pool.QueryRow(ctx, `
			select `+verificationInput+`
			from artifacts a join issues i on i.key = a.issue_key join projects p on p.key = i.project_key
			left join lateral (`+inboxsql.VerificationApprovalSQL+`) approved on true
			where a.id = $1::uuid`,
			artifact.ID).Scan(&read.version, &read.approved, &read.edit); err != nil {
			return computed, fmt.Errorf("read the Verification version of %s: %w", issue, err)
		}
		if checks, doc, err = c.beforeMergeChecks(ctx, artifact, read.approved); err != nil {
			return computed, err
		}
	}
	computed.offCI = c.checksOffCI(ctx, issue, read, checks)
	heads, err := c.heads.HeadsAttributedTo(ctx, c.pool, issue, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return computed, err
	}
	subjects, err := checkkit.CheckStateSubjects(ctx, c.pool, heads)
	if err != nil {
		return computed, err
	}
	ownRepo, err := c.ownRepository(ctx, issue)
	if err != nil {
		return computed, err
	}
	placement := checkStatesPlacement{ownRepo: ownRepo, heads: heads}
	for _, head := range heads {
		placement.bases = append(placement.bases, checkStateBasis{repo: strings.ToLower(head.Repo), head: head.HeadSHA})
	}

	var words checkkit.CheckWordsMemo
	for index := range checks {
		if err := words.Annotate(ctx, c.pool, &checks[index]); err != nil {
			return computed, err
		}
	}
	computed.ordinary = &ordinaryCheckInputs{
		issue: issue, doc: doc, ownRepo: ownRepo, checks: checks, verificationVersion: read.version,
	}
	type subjectCI struct {
		checks, ciChecks []displaymodel.CheckBlock
		cis              map[string]checkkit.CheckStateCI
		pullChecks       []workflowstore.PullCheckScope
	}
	reads := make([]subjectCI, len(subjects))
	var mapRepos []string
	for index, subject := range subjects {
		applicable := make(map[string]bool, len(checks))
		for _, pr := range subject.PullRequests {
			ids := checkapply.ChecksForPR(doc, subject.Repo, pr.Branch)
			reads[index].pullChecks = append(reads[index].pullChecks, workflowstore.PullCheckScope{
				Repository: pr.RowRepo, Number: pr.Number, Branch: pr.Branch, Checks: checkkit.NonNilStrings(ids),
			})
			for _, id := range ids {
				applicable[id] = true
			}
		}
		slices.SortFunc(reads[index].pullChecks, func(a, b workflowstore.PullCheckScope) int {
			if a.Number != b.Number {
				return a.Number - b.Number
			}
			if repository := strings.Compare(a.Repository, b.Repository); repository != 0 {
				return repository
			}
			return strings.Compare(a.Branch, b.Branch)
		})
		for _, check := range checks {
			if !applicable[check.BlockID] {
				continue
			}
			reads[index].checks = append(reads[index].checks, check)
			if _, valid := checkapply.RepoScope(check.CIRepo); valid && checkkit.ValidCICheck(check, checkkit.HasOrdinaryResult(check.Results)) {
				reads[index].ciChecks = append(reads[index].ciChecks, check)
			}
		}
		if key := refs.RepoKey(subject.Repo); len(reads[index].ciChecks) > 0 && !slices.Contains(mapRepos, key) {
			mapRepos = append(mapRepos, key)
		}
	}
	event := true
	var modeErr error
	if c.stagedCI && len(mapRepos) > 0 {
		event, modeErr = cievents.Serving(ctx, c.pool)
	}
	var ciMaps map[string]cichecks.Map
	mapFailed := modeErr
	if modeErr == nil {
		ciMaps, mapFailed = cichecks.ReadHeads(ctx, c.pool, mapRepos)
	}
	type ciBasis struct {
		check, commit string
	}
	derived := make(map[ciBasis][]displaymodel.CheckResult)
	var unread map[ciBasis]bool
	for index, subject := range subjects {
		if len(reads[index].ciChecks) == 0 {
			continue
		}
		head := checkkit.CheckStateHead{Repo: subject.Repo, Sha: subject.Head, Checks: reads[index].ciChecks,
			PullRequests: subject.PullRequests, CiMap: ciMaps[refs.RepoKey(subject.Repo)],
			KeepExpired: !subject.Current, ResultStore: c.pool}
		var cis map[string]checkkit.CheckStateCI
		err := mapFailed
		switch {
		case mapFailed != nil:
		case event:
			cis, err = checkStatesCIAt(ctx, c.evidence, c.dispatch, head)
		default:
			var expiry ciExpiry
			var whole ciWholeReads
			cis, expiry, whole, err = checkStatesListenerCIAt(ctx, c.ciRecords, head)
			if len(expiry.byPR) > 0 {
				computed.expiries = append(computed.expiries, checkStateExpiry{repo: subject.Repo, head: subject.Head, byPR: expiry.byPR})
			}
			if len(whole.ask) > 0 || len(whole.clear) > 0 {
				computed.wholeReads = append(computed.wholeReads, checkStateWholeReads{repo: subject.Repo, head: subject.Head, reads: whole})
			}
		}
		if !ciReadSettles(err) {
			computed.retry = true
			if computed.ciReadErr == nil {
				computed.ciReadErr = err
			}
			if unread == nil {
				unread = make(map[ciBasis]bool)
			}
			for _, check := range head.Checks {
				unread[ciBasis{check.BlockID, subject.Head}] = true
			}
			continue
		}
		reads[index].cis = cis
		for block, read := range cis {
			if read.Result == nil {
				continue
			}
			key := ciBasis{block, subject.Head}
			derived[key] = append(derived[key], placedDerived(*read.Result))
		}
	}

	open := placement.place(checks, nil)
	for index, subject := range subjects {
		placed := open
		if !subject.Current {
			placed = placement.place(checks, &subject)
		}
		head := headStates{repo: subject.Repo, head: subject.Head, checks: make([]string, 0, len(reads[index].checks)),
			pullChecks: reads[index].pullChecks, verificationVersion: read.version}
		for i, pr := range subject.PullRequests {
			if i == 0 || pr.Number != subject.PullRequests[i-1].Number {
				head.pullRequests = append(head.pullRequests, pr.Number)
			}
		}
		for _, scoped := range reads[index].checks {
			key := ciBasis{scoped.BlockID, subject.Head}
			head.checks = append(head.checks, key.check)
			if unread[key] {
				head.states = append(head.states, checkStateAt{check: key.check, deferred: true})
				continue
			}
			read, proved := reads[index].cis[key.check]
			head.states = append(head.states, stateAtSubject(placed[key.check], subject, read, proved, derived[key]))
		}
		computed.heads = append(computed.heads, head)
	}
	return computed, nil
}

func (c *checkStatesComputed) addStandaloneTestingHeads(workflow *workflowstore.TaskWorkflow) {
	inputs := c.ordinary
	if inputs == nil {
		return
	}
	byBasis := make(map[checkSetKey]int, len(c.heads))
	for i, head := range c.heads {
		byBasis[checkSetKey{head.repo, head.head}] = i
	}
	for _, placement := range workflow.StandaloneTestingPlacements() {
		key := checkSetKey{strings.ToLower(placement.Repository), placement.Revision}
		i, held := byBasis[key]
		if !held {
			i = len(c.heads)
			byBasis[key] = i
			c.heads = append(c.heads, headStates{repo: key.repo, head: key.head, verificationVersion: inputs.verificationVersion})
		}
		head := &c.heads[i]
		if head.revisionChecks != nil {
			continue
		}
		head.revisionChecks = []workflowstore.RevisionCheckScope{}
		basis := model.CheckBasis{Kind: model.CheckBasisNamed, Repo: key.repo, Commit: key.head}
		for _, check := range inputs.checks {
			repo, valid := checkapply.RepoScope(check.CIRepo)
			if !valid || repo != "" && repo != key.repo || len(check.Branches) != 0 || docs.CarriesCICheck(docs.CheckAttributesOfBlock(check)) {
				continue
			}
			state := ordinaryStateAtRevision(check, basis, inputs.ownRepo)
			head.revisionChecks = append(head.revisionChecks, workflowstore.RevisionCheckScope{
				Check: check.BlockID, State: state.state, Reason: state.reason, Results: state.results,
			})
			if !slices.Contains(head.checks, check.BlockID) {
				head.checks = append(head.checks, check.BlockID)
				head.states = append(head.states, state)
			}
		}
	}
}

func ordinaryStateAtRevision(check displaymodel.CheckBlock, basis model.CheckBasis, ownRepo string) checkStateAt {
	held := check.Results
	check.Results = nil
	for _, result := range held {
		repo := ownRepo
		if result.CommitRepo != nil {
			repo = *result.CommitRepo
		}
		if result.CommitSHA == basis.Commit && strings.EqualFold(repo, basis.Repo) {
			result.CommitStands = &model.ResultCommitStands{Answer: model.CommitAtBasis}
			check.Results = append(check.Results, result)
		}
	}
	state := checkkit.SubjectState(check, basis, basis.Repo, false, checkkit.PassAndFailCommits(check), nil)
	return checkStateAt{
		check: check.BlockID, version: check.Version, state: state.Answer, reason: state.Reason,
		roles: checkkit.NonNilStrings(state.Roles), results: checkkit.NonNilStrings(state.Results),
	}
}

func (c *checkStatesComputed) deliveredTestingEvidence() workflowstore.DeliveredTestingEvidence {
	if c.artifact == nil || c.ordinary == nil || len(c.ordinary.checks) == 0 {
		return workflowstore.DeliveredTestingEvidence{}
	}
	return workflowstore.DeliveredTestingEvidence{
		Artifact: *c.artifact, Version: c.ordinary.verificationVersion, Repository: c.ordinary.ownRepo, Read: c.ordinary.deliveredTestingChecks,
	}
}

func (inputs *ordinaryCheckInputs) deliveredTestingChecks(subject workflowstore.DeliveredTestingSubject) workflowstore.DeliveredTestingChecks {
	ids := checkapply.ChecksForPR(inputs.doc, strings.ToLower(subject.HeadRepository), subject.Branch)
	bases := []model.CheckBasis{
		{Kind: model.CheckBasisNamed, Repo: subject.Repository, Commit: subject.Merge},
		{Kind: model.CheckBasisNamed, Repo: subject.HeadRepository, Commit: subject.Head},
	}
	var evidence workflowstore.DeliveredTestingChecks
	for _, check := range inputs.checks {
		if !slices.Contains(ids, check.BlockID) || docs.CarriesCICheck(docs.CheckAttributesOfBlock(check)) {
			continue
		}
		scoped := check
		scoped.Results = nil
		for _, result := range check.Results {
			if result.IssueKey == inputs.issue && result.OrderTime().After(subject.MergedAt) {
				scoped.Results = append(scoped.Results, result)
			}
		}
		settled := workflowstore.TaskCheck{ID: check.BlockID}
		var passing, failing []string
		for _, basis := range bases {
			state := ordinaryStateAtRevision(scoped, basis, inputs.ownRepo)
			cursor := int64(0)
			for _, result := range scoped.Results {
				if result.EventSeq != nil && slices.Contains(state.results, result.ID) {
					cursor = max(cursor, *result.EventSeq)
				}
			}
			if cursor == 0 {
				continue
			}
			if settled.Cursor == 0 || state.reason == model.PassSubjectReasonFail ||
				settled.State == model.PassStandsYes && state.state != model.PassStandsYes {
				settled.State, settled.Reason = state.state, state.reason
			}
			settled.Cursor = max(settled.Cursor, cursor)
			switch {
			case state.reason == model.PassSubjectReasonFail:
				failing = append(failing, state.results...)
			case state.state == model.PassStandsYes:
				passing = append(passing, state.results...)
			}
		}
		evidence.Checks = append(evidence.Checks, settled)
		switch {
		case settled.Reason == model.PassSubjectReasonFail:
			evidence.FailedResults = append(evidence.FailedResults, failing...)
		case settled.State == model.PassStandsYes:
			evidence.PassResults = append(evidence.PassResults, passing...)
		}
	}
	return evidence
}

func stateAtSubject(check displaymodel.CheckBlock, subject checkkit.CheckStateSubject, read checkkit.CheckStateCI, proved bool, derivedThere []displaymodel.CheckResult) checkStateAt {
	met := check
	met.Results = append(slices.Clone(check.Results), derivedThere...)
	conflicted := checkkit.PassAndFailCommits(met)
	own := check
	var ci *model.CheckCI
	if proved {
		ci = read.Ci
		if read.Result != nil {
			own.Results = append(slices.Clone(check.Results), placedDerived(*read.Result))
		}
	}
	if conflicted[subject.Head] {
		own = met
	}
	number := subject.PullRequests[0].Number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: subject.Repo, Commit: subject.Head, PullRequest: &number}
	state := checkkit.SubjectState(own, basis, subject.Repo, read.Fallback, conflicted, ci)
	at := checkStateAt{
		check: check.BlockID, version: check.Version, state: state.Answer, reason: state.Reason,
		roles: checkkit.NonNilStrings(state.Roles), results: checkkit.NonNilStrings(state.Results),
		sources: resultSources(own.Results, state.Results),
	}
	if ci != nil {
		at.ciCase = ci.Case
		if read.Result != nil && ci.Result == read.Result.ID && ci.State == "fail" && at.reason == model.PassSubjectReasonFail {
			at.ciResult, at.ciLogURL, at.ciJobName = ci.Result, ci.URL, ci.Run
		}
	}
	if len(read.FailedJobs.IDs) > 0 {
		at.failedCIRunIDs = read.FailedJobs.IDs
		at.ciCase = read.FailedJobs.Conclusion
		if !cicase.Ended(at.ciCase) {
			at.ciCase = ciCaseFailure
		}
	}
	return at
}

func resultSources(recorded []displaymodel.CheckResult, named []string) []contracts.DispatchCheckResultSource {
	sources := make([]contracts.DispatchCheckResultSource, len(named))
	for index, id := range named {
		if at := slices.IndexFunc(recorded, func(result displaymodel.CheckResult) bool { return result.ID == id }); at >= 0 {
			project, _ := contracts.IssueProject(recorded[at].IssueKey)
			sources[index] = contracts.DispatchCheckResultSource{Project: project, Role: recorded[at].Role}
		}
	}
	return sources
}

func placedDerived(result displaymodel.CheckResult) displaymodel.CheckResult {
	moved := false
	result.CommitStands, result.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
	return result
}

func verificationOf(ctx context.Context, q core.Queryer, issue string) (model.Artifact, bool, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, checkkit.VerificationDocumentQuery, issue, ""))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, nil
	}
	if err != nil {
		return model.Artifact{}, false, fmt.Errorf("read the Verification document of %s: %w", issue, err)
	}
	return artifact, true, nil
}

func (c *checkStatesSettler) beforeMergeChecks(ctx context.Context, artifact model.Artifact, approved int) ([]displaymodel.CheckBlock, checkapply.Doc, error) {
	all, err := checkkit.CheckBlocksAt(ctx, c.pool, c.docs, artifact, approved, nil)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	doc := checkapply.DocOf(checkkit.CheckapplyChecks(all))
	recorded, err := checkkit.LoadCheckResults(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	retracted, err := checkkit.LoadCheckResultRetractions(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	checks := make([]displaymodel.CheckBlock, 0, len(all))
	for _, check := range all {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		check.Results = recorded[check.BlockID]
		if check.Results == nil {
			check.Results = []displaymodel.CheckResult{}
		}
		for index := range check.Results {
			if retraction, held := retracted[check.Results[index].ID]; held {
				check.Results[index].Retracted = &retraction
			}
		}
		checks = append(checks, check)
	}
	return checks, doc, nil
}

func (c *checkStatesSettler) ownRepository(ctx context.Context, issue string) (string, error) {
	repo, err := refs.IssueRepository(ctx, c.pool, issue)
	switch {
	case errors.Is(err, refs.ErrIssueRepoTooDeep), err == nil && repo == nil:
		return "", nil
	case err != nil:
		return "", err
	}
	return strings.ToLower(*repo), nil
}

type checkStateBasis struct {
	repo, head string
}

type checkStatesPlacement struct {
	ownRepo string
	bases   []checkStateBasis
	heads   []delivery.AttributedHead
}

func (p checkStatesPlacement) resultRepo(result displaymodel.CheckResult) string {
	if result.CommitRepo == nil {
		return p.ownRepo
	}
	if p.ownRepo != "" && checkkit.ParentReadThroughOwn(p.heads, p.ownRepo, *result.CommitRepo) {
		return p.ownRepo
	}
	return strings.ToLower(*result.CommitRepo)
}

func (p checkStatesPlacement) at(result displaymodel.CheckResult, repo, head string) bool {
	return result.CommitSHA == head && (p.ownRepo == "" || p.resultRepo(result) == repo)
}

func (p checkStatesPlacement) place(checks []displaymodel.CheckBlock, former *checkkit.CheckStateSubject) map[string]displaymodel.CheckBlock {
	placed := make(map[string]displaymodel.CheckBlock, len(checks))
	for _, check := range checks {
		scope, valid := checkapply.RepoScope(check.CIRepo)
		if !valid {
			check.Results = nil
			placed[check.BlockID] = check
			continue
		}
		results := slices.Clone(check.Results)
		for index := range results {
			result := &results[index]
			stands := model.CommitOtherCommit
			inScope := true
			if scope != "" {
				resultRepo, _ := checkapply.RepoScope(p.resultRepo(*result))
				inScope = scope == resultRepo
			}
			switch {
			case !inScope:
			case former != nil:
				if (scope == "" || scope == former.Repo) && p.at(*result, former.Repo, former.Head) {
					stands = model.CommitAtBasis
				}
			case slices.ContainsFunc(p.bases, func(basis checkStateBasis) bool {
				return (scope == "" || scope == basis.repo) && p.at(*result, basis.repo, basis.head)
			}):
				stands = model.CommitAtBasis
			}
			result.CommitStands = &model.ResultCommitStands{Answer: stands}
		}
		check.Results = results
		placed[check.BlockID] = check
	}
	return placed
}
