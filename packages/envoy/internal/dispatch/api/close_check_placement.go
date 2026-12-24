package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type closeCheckPlacement struct {
	artifactID, reviewID string
	version              int
	repo                 string
	heads                []closeHeadSubject
	members              []engineevent.EngineDeliveryPullRequest
	merges               []closeMerge
	unread               map[string]bool
	documentCheck        string
	defaults             map[string]defaultBranchAnswer
}

type closeHeadSubject struct {
	repo, pullRepo, linkedRepo, sha, ref string
	number, rank                         int
	inRepo, open, mergeTimeKnown         bool
}

func closeHeadSubjects(heads []delivery.AttributedHead) []closeHeadSubject {
	out := make([]closeHeadSubject, len(heads))
	for i, h := range heads {
		out[i] = closeHeadSubject{h.Repo, h.PullRepo, h.LinkedRepo, h.HeadSHA, h.HeadRef,
			h.Number, h.MergeRank, h.InRepo, h.Open, h.MergedAt != nil}
	}
	return out
}

func (s *server) preloadEngineCloseChecks(ctx context.Context, key string) (*closeCheckPlacement, error) {
	q := s.deps.Store.Pool
	p := &closeCheckPlacement{}
	artifact, held, err := s.verificationDocument(ctx, q, key, "")
	if err != nil || !held {
		return p, err
	}
	p.artifactID = artifact.ID
	review, err := docs.NewestReview(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	if review != nil {
		p.reviewID = review.ID
	}
	if err := q.QueryRow(ctx, `select coalesce(max(number),0) from artifact_versions where artifact_id=$1`, artifact.ID).Scan(&p.version); err != nil {
		return nil, err
	}
	checks, err := readCloseChecks(ctx, q, artifact, p.version)
	if err != nil || len(checks) == 0 {
		return p, err
	}
	set, _, _, err := readCloseDeliverySet(ctx, q, key)
	if err != nil {
		return nil, err
	}
	p.members, p.documentCheck = set.PullRequests, set.documentCheck
	if set.Delivers == "no_repository_change" && len(checks) == 1 && checks[0].BlockID == set.documentCheck {
		return p, nil
	}
	if s.deps.GitHub != nil {
		if err := s.takeResultsRead(ctx); err != nil {
			return nil, err
		}
		defer func() { <-s.resultsReads }()
	}
	repo, err := refs.IssueRepository(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if repo != nil {
		p.repo = *repo
	}
	reader := newComparisonReader(ctx, s, noCommitNamed)
	reader.repos[key] = repositoryAnswer{repo: repo, answered: true}
	reader.learn(ctx, checks)
	for _, check := range checks {
		reader.comparedWith(ctx, check)
	}
	p.unread = reader.failedDiscoveries[key]
	heads, err := reader.attributedHeads(ctx, key)
	if err != nil {
		return nil, err
	}
	p.heads = closeHeadSubjects(heads)
	p.merges, err = readCloseMerges(ctx, q, key, p.members)
	if err != nil {
		return nil, err
	}
	reads := closeCheckReads{q: q, now: s.resultsNow(), reader: reader}
	for _, check := range checks {
		if check.When == docs.CheckWhenBeforeMerge {
			continue
		}
		if _, err := s.closeBranchCheckStands(ctx, &reads, check, p.repo, p.merges); err != nil {
			return nil, err
		}
	}
	p.defaults = reader.defaults
	return p, ctx.Err()
}

func readCloseChecks(ctx context.Context, q queryer, artifact model.Artifact, version int) ([]displaymodel.CheckBlock, error) {
	if version == 0 {
		return nil, nil
	}
	stored, err := versions.Text(ctx, q, artifact.ID, version)
	if err != nil {
		return nil, err
	}
	if stored.File {
		return nil, nil
	}
	markdown, blocks, err := docs.VersionBlocks(stored)
	if err != nil {
		return nil, err
	}
	checks, err := checkBlocksOfRendering(artifact.ID, markdown, nil, nil)
	if err != nil {
		return nil, err
	}
	if len(checks) == 0 {
		return nil, nil
	}
	addressChecks(checks, artifact)
	digests := make(map[string]string, len(checks))
	for _, block := range blocks {
		if block.Type == "check" {
			digests[block.ID] = refs.BlockTextSum(markdown[block.From:block.To])
		}
	}
	rows, err := q.Query(ctx, `select block_id, changed_version, text_sha256
		from document_blocks where artifact_id=$1 and type='check'`, artifact.ID)
	if err != nil {
		return nil, err
	}
	indexed := make(map[string]indexedCheck, len(checks))
	for rows.Next() {
		var id string
		var block indexedCheck
		if err := rows.Scan(&id, &block.Version, &block.SHA256); err != nil {
			rows.Close()
			return nil, err
		}
		indexed[id] = block
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	results, err := loadCheckResults(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	retractions, err := loadCheckResultRetractions(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	var words checkWordsMemo
	for i := range checks {
		check := &checks[i]
		block, found := indexed[check.BlockID]
		if !found || block.Version > version || block.SHA256 != digests[check.BlockID] {
			continue
		}
		check.Version, check.SHA256 = block.Version, block.SHA256
		check.Results = results[check.BlockID]
		for j := range check.Results {
			if r, found := retractions[check.Results[j].ID]; found {
				check.Results[j].Retracted = &r
			}
		}
		if err := words.annotate(ctx, q, check); err != nil {
			return nil, err
		}
	}
	return checks, nil
}

func (s *server) checkEngineCloseBasis(ctx context.Context, tx pgx.Tx, artifact model.Artifact, key string, version int, reviewID string,
	set closeDeliverySet, merges []closeMerge, p *closeCheckPlacement, basis *engineCloseBasis) error {
	checks, err := readCloseChecks(ctx, tx, artifact, version)
	if err != nil {
		return err
	}
	if set.Delivers == "no_repository_change" {
		check := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == set.documentCheck })
		ref := set.documentCheck
		if ref == "" {
			ref = key
		}
		moved := p != nil && (p.artifactID != artifact.ID || p.reviewID != reviewID || p.version != version || p.documentCheck != set.documentCheck)
		if moved || check == -1 || !documentDeliveryStands(checks[check]) {
			basis.miss("delivery", ref)
		}
		if check != -1 {
			checks = slices.Delete(checks, check, check+1)
		}
	}
	if len(checks) == 0 {
		return nil
	}
	repo := ""
	if resolved, err := refs.IssueRepository(ctx, tx, key); err != nil {
		return err
	} else if resolved != nil {
		repo = *resolved
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, tx, key, delivery.HeadAnswers{})
	if err != nil {
		return err
	}
	moved := p != nil && (p.artifactID != artifact.ID || p.reviewID != reviewID || p.version != version || p.repo != repo ||
		!slices.Equal(p.heads, closeHeadSubjects(heads)) || !slices.Equal(p.members, set.PullRequests) || !slices.Equal(p.merges, merges))
	doc := checkapply.DocOf(checkapplyChecks(checks))
	reads := closeCheckReads{q: tx, now: s.resultsNow()}
	if p != nil {
		reads.defaults = p.defaults
	}
	for _, check := range checks {
		condition := "check"
		if check.When == checkWhenAfterMerge {
			condition = "after_merge"
		}
		if moved || check.Version == 0 || (p != nil && closeDiscoveryFailed(p, ciRepoScope(check))) {
			basis.miss(condition, check.Ref)
			continue
		}
		var stands bool
		if check.When == docs.CheckWhenBeforeMerge {
			stands, err = closeHeadCheckStands(ctx, tx, check, doc, repo, heads)
		} else {
			stands, err = s.closeBranchCheckStands(ctx, &reads, check, repo, merges)
		}
		if err != nil {
			return err
		}
		if !stands {
			basis.miss(condition, check.Ref)
		}
	}
	return nil
}

func documentDeliveryStands(check displaymodel.CheckBlock) bool {
	for _, result := range check.Results {
		if result.Retracted == nil && result.CheckVersion == check.Version && result.CheckSHA256 == check.SHA256 &&
			result.CheckWordsMoved != nil && !*result.CheckWordsMoved {
			return result.Verdict == "pass"
		}
	}
	return false
}

func closeDiscoveryFailed(p *closeCheckPlacement, scope string) bool {
	if scope == "" {
		return len(p.unread) != 0
	}
	return p.unread[scope]
}

func closeHeadCheckStands(ctx context.Context, tx pgx.Tx, check displaymodel.CheckBlock, doc checkapply.Doc, repo string, heads []delivery.AttributedHead) (bool, error) {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid {
		return false, nil
	}
	applicable := make([]delivery.AttributedHead, 0, len(heads))
	for _, head := range heads {
		if (scope == "" || strings.EqualFold(scope, head.Repo)) && slices.Contains(checkapply.ChecksForPR(doc, head.Repo, head.ApplicabilityBranch()), check.BlockID) {
			applicable = append(applicable, head)
		}
	}
	open := slices.ContainsFunc(applicable, func(h delivery.AttributedHead) bool { return h.Open })
	ordered := open || len(applicable) < 2 || !slices.ContainsFunc(applicable, func(h delivery.AttributedHead) bool { return h.MergedAt == nil })
	bases, subjects := pullRequestBases(applicable, &repo, open, ordered)
	if len(subjects) == 0 {
		return false, nil
	}
	if validCICheck(check, len(check.Results) != 0) {
		for _, subject := range subjects {
			var stands bool
			err := tx.QueryRow(ctx, `select exists (select 1 from check_states
				where issue_key=$1 and repo=lower($2) and head_sha=$3 and check_block_id=$4
				and check_artifact_id=$5 and check_version=$6 and state='yes' and event_seq<>0)
				and not exists (select 1 from check_states_owed where issue_key=$1 and (due_at<=clock_timestamp() or failures>0))`,
				check.IssueKey, subject.repo, subject.basis.Commit, check.BlockID, check.ArtifactID, check.Version).Scan(&stands)
			if err != nil || !stands {
				return false, err
			}
		}
		return true, nil
	}
	for i := range check.Results {
		result := &check.Results[i]
		result.CommitStands = &model.ResultCommitStands{Answer: model.CommitOtherCommit}
		for j, head := range applicable {
			if result.CommitSHA == head.HeadSHA && (repo == "" && result.CommitRepo == nil || strings.EqualFold(closeResultRepo(*result, repo), head.Repo)) {
				result.CommitStands = &model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &bases[j]}
				break
			}
		}
	}
	return passStandsOf(check, comparison{bases: bases, subjects: subjects}).Answer == model.PassStandsYes, nil
}

func closeResultRepo(result displaymodel.CheckResult, fallback string) string {
	if result.CommitRepo != nil {
		return *result.CommitRepo
	}
	return fallback
}

type closeCheckReads struct {
	q        queryer
	now      time.Time
	reader   *comparisonReader
	defaults map[string]defaultBranchAnswer
}

func (r *closeCheckReads) branch(ctx context.Context, repo, branch, sha string) (delivery.BranchAnswer, error) {
	if r.reader != nil {
		return r.reader.onBranch(ctx, repo, branch, sha), nil
	}
	var on bool
	var at time.Time
	err := r.q.QueryRow(ctx, `select on_branch, checked_at from branch_commits
		where repo=lower($1) and branch=$2 and sha=$3`, repo, branch, sha).Scan(&on, &at)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return delivery.BranchUnknown, nil
	case err != nil:
		return delivery.BranchUnknown, err
	case on:
		return delivery.BranchCarries, nil
	case r.now.Sub(at) < delivery.BranchCommitStaleAfter:
		return delivery.BranchDoesNotCarry, nil
	default:
		return delivery.BranchUnknown, nil
	}
}

func (r *closeCheckReads) holds(ctx context.Context, repo, sha, merge string) (delivery.HoldAnswer, error) {
	if sha == merge {
		return delivery.Holds, nil
	}
	if r.reader != nil {
		return r.reader.holds(ctx, repo, sha, merge), nil
	}
	var holds bool
	err := r.q.QueryRow(ctx, `select holds from commit_holds where repo=lower($1) and commit_sha=$2 and merge_sha=$3`, repo, sha, merge).Scan(&holds)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return delivery.HoldUnknown, nil
	case err != nil:
		return delivery.HoldUnknown, err
	case holds:
		return delivery.Holds, nil
	default:
		return delivery.DoesNotHold, nil
	}
}

