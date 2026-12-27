package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const closeBasisPreviewText = " A status change to done may carry external_links, repo or parent only with dry_run: true. " +
	"Dispatch checks the proposed comparison basis without storing any discovery or changing the issue. " +
	"A new unjudged merged basis returns 409 ISSUE_CLOSE_BASIS_CHANGED."

const issueCloseChecksText = " A close of an issue with a merged pull request is refused with " +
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

var errStaleCloseChecks = errors.New("close check inputs changed")

func closeCheckInputsChanged(key string) error {
	return errorf(apicode.IssueChecksChanged, "%s cannot be done yet: the inputs to its Verification checks changed while Dispatch read them. Retry the close.", key)
}

type closeCheckHead struct {
	repo, pullRepo, sha, branch, linkedRepo string
	base, merge                             string
	number, rank, attribution               int
	open, mergedTimeKnown, proven           bool
	mergedAt                                int64
}

type closeCheckBasis struct {
	merged bool
	repo   string
	heads  []closeCheckHead
}

func (a closeCheckBasis) equal(b closeCheckBasis) bool {
	return a.merged == b.merged && a.repo == b.repo && slices.Equal(a.heads, b.heads)
}

type closeCheckInputs struct {
	basis                closeCheckBasis
	artifact, version    string
	update               string
	results, retractions []string
}

func (a closeCheckInputs) equal(b closeCheckInputs) bool {
	return a.basis.equal(b.basis) && a.artifact == b.artifact && a.version == b.version && a.update == b.update &&
		slices.Equal(a.results, b.results) && slices.Equal(a.retractions, b.retractions)
}

type closeBasisEdit struct {
	repo, parent           *string
	namesRepo, namesParent bool
	links                  *[]string
}

func (input statusChangeInput) proposedCloseBasis(status string) (*closeBasisEdit, error) {
	if input.ExternalLinks == nil && input.Repo == nil && input.Parent == nil {
		return nil, nil
	}
	if !input.DryRun {
		return nil, errorf(apicode.StatusChangeInput, "external_links, repo and parent require dry_run on a status change")
	}
	if status != "done" {
		return nil, errorf(apicode.StatusChangeInput, "external_links, repo and parent preview the basis of a close; set status to done")
	}
	repo, namesRepo, err := parseIssueRepo(input.Repo, "repo", apicode.InvalidIssue)
	if err != nil {
		return nil, err
	}
	parent, namesParent, err := parseIssueParent(input.Parent)
	if err != nil {
		return nil, err
	}
	return newCloseBasisEdit(input.ExternalLinks, repo, namesRepo, parent, namesParent)
}

func newCloseBasisEdit(links *[]model.ExternalLink, repo *string, namesRepo bool, parent *string, namesParent bool) (*closeBasisEdit, error) {
	if links == nil && !namesRepo && !namesParent {
		return nil, nil
	}
	edit := &closeBasisEdit{repo: repo, parent: parent, namesRepo: namesRepo, namesParent: namesParent}
	if links != nil {
		urls := make([]string, len(*links))
		for i, link := range *links {
			if err := validateExternalURL(link.URL); err != nil {
				return nil, err
			}
			urls[i] = link.URL
		}
		edit.links = &urls
	}
	return edit, nil
}

func closeBasisChanged(key string) error {
	return errorf(apicode.IssueCloseBasisChanged,
		"%s cannot be closed in the same write that changes the pull requests its checks are compared with; save the links, repository or parent first, then retry the close", key)
}

func (s *server) proposedCloseBasis(ctx context.Context, q queryer, key string, before closeCheckInputs, edit *closeBasisEdit) (moves, recheck bool, err error) {
	if edit == nil {
		return false, false, nil
	}
	if before.artifact == "" {
		if before.basis.merged {
			return false, false, nil
		}
		if _, held, err := s.verificationDocument(ctx, q, key, ""); err != nil || !held {
			return false, false, err
		}
	}
	repo, err := refs.IssueRepositoryAfter(ctx, q, key, edit.namesRepo, edit.repo, edit.namesParent, edit.parent)
	if err != nil {
		return false, false, err
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, q, key, delivery.HeadAnswers{}, &delivery.ProposedHeadBasis{Repo: repo, Links: edit.links}, nil)
	if err != nil {
		return false, false, err
	}
	return hasMergedCloseHead(heads) && !before.basis.equal(closeCheckBasisOf(repo, heads)), true, nil
}

func hasMergedCloseHead(heads []delivery.AttributedHead) bool {
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return !head.Open })
}

func (s *server) readCloseCheckBasis(ctx context.Context, q queryer, key string) (closeCheckBasis, error) {
	var basis closeCheckBasis
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, q, key, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return basis, err
	}
	if !hasMergedCloseHead(heads) {
		return basis, nil
	}
	repo, err := refs.IssueRepository(ctx, q, key)
	if err != nil {
		return basis, err
	}
	return closeCheckBasisOf(repo, heads), nil
}

