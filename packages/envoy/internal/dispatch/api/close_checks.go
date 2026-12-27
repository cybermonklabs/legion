package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	"if the recheck refuses. Retry 503 ISSUE_CHECKS_CHANGED when Dispatch cannot confirm the check answers against stored state. " +
	"409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks; " +
	"save the links, repository, or parent first, then retry."

var errStaleCloseChecks = errors.New("close check inputs changed")

func closeCheckInputsChanged(key string) error {
	return errorf(apicode.IssueChecksChanged, "%s cannot be done yet: Dispatch could not confirm its Verification check answers against stored state. Retry the close.", key)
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
	results, retractions []string
}

func (a closeCheckInputs) equal(b closeCheckInputs) bool {
	return a.basis.equal(b.basis) && a.artifact == b.artifact && a.version == b.version && a.update == b.update &&
		slices.Equal(a.results, b.results) && slices.Equal(a.retractions, b.retractions)
}

func (input statusChangeInput) proposedCloseBasis(status string) (*delivery.CloseBasisEdit, error) {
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

func newCloseBasisEdit(links *[]model.ExternalLink, repo *string, namesRepo bool, parent *string, namesParent bool) (*delivery.CloseBasisEdit, error) {
	if links == nil && !namesRepo && !namesParent {
		return nil, nil
	}
	edit := &delivery.CloseBasisEdit{Repo: repo, Parent: parent, NamesRepo: namesRepo, NamesParent: namesParent}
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
	return errorf(apicode.IssueCloseBasisChanged,
		"%s cannot be closed in the same write that changes the pull requests its checks are compared with; save the links, repository or parent first, then retry the close", key)
}

func (s *server) closeBasisMoves(ctx context.Context, q queryer, key string, before closeCheckInputs, edit *delivery.CloseBasisEdit, snapshot delivery.CloseSnapshot) (moves, recheck bool, err error) {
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
	if snapshot.Proposed == nil {
		return false, false, nil
	}
	scan := repoScan{resolved: snapshot.Proposed.Repo, tooDeep: snapshot.Proposed.RepoTooDeep}
	if _, _, err := scan.resolve(key); err != nil {
		return false, false, err
	}
	proposed, err := closeCheckBasisOf(key, *snapshot.Proposed)
	if err != nil {
		return false, false, err
	}
	return proposed.merged && !before.basis.equal(proposed), true, nil
}

func hasMergedCloseHead(heads []delivery.AttributedHead) bool {
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return !head.Open })
}

func closeCheckBasisOf(key string, facts delivery.CloseFacts) (closeCheckBasis, error) {
	if !hasMergedCloseHead(facts.Heads) {
		return closeCheckBasis{}, nil
	}
	scan := repoScan{resolved: facts.Repo, tooDeep: facts.RepoTooDeep}
	_, repo, err := scan.resolve(key)
	if err != nil {
		return closeCheckBasis{}, err
	}
	basis := closeCheckBasis{merged: true}
	if repo != nil {
		basis.repo = *repo
	}
	basis.heads = make([]closeCheckHead, len(facts.Heads))
	for i, head := range facts.Heads {
		identity := closeCheckHead{
			repo: head.Repo, pullRepo: head.PullRepo, sha: head.HeadSHA, branch: head.ApplicabilityBranch(), linkedRepo: head.LinkedRepo,
			base: head.BaseRef, merge: head.MergeCommitSHA,
			number: head.Number, rank: head.MergeRank, attribution: head.AttributionRule, open: head.Open,
		}
		if head.MergedAt != nil {
			identity.mergedTimeKnown, identity.mergedAt = true, head.MergedAt.UnixMicro()
		}
		basis.heads[i] = identity
	}
	slices.SortFunc(basis.heads, func(a, b closeCheckHead) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number), cmp.Compare(a.pullRepo, b.pullRepo))
	})
	return basis, nil
}

type closeHeadFact struct {
	repo, pullRepo, linkedRepo, sha string
	number, rank                    int
	open, mergedTimeKnown           bool
	mergedAt                        int64
}

