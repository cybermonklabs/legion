package issuekit

import (
	"cmp"
	"context"
	"errors"

	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const IssueCloseChecksText = " A close of an issue with a merged pull request is refused with " +
	"409 ISSUE_CHECKS_NOT_PASSING while any check of its Verification document, including after_merge checks, " +
	"does not pass at the head where dispatch results --issue <KEY> compares it. If every check that does not pass " +
	"could not be read (read_failed), Dispatch returns 503 ISSUE_CHECKS_UNREADABLE and asks the caller to retry. " +
	"Both refusals leave the issue open, name the first ten checks that do not pass and the number of any more, " +
	"and give the command that shows them all. Close the issue once every check passes, or remove checks that no " +
	"longer apply from its Verification document. An issue with no merged pull request or no Verification document " +
	"closes as before. A status change's dry run does not confirm its answers against stored state, so it can answer 200 where the status change then refuses. A real status change checks all " +
	"issues it would close before changing any status. Document versions settled before a recheck are saved even " +
	"if the recheck refuses. Retry 503 ISSUE_CHECKS_CHANGED: on every attempt an input of the checks changed while Dispatch " +
	"read it, such as a check result, a deploy or a pull request, or Dispatch could not confirm the check answers against " +
	"stored state. " +
	"409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks, or the " +
	"repository the issue resolves to while those pull requests stay the same; " +
	"save the links, repository, or parent first, then retry."

func (input StatusChangeInput) proposedCloseBasis(status string) (*delivery.CloseBasisEdit, error) {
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

func NewCloseBasisEdit(links *[]model.ExternalLink, repo *string, namesRepo bool, parent *string, namesParent bool) (*delivery.CloseBasisEdit, error) {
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

func closeProposalNotPassing(ctx context.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead, proposed checkkit.StoredDecision) error {
	var unpassed []string
	for _, block := range read.Run.Blocks {
		if answer := proposed.Answers[block.BlockID]; answer != model.PassStandsYes {
			unpassed = append(unpassed, checkkit.NameCheckAnswer(block.BlockID, answer, proposed.Reasons[block.BlockID]))
		}
	}
	if len(unpassed) == 0 {
		return checkkit.CloseBasisChanged(key)
	}
	stored, err := issueExternalLinks(ctx, q, key)
	if err != nil {
		return err
	}
	return core.Errorf(apicode.IssueCloseBasisChanged,
		"%s cannot be closed in the same write that saves %s: with it, these checks do not pass: %s. Save the change first, and close the issue once they pass.",
		key, closeEditNames(read.Edit, stored), checkkit.ListCheckAnswers(unpassed))
}

func closeEditNames(edit *delivery.CloseBasisEdit, stored []model.ExternalLink) string {
	var names []string
	if edit.Links != nil {
		held := make(map[string]bool, len(stored))
		for _, link := range stored {
			held[linkIdentity(link.URL)] = true
		}
		for _, url := range *edit.Links {
			if !held[linkIdentity(url)] {
				names = append(names, url)
			}
		}
		if len(names) == 0 {
			names = append(names, "its external links")
		}
	}
	switch {
	case edit.NamesRepo && edit.Repo != nil:
		names = append(names, "repository "+*edit.Repo)
	case edit.NamesRepo:
		names = append(names, "the removal of its repository")
	}
	switch {
	case edit.NamesParent && edit.Parent != nil:
		names = append(names, "parent "+*edit.Parent)
	case edit.NamesParent:
		names = append(names, "the removal of its parent")
	}
	return checkkit.JoinAnd(names)
}

func linkIdentity(url string) string {
	if repo, number, pull := openingPullURLParts(url); pull {
		return repo + "#" + number
	}
	return url
}

func (s *Server) closeBasisMoves(key string, before core.CloseCheckInputs, edit *delivery.CloseBasisEdit, statement closeStatement) (moves, recheck bool, err error) {
	if edit == nil || before.Artifact == "" && (before.Basis.Merged || !statement.documented()) {
		return false, false, nil
	}
	snapshot := statement.snapshot
	if snapshot.Proposed == nil {
		return false, false, nil
	}
	scan := core.RepoScan{Resolved: snapshot.Proposed.Repo, TooDeep: snapshot.Proposed.RepoTooDeep}
	if _, _, err := scan.Resolve(key); err != nil {
		return false, false, err
	}
	proposed, err := closeCheckBasisOf(key, *snapshot.Proposed, false)
	if err != nil {
		return false, false, err
	}
	return proposed.Merged && !before.Basis.Equal(proposed), true, nil
}

func (s *Server) proposedCloseBasis(ctx context.Context, q core.Queryer, key string, before core.CloseCheckInputs, edit *delivery.CloseBasisEdit) (moves bool, err error) {
	if edit == nil {
		return false, nil
	}
	if before.Artifact == "" {
		if before.Basis.Merged {
			return false, nil
		}
		if _, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, key, ""); err != nil || !held {
			return false, err
		}
	}
	repo, err := refs.IssueRepositoryAfter(ctx, q, key, edit.NamesRepo, edit.Repo, edit.NamesParent, edit.Parent)
	if err != nil {
		return false, err
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, key, delivery.HeadAnswers{}, &delivery.ProposedHeadBasis{Repo: repo, Links: edit.Links}, nil)
	if err != nil {
		return false, err
	}
	return hasMergedCloseHead(heads) && !before.Basis.Equal(closeCheckBasisAt(repo, heads)), nil
}

func hasMergedCloseHead(heads []delivery.AttributedHead) bool {
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return !head.Open })
}