func closeCheckBasisOf(repo *string, heads []delivery.AttributedHead) closeCheckBasis {
	basis := closeCheckBasis{merged: true}
	if repo != nil {
		basis.repo = *repo
	}
	basis.heads = make([]closeCheckHead, len(heads))
	for i, head := range heads {
		identity := closeCheckHead{
			repo: head.Repo, pullRepo: head.PullRepo, sha: head.HeadSHA, branch: head.ApplicabilityBranch(), linkedRepo: head.LinkedRepo,
			base: head.BaseRef, merge: head.MergeCommitSHA,
			number: head.Number, rank: head.MergeRank, attribution: head.AttributionRule, open: head.Open,
			proven: head.Proven,
		}
		if head.MergedAt != nil {
			identity.mergedTimeKnown, identity.mergedAt = true, head.MergedAt.UnixMicro()
		}
		basis.heads[i] = identity
	}
	slices.SortFunc(basis.heads, func(a, b closeCheckHead) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number), cmp.Compare(a.pullRepo, b.pullRepo))
	})
	return basis
}

func (s *server) readCloseCheckInputs(ctx context.Context, q queryer, key string) (closeCheckInputs, error) {
	basis, err := s.readCloseCheckBasis(ctx, q, key)
	inputs := closeCheckInputs{basis: basis}
	if err != nil || !basis.merged {
		return inputs, err
	}
	artifact, held, err := s.verificationDocument(ctx, q, key, "")
	if err != nil || !held {
		return inputs, err
	}
	inputs.artifact = artifact.ID
	err = q.QueryRow(ctx, `
		select coalesce((select id::text from artifact_versions where artifact_id = $1 order by number desc limit 1), ''),
		       coalesce((select version::text || ':' || xmin::text from doc_updates
		                 where artifact_id = $1 order by version desc limit 1), ''),
		       coalesce(array_agg(result.id::text order by result.id), '{}'),
		       coalesce(array_agg(retraction.result_id::text order by result.id)
		         filter (where retraction.result_id is not null), '{}')
		  from check_results result
		  left join check_result_retractions retraction on retraction.result_id = result.id
		 where result.check_artifact_id = $1
	`, artifact.ID).Scan(&inputs.version, &inputs.update, &inputs.results, &inputs.retractions)
	return inputs, err
}

type closeCheckRead struct {
	inputs           closeCheckInputs
	edit             *closeBasisEdit
	basisRefused     bool
	deploys          map[string]currentDeploysAnswer
	commits          map[[3]string]comparedBranchCommit
	defaults         map[string]defaultBranchAnswer
	headProofs       map[headProof]struct{}
	storedPredicates map[storedHeadScope][]delivery.StoredHead
	refusal          error
}

