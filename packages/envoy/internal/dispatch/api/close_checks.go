package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	"closes as before. A status change's dry run reads each issue on its own and confirms nothing, so it can answer 200 where the status change then refuses. A real status change checks all " +
	"issues it would close before changing any status. Document versions settled before a recheck are saved even " +
	"if the recheck refuses. Retry 503 ISSUE_CHECKS_CHANGED, which Dispatch answers when no attempt confirms its read. " +
	"Its causes include an input of the read that changed before Dispatch confirmed it, such as the check results it read " +
	"(their ids, retractions and document version), the deploys it read, a cached default branch or the pull requests " +
	"that decide its checks, and checks that no longer all pass on the same basis when Dispatch decides them again from " +
	"one database snapshot of the stored facts they read, taking commit ancestry, the default branch and CI runs as the " +
	"read took them. " +
	"409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks, or the " +
	"repository the issue resolves to while those pull requests stay the same; " +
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
	supersessions        []string
	approvedVersion      int
	approvalRequired     bool
}

func (a closeCheckInputs) equal(b closeCheckInputs) bool {
	return a.basis.equal(b.basis) && a.artifact == b.artifact && a.version == b.version && a.update == b.update &&
		a.approvedVersion == b.approvedVersion && a.approvalRequired == b.approvalRequired &&
		slices.Equal(a.results, b.results) && slices.Equal(a.retractions, b.retractions) &&
		slices.Equal(a.supersessions, b.supersessions)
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
	proposed, err := closeCheckBasisOf(key, *snapshot.Proposed, false)
	if err != nil {
		return false, false, err
	}
	return proposed.merged && !before.basis.equal(proposed), true, nil
}

func (s *server) proposedCloseBasis(ctx context.Context, q queryer, key string, before closeCheckInputs, edit *delivery.CloseBasisEdit) (moves bool, err error) {
	if edit == nil {
		return false, nil
	}
	if before.artifact == "" {
		if before.basis.merged {
			return false, nil
		}
		if _, held, err := s.verificationDocument(ctx, q, key, ""); err != nil || !held {
			return false, err
		}
	}
	repo, err := refs.IssueRepositoryAfter(ctx, q, key, edit.NamesRepo, edit.Repo, edit.NamesParent, edit.Parent)
	if err != nil {
		return false, err
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, q, key, delivery.HeadAnswers{}, &delivery.ProposedHeadBasis{Repo: repo, Links: edit.Links}, nil)
	if err != nil {
		return false, err
	}
	return hasMergedCloseHead(heads) && !before.basis.equal(closeCheckBasisAt(repo, heads)), nil
}

func hasMergedCloseHead(heads []delivery.AttributedHead) bool {
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return !head.Open })
}

func closeCheckBasisOf(key string, facts delivery.CloseFacts, includeUnmerged bool) (closeCheckBasis, error) {
	if !includeUnmerged && !hasMergedCloseHead(facts.Heads) {
		return closeCheckBasis{}, nil
	}
	scan := repoScan{resolved: facts.Repo, tooDeep: facts.RepoTooDeep}
	_, repo, err := scan.resolve(key)
	if err != nil {
		return closeCheckBasis{}, err
	}
	return closeCheckBasisAt(repo, facts.Heads), nil
}