func closeCheckBasisOf(key string, facts delivery.CloseFacts, includeUnmerged bool) (core.CloseCheckBasis, error) {
	if !includeUnmerged && !hasMergedCloseHead(facts.Heads) {
		return core.CloseCheckBasis{}, nil
	}
	scan := core.RepoScan{Resolved: facts.Repo, TooDeep: facts.RepoTooDeep}
	_, repo, err := scan.Resolve(key)
	if err != nil {
		return core.CloseCheckBasis{}, err
	}
	return closeCheckBasisAt(repo, facts.Heads), nil
}

func closeCheckBasisAt(repo *string, heads []delivery.AttributedHead) core.CloseCheckBasis {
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

func (s *Server) ReadCloseCheckInputs(ctx context.Context, q core.Queryer, key string, verified bool) (core.CloseCheckInputs, model.Artifact, error) {
	statement, err := s.readCloseStatement(ctx, q, key, delivery.CloseFactQueries{}, verified)
	if err != nil {
		return core.CloseCheckInputs{}, model.Artifact{}, err
	}
	inputs, err := statement.inputsOf(key, verified)
	if err != nil || inputs.Artifact == "" {
		return inputs, model.Artifact{}, err
	}
	artifact, _, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, key, "")
	return inputs, artifact, err
}

func closeRequestedOf(ctx context.Context, key string, reader *checkkit.ComparisonReader) (checkkit.CloseRequested, error) {
	live := reader.Live()
	requested := checkkit.CloseRequested{
		Heads:      map[[2]string][]delivery.AttributedHead{},
		Predicates: map[[2]string]checkkit.PredicateAnswer{},
		Branches:   make(map[delivery.CloseBranchQuery]delivery.BranchAnswer, len(reader.Commits)),
	}
	for at, answer := range reader.Commits {
		if answer == delivery.BranchCarries || answer == delivery.BranchDoesNotCarry {
			requested.Branches[delivery.CloseBranchQuery{Repo: at[0], Branch: at[1], Commit: at[2]}] = answer
		}
	}
	if len(live.Unstored) == 0 {
		return requested, nil
	}
	attributed, err := reader.AttributedHeads(ctx, key)
	if err != nil {
		return checkkit.CloseRequested{}, err
	}
	request := live.RequestOf(ctx)
	for pair := range live.Unstored {
		answer, decided := live.Predicates[pair]
		fetched, held := request.PullsAt(pair[0], pair[1])
		if !decided || !held {
			continue
		}
		requested.Predicates[pair] = answer
		for _, pull := range fetched.Pulls.Heads {
			for _, head := range attributed {
				if head.Number == pull.Number && strings.EqualFold(head.RowRepo(), pull.Repo) {
					requested.Heads[pair] = append(requested.Heads[pair], head)
				}
			}
		}
	}
	return requested, nil
}

