package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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
	"409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks or the approved version they are read from; " +
	"save the links, repository, or parent first, then retry."

var errStaleCloseChecks = errors.New("close check inputs changed")

func closeCheckInputsChanged(key string) error {
	return errorf(apicode.IssueChecksChanged, "%s cannot be done yet: the inputs to its Verification checks changed while Dispatch read them. Retry the close.", key)
}

type closeCheckHead struct {
	repo, pullRepo, sha, branch, linkedRepo string
	base, merge                             string
	number, rank, attribution               int
	open, mergedTimeKnown                   bool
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
	approved             int
	blocks               []string
	results, retractions []string
	attesters            []string
}

func (a closeCheckInputs) equal(b closeCheckInputs) bool {
	return a.basis.equal(b.basis) && a.artifact == b.artifact && a.version == b.version && a.update == b.update &&
		a.approved == b.approved && slices.Equal(a.blocks, b.blocks) &&
		slices.Equal(a.results, b.results) && slices.Equal(a.retractions, b.retractions) && slices.Equal(a.attesters, b.attesters)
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
		"%s cannot be closed in the same write that changes the pull requests its checks are compared with or the approved version they are read from; save the links, repository or parent first, then retry the close", key)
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
		}
		identity.mergedTimeKnown, identity.mergedAt = mergedMicros(head.MergedAt)
		basis.heads[i] = identity
	}
	slices.SortFunc(basis.heads, func(a, b closeCheckHead) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number), cmp.Compare(a.pullRepo, b.pullRepo))
	})
	return basis
}

func mergedMicros(at *time.Time) (known bool, micros int64) {
	if at == nil {
		return false, 0
	}
	return true, at.UnixMicro()
}

func closeCheckLandings(pulls []delivery.MergedPullRequest) []closeCheckHead {
	landings := make([]closeCheckHead, len(pulls))
	for i, pull := range pulls {
		landings[i] = closeCheckHead{sha: pull.HeadSHA, base: pull.BaseRef, merge: pull.MergeCommitSHA, number: pull.Number}
		landings[i].mergedTimeKnown, landings[i].mergedAt = mergedMicros(pull.MergedAt)
	}
	slices.SortFunc(landings, func(a, b closeCheckHead) int { return cmp.Compare(a.number, b.number) })
	return landings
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
	if inputs.approved, err = approvedVerificationVersion(ctx, q, artifact.ID); err != nil {
		return inputs, err
	}
	if err := q.QueryRow(ctx, `
		select coalesce((select id::text from artifact_versions where artifact_id = $1 order by number desc limit 1), ''),
		       coalesce((select version::text || ':' || xmin::text from doc_updates
		                 where artifact_id = $1 order by version desc limit 1), ''),
		       array(select block_id || ':' || changed_version || ':' || text_sha256 from document_blocks
		             where artifact_id = $1 and type = 'check' order by block_id),
		       coalesce(array_agg(result.id::text || ':' || result.xmin::text order by result.id), '{}'),
		       coalesce(array_agg(retraction.result_id::text order by result.id)
		         filter (where retraction.result_id is not null), '{}')
		  from check_results result
		  left join check_result_retractions retraction on retraction.result_id = result.id
		 where result.check_artifact_id = $1
	`, artifact.ID).Scan(&inputs.version, &inputs.update, &inputs.blocks, &inputs.results, &inputs.retractions); err != nil {
		return inputs, fmt.Errorf("read what the checks of %s rest on: %w", key, err)
	}
	inputs.attesters, err = closeCheckAttesters(ctx, q, artifact.ID)
	return inputs, err
}

func closeCheckAttesters(ctx context.Context, q queryer, artifactID string) ([]string, error) {
	rows, err := q.Query(ctx, `select `+checkResultColumns+` from check_results
		where check_artifact_id = $1::uuid and ci_absent order by id`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the results of absent CI jobs of document %s: %w", artifactID, err)
	}
	results, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (displaymodel.CheckResult, error) { return scanCheckResult(row) })
	if err != nil {
		return nil, fmt.Errorf("read the results of absent CI jobs of document %s: %w", artifactID, err)
	}
	if err := annotateCIAttesters(ctx, q, map[string][]displaymodel.CheckResult{artifactID: results}); err != nil {
		return nil, err
	}
	attesters := make([]string, len(results))
	for i, result := range results {
		attesters[i] = result.ID + ":" + result.NotCounted
	}
	return attesters, nil
}

type closeCIRead struct {
	heads           []delivery.NewestHead
	openCurrent     []bool
	names, outcomes []string
}