func (r *closeCheckReads) defaultBranch(ctx context.Context, repo string) (string, error) {
	if r.reader != nil {
		if branch, _ := r.reader.defaultBranchIn(ctx, repo); branch != "" {
			return branch, nil
		}
	}
	var branch string
	err := r.q.QueryRow(ctx, `select coalesce(
		(select default_branch from merge_window_repositories where lower(repo)=lower($1) order by repo limit 1),
		(select min(base_ref) from repository_protected_bases where repo=lower($1) and source='github_default' having count(*)=1), '')`, repo).Scan(&branch)
	if seen := r.defaults[repo].branch; seen != "" && seen != branch {
		return "", err
	}
	return branch, err
}

func (s *server) closeBranchCheckStands(ctx context.Context, r *closeCheckReads, check displaymodel.CheckBlock, repo string, merges []closeMerge) (bool, error) {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid {
		return false, nil
	}
	if check.When == checkWhenDefaultBranch {
		against := repo
		if scope != "" {
			against = scope
		}
		if against == "" {
			return false, nil
		}
		pulls, err := s.attributedCloseMerges(ctx, r.q, check.IssueKey, repo, against)
		if err != nil {
			return false, err
		}
		subject := closeMerge{repo: against}
		if len(pulls) > 0 {
			if len(pulls) > 1 && slices.ContainsFunc(pulls, func(p delivery.MergedPullRequest) bool { return p.MergedAt == nil }) {
				return false, nil
			}
			subject.commit, subject.branch = pulls[0].MergeCommitSHA, pulls[0].BaseRef
			if subject.commit == "" || subject.branch == "" {
				return false, nil
			}
		}
		return closePassOnBranches(ctx, r, check, repo, subject, true)
	}
	against := repo
	if scope != "" {
		against = scope
	}
	if against != "" {
		pulls, err := s.attributedCloseMerges(ctx, r.q, check.IssueKey, repo, against)
		if err != nil {
			return false, err
		}
		if len(pulls) > 1 && slices.ContainsFunc(pulls, func(p delivery.MergedPullRequest) bool { return p.MergedAt == nil }) {
			return false, nil
		}
		if len(pulls) > 0 {
			newest := closeMerge{repo: against, commit: pulls[0].MergeCommitSHA, branch: pulls[0].BaseRef}
			if !slices.ContainsFunc(merges, func(m closeMerge) bool {
				return strings.EqualFold(m.repo, newest.repo) && m.commit == newest.commit && m.branch == newest.branch
			}) {
				merges = append(slices.Clone(merges), newest)
			}
		}
	}
	stands := len(merges) != 0
	for _, merge := range merges {
		if merge.commit == "" || merge.branch == "" || (scope != "" && !strings.EqualFold(scope, merge.repo)) {
			stands = false
			continue
		}
		pass, err := closePassOnBranches(ctx, r, check, repo, merge, false)
		if err != nil {
			return false, err
		}
		stands = stands && pass
	}
	return stands, nil
}