func (s *Server) ReadCloseChecks(ctx context.Context, key string, edit *delivery.CloseBasisEdit, authorize core.CloseAuthority) (*checkkit.CloseCheckRead, error) {
	return s.ReadProjectedCloseChecks(ctx, key, edit, authorize, nil)
}

func (s *Server) ReadProjectedCloseChecks(
	ctx context.Context, key string, edit *delivery.CloseBasisEdit, authorize core.CloseAuthority, projection *checkkit.IssueStateVerification,
) (*checkkit.CloseCheckRead, error) {
	ctx = checkkit.WithCloseOf(checkkit.WithCloseRequest(ctx), key)
	read, schema, err := docs.JudgeUnderSchema(ctx, func(schema pmdoc.Schema) (*checkkit.CloseCheckRead, error) {
		checkkit.CloseRequestOf(ctx).ReadUnder(schema)
		return s.readCloseChecksUnderSchema(ctx, key, edit, authorize, projection)
	})
	if refused := core.FenceRefusal(ctx); refused != nil {
		return nil, refused
	}
	if err != nil || read == nil {
		return nil, err
	}
	read.Schema = schema
	return read, nil
}

func (s *Server) readCloseChecksUnderSchema(
	ctx context.Context, key string, edit *delivery.CloseBasisEdit, authorize core.CloseAuthority, projection *checkkit.IssueStateVerification,
) (*checkkit.CloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	if authorize == nil {
		return s.readCloseChecksReadOnly(ctx, pool, key, edit)
	}
	if _, open, err := core.IssueStatus(ctx, key, core.PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	statement, err := s.readCloseStatement(ctx, pool, key, delivery.CloseFactQueries{Edit: edit}, false)
	if err != nil {
		return nil, err
	}
	inputs, err := statement.inputsOf(key, false)
	if err != nil {
		return nil, err
	}
	read := &checkkit.CloseCheckRead{Inputs: inputs, Edit: edit, Authorize: authorize}
	moves, _, err := s.closeBasisMoves(key, inputs, edit, statement)
	if err := read.RefuseBasis(ctx, pool, key, moves, err); err != nil {
		return nil, err
	}
	if read.BasisRefused || inputs.Artifact == "" {
		return read, nil
	}
	if err := authorize(ctx); err != nil {
		return nil, err
	}
	ctx = store.AsideFromRequest(ctx)
	if projection == nil {
		if projection, err = s.closeVerification(ctx, read.Inputs); err != nil {
			read.Refusal = err
			return read, nil
		}
	}
	results, reader, err := checkkit.Of(s.Server).DiscoverIssueChecks(ctx, key, checkkit.NoCommitNamed, false, nil, nil, checkkit.ResultsView{EveryResult: true, CloseChecks: true, Selected: &read.Inputs}, projection)
	if reader != nil {
		request := reader.Live().RequestOf(ctx)
		if err := read.AuthorizeWholeReads(ctx, request); err != nil {
			return nil, err
		}
		if flushErr := request.FlushWholeReads(ctx, pool); flushErr != nil {
			read.Refusal = flushErr
			return read, nil
		}
	}
	if err != nil {
		read.Refusal = err
		return read, nil
	}
	read.Refusal = closeChecksRefusal(key, results)
	if reader == nil {
		return read, nil
	}
	read.Deploys = checkkit.CheckedDeployReads(results.Checks, reader.Deploys)
	flushed, err := s.runCloseChecks(ctx, pool, key, read, reader, results.Checks)
	if err != nil {
		return nil, err
	}
	if flushed != nil {
		read.Refusal, read.Run = flushed, nil
	}
	return read, nil
}

func (s *Server) runCloseChecks(ctx context.Context, pool *store.Pool, key string, read *checkkit.CloseCheckRead, reader *checkkit.ComparisonReader, checks []displaymodel.CheckBlock) (flushed, err error) {
	read.Copies = checkkit.CloseCopiesOf(reader)
	if read.Run, err = s.closeRunOf(ctx, reader); err != nil {
		return nil, err
	}
	read.Run.Answers = make(map[string]string, len(checks))
	read.Run.Reasons = make(map[string]string, len(checks))
	for _, check := range checks {
		read.Run.Answers[check.BlockID] = check.PassStands.Answer
		read.Run.Reasons[check.BlockID] = closeCheckReason(check)
	}
	read.Run.Failures = checkkit.FailuresAtBasis(checks)
	if read.Run.Requested, err = closeRequestedOf(ctx, key, reader); err != nil {
		return nil, err
	}
	read.Run.Live.NeededHeads = map[checkkit.MergeRow]bool{}
	for _, check := range checks {
		bases := slices.Clone(check.ComparedWith)
		for _, subject := range check.PassStands.Subjects {
			bases = append(bases, subject.Basis)
		}
		for _, result := range check.Results {
			if result.CommitStands != nil && result.CommitStands.Basis != nil {
				bases = append(bases, *result.CommitStands.Basis)
			}
		}
		for _, answer := range read.Run.Live.RequestOf(ctx).Pulls {
			for _, head := range answer.Pulls.Heads {
				for _, basis := range bases {
					if repo := cmp.Or(basis.Repo, check.Repo); repo != "" && !strings.EqualFold(repo, head.Repo) {
						continue
					}
					if basis.PullRequest != nil && *basis.PullRequest == head.Number && basis.Commit == head.HeadSHA ||
						head.MergeCommitSHA != "" && basis.MergeCommit == head.MergeCommitSHA {
						read.Run.Live.NeededHeads[checkkit.MergeRowOf(head.Repo, head.Number)] = true
					}
				}
			}
		}
	}
	request := read.Run.Live.RequestOf(ctx)
	if err := s.prepareCloseRun(ctx, pool, key, read); err != nil {
		flushErr := read.AuthorizeWholeReads(ctx, request)
		if flushErr == nil {
			flushErr = request.FlushWholeReads(ctx, pool)
		}
		if flushErr != nil {
			s.Log().Warn("dispatch: store the whole-read requests of a close whose pre-run failed", append([]any{"issue", key}, apirefusal.LogFields(flushErr)...)...)
		}
		return nil, err
	}
	if err := read.AuthorizeWholeReads(ctx, request); err != nil {
		return nil, err
	}
	flushed = request.FlushWholeReads(ctx, pool)
	return flushed, nil
}

func (s *Server) StartCloseCheckRead(ctx context.Context, q core.Queryer, key string, edit *delivery.CloseBasisEdit) (*checkkit.CloseCheckRead, error) {
	if _, open, err := core.IssueStatus(ctx, key, core.PooledOwnerRead(q)); err != nil || !open {
		return nil, err
	}
	inputs, _, err := s.ReadCloseCheckInputs(ctx, q, key, false)
	if err != nil {
		return nil, err
	}
	read := &checkkit.CloseCheckRead{Inputs: inputs, Edit: edit}
	moves, err := s.proposedCloseBasis(ctx, q, key, inputs, edit)
	if err := read.RefuseBasis(ctx, q, key, moves, err); err != nil {
		return nil, err
	}
	return read, nil
}

func (s *Server) closeVerification(ctx context.Context, inputs core.CloseCheckInputs) (*checkkit.IssueStateVerification, error) {
	if inputs.ApprovedVersion != 0 {
		return &checkkit.IssueStateVerification{Artifact: inputs.Artifact, Approved: inputs.ApprovedVersion}, nil
	}
	return liveVerification(ctx, s.Deps.Docs, inputs.Artifact)
}

func (s *Server) readCloseChecksReadOnly(ctx context.Context, q core.Queryer, key string, edit *delivery.CloseBasisEdit) (*checkkit.CloseCheckRead, error) {
	read, err := s.StartCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil || read.BasisRefused || read.Inputs.Artifact == "" {
		return read, err
	}
	ctx = store.AsideFromRequest(ctx)
	projection, err := s.closeVerification(ctx, read.Inputs)
	if err != nil {
		read.Refusal = err
		return read, nil
	}
	results, reader, err := checkkit.Of(s.Server).DiscoverIssueChecks(ctx, key, checkkit.NoCommitNamed, true, nil, nil, checkkit.ResultsView{EveryResult: true, Selected: &read.Inputs}, projection)
	if err != nil {
		read.Refusal = err
		return read, nil
	}
	if reader != nil {
		read.Deploys = checkkit.CheckedDeployReads(results.Checks, reader.Deploys)
		read.Branches = maps.Clone(reader.Live().Observed)
		read.Containing = reader.ContainingMerges
	}
	read.Refusal = closeChecksRefusal(key, results)
	return read, nil
}

// ConfirmDryRunClose confirms the live read of a close's dry run with ConfirmLiveCloseRead, then
// answers the read's own refusal. It decides no check again.
func (s *Server) ConfirmDryRunClose(ctx context.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead) error {
	if read == nil {
		return core.ErrStaleCloseChecks
	}
	if s.CloseConfirming != nil {
		if done := s.CloseConfirming(ctx, key); done != nil {
			defer done()
		}
	}
	if err := s.ConfirmLiveCloseRead(ctx, q, key, read); err != nil {
		return err
	}
	return read.Refusal
}

func (s *Server) closeRunOf(ctx context.Context, reader *checkkit.ComparisonReader) (*checkkit.CloseRun, error) {
	live := reader.Live()
	trace := live.Trace
	for index := range trace.Blocks {
		if err := reader.Words.Annotate(ctx, s.Deps.Store.Pool, &trace.Blocks[index]); err != nil {
			return nil, err
		}
	}
	run := &checkkit.CloseRun{Live: live, Blocks: trace.Blocks, Words: reader.Words, Discovers: live.Discovers(), Keys: reader.Asked.Clone()}
	for _, block := range trace.Blocks {
		for _, result := range block.Results {
			run.Commits = append(run.Commits, result.CommitSHA)
		}
	}
	return run, nil
}

func (s *Server) prepareCloseRun(ctx context.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead) error {
	run := read.Run
	for range checkkit.Of(s.Server).ClosePreRunLimit() {
		view, err := s.captureCloseView(ctx, q, key, read, run.Queries(read.Edit, read.Copies))
		if err != nil {
			return err
		}
		if !view.snapshot.Found {
			return nil
		}
		for at, merges := range view.containing {
			if _, held := read.Copies.Containing[at]; !held && len(merges) > 0 {
				checkkit.KeepAnswer(&read.Copies.Containing, at, merges)
			}
		}
		for {
			var misses, fills checkkit.CloseMisses
			remote := read.Remote(ctx)
			for _, proposed := range view.decided() {
				var requested *checkkit.CloseRequested
				if read.Refusal != nil && !proposed {
					requested = &run.Requested
				}
				decided, err := s.decideFromStorage(ctx, key, read, view, proposed, remote, requested)
				if err != nil {
					return err
				}
				run.Keys.Add(decided.Wanted)
				run.Keys.Add(decided.Misses.Keys)
				misses.Add(decided.Misses)
				fills.Add(decided.Misses)
			}
			if !misses.Any() {
				return nil
			}
			if fills.Strict() {
				fills.Predicates = nil
			}
			filled, restate, retry, err := s.fillCloseMisses(ctx, key, read, fills)
			if err != nil {
				return err
			}
			if retry {
				return core.ErrStaleCloseChecks
			}
			if restate || misses.Keys.Size() > 0 {
				break
			}
			if !filled {
				return nil
			}
		}
	}
	return nil
}

func (s *Server) fillCloseMisses(ctx context.Context, key string, read *checkkit.CloseCheckRead, misses checkkit.CloseMisses) (filled, restate, retry bool, err error) {
	if err := read.Authorize(ctx); err != nil {
		return false, false, false, err
	}
	live, copies := read.Run.Live, &read.Copies
	for _, hold := range misses.Holds {
		pair := [3]string{hold.Repo, hold.Commit, hold.Merge}
		learned, held := copies.Holds[pair]
		if !held {
			learned = live.Holds(ctx, hold.Repo, hold.Commit, hold.Merge)
			checkkit.KeepAnswer(&copies.Holds, pair, learned)
			filled = true
		}
		if delivery.StoreCommitHoldAnswer(ctx, s.Deps.Store.Pool, hold.Repo, hold.Commit, hold.Merge, learned.Answer, checkkit.Of(s.Server).ResultsNow()) {
			restate = true
		}
	}
	for _, branch := range misses.Branches {
		pair := [3]string{strings.ToLower(branch.Repo), branch.Branch, branch.Commit}
		if _, held := copies.Branches[pair]; held {
			continue
		}
		switch answer, stored := live.FillOnBranch(ctx, branch.Repo, branch.Branch, branch.Commit); {
		case stored:
			restate = true
		case answer == delivery.BranchUnknown || answer == delivery.BranchUnseen || live.ReadOnly && answer == delivery.BranchDoesNotCarry:
			checkkit.KeepAnswer(&copies.Branches, pair, answer)
			filled = true
		}
	}
	for _, merged := range misses.Merged {
		if live.FillMergedPull(ctx, merged.Repo, merged.Number) {
			restate = true
		}
	}
	for _, head := range misses.Predicates {
		stored, applied := live.FillPredicate(ctx, key, head.Repo, head.Commit)
		restate, retry = restate || stored, retry || applied
	}
	for _, repo := range misses.Defaults {
		if _, held := copies.Defaults[strings.ToLower(repo)]; !held {
			branch, answered := live.FillDefaultBranch(ctx, repo)
			copies.Defaults[strings.ToLower(repo)] = core.DefaultBranchAnswer{Branch: branch, Read: answered}
			filled = true
		}
	}
	for _, key := range misses.Exact {
		if _, held := copies.Exact[key]; !held {
			copies.Exact[key] = live.ExactOnBranch(ctx, key[0], key[1], key[2])
			filled = true
		}
	}
	if len(misses.Ci) > 0 && live.ReadMissedCI(ctx, key, misses.Ci) {
		filled = true
	}
	return filled, restate, retry, nil
}

func (s *Server) decideFromStorage(ctx context.Context, key string, read *checkkit.CloseCheckRead, view *closeView, proposed bool,
	remote *checkkit.CloseRemote, requested *checkkit.CloseRequested) (checkkit.StoredDecision, error) {
	run := read.Run
	remoteCopy := *remote
	remote = &remoteCopy
	remote.StorageOnly = requested == nil && read.Refusal == nil
	facts := view.factsOf(key, proposed, run.Discovers, remote, requested, checkkit.Of(s.Server).ResultsNow())
	facts.Words = run.Words
	reader := checkkit.NewReader(checkkit.NoCommitNamed, facts, map[string]core.RepositoryAnswer{})
	reader.Asked = &checkkit.CloseKeySet{}
	blocks := checkkit.CloneCheckBlocks(run.Blocks)
	if _, err := checkkit.DecideChecks(ctx, reader, key, blocks, nil); err != nil {
		if !errors.Is(err, checkkit.ErrCloseFactMissing) {
			return checkkit.StoredDecision{}, err
		}
		facts.Misses.Other = true
	}
	answers, reasons := make(map[string]string, len(blocks)), make(map[string]string, len(blocks))
	for _, block := range blocks {
		answers[block.BlockID], reasons[block.BlockID] = block.PassStands.Answer, closeCheckReason(block)
	}
	decided := checkkit.StoredDecision{Answers: answers, Reasons: reasons, Failures: checkkit.FailuresAtBasis(blocks), Wanted: *reader.Asked, Misses: facts.Misses}
	if !remote.StorageOnly || decided.Misses.Any() || !decided.Passes() {
		decided.Unstored = !decided.Misses.Any() && facts.Unstored.Any()
		if requested == nil {
			decided.Misses.Add(facts.Unstored)
		}
	}
	return decided, nil
}

func (s *Server) decideCloseAgain(ctx context.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead, view *closeView) error {
	if !view.snapshot.Found {
		return core.ErrStaleCloseChecks
	}
	remote := read.Remote(ctx)
	if read.Refusal != nil {
		stored, err := s.decideFromStorage(ctx, key, read, view, false, remote, &read.Run.Requested)
		if err != nil {
			return err
		}
		if !stored.DecidesAs(read.Run.Answers, read.Run.Reasons) && !stored.Unread(read.Run.Answers) {
			return core.ErrStaleCloseChecks
		}
		return nil
	}
	stored, err := s.decideFromStorage(ctx, key, read, view, false, remote, nil)
	if err != nil {
		return err
	}
	if !stored.Agrees(read.Run.Answers) {
		return stored.Stale(read.Run.Answers)
	}
	if !stored.Passes() || read.Verified && stored.PlacesAFailureBeyond(read.Run.Failures) {
		return core.ErrStaleCloseChecks
	}
	if view.snapshot.Proposed == nil || !hasMergedCloseHead(view.snapshot.Proposed.Heads) {
		return nil
	}
	proposed, err := s.decideFromStorage(ctx, key, read, view, true, remote, nil)
	if err != nil {
		return err
	}
	switch {
	case proposed.Agrees(stored.Answers):
		return nil
	case proposed.Misses.Any(), proposed.Unread(stored.Answers):
		return proposed.Stale(stored.Answers)
	}
	return closeProposalNotPassing(ctx, q, key, read, proposed)
}

func (s *Server) ConfirmCloseCheckRead(ctx context.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead) (recheck bool, err error) {
	if read == nil {
		return false, core.ErrStaleCloseChecks
	}
	if s.CloseConfirming != nil {
		if done := s.CloseConfirming(ctx, key); done != nil {
			defer done()
		}
	}
	queries := delivery.CloseFactQueries{Edit: read.Edit}
	if read.Run != nil {
		queries = read.Run.Queries(read.Edit, read.Copies)
	}
	view, err := s.captureCloseView(ctx, q, key, read, queries)
	if err != nil {
		return false, err
	}
	inputs, err := view.inputsOf(key, read.Verified)
	if err != nil {
		return false, err
	}
	moves, recheck, err := s.closeBasisMoves(key, inputs, read.Edit, view.closeStatement)
	if err != nil {
		return false, err
	}
	if moves {
		return false, checkkit.CloseBasisChanged(key)
	}
	if read.BasisRefused || !read.Inputs.Equal(inputs) {
		return false, core.ErrStaleCloseChecks
	}
	if read.Run != nil && read.Inputs.Artifact != "" {
		if read.Refusal != nil {
			if err := checkkit.Of(s.Server).ConfirmStoredBranches(ctx, q, read.Run.Live.Observed); err != nil {
				return false, err
			}
		}
		if err := s.decideCloseAgain(ctx, q, key, read, view); err != nil {
			return false, err
		}
	}
	if err := checkkit.ConfirmContainingMerges(ctx, q, read.Copies.Containing); err != nil {
		return false, err
	}
	for repo, before := range read.Deploys {
		current, found := view.deploys[repo]
		if !found || current.Err != nil || !before.StillCurrent(current.Deploys) {
			return false, core.ErrStaleCloseChecks
		}
	}
	if read.Verified {
		for repo, before := range read.Copies.Defaults {
			now, err := s.Branches.MarkDefaultBranch(ctx, q, repo)
			if err != nil {
				return false, err
			}
			if read.Run.Live.RequestOf(ctx).Marks[repo].LearnedAnother(now, before.Branch) {
				return false, core.ErrStaleCloseChecks
			}
		}
		return recheck, read.Refusal
	}
	for repo, before := range read.Copies.Defaults {
		branch, access := s.Branches.CachedDefaultBranch(repo)
		if before.Branch != branch || before.Read != access {
			return false, core.ErrStaleCloseChecks
		}
	}
	return recheck, read.Refusal
}

func closeChecksRefusal(key string, results checkkit.IssueCheckResults) error {
	var unpassed []string
	unread := 0
	for _, check := range results.Checks {
		stands := check.PassStands
		if stands.Answer == model.PassStandsYes {
			continue
		}
		reason := closeCheckReason(check)
		if reason == model.PassStandsReasonReadFailed {
			unread++
		}
		unpassed = append(unpassed, checkkit.NameCheckAnswer(check.BlockID, stands.Answer, reason))
	}
	if len(unpassed) == 0 {
		return nil
	}
	code := apicode.IssueChecksNotPassing
	pending, diagnosis, retry := "", "do not pass as Dispatch computes them", ""
	if len(unpassed) == unread {
		code = apicode.IssueChecksUnreadable
		pending, diagnosis, retry = " yet", "could not be read by Dispatch", "Retry the close; "
	}
	return core.Errorf(code,
		"%s cannot be done%s: it has a merged pull request, and %d of the %d checks of its Verification document %s: %s. %sdispatch results --issue %s shows each one; close the issue once every check passes, or remove from its Verification document each check that no longer applies.",
		key, pending, len(unpassed), len(results.Checks), diagnosis, checkkit.ListCheckAnswers(unpassed), retry, key)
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