func (s *server) closeCIOutcomes(ctx context.Context, q queryer, read closeCIRead) ([]string, error) {
	repos := make([]string, len(read.heads))
	for i, head := range read.heads {
		repos[i] = refs.RepoKey(head.Repo)
	}
	ciMaps, err := cichecks.ReadHeads(ctx, q, repos)
	if err != nil {
		return nil, err
	}
	if s.deps.StagedCI {
		serving, err := cievents.Serving(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("read the CI serving mode: %w", err)
		}
		if !serving {
			return storedCIRunsOf(ctx, q, read, repos, ciMaps)
		}
	}
	outcomes := []string{"Dispatch's own CI record serves"}
	for i, head := range read.heads {
		recorded, err := cievents.Read(ctx, q, head.Repo, head.HeadSHA)
		if err != nil {
			return nil, err
		}
		answers, _ := ciSelect(recorded, s.deps.DispatchChecks, ciMaps[repos[i]], read.names, read.openCurrent[i], head)
		for _, name := range read.names {
			answer := answers[name]
			absent := (answer.AbsenceEligible || cichecks.IsWholeSuiteJob(name)) && eventAbsenceVerified(recorded)
			outcomes = append(outcomes, fmt.Sprintf("%s %q %q %q %t", head.HeadSHA, name, answer.Case, answer.Conclusion, absent))
		}
	}
	return outcomes, nil
}

func storedCIRunsOf(ctx context.Context, q queryer, read closeCIRead, repos []string, ciMaps map[string]cichecks.Map) ([]string, error) {
	commits, numbers := make([]string, len(read.heads)), make([]int, len(read.heads))
	var names []string
	for i, head := range read.heads {
		commits[i], numbers[i] = head.HeadSHA, head.Number
		for name := range ciMaps[repos[i]].RunNames(read.names) {
			names = append(names, name, contracts.CheckNameKey(name))
		}
	}
	rows, err := q.Query(ctx, `
		with head as (select * from unnest($1::text[], $2::text[], $3::integer[]) as head (repo, sha, number))
		select concat_ws(' ', 'map', repo, map_id) as fact from ci_check_map_heads where repo = any($1)
		union
		select concat_ws(' ', 'run', newest.head_sha, newest.app_id, newest.status, newest.conclusion, newest.name)
		  from (select distinct on (run.head_sha, run.name, run.app_id) run.*
		          from head
		          join ci_check_runs run on lower(run.repo) = head.repo and run.head_sha = head.sha
		         where run.name = any($4)
		         order by run.head_sha, run.name, run.app_id, run.check_run_id desc) newest
		union
		select concat_ws(' ', 'settled', settled.head_sha, run->>'conclusion', run->>'name')
		  from head
		 cross join merge_window_repositories watched
		  join pull_request_window_checks settled
		    on settled.repo = watched.repo and settled.number = head.number and settled.head_sha = head.sha
		 cross join lateral jsonb_path_query(settled.settlement, '$.check_runs[*]') run
		 where run->>'name' = any($4)
		 order by fact`, repos, commits, numbers, names)
	if err != nil {
		return nil, fmt.Errorf("read the stored runs of %d CI jobs at %d heads: %w", len(read.names), len(read.heads), err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the stored runs of %d CI jobs at %d heads: %w", len(read.names), len(read.heads), err)
	}
	return runs, nil
}

type closeCheckRead struct {
	inputs       closeCheckInputs
	edit         *closeBasisEdit
	basisRefused bool
	deploys      map[string]currentDeploysAnswer
	commits      map[[3]string]comparedBranchCommit
	defaults     map[string]defaultBranchAnswer
	landings     map[[2]string]mergeSet
	answers      delivery.HeadAnswers
	ci           closeCIRead
	refusal      error
}

func (s *server) readCloseChecks(ctx context.Context, key string, edit *closeBasisEdit, readOnly bool) (*closeCheckRead, error) {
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
	results, reader, err := s.discoverIssueChecksView(ctx, key, noCommitNamed, readOnly, nil, nil, resultsView{forClose: true})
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
		read.landings, read.answers = reader.landingSets, reader.answers
		read.ci = reader.closeCI
		if !reader.readOnly {
			read.defaults = reader.defaults
		}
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
		branch, access := s.branches.CachedDefaultBranch(repo)
		if before.branch != branch || before.read != access {
			return false, errStaleCloseChecks
		}
	}
	for landed, before := range read.landings {
		if !before.read {
			continue
		}
		current, err := delivery.LandingOf(ctx, q, landed[0], landed[1], read.answers)
		if err != nil {
			return false, err
		}
		if !slices.Equal(closeCheckLandings(before.pulls), closeCheckLandings(current)) {
			return false, errStaleCloseChecks
		}
	}
	if len(read.ci.heads) != 0 {
		current, err := s.closeCIOutcomes(ctx, q, read.ci)
		if err != nil {
			return false, err
		}
		if !slices.Equal(read.ci.outcomes, current) {
			return false, errStaleCloseChecks
		}
	}
	if len(read.commits) != 0 {
		now := s.resultsNow()
		for key, before := range read.commits {
			current, err := before.stored.StillCurrent(ctx, q, key[0], key[2], now)
			if err != nil {
				return false, err
			}
			if !current {
				return false, errStaleCloseChecks
			}
		}
	}
	return recheck, read.refusal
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
	for _, step := range steps {
		if !step.changesStatus() || *step.statusAfter != "done" {
			continue
		}
		var edit *closeBasisEdit
		if step.key == run.key {
			edit = run.change.closeEdit
		}
		read, err := run.server.readCloseChecks(ctx, step.key, edit, run.change.dryRun)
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
			read, err = s.readCloseChecks(ctx, step.key, read.edit, false)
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