func closeCheckBasisAt(repo *string, heads []delivery.AttributedHead) closeCheckBasis {
	basis := closeCheckBasis{merged: hasMergedCloseHead(heads)}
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

func (s *server) readCloseCheckInputs(ctx context.Context, q queryer, key string, verified bool) (closeCheckInputs, model.Artifact, error) {
	snapshot, err := delivery.ReadCloseFacts(ctx, q, key, delivery.CloseFactQueries{})
	if err != nil {
		return closeCheckInputs{}, model.Artifact{}, err
	}
	return s.closeCheckInputsOf(ctx, q, key, snapshot.Stored, verified)
}

func (s *server) closeCheckInputsOf(ctx context.Context, q queryer, key string, stored delivery.CloseFacts, verified bool) (closeCheckInputs, model.Artifact, error) {
	basis, err := closeCheckBasisOf(key, stored, verified)
	inputs := closeCheckInputs{basis: basis}
	if err != nil || (!verified && !basis.merged) {
		return inputs, model.Artifact{}, err
	}
	artifact, held, err := s.verificationDocument(ctx, q, key, "")
	if err != nil || !held {
		return inputs, model.Artifact{}, err
	}
	inputs.artifact = artifact.ID
	if verified {
		inputs.approvedVersion, inputs.approvalRequired, err = readVerificationApproval(ctx, q, artifact.ID)
		if err != nil || (inputs.approvalRequired && inputs.approvedVersion == 0) {
			return inputs, artifact, err
		}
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
	`, artifact.ID, inputs.approvedVersion == 0).Scan(&inputs.version, &inputs.update, &inputs.results, &inputs.retractions, &inputs.supersessions)
	return inputs, artifact, err
}

type closeAuthority func(ctx context.Context) error

type closeCheckRead struct {
	inputs       closeCheckInputs
	edit         *delivery.CloseBasisEdit
	storedShared bool
	basisRefused bool
	verified     bool
	refusal      error
	copies       closeCopies
	run          *closeRun
	authorize    closeAuthority
}

func (read *closeCheckRead) authorizeWholeReads(ctx context.Context, request *closeRequest) error {
	if len(request.pendingWholeReads()) == 0 {
		return nil
	}
	return read.authorize(ctx)
}

type closeRun struct {
	live       *liveFacts
	blocks     []displaymodel.CheckBlock
	answers    map[string]string
	storedView *delivery.CloseFacts
	observed   storedDecision
	words      checkWordsMemo
	discovers  bool
	keys       closeKeySet
	commits    []string
}

func (run *closeRun) queries(edit *delivery.CloseBasisEdit, copies closeCopies) delivery.CloseFactQueries {
	queries := run.keys.queries(edit)
	queries.Commits, queries.Depth = run.commits, mergeLandings
	for key, answer := range copies.holds {
		if answer == delivery.Holds {
			queries.Held = append(queries.Held, delivery.CloseHoldQuery{Repo: key[0], Commit: key[1], Merge: key[2]})
		}
	}
	return queries
}

func (s *server) readCloseChecks(ctx context.Context, key string, edit *delivery.CloseBasisEdit, authorize closeAuthority) (*closeCheckRead, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := issueStatus(ctx, key, pooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	if authorize == nil {
		return s.readCloseChecksReadOnly(ctx, pool, key, edit)
	}
	snapshot, err := delivery.ReadCloseFacts(ctx, pool, key, delivery.CloseFactQueries{Edit: edit})
	if err != nil {
		return nil, err
	}
	inputs, _, err := s.closeCheckInputsOf(ctx, pool, key, snapshot.Stored, false)
	if err != nil {
		return nil, err
	}
	read := &closeCheckRead{inputs: inputs, edit: edit, authorize: authorize}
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
	results, reader, err := s.discoverIssueChecksView(ctx, key, noCommitNamed, false, nil, nil, resultsView{closeChecks: true})
	if reader != nil {
		read.storedShared = reader.live().storedShared
		request := reader.live().requestOf(ctx)
		if err := read.authorizeWholeReads(ctx, request); err != nil {
			return nil, err
		}
		if flushErr := request.flushWholeReads(ctx, pool); flushErr != nil {
			read.refusal = flushErr
			return read, nil
		}
	}
	if err != nil {
		read.refusal = err
		return read, nil
	}
	read.refusal = closeChecksRefusal(key, results)
	if reader == nil {
		return read, nil
	}
	flushed, err := s.runCloseChecks(ctx, pool, key, read, reader, results.Checks)
	if err != nil {
		return nil, err
	}
	if flushed != nil {
		read.refusal, read.run = flushed, nil
	}
	return read, nil
}

func (s *server) runCloseChecks(ctx context.Context, pool *store.Pool, key string, read *closeCheckRead, reader *comparisonReader, checks []displaymodel.CheckBlock) (flushed, err error) {
	read.copies = closeCopiesOf(reader)
	if read.run, err = s.closeRunOf(ctx, reader); err != nil {
		return nil, err
	}
	read.run.answers = make(map[string]string, len(checks))
	for _, check := range checks {
		read.run.answers[check.BlockID] = check.PassStands.Answer
	}
	if err := s.prepareCloseRun(ctx, pool, key, read); err != nil {
		return nil, err
	}
	if read.refusal != nil && read.run.storedView != nil {
		if read.run.observed, err = s.decideFromStorage(ctx, pool, key, read, *read.run.storedView, false, read.run.keys, read.run.live.observed); err != nil {
			return nil, err
		}
	}
	request := read.run.live.requestOf(ctx)
	if err := read.authorizeWholeReads(ctx, request); err != nil {
		return nil, err
	}
	flushed = request.flushWholeReads(ctx, pool)
	read.storedShared = read.run.live.storedShared
	return flushed, nil
}

func (s *server) readCloseChecksReadOnly(ctx context.Context, q queryer, key string, edit *delivery.CloseBasisEdit) (*closeCheckRead, error) {
	inputs, _, err := s.readCloseCheckInputs(ctx, q, key, false)
	if err != nil {
		return nil, err
	}
	read := &closeCheckRead{inputs: inputs, edit: edit}
	moves, err := s.proposedCloseBasis(ctx, q, key, inputs, edit)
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
	results, _, err := s.discoverIssueChecksView(store.WithoutBeforeCommit(ctx), key, noCommitNamed, true, nil, nil, resultsView{})
	if err != nil {
		read.refusal = err
		return read, nil
	}
	read.refusal = closeChecksRefusal(key, results)
	return read, nil
}

func closeCopiesOf(reader *comparisonReader) closeCopies {
	copies := closeCopies{
		holds:      maps.Clone(reader.holdAnswers),
		defaults:   maps.Clone(reader.defaults),
		deploys:    make(map[string]currentDeploysAnswer, len(reader.deploys)),
		exact:      maps.Clone(reader.exactCommits),
		containing: maps.Clone(reader.containingMerges),
		request:    reader.live().request,
	}
	maps.Copy(copies.deploys, reader.deploys)
	return copies
}

func (s *server) closeRunOf(ctx context.Context, reader *comparisonReader) (*closeRun, error) {
	live := reader.live()
	trace := live.trace
	for index := range trace.blocks {
		if err := reader.words.annotate(ctx, s.deps.Store.Pool, &trace.blocks[index]); err != nil {
			return nil, err
		}
	}
	run := &closeRun{live: live, blocks: trace.blocks, words: reader.words, discovers: live.Discovers(), keys: reader.asked.clone()}
	for _, block := range trace.blocks {
		for _, result := range block.Results {
			run.commits = append(run.commits, result.CommitSHA)
		}
	}
	return run, nil
}

const closePreRunStatements = mergeLandings + 2

func (s *server) closePreRunLimit() int {
	if s.closePreRunBound > 0 {
		return s.closePreRunBound
	}
	return closePreRunStatements
}

func (s *server) prepareCloseRun(ctx context.Context, q queryer, key string, read *closeCheckRead) error {
	run := read.run
	for range s.closePreRunLimit() {
		snapshot, err := delivery.ReadCloseFacts(ctx, q, key, run.queries(read.edit, read.copies))
		if err != nil {
			return err
		}
		if !snapshot.Found {
			return nil
		}
		views := []delivery.CloseFacts{snapshot.Stored}
		if snapshot.Proposed != nil && hasMergedCloseHead(snapshot.Proposed.Heads) {
			views = append(views, *snapshot.Proposed)
		}
		asked := run.keys.clone()
		for {
			var misses closeMisses
			for index, view := range views {
				decided, err := s.decideFromStorage(ctx, q, key, read, view, index > 0, asked, nil)
				if err != nil {
					return err
				}
				if index == 0 {
					run.storedView = &views[index]
				}
				run.keys.add(decided.wanted)
				misses.add(decided.misses)
			}
			if !misses.any() {
				return nil
			}
			filled, restate, err := s.fillCloseMisses(ctx, key, read, misses)
			if err != nil {
				return err
			}
			if restate || misses.keys.size() > 0 {
				break
			}
			if !filled {
				return nil
			}
		}
	}
	return nil
}

func (s *server) fillCloseMisses(ctx context.Context, key string, read *closeCheckRead, misses closeMisses) (filled, restate bool, err error) {
	if err := read.authorize(ctx); err != nil {
		return false, false, err
	}
	live, copies := read.run.live, &read.copies
	for _, hold := range misses.holds {
		pair := [3]string{hold.Repo, hold.Commit, hold.Merge}
		if _, held := copies.holds[pair]; !held {
			copies.holds[pair] = live.Holds(ctx, hold.Repo, hold.Commit, hold.Merge)
			filled = true
		}
	}
	for _, branch := range misses.branches {
		pair := [3]string{strings.ToLower(branch.Repo), branch.Branch, branch.Commit}
		if _, held := copies.branches[pair]; held {
			continue
		}
		switch answer, stored := live.fillOnBranch(ctx, branch.Repo, branch.Branch, branch.Commit); {
		case stored:
			restate = true
		case answer == delivery.BranchUnknown || answer == delivery.BranchUnseen:
			keepAnswer(&copies.branches, pair, answer)
			filled = true
		}
	}
	for _, merged := range misses.merged {
		if !copies.request.refreshedRow(mergeRowOf(merged.Repo, merged.Number)) {
			live.fillMergedPull(ctx, merged.Repo, merged.Number)
			restate = true
		}
	}
	for _, repo := range misses.defaults {
		if _, held := copies.defaults[strings.ToLower(repo)]; !held {
			branch, answered := live.fillDefaultBranch(ctx, repo)
			copies.defaults[strings.ToLower(repo)] = defaultBranchAnswer{branch: branch, read: answered}
			filled = true
		}
	}
	for _, repo := range misses.deploys {
		if answer := live.Deploys(ctx, repo); answer.err == nil {
			copies.deploys[repo] = answer
			filled = true
		}
	}
	for _, key := range misses.exact {
		if _, held := copies.exact[key]; !held {
			copies.exact[key] = live.ExactOnBranch(ctx, key[0], key[1], key[2])
			filled = true
		}
	}
	if len(misses.ci) > 0 && live.readMissedCI(ctx, key, misses.ci) {
		filled = true
	}
	return filled, restate, nil
}

type storedDecision struct {
	answers map[string]string
	reasons map[string]string
	wanted  closeKeySet
	misses  closeMisses
}

func (d storedDecision) agrees(answers map[string]string) bool {
	return !d.misses.any() && maps.Equal(d.answers, answers)
}

func (d storedDecision) decidesAs(other storedDecision) bool {
	return !d.misses.any() && maps.Equal(d.answers, other.answers) && maps.Equal(d.reasons, other.reasons)
}

func (d storedDecision) passes() bool {
	for _, answer := range d.answers {
		if answer != model.PassStandsYes {
			return false
		}
	}
	return true
}

func (s *server) decideFromStorage(ctx context.Context, q queryer, key string, read *closeCheckRead, view delivery.CloseFacts, proposed bool, asked closeKeySet,
	observed map[delivery.CloseBranchQuery]delivery.BranchAnswer) (storedDecision, error) {
	run := read.run
	facts := newStoredFacts(key, view, asked, &read.copies, s.resultsNow())
	facts.proposed = proposed
	facts.discovers, facts.observed = run.discovers, observed
	facts.server, facts.q = s, q
	reader := newReader(s, noCommitNamed, facts, map[string]repositoryAnswer{})
	reader.words, reader.asked = run.words, &closeKeySet{}
	blocks := cloneCheckBlocks(run.blocks)
	if _, err := s.decideChecks(ctx, reader, key, blocks, nil); err != nil {
		return storedDecision{}, err
	}
	answers, reasons := make(map[string]string, len(blocks)), make(map[string]string, len(blocks))
	for _, block := range blocks {
		answers[block.BlockID], reasons[block.BlockID] = block.PassStands.Answer, closeCheckReason(block)
	}
	return storedDecision{answers: answers, reasons: reasons, wanted: *reader.asked, misses: facts.misses}, nil
}

func (s *server) decideCloseAgain(ctx context.Context, q queryer, key string, read *closeCheckRead, snapshot delivery.CloseSnapshot) error {
	if !snapshot.Found {
		return errStaleCloseChecks
	}
	stored, err := s.decideFromStorage(ctx, q, key, read, snapshot.Stored, false, read.run.keys, nil)
	if err != nil {
		return err
	}
	if read.refusal != nil {
		if !stored.decidesAs(read.run.observed) {
			return errStaleCloseChecks
		}
		return nil
	}
	if !stored.agrees(read.run.answers) {
		return errStaleCloseChecks
	}
	if !stored.passes() {
		return errStaleCloseChecks
	}
	if snapshot.Proposed == nil || !hasMergedCloseHead(snapshot.Proposed.Heads) {
		return nil
	}
	proposed, err := s.decideFromStorage(ctx, q, key, read, *snapshot.Proposed, true, read.run.keys, nil)
	if err != nil {
		return err
	}
	switch {
	case proposed.agrees(stored.answers):
		return nil
	case proposed.misses.any():
		return errStaleCloseChecks
	}
	return closeBasisChanged(key)
}

func (s *server) confirmCloseCheckRead(ctx context.Context, q queryer, key string, read *closeCheckRead) (recheck bool, err error) {
	if read == nil {
		return false, errStaleCloseChecks
	}
	if s.closeConfirming != nil {
		if done := s.closeConfirming(ctx, key); done != nil {
			defer done()
		}
	}
	queries := delivery.CloseFactQueries{Edit: read.edit}
	if read.run != nil {
		queries = read.run.queries(read.edit, read.copies)
	}
	snapshot, err := delivery.ReadCloseFacts(ctx, q, key, queries)
	if err != nil {
		return false, err
	}
	inputs, _, err := s.closeCheckInputsOf(ctx, q, key, snapshot.Stored, read.verified)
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
	if read.run != nil && read.inputs.artifact != "" {
		if err := s.decideCloseAgain(ctx, q, key, read, snapshot); err != nil {
			return false, err
		}
	}
	if err := confirmContainingMerges(ctx, q, read.copies.containing); err != nil {
		return false, err
	}
	if read.verified {
		return recheck, read.refusal
	}
	for repo, before := range read.copies.deploys {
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
	for repo, before := range read.copies.defaults {
		branch, access := s.branches.CachedDefaultBranch(repo)
		if before.branch != branch || before.read != access {
			return false, errStaleCloseChecks
		}
	}
	return recheck, read.refusal
}

func confirmContainingMerges(ctx context.Context, q queryer, read map[[2]string][]workflowstore.ContainingMerge) error {
	for key, before := range read {
		now, err := childContainingMerges(ctx, q, key[0], key[1])
		if err != nil {
			return err
		}
		if !slices.EqualFunc(before, now, func(a, b workflowstore.ContainingMerge) bool {
			return a.Pull == b.Pull && a.Head == b.Head && a.Finalized == b.Finalized && slices.Equal(a.Inputs, b.Inputs)
		}) {
			return errStaleCloseChecks
		}
	}
	return nil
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
		if !step.closes() {
			continue
		}
		read, err := run.server.readCloseChecks(ctx, step.key, run.closeEdit(step.key), run.authority(step.key))
		if err != nil {
			return err
		}
		if read == nil {
			continue
		}
		if read.refusal != nil && run.change.dryRun {
			return read.refusal
		}
		if run.closeReads == nil {
			run.closeReads = make(map[string]*closeCheckRead)
		}
		run.closeReads[step.key] = read
		if read.refusal == nil {
			continue
		}
		if err := run.confirmClosingChecks(ctx, []string{step.key}, newCloseWindowCounts()); err != nil {
			return err
		}
	}
	return nil
}

func (run *statusChangeRun) closeEdit(key string) *delivery.CloseBasisEdit {
	if key == run.key {
		return run.change.closeEdit
	}
	return nil
}

func (run *statusChangeRun) authority(key string) closeAuthority {
	if run.change.dryRun {
		return nil
	}
	return func(ctx context.Context) error {
		return run.server.refuseUnauthorizedCloseBeforeSettlement(ctx, issueWriteCall{writer: run.writer, key: key}, false, nil, nil, nil)
	}
}

func (run *statusChangeRun) settleClosingChecks(ctx context.Context, steps []statusChangeStep) error {
	if run.closeReads == nil {
		run.closeReads = make(map[string]*closeCheckRead)
	}
	run.settled = make(map[string]bool, len(run.closeReads))
	for _, step := range steps {
		if !step.closes() {
			continue
		}
		if run.closeReads[step.key] != nil {
			if err := run.authority(step.key)(ctx); err != nil {
				return err
			}
			run.server.settleIssueBeforeClose(run.outliving, step.key)
			run.settled[step.key] = true
		}
		run.closing = append(run.closing, step.key)
	}
	run.counts = newCloseWindowCounts()
	return run.confirmClosingChecks(ctx, run.closing, run.counts)
}

func (run *statusChangeRun) readAgainInGroup(key string) func(ctx context.Context) (*closeCheckRead, error) {
	return func(ctx context.Context) (*closeCheckRead, error) {
		if err := run.confirmAgain(ctx, key); err != nil {
			return nil, err
		}
		return run.closeReads[key], nil
	}
}

func (run *statusChangeRun) confirmAgain(ctx context.Context, keys ...string) error {
	for _, key := range keys {
		run.closeReads[key] = nil
	}
	for _, key := range run.closing {
		if run.closeReads[key] == nil {
			run.counts.confirmed[key] = 0
		}
	}
	return run.confirmClosingChecks(ctx, run.closing, run.counts)
}

const statusChangeCloseConfirmations = 1 + closeCheckAttempts

func (run *statusChangeRun) confirmClosingChecks(ctx context.Context, keys []string, counts *closeWindowCounts) error {
	s := run.server
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	return s.closeWindows(ctx, keys, run.closeReads, statusChangeCloseConfirmations, counts, func(ctx context.Context, key string, read *closeCheckRead) error {
		if read == nil {
			authorize := run.authority(key)
			if err := authorize(ctx); err != nil {
				return err
			}
			reread, err := s.readCloseChecks(ctx, key, run.closeEdit(key), authorize)
			run.closeReads[key] = reread
			if err != nil || reread == nil {
				return err
			}
			read = reread
		}
		_, err := s.confirmCloseCheckRead(ctx, pool, key, read)
		return err
	})
}

type closeWindowCounts struct {
	confirmed, stale map[string]int
	tried, shared    int
}

func newCloseWindowCounts() *closeWindowCounts {
	return &closeWindowCounts{confirmed: map[string]int{}, stale: map[string]int{}}
}

func (s *server) closeWindows(ctx context.Context, keys []string, reads map[string]*closeCheckRead, windows int, counts *closeWindowCounts,
	attempt func(ctx context.Context, key string, read *closeCheckRead) error) error {
	due := func(key string) bool {
		at := counts.confirmed[key]
		return at == 0 || at < counts.shared
	}
	for slices.ContainsFunc(keys, due) {
		for _, key := range keys {
			if !due(key) {
				continue
			}
			if counts.stale[key] == windows {
				return closeCheckInputsChanged(key)
			}
			counts.tried++
			given := reads[key]
			err := attempt(ctx, key, given)
			if read := reads[key]; given == nil && read != nil && read.storedShared {
				counts.shared = counts.tried
			}
			switch {
			case errors.Is(err, errStaleCloseChecks):
				reads[key], counts.confirmed[key] = nil, 0
				counts.stale[key]++
			case err != nil:
				return err
			default:
				counts.confirmed[key] = counts.tried
			}
		}
	}
	return nil
}
