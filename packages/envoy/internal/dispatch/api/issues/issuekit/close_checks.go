package issuekit

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const IssueCloseChecksText = " A close of an issue with a merged pull request is refused with " +
	"409 ISSUE_CHECKS_NOT_PASSING while any check of its Verification document, including after_merge checks, " +
	"does not pass at the head where dispatch results --issue <KEY> compares it. If every check that does not pass " +
	"could not be read (read_failed), Dispatch returns 503 ISSUE_CHECKS_UNREADABLE and asks the caller to retry. " +
	"Both refusals leave the issue open, name the first ten checks that do not pass and the number of any more, " +
	"and give the command that shows them all; a refusal judged at the merges of its tasks' pull requests names those merges instead. " +
	"Close the issue once every check passes, or remove checks that no " +
	"longer apply from its Verification document. An issue with no merged pull request attributed to it is held to " +
	"the same checks when a pull request of a task of its workflow merged: each check of its Verification document runs, and " +
	"an after_merge or default_branch check passes only on a build proved to contain each merge of the tasks' pull requests. " +
	"An issue with no merged pull request of its own or of its tasks, or with no Verification document, " +
	"closes as before. A status change's dry run answers the same check refusal. A real status change checks all " +
	"issues it would close before changing any status. Document versions settled before a recheck are saved even " +
	"if the recheck refuses. Retry 503 ISSUE_CHECKS_CHANGED if the stored inputs keep changing. " +
	"409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks; " +
	"save the links, repository, or parent first, then retry."

func CloseCheckInputsChanged(key string) error {
	return core.Errorf(apicode.IssueChecksChanged, "%s cannot be done yet: the inputs to its Verification checks changed while Dispatch read them. Retry the close.", key)
}

func (input StatusChangeInput) proposedCloseBasis(status string) (*core.CloseBasisEdit, error) {
	if input.ExternalLinks == nil && input.Repo == nil && input.Parent == nil {
		return nil, nil
	}
	if !input.DryRun {
		return nil, core.Errorf(apicode.StatusChangeInput, "external_links, repo and parent require dry_run on a status change")
	}
	if status != "done" {
		return nil, core.Errorf(apicode.StatusChangeInput, "external_links, repo and parent preview the basis of a close; set status to done")
	}
	repo, namesRepo, err := core.ParseIssueRepo(input.Repo, "repo", apicode.InvalidIssue)
	if err != nil {
		return nil, err
	}
	parent, namesParent, err := parseIssueParent(input.Parent)
	if err != nil {
		return nil, err
	}
	return NewCloseBasisEdit(input.ExternalLinks, repo, namesRepo, parent, namesParent)
}

func NewCloseBasisEdit(links *[]model.ExternalLink, repo *string, namesRepo bool, parent *string, namesParent bool) (*core.CloseBasisEdit, error) {
	if links == nil && !namesRepo && !namesParent {
		return nil, nil
	}
	edit := &core.CloseBasisEdit{Repo: repo, Parent: parent, NamesRepo: namesRepo, NamesParent: namesParent}
	if links != nil {
		urls := make([]string, len(*links))
		for i, link := range *links {
			if err := validateExternalURL(link.URL); err != nil {
				return nil, err
			}
			urls[i] = link.URL
		}
		edit.Links = &urls
	}
	return edit, nil
}

func closeBasisChanged(key string) error {
	return core.Errorf(apicode.IssueCloseBasisChanged,
		"%s cannot be closed in the same write that changes the pull requests its checks are compared with; save the links, repository or parent first, then retry the close", key)
}

func (s *Server) proposedCloseBasis(ctx context.Context, q core.Queryer, key string, before core.CloseCheckInputs, edit *core.CloseBasisEdit) (moves, recheck bool, err error) {
	if edit == nil {
		return false, false, nil
	}
	if before.Artifact == "" {
		if before.Basis.Merged {
			return false, false, nil
		}
		if _, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, key, ""); err != nil || !held {
			return false, false, err
		}
	}
	movesParent, err := MovesSeenParent(ctx, q, key, edit.Parent, edit.NamesParent)
	if err != nil {
		return false, false, err
	}
	repo, err := refs.IssueRepositoryAfter(ctx, q, key, edit.NamesRepo, edit.Repo, movesParent, edit.Parent)
	if err != nil {
		return false, false, err
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, key, delivery.HeadAnswers{}, &delivery.ProposedHeadBasis{Repo: repo, Links: edit.Links}, nil)
	if err != nil {
		return false, false, err
	}
	return hasMergedCloseHead(heads) && !before.Basis.Equal(closeCheckBasisOf(repo, heads)), true, nil
}

