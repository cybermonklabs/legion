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
	basis.heads = closeCheckHeadsOf(heads)
	return basis
}

func closeCheckHeadsOf(heads []delivery.AttributedHead) []closeCheckHead {
	identities := make([]closeCheckHead, len(heads))
	for i, head := range heads {
		identity := closeCheckHead{
			repo: head.Repo, pullRepo: head.PullRepo, sha: head.HeadSHA, branch: head.ApplicabilityBranch(), linkedRepo: head.LinkedRepo,
			base: head.BaseRef, merge: head.MergeCommitSHA,
			number: head.Number, rank: head.MergeRank, attribution: head.AttributionRule, open: head.Open,
		}
		if head.MergedAt != nil {
			identity.mergedTimeKnown, identity.mergedAt = true, head.MergedAt.UnixMicro()
		}
		identities[i] = identity
	}
	slices.SortFunc(identities, func(a, b closeCheckHead) int {
		if a.open != b.open {
			if a.open {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(b.number, a.number), cmp.Compare(a.repo, b.repo), cmp.Compare(a.pullRepo, b.pullRepo))
	})
	openRank, mergedRank := 0, 0
	for i := range identities {
		if identities[i].open {
			openRank++
			identities[i].rank = openRank
		} else {
			mergedRank++
			identities[i].rank = mergedRank
		}
	}
	slices.SortFunc(identities, func(a, b closeCheckHead) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number), cmp.Compare(a.pullRepo, b.pullRepo))
	})
	return identities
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
	inputs       closeCheckInputs
	edit         *closeBasisEdit
	basisRefused bool
	deploys      map[string]currentDeploysAnswer
	defaults     map[string]defaultBranchAnswer
	reader       *comparisonReader
	refusal      error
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
		if err := s.confirmCloseBasisChange(ctx, pool, key, read); err != nil {
			read.refusal = err
		}
	}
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
	if err := s.confirmCloseEvidence(ctx, q, key, read); err != nil {
		return false, err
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
	heads         map[string][]closeCheckHead
	discovery     map[string]bool
	branches      map[delivery.CloseBranchQuery]delivery.BranchAnswer
	mergePresence map[[2]string]bool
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
			f.heads = map[string][]closeCheckHead{}
		}
		f.heads[scope] = heads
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
		f.heads = map[string][]closeCheckHead{}
	}
	f.heads[strings.ToLower(scope)] = closeCheckHeadsOf(heads)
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
	closing := read.reader.closing
	var queries delivery.CloseFactQueries
	if read.edit != nil {
		queries.Edit = &delivery.CloseBasisEdit{
			Repo: read.edit.repo, Parent: read.edit.parent,
			NamesRepo: read.edit.namesRepo, NamesParent: read.edit.namesParent,
			Links: read.edit.links,
		}
	}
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

func (s *server) confirmCloseBasisChange(ctx context.Context, q queryer, key string, read *closeCheckRead) error {
	if read.reader == nil || read.reader.closing == nil || len(read.reader.closing.checks) == 0 || read.edit == nil {
		return nil
	}
	snapshot, err := delivery.ReadCloseFacts(ctx, q, key, closeFactQueries(key, read))
	if err != nil {
		return err
	}
	if !snapshot.Found || snapshot.Proposed == nil {
		return nil
	}
	now := s.resultsNow()
	if s.closeFactsMatch(ctx, q, read.reader, snapshot.Stored, now) &&
		!s.closeFactsMatch(ctx, q, read.reader, *snapshot.Proposed, now) {
		return closeBasisChanged(key)
	}
	return nil
}

func (s *server) confirmCloseEvidence(ctx context.Context, q queryer, key string, read *closeCheckRead) error {
	if read.reader == nil || read.reader.closing == nil || len(read.reader.closing.checks) == 0 {
		return nil
	}
	snapshot, err := delivery.ReadCloseFacts(ctx, q, key, closeFactQueries(key, read))
	if err != nil {
		return err
	}
	if !snapshot.Found {
		return errStaleCloseChecks
	}
	now := s.resultsNow()
	storedOK := s.closeFactsMatch(ctx, q, read.reader, snapshot.Stored, now)
	if snapshot.Proposed != nil {
		if !s.closeFactsMatch(ctx, q, read.reader, *snapshot.Proposed, now) {
			if storedOK {
				return closeBasisChanged(key)
			}
			return errStaleCloseChecks
		}
	}
	if !storedOK {
		return errStaleCloseChecks
	}
	return nil
}

func (s *server) closeFactsMatch(ctx context.Context, q queryer, before *comparisonReader, facts delivery.CloseFacts, now time.Time) bool {
	closing := before.closing
	predicates := make(map[delivery.CloseHeadQuery]closeHeadAnswer, len(facts.Predicates))
	for _, predicate := range facts.Predicates {
		predicates[delivery.CloseHeadQuery{Repo: strings.ToLower(predicate.Repo), Commit: predicate.Commit}] = closeHeadAnswer{
			stored: predicate.Stored, unattributed: predicate.Unattributed,
		}
	}
	branches := make(map[delivery.CloseBranchQuery]delivery.BranchAnswer, len(facts.Branches))
	for _, branch := range facts.Branches {
		branches[delivery.CloseBranchQuery{Repo: strings.ToLower(branch.Repo), Branch: branch.Branch, Commit: branch.Commit}] = branch.Answer(now)
	}
	linked := make(map[string][]delivery.MergedPullRequest, len(facts.Linked))
	linkedNames := make([]string, 0, len(facts.Linked))
	for _, entry := range facts.Linked {
		name := strings.ToLower(entry.Repo)
		linked[name] = entry.Pulls
		if len(entry.Pulls) > 0 {
			linkedNames = append(linkedNames, name)
		}
	}
	slices.Sort(linkedNames)

	var replay *comparisonReader
	for _, checkFacts := range closing.checks {
		for scope, want := range checkFacts.heads {
			got := facts.Heads
			if scope != "" {
				got = repositoryHeads(got, scope)
			}
			if !slices.Equal(want, closeCheckHeadsOf(got)) {
				return false
			}
		}
		for scope := range checkFacts.discovery {
			for headKey, want := range closing.heads {
				if headKey[2] != closing.issue || scope != "" && scope != headKey[0] {
					continue
				}
				got, ok := predicates[delivery.CloseHeadQuery{Repo: headKey[0], Commit: headKey[1]}]
				if !ok || got != want {
					return false
				}
			}
		}
		for branchKey, want := range checkFacts.branches {
			got, ok := branches[branchKey]
			if !ok || got != want {
				return false
			}
		}
		for key, want := range checkFacts.mergePresence {
			if key[0] != closing.issue {
				return false
			}
			var got bool
			if key[1] == "" {
				got = len(facts.Merges) > 0
			} else {
				got = len(linked[key[1]]) > 0
			}
			if got != want {
				return false
			}
		}
		for issue, want := range checkFacts.linkedRepos {
			if issue != closing.issue || !slices.Equal(want, linkedNames) {
				return false
			}
		}
		if len(checkFacts.afterMerges) > 0 || len(checkFacts.merges) > 0 {
			if replay == nil {
				replay = newCloseReplayReader(s, before, q, facts)
			}
			for _, fact := range checkFacts.afterMerges {
				if replay.afterMergeIn(ctx, fact.issue, fact.repo, fact.linked) != fact.selection {
					return false
				}
			}
			for _, fact := range checkFacts.merges {
				if replay.mergeOn(ctx, fact.issue, fact.repo, fact.branch, fact.linked) != fact.answer {
					return false
				}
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