func closeHeadFactsOf(heads []delivery.AttributedHead) []closeHeadFact {
	facts := make([]closeHeadFact, len(heads))
	for i, head := range heads {
		fact := closeHeadFact{
			repo: head.Repo, pullRepo: head.PullRepo, linkedRepo: head.LinkedRepo, sha: head.HeadSHA,
			number: head.Number, rank: head.MergeRank, open: head.Open,
		}
		if head.MergedAt != nil {
			fact.mergedTimeKnown, fact.mergedAt = true, head.MergedAt.UnixMicro()
		}
		facts[i] = fact
	}
	slices.SortFunc(facts, func(a, b closeHeadFact) int {
		if a.open != b.open {
			if a.open {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(b.number, a.number), cmp.Compare(a.repo, b.repo), cmp.Compare(a.pullRepo, b.pullRepo))
	})
	openRank, mergedRank := 0, 0
	for i := range facts {
		if facts[i].open {
			openRank++
			facts[i].rank = openRank
		} else {
			mergedRank++
			facts[i].rank = mergedRank
		}
	}
	slices.SortFunc(facts, func(a, b closeHeadFact) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number), cmp.Compare(a.pullRepo, b.pullRepo))
	})
	return facts
}

func (s *server) readCloseCheckInputs(ctx context.Context, q queryer, key string) (closeCheckInputs, error) {
	snapshot, err := delivery.ReadCloseFacts(ctx, q, key, delivery.CloseFactQueries{}, delivery.HeadAnswers{})
	if err != nil {
		return closeCheckInputs{}, err
	}
	return s.closeCheckInputsOf(ctx, q, key, snapshot.Stored)
}

func (s *server) closeCheckInputsOf(ctx context.Context, q queryer, key string, stored delivery.CloseFacts) (closeCheckInputs, error) {
	basis, err := closeCheckBasisOf(key, stored)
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
	inputs       closeCheckInputs
	edit         *delivery.CloseBasisEdit
	basisRefused bool
	deploys      map[string]currentDeploysAnswer
	defaults     map[string]defaultBranchAnswer
	reader       *comparisonReader
	refusal      error
}

func (read *closeCheckRead) confirmsFacts() bool {
	return read.reader != nil && read.reader.closing != nil && len(read.reader.closing.checks) > 0
}

func (s *server) readCloseChecks(ctx context.Context, key string, edit *delivery.CloseBasisEdit) (*closeCheckRead, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := issueStatus(ctx, key, pooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	snapshot, err := delivery.ReadCloseFacts(ctx, pool, key, delivery.CloseFactQueries{Edit: edit}, delivery.HeadAnswers{})
	if err != nil {
		return nil, err
	}
	inputs, err := s.closeCheckInputsOf(ctx, pool, key, snapshot.Stored)
	if err != nil {
		return nil, err
	}
	read := &closeCheckRead{inputs: inputs, edit: edit}
	moves, _, err := s.closeBasisMoves(ctx, pool, key, inputs, edit, snapshot)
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
	results, reader, err := s.discoverIssueChecksView(ctx, key, noCommitNamed, nil, nil, resultsView{closeChecks: true})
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
		read.reader = reader
		if !reader.readOnly {
			read.defaults = reader.defaults
		}
	}
	read.refusal = closeChecksRefusal(key, results)
	if read.refusal == nil && edit != nil {
		read.refusal = s.closeBasisRefusal(ctx, pool, key, read)
	}
	return read, nil
}