func hasMergedCloseHead(heads []delivery.AttributedHead) bool {
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return !head.Open })
}

func (s *Server) readCloseCheckBasis(ctx context.Context, q core.Queryer, key string, includeUnmerged bool) (core.CloseCheckBasis, error) {
	var basis core.CloseCheckBasis
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, key, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return basis, err
	}
	if !includeUnmerged && !hasMergedCloseHead(heads) {
		return basis, nil
	}
	repo, err := refs.IssueRepository(ctx, q, key)
	if err != nil {
		return basis, err
	}
	return closeCheckBasisOf(repo, heads), nil
}

func closeCheckBasisOf(repo *string, heads []delivery.AttributedHead) core.CloseCheckBasis {
	basis := core.CloseCheckBasis{Merged: hasMergedCloseHead(heads)}
	if repo != nil {
		basis.Repo = *repo
	}
	basis.Heads = make([]core.CloseCheckHead, len(heads))
	for i, head := range heads {
		identity := core.CloseCheckHead{
			Repo: head.Repo, PullRepo: head.PullRepo, Sha: head.HeadSHA, Branch: head.ApplicabilityBranch(), LinkedRepo: head.LinkedRepo,
			Base: head.BaseRef, Merge: head.MergeCommitSHA,
			Number: head.Number, Rank: head.MergeRank, Attribution: head.AttributionRule, Open: head.Open,
		}
		if head.MergedAt != nil {
			identity.MergedTimeKnown, identity.MergedAt = true, head.MergedAt.UnixMicro()
		}
		basis.Heads[i] = identity
	}
	slices.SortFunc(basis.Heads, func(a, b core.CloseCheckHead) int {
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number), cmp.Compare(a.PullRepo, b.PullRepo))
	})
	return basis
}

func (s *Server) readCloseCheckInputs(ctx context.Context, q core.Queryer, key string) (core.CloseCheckInputs, error) {
	inputs, _, err := s.closeCheckInputsFor(ctx, q, key, false)
	return inputs, err
}