func (s *server) readCloseChecks(ctx context.Context, key string, edit *closeBasisEdit) (*closeCheckRead, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := issueStatus(ctx, key, pooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, err := s.readCloseCheckInputs(ctx, pool, key)
	if err != nil {
		return nil, err
	}
	read := &closeCheckRead{inputs: inputs, edit: edit}
	moves, _, err := s.proposedCloseBasis(ctx, pool, key, inputs, edit)
	if err != nil {
		return nil, err
	}
	if moves {
		read.basisRefused = true
		read.refusal = closeBasisChanged(key)
		return read, nil
	}
	if inputs.artifact == "" {
		return read, nil
	}
	ctx = store.WithoutBeforeCommit(ctx)
	results, reader, err := s.discoverIssueChecksView(ctx, key, noCommitNamed, nil, nil, resultsView{confirmClose: true})
	if reader != nil && len(reader.wholeReads) > 0 {
		flushErr := func() error {
			tx, beginErr := pool.Begin(ctx)
			if beginErr != nil {
				return beginErr
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if execErr := delivery.RequestCIWholeReads(ctx, tx, reader.wholeReads); execErr != nil {
				return execErr
			}
			return tx.Commit(ctx)
		}()
		if flushErr != nil {
			read.refusal = flushErr
			return read, nil
		}
	}
	if err != nil {
		read.refusal = err
		return read, nil
	}
	if reader != nil {
		read.deploys = reader.deploys
		read.commits = reader.commits
		read.headProofs = reader.headProofs
		read.storedPredicates = reader.storedPredicates
		read.defaults = reader.defaults
	}
	read.refusal = closeChecksRefusal(key, results)
	return read, nil
}

func (s *server) confirmCloseCheckRead(ctx context.Context, q queryer, key string, read *closeCheckRead) (recheck bool, err error) {
	if read == nil {
		return false, errStaleCloseChecks
	}
	inputs, err := s.readCloseCheckInputs(ctx, q, key)
	if err != nil {
		return false, err
	}
	moves, recheck, err := s.proposedCloseBasis(ctx, q, key, inputs, read.edit)
	if err != nil {
		return false, err
	}
	if moves {
		return false, closeBasisChanged(key)
	}
	if read.basisRefused || !read.inputs.equal(inputs) {
		return false, errStaleCloseChecks
	}
	proofs := make(map[headProofScope]map[headProof]struct{})
	for used := range read.headProofs {
		current, held := proofs[used.scope]
		if !held {
			current, err = s.currentHeadProofs(ctx, q, used.scope, delivery.HeadAnswers{})
			if err != nil {
				return false, err
			}
			proofs[used.scope] = current
		}
		if _, holds := current[used]; !holds {
			return false, errStaleCloseChecks
		}
	}
	for scope, before := range read.storedPredicates {
		current, err := delivery.HeadStoredAt(ctx, q, scope.repo, scope.commit, scope.issue, delivery.HeadAnswers{})
		if err != nil {
			return false, err
		}
		if !slices.EqualFunc(before, current, func(a, b delivery.StoredHead) bool {
			return a.Repo == b.Repo && a.Number == b.Number && a.Unattributed == b.Unattributed &&
				a.Incomplete.By == b.Incomplete.By && a.Incomplete.Cause == b.Incomplete.Cause && a.Incomplete.At.Equal(b.Incomplete.At)
		}) {
			return false, errStaleCloseChecks
		}
	}
	for repo, before := range read.deploys {
		if before.err != nil {
			continue
		}
		current, err := delivery.CurrentDeploys(ctx, q, repo)
		if err != nil {
			return false, err
		}
		if !slices.EqualFunc(before.deploys, current, func(a, b displaymodel.Deploy) bool { return a.ID == b.ID }) {
			return false, errStaleCloseChecks
		}
	}
	for repo, before := range read.defaults {
		stored, held, err := delivery.StoredDefaultBranch(ctx, q, repo)
		if err != nil {
			return false, err
		}
		branch, access := "", delivery.RepositoryReadFailed
		switch {
		case held && stored.Branch != "":
			branch, access = stored.Branch, delivery.RepositoryReadable
		case held && stored.RefusedCause != "":
			access = delivery.RepositoryUnseen
		}
		if before.branch != branch || before.read != access {
			return false, errStaleCloseChecks
		}
	}
	for key, before := range read.commits {
		current, err := before.stored.StillCurrent(ctx, q, key[0], key[2])
		if err != nil {
			return false, err
		}
		if !current {
			return false, errStaleCloseChecks
		}
	}
	return recheck, read.refusal
}

func (s *server) currentHeadProofs(ctx context.Context, q queryer, scope headProofScope, answers delivery.HeadAnswers) (map[headProof]struct{}, error) {
	proofs := map[headProof]struct{}{}
	if scope.origin == headProofAttributed {
		heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, q, scope.issue, answers, nil, nil)
		if err != nil {
			return nil, err
		}
		for _, head := range heads {
			if head.Proven {
				proofs[headProofKey(scope, head.RowRepo(), head.HeadSHA, head.Number)] = struct{}{}
			}
		}
		return proofs, nil
	}
	var pulls []delivery.MergedPullRequest
	var err error
	if scope.origin == headProofLinkedMerge {
		pulls, err = s.deps.Attributor.MergeIn(ctx, q, scope.issue, scope.repo, answers)
	} else {
		pulls, err = s.deps.Attributor.MergeOfIssue(ctx, q, scope.issue, answers)
	}
	if err != nil {
		return nil, err
	}
	for _, pull := range pulls {
		if pull.Proven {
			proofs[headProofKey(scope, pull.Repo, pull.HeadSHA, pull.Number)] = struct{}{}
		}
	}
	return proofs, nil
}

func closeChecksRefusal(key string, results issueCheckResults) error {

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
	return errorf(code,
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

func (run *statusChangeRun) readClosingChecks(ctx context.Context, steps []statusChangeStep) error {
	if run.change.dryRun {
		ctx = context.WithValue(ctx, readOnlyCheckDiscoveryKey{}, true)
	}
	for _, step := range steps {
		if !step.changesStatus() || *step.statusAfter != "done" {
			continue
		}
		var edit *closeBasisEdit
		if step.key == run.key {
			edit = run.change.closeEdit
		}
		read, err := run.server.readCloseChecks(ctx, step.key, edit)
		if err != nil {
			return err
		}
		if read == nil {
			continue
		}
		if read.refusal != nil {
			return read.refusal
		}
		if run.closeReads == nil {
			run.closeReads = make(map[string]*closeCheckRead)
		}
		run.closeReads[step.key] = read
	}
	return nil
}

func (run *statusChangeRun) settleClosingChecks(ctx context.Context, steps []statusChangeStep) error {
	s := run.server
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	for _, step := range steps {
		if run.closeReads[step.key] != nil {
			s.settleIssueBeforeClose(run.outliving, step.key)
		}
	}
	for _, step := range steps {
		read := run.closeReads[step.key]
		if read == nil {
			continue
		}
		_, err := s.confirmCloseCheckRead(ctx, pool, step.key, read)
		if errors.Is(err, errStaleCloseChecks) {
			read, err = s.readCloseChecks(ctx, step.key, read.edit)
			if err == nil && read != nil {
				err = read.refusal
			}
			run.closeReads[step.key] = read
		}
		if err != nil {
			return err
		}
	}
	return nil
}