func (s *server) confirmCloseCheckRead(ctx context.Context, q queryer, key string, read *closeCheckRead) (recheck bool, err error) {
	if read == nil {
		return false, errStaleCloseChecks
	}
	snapshot, err := delivery.ReadCloseFacts(ctx, q, key, closeFactQueries(key, read), delivery.HeadAnswers{})
	if err != nil {
		return false, err
	}
	inputs, err := s.closeCheckInputsOf(ctx, q, key, snapshot.Stored)
	if err != nil {
		return false, err
	}
	moves, recheck, err := s.closeBasisMoves(ctx, q, key, inputs, read.edit, snapshot)
	if err != nil {
		return false, err
	}
	if moves {
		return false, closeBasisChanged(key)
	}
	if read.basisRefused || !read.inputs.equal(inputs) {
		return false, errStaleCloseChecks
	}
	if read.confirmsFacts() {
		if !snapshot.Found {
			return false, errStaleCloseChecks
		}
		stored, unchanged := s.closeFactsHold(ctx, q, read.reader, snapshot)
		if !stored {
			return false, errStaleCloseChecks
		}
		if !unchanged {
			return false, closeBasisChanged(key)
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
	for _, before := range read.defaults {
		branch, access := s.branches.CachedDefaultBranch(before.spelled)
		if before.branch != branch || before.read != access {
			return false, errStaleCloseChecks
		}
	}
	return recheck, read.refusal
}

type closeHeadAnswer struct {
	stored, unattributed bool
}

type closeAfterMergeFact struct {
	issue, repo string
	linked      bool
	selection   afterMergeSelection
}

type closeMergeOnFact struct {
	issue, repo, branch string
	linked              bool
	answer              mergeAnswer
}

type closeFacts struct {
	heads         map[string][]closeHeadFact
	rowRepos      map[string]bool
	discovery     map[string]bool
	branches      map[delivery.CloseBranchQuery]delivery.BranchAnswer
	mergePresence map[[2]string]bool
	merged        map[string]bool
	linkedRepos   map[string][]string
	afterMerges   map[[2]string]closeAfterMergeFact
	merges        map[[3]string]closeMergeOnFact
}

func (f *closeFacts) add(other *closeFacts) {
	if f == nil || other == nil {
		return
	}
	for scope, heads := range other.heads {
		if f.heads == nil {
			f.heads = map[string][]closeHeadFact{}
		}
		f.heads[scope] = heads
	}
	for repo, own := range other.rowRepos {
		f.recordRowRepository(repo, own)
	}
	for scope := range other.discovery {
		f.recordDiscovery(scope)
	}
	for key, answer := range other.branches {
		if f.branches == nil {
			f.branches = map[delivery.CloseBranchQuery]delivery.BranchAnswer{}
		}
		f.branches[key] = answer
	}
	for key, present := range other.mergePresence {
		f.recordMergePresence(key, present)
	}
	for issue, merged := range other.merged {
		f.recordMerged(issue, merged)
	}
	for issue, repos := range other.linkedRepos {
		if f.linkedRepos == nil {
			f.linkedRepos = map[string][]string{}
		}
		f.linkedRepos[issue] = repos
	}
	for key, fact := range other.afterMerges {
		f.recordAfterMerge(key, fact)
	}
	for key, fact := range other.merges {
		f.recordMergeOn(key, fact)
	}
}

func (f *closeFacts) recordHeads(scope string, heads []delivery.AttributedHead) {
	if f == nil {
		return
	}
	if f.heads == nil {
		f.heads = map[string][]closeHeadFact{}
	}
	f.heads[strings.ToLower(scope)] = closeHeadFactsOf(heads)
}

func (f *closeFacts) recordRowRepository(repo string, own bool) {
	if f == nil {
		return
	}
	if f.rowRepos == nil {
		f.rowRepos = map[string]bool{}
	}
	f.rowRepos[strings.ToLower(repo)] = own
}

func (f *closeFacts) recordDiscovery(scope string) {
	if f == nil {
		return
	}
	if f.discovery == nil {
		f.discovery = map[string]bool{}
	}
	f.discovery[strings.ToLower(scope)] = true
}

func (f *closeFacts) recordBranch(repo, branch, sha string, answer delivery.BranchAnswer) {
	if f == nil {
		return
	}
	if f.branches == nil {
		f.branches = map[delivery.CloseBranchQuery]delivery.BranchAnswer{}
	}
	f.branches[delivery.CloseBranchQuery{Repo: strings.ToLower(repo), Branch: branch, Commit: sha}] = answer
}

func (f *closeFacts) recordMergePresence(key [2]string, present bool) {
	if f == nil {
		return
	}
	if f.mergePresence == nil {
		f.mergePresence = map[[2]string]bool{}
	}
	f.mergePresence[key] = present
}

func (f *closeFacts) recordMerged(issue string, merged bool) {
	if f == nil {
		return
	}
	if f.merged == nil {
		f.merged = map[string]bool{}
	}
	f.merged[issue] = merged
}

func (f *closeFacts) recordLinkedRepos(issue string, repos []string) {
	if f == nil {
		return
	}
	if f.linkedRepos == nil {
		f.linkedRepos = map[string][]string{}
	}
	names := make([]string, len(repos))
	for i, repo := range repos {
		names[i] = strings.ToLower(repo)
	}
	slices.Sort(names)
	f.linkedRepos[issue] = slices.Compact(names)
}

func (f *closeFacts) recordAfterMerge(key [2]string, fact closeAfterMergeFact) {
	if f == nil {
		return
	}
	if f.afterMerges == nil {
		f.afterMerges = map[[2]string]closeAfterMergeFact{}
	}
	f.afterMerges[key] = fact
}

func (f *closeFacts) recordMergeOn(key [3]string, fact closeMergeOnFact) {
	if f == nil {
		return
	}
	if f.merges == nil {
		f.merges = map[[3]string]closeMergeOnFact{}
	}
	f.merges[key] = fact
}

type closeComparisonRead struct {
	issue       string
	heads       map[[3]string]closeHeadAnswer
	landings    map[delivery.CloseLandingQuery]bool
	checks      map[string]*closeFacts
	using       *closeFacts
	baseFacts   map[comparisonKey]*closeFacts
	linkedFacts map[[3]string]*closeFacts
}

func newCloseComparisonRead(issue string) *closeComparisonRead {
	return &closeComparisonRead{
		issue:       issue,
		heads:       map[[3]string]closeHeadAnswer{},
		landings:    map[delivery.CloseLandingQuery]bool{},
		checks:      map[string]*closeFacts{},
		baseFacts:   map[comparisonKey]*closeFacts{},
		linkedFacts: map[[3]string]*closeFacts{},
	}
}

func (c *comparisonReader) pushCloseFacts(facts *closeFacts) func() {
	if c.closing == nil {
		return func() {}
	}
	previous := c.closing.using
	c.closing.using = facts
	return func() { c.closing.using = previous }
}

func closeCheckEvidence(check displaymodel.CheckBlock, compared comparison, base *closeFacts, results []*closeFacts) *closeFacts {
	kept := &closeFacts{}
	kept.add(base)
	if compared.live || check.When == checkWhenAfterMerge || check.When == checkWhenDefaultBranch {
		for i, result := range check.Results {
			state := standingCommit(result)
			if state == "" {
				continue
			}
			kept.add(results[i])
			if state == model.CommitUnknown {
				break
			}
			if state == model.CommitAtBasis {
				for j := i + 1; j < len(check.Results); j++ {
					at := check.Results[j]
					if standingCommit(at) == model.CommitAtBasis && (compared.live || at.CommitSHA == result.CommitSHA) {
						kept.add(results[j])
					}
				}
				break
			}
		}
		return kept
	}
	for i, result := range check.Results {
		if standingCommit(result) == model.CommitAtBasis || len(compared.subjects) == 0 && standingCommit(result) != "" {
			kept.add(results[i])
		}
	}
	return kept
}

func closeFactQueries(key string, read *closeCheckRead) delivery.CloseFactQueries {
	queries := delivery.CloseFactQueries{Edit: read.edit}
	if !read.confirmsFacts() {
		return queries
	}
	closing := read.reader.closing
	needLandings := false
	for _, facts := range closing.checks {
		for scope := range facts.discovery {
			for headKey := range closing.heads {
				if headKey[2] == key && (scope == "" || scope == headKey[0]) {
					queries.Heads = append(queries.Heads, delivery.CloseHeadQuery{Repo: headKey[0], Commit: headKey[1]})
				}
			}
		}
		for branchKey := range facts.branches {
			queries.Branches = append(queries.Branches, branchKey)
		}
		if len(facts.afterMerges) > 0 || len(facts.merges) > 0 {
			needLandings = true
		}
	}
	if needLandings {
		for landingKey := range closing.landings {
			queries.Landings = append(queries.Landings, landingKey)
		}
	}
	return queries
}

func (s *server) closeBasisRefusal(ctx context.Context, q queryer, key string, read *closeCheckRead) error {
	if !read.confirmsFacts() {
		return nil
	}
	var learned delivery.HeadAnswers
	if read.reader.readOnly {
		learned = read.reader.answers
	}
	snapshot, err := delivery.ReadCloseFacts(ctx, q, key, closeFactQueries(key, read), learned)
	if err != nil {
		return err
	}
	if !snapshot.Found {
		return nil
	}
	if _, unchanged := s.closeFactsHold(ctx, q, read.reader, snapshot); !unchanged {
		return closeBasisChanged(key)
	}
	return nil
}

func (s *server) closeFactsHold(ctx context.Context, q queryer, before *comparisonReader, snapshot delivery.CloseSnapshot) (stored, unchanged bool) {
	now := s.resultsNow()
	storedView := s.closeFactsViewOf(before, q, snapshot.Stored, now)
	stored = closeFactsAgree(ctx, before.closing, storedView, nil)
	unchanged = snapshot.Proposed == nil || !hasMergedCloseHead(snapshot.Proposed.Heads) ||
		closeFactsAgree(ctx, before.closing, s.closeFactsViewOf(before, q, *snapshot.Proposed, now), storedView)
	return stored, unchanged
}

type closeFactsView struct {
	server      *server
	before      *comparisonReader
	q           queryer
	facts       delivery.CloseFacts
	predicates  map[delivery.CloseHeadQuery]closeHeadAnswer
	branches    map[delivery.CloseBranchQuery]delivery.BranchAnswer
	linked      map[string][]delivery.MergedPullRequest
	linkedNames []string
	replay      *comparisonReader
}

func (s *server) closeFactsViewOf(before *comparisonReader, q queryer, facts delivery.CloseFacts, now time.Time) *closeFactsView {
	view := &closeFactsView{
		server: s, before: before, q: q, facts: facts,
		predicates:  make(map[delivery.CloseHeadQuery]closeHeadAnswer, len(facts.Predicates)),
		branches:    make(map[delivery.CloseBranchQuery]delivery.BranchAnswer, len(facts.Branches)),
		linked:      make(map[string][]delivery.MergedPullRequest, len(facts.Linked)),
		linkedNames: make([]string, 0, len(facts.Linked)),
	}
	for _, predicate := range facts.Predicates {
		view.predicates[delivery.CloseHeadQuery{Repo: strings.ToLower(predicate.Repo), Commit: predicate.Commit}] = closeHeadAnswer{
			stored: predicate.Stored, unattributed: predicate.Unattributed,
		}
	}
	for _, branch := range facts.Branches {
		view.branches[delivery.CloseBranchQuery{Repo: strings.ToLower(branch.Repo), Branch: branch.Branch, Commit: branch.Commit}] = branch.Answer(now)
	}
	for _, entry := range facts.Linked {
		name := strings.ToLower(entry.Repo)
		view.linked[name] = entry.Pulls
		if len(entry.Pulls) > 0 {
			view.linkedNames = append(view.linkedNames, name)
		}
	}
	slices.Sort(view.linkedNames)
	return view
}

func (v *closeFactsView) heads(blockID, scope string) []closeHeadFact {
	heads := v.facts.Heads
	if scope != "" {
		heads = repositoryHeads(heads, scope)
	}
	return closeHeadFactsOf(v.before.applicableHeads(v.before.closing.issue, blockID, heads))
}

func (v *closeFactsView) ownRow(repo string) bool {
	own := v.facts.Repo
	return own != nil && (strings.EqualFold(repo, *own) || parentReadThroughOwn(v.facts.Heads, *own, repo))
}

func (v *closeFactsView) predicate(headKey [3]string) (closeHeadAnswer, bool) {
	answer, ok := v.predicates[delivery.CloseHeadQuery{Repo: headKey[0], Commit: headKey[1]}]
	return answer, ok
}

func (v *closeFactsView) branch(key delivery.CloseBranchQuery) (delivery.BranchAnswer, bool) {
	answer, ok := v.branches[key]
	return answer, ok
}

func (v *closeFactsView) mergePresent(repo string) bool {
	if repo == "" {
		return len(v.facts.Merges) > 0
	}
	return len(v.linked[repo]) > 0
}

func (v *closeFactsView) merged() bool {
	return len(v.facts.Merges) > 0 || len(v.linkedNames) > 0
}

func (v *closeFactsView) replayer() *comparisonReader {
	if v.replay == nil {
		v.replay = newCloseReplayReader(v.server, v.before, v.q, v.facts)
	}
	return v.replay
}

func (v *closeFactsView) afterMerge(ctx context.Context, fact closeAfterMergeFact) afterMergeSelection {
	return v.replayer().afterMergeIn(ctx, fact.issue, fact.repo, fact.linked)
}

func (v *closeFactsView) mergeOn(ctx context.Context, fact closeMergeOnFact) mergeAnswer {
	return v.replayer().mergeOn(ctx, fact.issue, fact.repo, fact.branch, fact.linked)
}

func closeFactsAgree(ctx context.Context, closing *closeComparisonRead, view, against *closeFactsView) bool {
	for blockID, checkFacts := range closing.checks {
		for scope, want := range checkFacts.heads {
			if against != nil {
				want = against.heads(blockID, scope)
			}
			if !slices.Equal(want, view.heads(blockID, scope)) {
				return false
			}
		}
		for repo, want := range checkFacts.rowRepos {
			if against != nil {
				want = against.ownRow(repo)
			}
			if view.ownRow(repo) != want {
				return false
			}
		}
		for scope := range checkFacts.discovery {
			for headKey, want := range closing.heads {
				if headKey[2] != closing.issue || scope != "" && scope != headKey[0] {
					continue
				}
				wantOK := true
				if against != nil {
					want, wantOK = against.predicate(headKey)
				}
				if got, ok := view.predicate(headKey); ok != wantOK || got != want {
					return false
				}
			}
		}
		for branchKey, want := range checkFacts.branches {
			wantOK := true
			if against != nil {
				want, wantOK = against.branch(branchKey)
			}
			if got, ok := view.branch(branchKey); ok != wantOK || got != want {
				return false
			}
		}
		for key, want := range checkFacts.mergePresence {
			if key[0] != closing.issue {
				return false
			}
			if against != nil {
				want = against.mergePresent(key[1])
			}
			if view.mergePresent(key[1]) != want {
				return false
			}
		}
		for issue, want := range checkFacts.merged {
			if issue != closing.issue {
				return false
			}
			if against != nil {
				want = against.merged()
			}
			if view.merged() != want {
				return false
			}
		}
		for issue, want := range checkFacts.linkedRepos {
			if issue != closing.issue {
				return false
			}
			if against != nil {
				want = against.linkedNames
			}
			if !slices.Equal(want, view.linkedNames) {
				return false
			}
		}
		for _, fact := range checkFacts.afterMerges {
			want := fact.selection
			if against != nil {
				want = against.afterMerge(ctx, fact)
			}
			if view.afterMerge(ctx, fact) != want {
				return false
			}
		}
		for _, fact := range checkFacts.merges {
			want := fact.answer
			if against != nil {
				want = against.mergeOn(ctx, fact)
			}
			if view.mergeOn(ctx, fact) != want {
				return false
			}
		}
	}
	return true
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
		var edit *delivery.CloseBasisEdit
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