func (s *server) attributedCloseMerges(ctx context.Context, q queryer, issue, repository, against string) ([]delivery.MergedPullRequest, error) {
	if strings.EqualFold(repository, against) {
		return s.deps.Attributor.MergeOfIssue(ctx, q, issue, delivery.HeadAnswers{})
	}
	return s.deps.Attributor.MergeIn(ctx, q, issue, against, delivery.HeadAnswers{})
}

func closePassOnBranches(ctx context.Context, r *closeCheckReads, check displaymodel.CheckBlock, repo string, merge closeMerge, trunkOnly bool) (bool, error) {
	trunk, err := r.defaultBranch(ctx, merge.repo)
	if err != nil {
		return false, err
	}
	var branches []closeMerge
	if !trunkOnly {
		branches = append(branches, merge)
	}
	if trunk != "" && (trunkOnly || trunk != merge.branch) {
		onTrunk, err := closeMergeOnBranch(ctx, r, merge, trunk)
		if err != nil {
			return false, err
		}
		if onTrunk.branch != "" {
			branches = append(branches, onTrunk)
		} else if trunkOnly {
			return false, nil
		}
	}
	if len(branches) == 0 {
		return false, nil
	}
	if repo == "" {
		repo = merge.repo
	}
	compared := comparison{}
	if readsTheLiveDeploy(check) {
		compared.live = true
		deploys, err := delivery.CurrentDeploys(ctx, r.q, merge.repo)
		if err != nil {
			return false, err
		}
		program, _ := programOf(check, deploys)
		for _, deploy := range deploys {
			if deploy.Program == program {
				compared.deploy = &displaymodel.CheckDeploy{Program: program, Commit: deploy.Commit, DeployedAt: deploy.DeployedAt}
				answer, err := closeCommitOnBranches(ctx, r, branches, deploy.Commit)
				if err != nil {
					return false, err
				}
				compared.deployHolds.Answer = answer
				break
			}
		}
		if compared.deploy == nil {
			return false, nil
		}
	}
	for i := range check.Results {
		result := &check.Results[i]
		answer := model.CommitOtherCommit
		if strings.EqualFold(closeResultRepo(*result, repo), merge.repo) && result.Retracted == nil && result.CheckWordsMoved != nil && !*result.CheckWordsMoved {
			answer, err = closeCommitOnBranches(ctx, r, branches, result.CommitSHA)
			if err != nil {
				return false, err
			}
		}
		result.CommitStands = &model.ResultCommitStands{Answer: answer}
		result.NotCounted = ""
	}
	markNotCounted(&check, compared)
	return passStandsOf(check, compared).Answer == model.PassStandsYes, nil
}

