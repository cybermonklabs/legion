package issuekit

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"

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
	"and give the command that shows them all. Close the issue once every check passes, or remove checks that no " +
	"longer apply from its Verification document. An issue with no merged pull request or no Verification document " +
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
	if len(before.Basis.Containing) != 0 && (movesParent || repo == nil || *repo != before.Basis.Repo) {
		return true, true, nil
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, key, delivery.HeadAnswers{}, &delivery.ProposedHeadBasis{Repo: repo, Links: edit.Links}, nil)
	if err != nil {
		return false, false, err
	}
	after := closeCheckBasisOf(repo, heads)
	after.Containing = before.Basis.Containing
	after.Deliveries = before.Basis.Deliveries
	after.Merged = after.Merged || len(after.Containing) != 0
	return after.Merged && !before.Basis.Equal(after), true, nil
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
	repo, err := refs.IssueRepository(ctx, q, key)
	if err != nil {
		return basis, err
	}
	basis = closeCheckBasisOf(repo, heads)
	if !basis.Merged && repo != nil {
		basis.Containing, err = checkkit.ChildContainingMerges(ctx, q, key, *repo, false)
		if err != nil {
			return core.CloseCheckBasis{}, err
		}
		basis.Merged = len(basis.Containing) != 0
	}
	if !includeUnmerged && !basis.Merged {
		return core.CloseCheckBasis{}, nil
	}
	if !includeUnmerged && len(basis.Containing) == 0 {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, q, key)
		if err != nil {
			return core.CloseCheckBasis{}, err
		}
		for _, merge := range selectedCloseCheckMerges(workflow, workflow.TaskCloseMerge) {
			basis.Deliveries = append(basis.Deliveries, core.CloseCheckDeliveryBasis{
				Repo: merge.repository, Branch: merge.branch, Merge: merge.commit, Pull: merge.pull,
			})
		}
	}
	return basis, nil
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
	if err != nil || (!verified && !basis.Merged) {
		return inputs, model.Artifact{}, err
	}
	artifact, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, key, "")
	if err != nil || !held {
		return inputs, model.Artifact{}, err
	}
	inputs.Artifact = artifact.ID
	inputs.ApprovedVersion, inputs.ApprovalRequired, err = checkkit.ReadVerificationApproval(ctx, q, artifact.ID)
	if err != nil || (verified && inputs.ApprovalRequired && inputs.ApprovedVersion == 0) {
		return inputs, artifact, err
	}
	err = q.QueryRow(ctx, `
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
	return inputs, artifact, err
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
	var merges []closeCheckMerge
	for _, delivery := range read.Inputs.Basis.Deliveries {
		merges = append(merges, closeCheckMerge{repository: delivery.Repo, branch: delivery.Branch, commit: delivery.Merge, pull: delivery.Pull})
	}
	merges = appendContainingCloseMerges(merges, reader, key)
	for i := range results.Checks {
		check := &results.Checks[i]
		if check.PassStands.Answer != model.PassStandsYes && !checkkit.MissingProductionResult(*check) {
			continue
		}
		for _, merge := range mergesJudging(*check, merges) {
			reader.ReadCloseDeliveryCoverage(ctx, *check, merge.repository, merge.commit)
			if err := checkkit.CloseDeliveryCoverageError(*check, merge.repository, merge.commit, reader.HoldAnswers); err != nil {
				check.PassStands.Answer, check.PassStands.Reason = model.PassStandsUnknown, model.PassStandsReasonReadFailed
				break
			}
			stands := checkkit.ClosePassAtDelivery(*check, merge.repository, merge.branch, merge.commit, reader.HoldAnswers)
			if stands.Answer != model.PassStandsYes && stands.Reason != checkkit.NoResultFromDeploy {
				check.PassStands = stands
				break
			}
		}
	}
	read.Comparisons = closeCheckComparisonsOf(reader, results.Checks)
	read.Refusal = closeChecksRefusal(key, results)
	if read.Refusal != nil && read.Inputs.ApprovedVersion != 0 {
		read.OnlyMissingProductionResults = !slices.ContainsFunc(results.Checks, func(check displaymodel.CheckBlock) bool {
			return check.PassStands.Answer != model.PassStandsYes && !checkkit.MissingProductionResult(check)
		})
	}
	return read, nil
}

func appendContainingCloseMerges(merges []closeCheckMerge, reader *checkkit.ComparisonReader, issue string) []closeCheckMerge {
	if reader == nil {
		return merges
	}
	start := len(merges)
	for key, pulls := range reader.ChildDeliveries {
		if key.Issue != issue {
			continue
		}
		for _, proved := range pulls {
			pull := proved.Pull
			merge := closeCheckMerge{repository: pull.Repo, branch: pull.BaseRef, commit: pull.MergeCommitSHA, pull: pull.Number}
			if !slices.ContainsFunc(merges, func(other closeCheckMerge) bool { return merge.key() == other.key() }) {
				merges = append(merges, merge)
			}
		}
	}
	slices.SortFunc(merges[start:], func(a, b closeCheckMerge) int {
		return cmp.Or(cmp.Compare(a.repository, b.repository), cmp.Compare(a.pull, b.pull), cmp.Compare(a.commit, b.commit))
	})
	return merges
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
		if !slices.EqualFunc(before, now, workflowstore.ContainingMerge.Equal) {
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

func closeChecksRefusal(key string, results checkkit.IssueCheckResults) error {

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
	return core.Errorf(code,
		"%s cannot be done%s: it has a merged pull request, and %d of the %d checks of its Verification document %s: %s. %sdispatch results --issue %s shows each one; close the issue once every check passes, or remove from its Verification document each check that no longer applies.",
		key, pending, unpassed, len(results.Checks), diagnosis, listed, retry, key)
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