func (s *Server) closeCheckInputsFor(ctx context.Context, q core.Queryer, key string, verified bool) (core.CloseCheckInputs, model.Artifact, error) {
	basis, err := s.readCloseCheckBasis(ctx, q, key, verified)
	inputs := core.CloseCheckInputs{Basis: basis}
	if err != nil {
		return inputs, model.Artifact{}, err
	}
	// With no merged pull request attributed to the issue, an ordinary close still owes the checks of each
	// merge that a task of the issue's workflow delivered (INFRA-10393). Most such issues have no task
	// workflow, which one exists query settles before the Verification document and the workflow are read.
	atDeliveries := !verified && !basis.Merged
	if atDeliveries {
		if tasks, err := workflowstore.HasTaskSlots(ctx, q, key); err != nil || !tasks {
			return inputs, model.Artifact{}, err
		}
	}
	artifact, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, key, "")
	if err != nil || !held {
		return inputs, model.Artifact{}, err
	}
	if atDeliveries {
		inputs.Deliveries, err = readCloseCheckDeliveries(ctx, q, key)
		if err != nil || len(inputs.Deliveries) == 0 {
			return inputs, model.Artifact{}, err
		}
	}
	inputs.Artifact = artifact.ID
	inputs.ApprovedVersion, inputs.ApprovalRequired, err = checkkit.ReadVerificationApproval(ctx, q, artifact.ID)
	if err != nil || (verified && inputs.ApprovalRequired && inputs.ApprovedVersion == 0) {
		return inputs, artifact, err
	}
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
		select case when $2 then coalesce(
		         (select id::text from artifact_versions where artifact_id = $1 order by number desc limit 1), '') else '' end,
		       case when $2 then coalesce((select version::text || ':' || xmin::text from doc_updates
		                 where artifact_id = $1 order by version desc limit 1), '') else '' end,
		       coalesce(array_agg(result.id::text order by result.id), '{}'),
		       coalesce(array_agg(retraction.result_id::text order by result.id)
		         filter (where retraction.result_id is not null), '{}'),
		       coalesce(array_agg(supersession.later_result_id::text order by result.id)
		         filter (where supersession.later_result_id is not null), '{}')
		  from check_results result
		  left join check_result_retractions retraction on retraction.result_id = result.id
		  left join check_result_supersessions supersession on supersession.later_result_id = result.id
		 where result.check_artifact_id = $1
	`, artifact.ID, !verified || inputs.ApprovedVersion == 0).Scan(&inputs.Version, &inputs.Update, &inputs.Results, &inputs.Retractions, &inputs.Supersessions)
	})
	return inputs, artifact, err
}

// readCloseCheckDeliveries reads the merges that the tasks of the issue's workflow delivered, as the
// verified close selects them for its coverage reads (readCloseCheckMerges): ExpectedTaskCloseMerge also
// names a merge whose inclusion of the task's report is not recorded yet, since only a verified close
// records it, so the ordinary close skips no delivered merge.
func readCloseCheckDeliveries(ctx context.Context, q core.Queryer, key string) ([]core.CloseCheckDelivery, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, q, key)
	if err != nil {
		return nil, fmt.Errorf("read the delivered merges of %s: %w", key, err)
	}
	var deliveries []core.CloseCheckDelivery
	for _, merge := range selectedCloseCheckMerges(workflow, workflow.ExpectedTaskCloseMerge) {
		deliveries = append(deliveries, core.CloseCheckDelivery{Repository: merge.repository, Branch: merge.branch, Merge: merge.commit, Pull: merge.pull})
	}
	return deliveries, nil
}

// judgeChecksAtDeliveries judges each after_merge and default_branch check at the merges that the issue's
// tasks delivered, as a verified close does (closeCheckVerdicts): such a check passes only with a standing
// pass on a build proved to contain each of those merges. An ordinary close calls it when no merged pull
// request is attributed to the issue, so the checks' own answers have no merge to compare with. The
// coverage reads can ask GitHub, so they hold a check-read slot under the results caller, as the
// verified close's reads do (compareChecksAsClose). A definite answer other than a pass at one merge
// decides the check; only when no merge decides it and a coverage read failed does it answer read_failed.
func (s *Server) judgeChecksAtDeliveries(ctx context.Context, reader *checkkit.ComparisonReader, checks []displaymodel.CheckBlock, deliveries []core.CloseCheckDelivery) error {
	merges := make([]closeCheckMerge, len(deliveries))
	for i, delivered := range deliveries {
		merges[i] = closeCheckMerge{repository: delivered.Repository, branch: delivered.Branch, commit: delivered.Merge, pull: delivered.Pull}
	}
	var holds map[[3]string]core.HoldRead
	if reader != nil && slices.ContainsFunc(checks, judgedAtDelivery) {
		if githubrate.CallerOf(ctx) == core.GitHubCaller {
			ctx = githubrate.WithCaller(ctx, checkkit.ResultsCaller)
		}
		if s.Deps.ResultsGitHubForAPI() != nil {
			release, err := s.CheckReads.Take(ctx)
			if err != nil {
				return err
			}
			defer release()
		}
		for _, check := range checks {
			for _, merge := range mergesJudging(check, merges) {
				reader.ReadCloseDeliveryCoverage(ctx, check, merge.repository, merge.commit)
			}
		}
		holds = reader.HoldAnswers
	}
	for i := range checks {
		check := checks[i]
		judging := mergesJudging(check, merges)
		if len(judging) == 0 {
			continue
		}
		var stands displaymodel.CheckPassStands
		decided, unread := false, false
		for _, merge := range judging {
			if checkkit.CloseDeliveryCoverageError(check, merge.repository, merge.commit, holds) != nil {
				unread = true
				continue
			}
			stands = checkkit.ClosePassAtDelivery(check, merge.repository, merge.branch, merge.commit, holds)
			if stands.Answer != model.PassStandsYes {
				decided = true
				break
			}
		}
		if unread && !decided {
			stands = displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}
		}
		checks[i].PassStands = stands
	}
	return nil
}

func (s *Server) ReadCloseChecks(ctx context.Context, key string, edit *core.CloseBasisEdit, readOnly bool) (*core.CloseCheckRead, error) {
	return s.ReadProjectedCloseChecks(ctx, key, edit, readOnly, nil)
}

func (s *Server) ReadProjectedCloseChecks(
	ctx context.Context, key string, edit *core.CloseBasisEdit, readOnly bool, projection *checkkit.IssueStateVerification,
) (*core.CloseCheckRead, error) {
	facts, shared := ctx.Value(checkkit.GitHubFactsKey{}).(*core.GitHubFacts)
	if !shared {
		facts = checkkit.NewGitHubFacts()
		ctx = checkkit.WithGitHubFacts(ctx, facts)
	}
	read, schema, err := docs.JudgeUnderSchema(ctx, func(pmdoc.Schema) (*core.CloseCheckRead, error) {
		return s.readCloseChecksUnderSchema(ctx, key, edit, readOnly, projection)
	})
	if refused := core.FenceRefusal(ctx); refused != nil {
		return nil, refused
	}
	if err != nil || read == nil {
		return nil, err
	}
	read.Schema, read.Facts = schema, facts
	return read, nil
}

func (s *Server) readCloseChecksUnderSchema(
	ctx context.Context, key string, edit *core.CloseBasisEdit, readOnly bool, projection *checkkit.IssueStateVerification,
) (*core.CloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	read, err := s.StartCloseCheckRead(ctx, pool, key, edit)
	if err != nil || read == nil || read.BasisRefused || read.Inputs.Artifact == "" {
		return read, err
	}
	ctx = store.AsideFromRequest(ctx)
	if projection == nil {
		if approved := read.Inputs.ApprovedVersion; approved != 0 {
			projection = &checkkit.IssueStateVerification{Artifact: read.Inputs.Artifact, Approved: approved}
		} else if projection, err = liveVerification(ctx, s.Deps.Docs, read.Inputs.Artifact); err != nil {
			read.Refusal = err
			return read, nil
		}
	}
	results, reader, err := checkkit.Of(s.Server).DiscoverIssueChecks(ctx, key, checkkit.NoCommitNamed, readOnly, nil, nil, checkkit.ResultsView{EveryResult: true}, projection)
	if err == nil && len(read.Inputs.Deliveries) != 0 {
		err = s.judgeChecksAtDeliveries(ctx, reader, results.Checks, read.Inputs.Deliveries)
	}
	if reader != nil && len(reader.WholeReads) > 0 {
		flushErr := func() error {
			tx, beginErr := pool.Begin(ctx)
			if beginErr != nil {
				return beginErr
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if execErr := delivery.RequestCIWholeReads(ctx, tx, reader.WholeReads); execErr != nil {
				return execErr
			}
			return tx.Commit(ctx)
		}()
		if flushErr != nil {
			read.Refusal = flushErr
			return read, nil
		}
	}
	if err != nil {
		read.Refusal = err
		return read, nil
	}
	read.Comparisons = closeCheckComparisonsOf(reader, results.Checks)
	read.Refusal = closeChecksRefusal(key, results, read.Inputs.Deliveries)
	return read, nil
}

func (s *Server) StartCloseCheckRead(ctx context.Context, q core.Queryer, key string, edit *core.CloseBasisEdit) (*core.CloseCheckRead, error) {
	if _, open, err := core.IssueStatus(ctx, key, core.PooledOwnerRead(q)); err != nil || !open {
		return nil, err
	}
	inputs, err := s.readCloseCheckInputs(ctx, q, key)
	if err != nil {
		return nil, err
	}
	read := &core.CloseCheckRead{Inputs: inputs, Edit: edit}
	moves, _, err := s.proposedCloseBasis(ctx, q, key, inputs, edit)
	if err != nil {
		if errors.Is(err, refs.ErrIssueRepoTooDeep) && edit != nil && edit.Parent != nil {
			parentErr := RefuseParentTooDeep(ctx, q, key, *edit.Parent)
			var refusal *apicode.Refused
			if errors.As(parentErr, &refusal) && refusal.Code == apicode.ParentTooDeep {
				read.BasisRefused = true
				read.Refusal = parentErr
				return read, nil
			}
			if parentErr != nil {
				return nil, parentErr
			}
		}
		return nil, err
	}
	if moves {
		read.BasisRefused = true
		read.Refusal = closeBasisChanged(key)
	}
	return read, nil
}

func (s *Server) ConfirmCloseCheckRead(ctx context.Context, q core.Queryer, key string, read *core.CloseCheckRead) (recheck bool, err error) {
	if read == nil {
		return false, core.ErrStaleCloseChecks
	}
	inputs, err := s.readCloseCheckInputs(ctx, q, key)
	if err != nil {
		return false, err
	}
	moves, recheck, err := s.proposedCloseBasis(ctx, q, key, inputs, read.Edit)
	if err != nil {
		return false, err
	}
	if moves {
		return false, closeBasisChanged(key)
	}
	if read.BasisRefused || !read.Inputs.Equal(inputs) {
		return false, core.ErrStaleCloseChecks
	}
	if err := s.confirmCloseCheckComparisons(ctx, q, read.Comparisons); err != nil {
		return false, err
	}
	return recheck, read.Refusal
}

func closeCheckComparisonsOf(reader *checkkit.ComparisonReader, checks []displaymodel.CheckBlock) core.CloseCheckComparisons {
	if reader == nil {
		return core.CloseCheckComparisons{}
	}
	read := core.CloseCheckComparisons{UsedAnswers: reader.Used, Deploys: checkedDeployReads(checks, reader.Deploys)}
	if reader.ReadOnly {
		read.Defaults = nil
	}
	return read
}

func (s *Server) confirmCloseCheckComparisons(ctx context.Context, q core.Queryer, read core.CloseCheckComparisons) error {
	if err := read.Deploys.Confirm(ctx, q); err != nil {
		return err
	}
	for key, before := range read.Containing {
		now, err := checkkit.ChildContainingMerges(ctx, q, key.Issue, key.Repository, key.Crossed)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(before, now, func(a, b workflowstore.ContainingMerge) bool {
			return a.Pull == b.Pull && a.Head == b.Head && a.Finalized == b.Finalized && slices.Equal(a.Inputs, b.Inputs)
		}) {
			return core.ErrStaleCloseChecks
		}
	}
	for repo, before := range read.Defaults {
		branch, access := s.Branches.CachedDefaultBranch(repo)
		if before.Branch != branch || before.Read != access {
			return core.ErrStaleCloseChecks
		}
	}
	if len(read.Commits) != 0 {
		now := checkkit.Of(s.Server).ResultsNow()
		for key, before := range read.Commits {
			current, err := before.Stored.StillCurrent(ctx, q, key[0], key[2], now)
			if err != nil {
				return err
			}
			if !current {
				return core.ErrStaleCloseChecks
			}
		}
	}
	return nil
}

func closeChecksRefusal(key string, results checkkit.IssueCheckResults, deliveries []core.CloseCheckDelivery) error {

	const maxNamed = 10
	var names [maxNamed]string
	unpassed, unread := 0, 0
	for _, check := range results.Checks {
		stands := check.PassStands
		if stands.Answer == model.PassStandsYes {
			continue
		}
		reason := closeCheckReason(check)
		if reason == model.PassStandsReasonReadFailed {
			unread++
		}
		if unpassed < maxNamed {
			if reason == "" {
				names[unpassed] = check.BlockID + " (" + stands.Answer + ")"
			} else {
				names[unpassed] = check.BlockID + " (" + stands.Answer + ", " + reason + ")"
			}
		}
		unpassed++
	}
	if unpassed == 0 {
		return nil
	}
	listed := strings.Join(names[:min(unpassed, maxNamed)], ", ")
	if unpassed > maxNamed {
		listed += fmt.Sprintf(", and %d more", unpassed-maxNamed)
	}
	code := apicode.IssueChecksNotPassing
	pending, diagnosis, retry := "", "do not pass as Dispatch computes them", ""
	if unpassed == unread {
		code = apicode.IssueChecksUnreadable
		pending, diagnosis, retry = " yet", "could not be read by Dispatch", "Retry the close; "
	}
	subject, shows := "it has a merged pull request", "dispatch results --issue "+key+" shows each one"
	if len(deliveries) != 0 {
		named := make([]string, len(deliveries))
		for i, delivered := range deliveries {
			named[i] = delivered.Repository + "@" + delivered.Merge
		}
		subject = "no merged pull request is attributed to it, but its tasks merged " + strings.Join(named, ", ")
		shows = "each after_merge and default_branch check must pass on a build that contains those merges"
		if retry == "" {
			shows = "Each" + strings.TrimPrefix(shows, "each")
		}
	}
	return core.Errorf(code,
		"%s cannot be done%s: %s, and %d of the %d checks of its Verification document %s: %s. %s%s; close the issue once every check passes, or remove from its Verification document each check that no longer applies.",
		key, pending, subject, unpassed, len(results.Checks), diagnosis, listed, retry, shows)
}

func closeCheckReason(check displaymodel.CheckBlock) string {
	stands := check.PassStands
	if stands.Answer == model.PassStandsUnknown && stands.Reason == model.PassStandsReasonNotPlaced && len(stands.Results) == 1 {
		for _, result := range check.Results {
			if result.ID == stands.Results[0] && result.CommitStands.Reason == model.ReasonReadFailed {
				return model.PassStandsReasonReadFailed
			}
		}
	}
	if stands.Reason != "" {
		return stands.Reason
	}
	var reason string
	for _, subject := range stands.Subjects {
		if subject.Answer == model.PassStandsYes {
			continue
		}
		if subject.Reason == "" || (reason != "" && subject.Reason != reason) {
			return ""
		}
		reason = subject.Reason
	}
	return reason
}