func closeCommitOnBranches(ctx context.Context, r *closeCheckReads, branches []closeMerge, sha string) (string, error) {
	unknown := false
	for _, b := range branches {
		if sha == b.commit {
			return model.CommitAtBasis, nil
		}
		branch, err := r.branch(ctx, b.repo, b.branch, sha)
		if err != nil {
			return "", err
		}
		switch branch {
		case delivery.BranchUnknown:
			unknown = true
		case delivery.BranchCarries:
			if b.commit == "" {
				return model.CommitAtBasis, nil
			}
			holds, err := r.holds(ctx, b.repo, sha, b.commit)
			if err != nil {
				return "", err
			}
			if holds == delivery.Holds {
				return model.CommitAtBasis, nil
			}
			unknown = unknown || holds == delivery.HoldUnknown
		}
	}
	if unknown {
		return model.CommitUnknown, nil
	}
	return model.CommitOtherCommit, nil
}

func closeMergeOnBranch(ctx context.Context, r *closeCheckReads, merge closeMerge, target string) (closeMerge, error) {
	if merge.commit == "" {
		merge.branch = target
		return merge, nil
	}
	for landed := 0; landed <= mergeLandings; landed++ {
		if merge.branch == target {
			return merge, nil
		}
		if landed == mergeLandings || merge.branch == "" {
			break
		}
		pulls, err := delivery.LandingOf(ctx, r.q, merge.repo, merge.branch, delivery.HeadAnswers{})
		if err != nil {
			return closeMerge{}, err
		}
		if len(pulls) > 1 && slices.ContainsFunc(pulls, func(p delivery.MergedPullRequest) bool { return p.MergedAt == nil }) {
			return closeMerge{}, nil
		}
		found := false
		for _, p := range pulls {
			holds, err := r.holds(ctx, merge.repo, p.HeadSHA, merge.commit)
			if err != nil {
				return closeMerge{}, err
			}
			if holds == delivery.HoldUnknown || holds == delivery.Holds && p.MergeCommitSHA == "" {
				return closeMerge{}, nil
			}
			if holds == delivery.Holds {
				merge.branch, merge.commit = p.BaseRef, p.MergeCommitSHA
				found = true
				break
			}
		}
		if !found {
			break
		}
	}
	return closeMerge{}, nil
}
