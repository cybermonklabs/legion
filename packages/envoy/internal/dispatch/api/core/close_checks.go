package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	"closes as before. A status change's dry run does not confirm its answers against stored state, so it can answer 200 where the status change then refuses. A real status change checks all " +
	"issues it would close before changing any status. Document versions settled before a recheck are saved even " +
	"if the recheck refuses. Retry 503 ISSUE_CHECKS_CHANGED: on every attempt an input of the checks changed while Dispatch " +
	"read it, such as a check result, a deploy or a pull request, or Dispatch could not confirm the check answers against " +
	"stored state. " +
	"409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks, or the " +
	"repository the issue resolves to while those pull requests stay the same; " +
	"save the links, repository, or parent first, then retry."

var ErrStaleCloseChecks = errors.New("close check inputs changed")

var errCloseChecksUnconfirmed = fmt.Errorf("a fact of a close check could not be read or stored: %w", ErrStaleCloseChecks)

// CloseChecksChanged refuses the close of key whose last attempt ended in stale.
func CloseChecksChanged(key string, stale error) error {
	if errors.Is(stale, errCloseChecksUnconfirmed) {
		return Errorf(apicode.IssueChecksChanged, "%s cannot be done yet: Dispatch could not confirm its Verification check answers against stored state. Retry the close.", key)
	}
	return Errorf(apicode.IssueChecksChanged, "%s cannot be done yet: the inputs to its Verification checks changed while Dispatch read them. Retry the close.", key)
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
	attesters            string
	approvedVersion      int
	approvalRequired     bool
}

func (a closeCheckInputs) Equal(b closeCheckInputs) bool {
	return a.approvedVersion == b.approvedVersion && a.approvalRequired == b.approvalRequired && a.equalBesideApproval(b)
}

func (a closeCheckInputs) equalBesideApproval(b closeCheckInputs) bool {
	return a.basis.equal(b.basis) && a.artifact == b.artifact && a.version == b.version && a.update == b.update &&
		a.attesters == b.attesters &&
		slices.Equal(a.results, b.results) && slices.Equal(a.retractions, b.retractions) &&
		slices.Equal(a.supersessions, b.supersessions)
}

func (input StatusChangeInput) proposedCloseBasis(status string) (*delivery.CloseBasisEdit, error) {
	if input.ExternalLinks == nil && input.Repo == nil && input.Parent == nil {
		return nil, nil
	}
	if !input.DryRun {
		return nil, Errorf(apicode.StatusChangeInput, "external_links, repo and parent require dry_run on a status change")
	}
	if status != "done" {
		return nil, Errorf(apicode.StatusChangeInput, "external_links, repo and parent preview the basis of a close; set status to done")
	}
	repo, namesRepo, err := ParseIssueRepo(input.Repo, "repo", apicode.InvalidIssue)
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
	return Errorf(apicode.IssueCloseBasisChanged,
		"%s cannot be closed in the same write that changes the pull requests its checks are compared with; save the links, repository or parent first, then retry the close", key)
}

func closeProposalNotPassing(ctx context.Context, q Queryer, key string, read *CloseCheckRead, proposed storedDecision) error {
	var unpassed []string
	for _, block := range read.run.blocks {
		if answer := proposed.answers[block.BlockID]; answer != model.PassStandsYes {
			unpassed = append(unpassed, nameCheckAnswer(block.BlockID, answer, proposed.reasons[block.BlockID]))
		}
	}
	if len(unpassed) == 0 {
		return closeBasisChanged(key)
	}
	stored, err := issueExternalLinks(ctx, q, key)
	if err != nil {
		return err
	}
	return Errorf(apicode.IssueCloseBasisChanged,
		"%s cannot be closed in the same write that saves %s: with it, these checks do not pass: %s. Save the change first, and close the issue once they pass.",
		key, closeEditNames(read.edit, stored), listCheckAnswers(unpassed))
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
	return JoinAnd(names)
}

func linkIdentity(url string) string {
	if repo, number, pull := openingPullURLParts(url); pull {
		return repo + "#" + number
	}
	return url
}

func (s *Server) closeBasisMoves(key string, before closeCheckInputs, edit *delivery.CloseBasisEdit, statement closeStatement) (moves, recheck bool, err error) {
	if edit == nil || before.artifact == "" && (before.basis.merged || !statement.documented()) {
		return false, false, nil
	}
	snapshot := statement.snapshot
	if snapshot.Proposed == nil {
		return false, false, nil
	}
	scan := repoScan{Resolved: snapshot.Proposed.Repo, TooDeep: snapshot.Proposed.RepoTooDeep}
	if _, _, err := scan.resolve(key); err != nil {
		return false, false, err
	}
	proposed, err := closeCheckBasisOf(key, *snapshot.Proposed, false)
	if err != nil {
		return false, false, err
	}
	return proposed.merged && !before.basis.equal(proposed), true, nil
}

func (s *Server) proposedCloseBasis(ctx context.Context, q Queryer, key string, before closeCheckInputs, edit *delivery.CloseBasisEdit) (moves bool, err error) {
	if edit == nil {
		return false, nil
	}
	if before.artifact == "" {
		if before.basis.merged {
			return false, nil
		}
		if _, held, err := s.VerificationDocument(ctx, q, key, ""); err != nil || !held {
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
	return hasMergedCloseHead(heads) && !before.basis.equal(closeCheckBasisAt(repo, heads)), nil
}

func hasMergedCloseHead(heads []delivery.AttributedHead) bool {
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return !head.Open })
}

func closeCheckBasisOf(key string, facts delivery.CloseFacts, includeUnmerged bool) (closeCheckBasis, error) {
	if !includeUnmerged && !hasMergedCloseHead(facts.Heads) {
		return closeCheckBasis{}, nil
	}
	scan := repoScan{Resolved: facts.Repo, TooDeep: facts.RepoTooDeep}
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

func (s *Server) ReadCloseCheckInputs(ctx context.Context, q Queryer, key string, verified bool) (closeCheckInputs, model.Artifact, error) {
	statement, err := s.readCloseStatement(ctx, q, key, delivery.CloseFactQueries{}, verified)
	if err != nil {
		return closeCheckInputs{}, model.Artifact{}, err
	}
	inputs, err := statement.inputsOf(key, verified)
	if err != nil || inputs.artifact == "" {
		return inputs, model.Artifact{}, err
	}
	artifact, _, err := s.VerificationDocument(ctx, q, key, "")
	return inputs, artifact, err
}

type CloseAuthority func(ctx context.Context) error

type CloseCheckRead struct {
	Inputs       closeCheckInputs `json:"-" dispatch:"private"`
	edit         *delivery.CloseBasisEdit
	basisRefused bool
	Verified     bool                                                `json:"-" dispatch:"private"`
	Refusal      error                                               `json:"-" dispatch:"private"`
	Deploys      closeDeployReads                                    `json:"-" dispatch:"private"`
	Branches     map[delivery.CloseBranchQuery]delivery.BranchAnswer `json:"-" dispatch:"private"`
	Containing   map[[2]string][]workflowstore.ContainingMerge       `json:"-" dispatch:"private"`
	Schema       pmdoc.Schema                                        `json:"-" dispatch:"private"`
	copies       closeCopies
	run          *closeRun
	authorize    CloseAuthority
}

// Refused is the refusal that the read itself ended in, or nil.
func (read *CloseCheckRead) Refused() error { return read.Refusal }

// CloseCheckReadOf is the read that a write call holds, or nil for a call that holds none.
func CloseCheckReadOf(held CloseRead) *CloseCheckRead {
	read, _ := held.(*CloseCheckRead)
	return read
}

func (read *CloseCheckRead) authorizeWholeReads(ctx context.Context, request *closeRequest) error {
	if len(request.pendingWholeReads()) == 0 {
		return nil
	}
	return read.authorize(ctx)
}

type closeRun struct {
	live      *liveFacts
	blocks    []displaymodel.CheckBlock
	answers   map[string]string
	reasons   map[string]string
	failures  []string
	requested closeRequested
	words     CheckWordsMemo
	discovers bool
	keys      closeKeySet
	commits   []string
}

type closeRequested struct {
	heads      map[[2]string][]delivery.AttributedHead
	predicates map[[2]string]predicateAnswer
	branches   map[delivery.CloseBranchQuery]delivery.BranchAnswer
}

func closeRequestedOf(ctx context.Context, key string, reader *ComparisonReader) (closeRequested, error) {
	live := reader.Live()
	requested := closeRequested{
		heads:      map[[2]string][]delivery.AttributedHead{},
		predicates: map[[2]string]predicateAnswer{},
		branches:   make(map[delivery.CloseBranchQuery]delivery.BranchAnswer, len(reader.commits)),
	}
	for at, answer := range reader.commits {
		if answer == delivery.BranchCarries || answer == delivery.BranchDoesNotCarry {
			requested.branches[delivery.CloseBranchQuery{Repo: at[0], Branch: at[1], Commit: at[2]}] = answer
		}
	}
	if len(live.unstored) == 0 {
		return requested, nil
	}
	attributed, err := reader.attributedHeads(ctx, key)
	if err != nil {
		return closeRequested{}, err
	}
	request := live.requestOf(ctx)
	for pair := range live.unstored {
		answer, decided := live.predicates[pair]
		fetched, held := request.pullsAt(pair[0], pair[1])
		if !decided || !held {
			continue
		}
		requested.predicates[pair] = answer
		for _, pull := range fetched.pulls.Heads {
			for _, head := range attributed {
				if head.Number == pull.Number && strings.EqualFold(head.RowRepo(), pull.Repo) {
					requested.heads[pair] = append(requested.heads[pair], head)
				}
			}
		}
	}
	return requested, nil
}

func (run *closeRun) queries(edit *delivery.CloseBasisEdit, copies closeCopies) delivery.CloseFactQueries {
	queries := run.keys.queries(edit)
	queries.Commits, queries.Depth = run.commits, mergeLandings
	for key, read := range copies.holds {
		if read.answer == delivery.Holds {
			queries.Held = append(queries.Held, delivery.CloseHoldQuery{Repo: key[0], Commit: key[1], Merge: key[2]})
		}
	}
	return queries
}

func (s *Server) ReadCloseChecks(ctx context.Context, key string, edit *delivery.CloseBasisEdit, authorize CloseAuthority) (*CloseCheckRead, error) {
	return s.ReadProjectedCloseChecks(ctx, key, edit, authorize, nil)
}

func (s *Server) ReadProjectedCloseChecks(
	ctx context.Context, key string, edit *delivery.CloseBasisEdit, authorize CloseAuthority, projection *IssueStateVerification,
) (*CloseCheckRead, error) {
	ctx = withCloseOf(WithCloseRequest(ctx), key)
	read, schema, err := pmdoc.UnderOneSchema(func(schema pmdoc.Schema) (*CloseCheckRead, error) {
		closeRequestOf(ctx).readUnder(schema)
		return s.readCloseChecksUnderSchema(ctx, key, edit, authorize, projection)
	})
	if refused := FenceRefusal(ctx); refused != nil {
		return nil, refused
	}
	if err != nil || read == nil {
		return nil, err
	}
	read.Schema = schema
	return read, nil
}

func (s *Server) readCloseChecksUnderSchema(
	ctx context.Context, key string, edit *delivery.CloseBasisEdit, authorize CloseAuthority, projection *IssueStateVerification,
) (*CloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	if authorize == nil {
		return s.readCloseChecksReadOnly(ctx, pool, key, edit)
	}
	if _, open, err := IssueStatus(ctx, key, PooledOwnerRead(pool)); err != nil || !open {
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
	read := &CloseCheckRead{Inputs: inputs, edit: edit, authorize: authorize}
	moves, _, err := s.closeBasisMoves(key, inputs, edit, statement)
	if err := read.refuseBasis(ctx, pool, key, moves, err); err != nil {
		return nil, err
	}
	if read.basisRefused || inputs.artifact == "" {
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
	results, reader, err := s.discoverIssueChecks(ctx, key, NoCommitNamed, false, nil, nil, ResultsView{EveryResult: true, closeChecks: true, selected: &read.Inputs}, projection)
	if reader != nil {
		request := reader.Live().requestOf(ctx)
		if err := read.authorizeWholeReads(ctx, request); err != nil {
			return nil, err
		}
		if flushErr := request.flushWholeReads(ctx, pool); flushErr != nil {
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
	read.Deploys = CheckedDeployReads(results.Checks, reader.Deploys)
	flushed, err := s.runCloseChecks(ctx, pool, key, read, reader, results.Checks)
	if err != nil {
		return nil, err
	}
	if flushed != nil {
		read.Refusal, read.run = flushed, nil
	}
	return read, nil
}

func (s *Server) runCloseChecks(ctx context.Context, pool *store.Pool, key string, read *CloseCheckRead, reader *ComparisonReader, checks []displaymodel.CheckBlock) (flushed, err error) {
	read.copies = closeCopiesOf(reader)
	if read.run, err = s.closeRunOf(ctx, reader); err != nil {
		return nil, err
	}
	read.run.answers = make(map[string]string, len(checks))
	read.run.reasons = make(map[string]string, len(checks))
	for _, check := range checks {
		read.run.answers[check.BlockID] = check.PassStands.Answer
		read.run.reasons[check.BlockID] = closeCheckReason(check)
	}
	read.run.failures = failuresAtBasis(checks)
	if read.run.requested, err = closeRequestedOf(ctx, key, reader); err != nil {
		return nil, err
	}
	read.run.live.neededHeads = map[mergeRow]bool{}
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
		for _, answer := range read.run.live.requestOf(ctx).pulls {
			for _, head := range answer.pulls.Heads {
				for _, basis := range bases {
					if repo := cmp.Or(basis.Repo, check.Repo); repo != "" && !strings.EqualFold(repo, head.Repo) {
						continue
					}
					if basis.PullRequest != nil && *basis.PullRequest == head.Number && basis.Commit == head.HeadSHA ||
						head.MergeCommitSHA != "" && basis.MergeCommit == head.MergeCommitSHA {
						read.run.live.neededHeads[mergeRowOf(head.Repo, head.Number)] = true
					}
				}
			}
		}
	}
	request := read.run.live.requestOf(ctx)
	if err := s.prepareCloseRun(ctx, pool, key, read); err != nil {
		flushErr := read.authorizeWholeReads(ctx, request)
		if flushErr == nil {
			flushErr = request.flushWholeReads(ctx, pool)
		}
		if flushErr != nil {
			s.Log().Warn("dispatch: store the whole-read requests of a close whose pre-run failed", append([]any{"issue", key}, apirefusal.LogFields(flushErr)...)...)
		}
		return nil, err
	}
	if err := read.authorizeWholeReads(ctx, request); err != nil {
		return nil, err
	}
	flushed = request.flushWholeReads(ctx, pool)
	return flushed, nil
}

func (s *Server) startCloseCheckRead(ctx context.Context, q Queryer, key string, edit *delivery.CloseBasisEdit) (*CloseCheckRead, error) {
	if _, open, err := IssueStatus(ctx, key, PooledOwnerRead(q)); err != nil || !open {
		return nil, err
	}
	inputs, _, err := s.ReadCloseCheckInputs(ctx, q, key, false)
	if err != nil {
		return nil, err
	}
	read := &CloseCheckRead{Inputs: inputs, edit: edit}
	moves, err := s.proposedCloseBasis(ctx, q, key, inputs, edit)
	if err := read.refuseBasis(ctx, q, key, moves, err); err != nil {
		return nil, err
	}
	return read, nil
}

func (read *CloseCheckRead) refuseBasis(ctx context.Context, q Queryer, key string, moves bool, err error) error {
	if errors.Is(err, refs.ErrIssueRepoTooDeep) && read.edit != nil && read.edit.Parent != nil {
		var refusal *apicode.Refused
		parentErr := refuseParentTooDeep(ctx, q, key, *read.edit.Parent)
		if errors.As(parentErr, &refusal) && refusal.Code == apicode.ParentTooDeep {
			read.basisRefused, read.Refusal = true, parentErr
			return nil
		}
		if parentErr != nil {
			return parentErr
		}
	}
	if err != nil {
		return err
	}
	if moves {
		read.basisRefused, read.Refusal = true, closeBasisChanged(key)
	}
	return nil
}

func (s *Server) closeVerification(ctx context.Context, inputs closeCheckInputs) (*IssueStateVerification, error) {
	if inputs.approvedVersion != 0 {
		return &IssueStateVerification{Artifact: inputs.artifact, Approved: inputs.approvedVersion}, nil
	}
	return liveVerification(ctx, s.Deps.Docs, inputs.artifact)
}

func (s *Server) readCloseChecksReadOnly(ctx context.Context, q Queryer, key string, edit *delivery.CloseBasisEdit) (*CloseCheckRead, error) {
	read, err := s.startCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil || read.basisRefused || read.Inputs.artifact == "" {
		return read, err
	}
	ctx = store.AsideFromRequest(ctx)
	projection, err := s.closeVerification(ctx, read.Inputs)
	if err != nil {
		read.Refusal = err
		return read, nil
	}
	results, reader, err := s.discoverIssueChecks(ctx, key, NoCommitNamed, true, nil, nil, ResultsView{EveryResult: true, selected: &read.Inputs}, projection)
	if err != nil {
		read.Refusal = err
		return read, nil
	}
	if reader != nil {
		read.Deploys = CheckedDeployReads(results.Checks, reader.Deploys)
		read.Branches = maps.Clone(reader.Live().Observed)
		read.Containing = reader.ContainingMerges
	}
	read.Refusal = closeChecksRefusal(key, results)
	return read, nil
}

// ConfirmingClose runs the server's CloseConfirming for key, and answers what its caller runs once the
// confirmation ended.
func (s *Server) ConfirmingClose(ctx context.Context, key string) (done func()) {
	if s.CloseConfirming != nil {
		if done := s.CloseConfirming(ctx, key); done != nil {
			return done
		}
	}
	return func() {}
}

// ConfirmDryRunClose confirms the live read of a close's dry run with ConfirmLiveCloseRead, then
// answers the read's own refusal. It decides no check again.
func (s *Server) ConfirmDryRunClose(ctx context.Context, q Queryer, key string, read *CloseCheckRead) error {
	if read == nil {
		return ErrStaleCloseChecks
	}
	defer s.ConfirmingClose(ctx, key)()
	if err := s.ConfirmLiveCloseRead(ctx, q, key, read); err != nil {
		return err
	}
	return read.Refusal
}

func closeCopiesOf(reader *ComparisonReader) closeCopies {
	copies := closeCopies{
		holds:      maps.Clone(reader.holdAnswers),
		defaults:   maps.Clone(reader.defaults),
		deploys:    make(map[string]currentDeploysAnswer, len(reader.Deploys)),
		exact:      maps.Clone(reader.ExactCommits),
		containing: maps.Clone(reader.ContainingMerges),
	}
	maps.Copy(copies.deploys, reader.Deploys)
	return copies
}

func (s *Server) closeRunOf(ctx context.Context, reader *ComparisonReader) (*closeRun, error) {
	live := reader.Live()
	trace := live.trace
	for index := range trace.blocks {
		if err := reader.words.Annotate(ctx, s.Deps.Store.Pool, &trace.blocks[index]); err != nil {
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

func (s *Server) closePreRunLimit() int {
	if s.ClosePreRunBound > 0 {
		return s.ClosePreRunBound
	}
	return closePreRunStatements
}

func (s *Server) prepareCloseRun(ctx context.Context, q Queryer, key string, read *CloseCheckRead) error {
	run := read.run
	for range s.closePreRunLimit() {
		view, err := s.captureCloseView(ctx, q, key, read, run.queries(read.edit, read.copies))
		if err != nil {
			return err
		}
		if !view.snapshot.Found {
			return nil
		}
		for at, merges := range view.containing {
			if _, held := read.copies.containing[at]; !held && len(merges) > 0 {
				keepAnswer(&read.copies.containing, at, merges)
			}
		}
		for {
			var misses, fills closeMisses
			remote := read.remote(ctx)
			for _, proposed := range view.decided() {
				var requested *closeRequested
				if read.Refusal != nil && !proposed {
					requested = &run.requested
				}
				decided, err := s.decideFromStorage(ctx, key, read, view, proposed, remote, requested)
				if err != nil {
					return err
				}
				run.keys.add(decided.wanted)
				run.keys.add(decided.misses.keys)
				misses.add(decided.misses)
				fills.add(decided.misses)
			}
			if !misses.any() {
				return nil
			}
			if fills.strict() {
				fills.predicates = nil
			}
			filled, restate, retry, err := s.fillCloseMisses(ctx, key, read, fills)
			if err != nil {
				return err
			}
			if retry {
				return ErrStaleCloseChecks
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

func (s *Server) fillCloseMisses(ctx context.Context, key string, read *CloseCheckRead, misses closeMisses) (filled, restate, retry bool, err error) {
	if err := read.authorize(ctx); err != nil {
		return false, false, false, err
	}
	live, copies := read.run.live, &read.copies
	for _, hold := range misses.holds {
		pair := [3]string{hold.Repo, hold.Commit, hold.Merge}
		learned, held := copies.holds[pair]
		if !held {
			learned = live.Holds(ctx, hold.Repo, hold.Commit, hold.Merge)
			keepAnswer(&copies.holds, pair, learned)
			filled = true
		}
		if delivery.StoreCommitHoldAnswer(ctx, s.Deps.Store.Pool, hold.Repo, hold.Commit, hold.Merge, learned.answer, s.ResultsNow()) {
			restate = true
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
		case answer == delivery.BranchUnknown || answer == delivery.BranchUnseen || live.readOnly && answer == delivery.BranchDoesNotCarry:
			keepAnswer(&copies.branches, pair, answer)
			filled = true
		}
	}
	for _, merged := range misses.merged {
		if live.fillMergedPull(ctx, merged.Repo, merged.Number) {
			restate = true
		}
	}
	for _, head := range misses.predicates {
		stored, applied := live.fillPredicate(ctx, key, head.Repo, head.Commit)
		restate, retry = restate || stored, retry || applied
	}
	for _, repo := range misses.defaults {
		if _, held := copies.defaults[strings.ToLower(repo)]; !held {
			branch, answered := live.fillDefaultBranch(ctx, repo)
			copies.defaults[strings.ToLower(repo)] = defaultBranchAnswer{branch: branch, read: answered}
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
	return filled, restate, retry, nil
}

type storedDecision struct {
	answers  map[string]string
	reasons  map[string]string
	failures []string
	wanted   closeKeySet
	misses   closeMisses
	unstored bool
}

func (d storedDecision) agrees(answers map[string]string) bool {
	return !d.misses.any() && maps.Equal(d.answers, answers)
}

func (d storedDecision) decidesAs(answers, reasons map[string]string) bool {
	return !d.misses.any() && maps.Equal(d.answers, answers) && maps.Equal(d.reasons, reasons)
}

func (d storedDecision) unread(answers map[string]string) bool {
	if d.misses.any() || d.unstored {
		return d.unstored
	}
	failed := false
	for check, answer := range d.answers {
		if answer == answers[check] {
			continue
		}
		if d.reasons[check] != model.PassStandsReasonReadFailed {
			return false
		}
		failed = true
	}
	return failed
}

func (d storedDecision) stale(answers map[string]string) error {
	if d.unread(answers) {
		return errCloseChecksUnconfirmed
	}
	return ErrStaleCloseChecks
}

func (d storedDecision) placesAFailureBeyond(read []string) bool {
	return slices.ContainsFunc(d.failures, func(failure string) bool { return !slices.Contains(read, failure) })
}

func (d storedDecision) passes() bool {
	for _, answer := range d.answers {
		if answer != model.PassStandsYes {
			return false
		}
	}
	return true
}

func (s *Server) decideFromStorage(ctx context.Context, key string, read *CloseCheckRead, view *closeView, proposed bool,
	remote *closeRemote, requested *closeRequested) (storedDecision, error) {
	run := read.run
	remoteCopy := *remote
	remote = &remoteCopy
	remote.storageOnly = requested == nil && read.Refusal == nil
	facts := view.factsOf(key, proposed, run.discovers, remote, requested, s.ResultsNow())
	facts.words = run.words
	reader := newReader(NoCommitNamed, facts, map[string]RepositoryAnswer{})
	reader.asked = &closeKeySet{}
	blocks := cloneCheckBlocks(run.blocks)
	if _, err := DecideChecks(ctx, reader, key, blocks, nil); err != nil {
		if !errors.Is(err, errCloseFactMissing) {
			return storedDecision{}, err
		}
		facts.misses.other = true
	}
	answers, reasons := make(map[string]string, len(blocks)), make(map[string]string, len(blocks))
	for _, block := range blocks {
		answers[block.BlockID], reasons[block.BlockID] = block.PassStands.Answer, closeCheckReason(block)
	}
	decided := storedDecision{answers: answers, reasons: reasons, failures: failuresAtBasis(blocks), wanted: *reader.asked, misses: facts.misses}
	if !remote.storageOnly || decided.misses.any() || !decided.passes() {
		decided.unstored = !decided.misses.any() && facts.unstored.any()
		if requested == nil {
			decided.misses.add(facts.unstored)
		}
	}
	return decided, nil
}

func (s *Server) decideCloseAgain(ctx context.Context, q Queryer, key string, read *CloseCheckRead, view *closeView) error {
	if !view.snapshot.Found {
		return ErrStaleCloseChecks
	}
	remote := read.remote(ctx)
	if read.Refusal != nil {
		stored, err := s.decideFromStorage(ctx, key, read, view, false, remote, &read.run.requested)
		if err != nil {
			return err
		}
		if !stored.decidesAs(read.run.answers, read.run.reasons) && !stored.unread(read.run.answers) {
			return ErrStaleCloseChecks
		}
		return nil
	}
	stored, err := s.decideFromStorage(ctx, key, read, view, false, remote, nil)
	if err != nil {
		return err
	}
	if !stored.agrees(read.run.answers) {
		return stored.stale(read.run.answers)
	}
	if !stored.passes() || read.Verified && stored.placesAFailureBeyond(read.run.failures) {
		return ErrStaleCloseChecks
	}
	if view.snapshot.Proposed == nil || !hasMergedCloseHead(view.snapshot.Proposed.Heads) {
		return nil
	}
	proposed, err := s.decideFromStorage(ctx, key, read, view, true, remote, nil)
	if err != nil {
		return err
	}
	switch {
	case proposed.agrees(stored.answers):
		return nil
	case proposed.misses.any(), proposed.unread(stored.answers):
		return proposed.stale(stored.answers)
	}
	return closeProposalNotPassing(ctx, q, key, read, proposed)
}

func (s *Server) ConfirmCloseCheckRead(ctx context.Context, q Queryer, key string, read *CloseCheckRead) (recheck bool, err error) {
	if read == nil {
		return false, ErrStaleCloseChecks
	}
	defer s.ConfirmingClose(ctx, key)()
	queries := delivery.CloseFactQueries{Edit: read.edit}
	if read.run != nil {
		queries = read.run.queries(read.edit, read.copies)
	}
	view, err := s.captureCloseView(ctx, q, key, read, queries)
	if err != nil {
		return false, err
	}
	inputs, err := view.inputsOf(key, read.Verified)
	if err != nil {
		return false, err
	}
	moves, recheck, err := s.closeBasisMoves(key, inputs, read.edit, view.closeStatement)
	if err != nil {
		return false, err
	}
	if moves {
		return false, closeBasisChanged(key)
	}
	if read.basisRefused || !read.Inputs.Equal(inputs) {
		return false, ErrStaleCloseChecks
	}
	if read.run != nil && read.Inputs.artifact != "" {
		if read.Refusal != nil {
			if err := s.confirmStoredBranches(ctx, q, read.run.live.Observed); err != nil {
				return false, err
			}
		}
		if err := s.decideCloseAgain(ctx, q, key, read, view); err != nil {
			return false, err
		}
	}
	if err := ConfirmContainingMerges(ctx, q, read.copies.containing); err != nil {
		return false, err
	}
	for repo, before := range read.Deploys {
		current, found := view.deploys[repo]
		if !found || current.err != nil || !before.stillCurrent(current.deploys) {
			return false, ErrStaleCloseChecks
		}
	}
	if read.Verified {
		for repo, before := range read.copies.defaults {
			now, err := s.Branches.MarkDefaultBranch(ctx, q, repo)
			if err != nil {
				return false, err
			}
			if read.run.live.requestOf(ctx).marks[repo].LearnedAnother(now, before.branch) {
				return false, ErrStaleCloseChecks
			}
		}
		return recheck, read.Refusal
	}
	for repo, before := range read.copies.defaults {
		branch, access := s.Branches.CachedDefaultBranch(repo)
		if before.branch != branch || before.read != access {
			return false, ErrStaleCloseChecks
		}
	}
	return recheck, read.Refusal
}

func ConfirmContainingMerges(ctx context.Context, q Queryer, read map[[2]string][]workflowstore.ContainingMerge) error {
	for key, before := range read {
		now, err := childContainingMerges(ctx, q, key[0], key[1])
		if err != nil {
			return err
		}
		if !slices.EqualFunc(before, now, func(a, b workflowstore.ContainingMerge) bool {
			return a.Pull == b.Pull && a.Head == b.Head && a.Finalized == b.Finalized && slices.Equal(a.Inputs, b.Inputs)
		}) {
			return ErrStaleCloseChecks
		}
	}
	return nil
}

func nameCheckAnswer(block, answer, reason string) string {
	if reason == "" {
		return block + " (" + answer + ")"
	}
	return block + " (" + answer + ", " + reason + ")"
}

func listCheckAnswers(named []string) string {
	const most = 10
	listed := strings.Join(named[:min(len(named), most)], ", ")
	if len(named) > most {
		listed += fmt.Sprintf(", and %d more", len(named)-most)
	}
	return listed
}

func closeChecksRefusal(key string, results IssueCheckResults) error {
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
		unpassed = append(unpassed, nameCheckAnswer(check.BlockID, stands.Answer, reason))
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
	return Errorf(code,
		"%s cannot be done%s: it has a merged pull request, and %d of the %d checks of its Verification document %s: %s. %sdispatch results --issue %s shows each one; close the issue once every check passes, or remove from its Verification document each check that no longer applies.",
		key, pending, len(unpassed), len(results.Checks), diagnosis, listCheckAnswers(unpassed), retry, key)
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

type CloseWindowCounts struct {
	Confirmed     map[string]int `json:"-" dispatch:"private"`
	stale         map[string]int
	Refusal       error `json:"-" dispatch:"private"`
	last          map[string]error
	tried, shared int
}

func NewCloseWindowCounts() *CloseWindowCounts {
	return &CloseWindowCounts{Confirmed: map[string]int{}, stale: map[string]int{}, last: map[string]error{}}
}

func (s *Server) CloseWindows(ctx context.Context, keys []string, reads map[string]*CloseCheckRead, windows int, counts *CloseWindowCounts,
	attempt func(ctx context.Context, key string, read *CloseCheckRead) error) error {
	due := func(key string) bool {
		at := counts.Confirmed[key]
		return at == 0 || at < counts.shared
	}
	ctx = WithCloseRequest(ctx)
	request := closeSharedOf(ctx)
	for slices.ContainsFunc(keys, due) {
		for _, key := range keys {
			if !due(key) {
				continue
			}
			if counts.stale[key] == windows {
				if counts.Refusal != nil {
					return counts.Refusal
				}
				return CloseChecksChanged(key, counts.last[key])
			}
			counts.tried++
			request.storedShared = false
			err := attempt(ctx, key, reads[key])
			if request.storedShared {
				counts.shared = counts.tried
			}
			switch {
			case errors.Is(err, ErrStaleCloseChecks):
				if refused := FenceRefusal(ctx); refused != nil {
					return refused
				}
				request.answersOf(key).startAttempt()
				if read := reads[key]; counts.Refusal != nil && read != nil && read.Refusal != nil {
					counts.Refusal = read.Refusal
				}
				reads[key], counts.Confirmed[key] = nil, 0
				counts.stale[key]++
				counts.last[key] = err
			case err != nil:
				return err
			default:
				counts.Confirmed[key] = counts.tried
			}
		}
	}
	return nil
}

func (change StatusChange) ClosingSteps(named string, steps []StatusChangeStep) iter.Seq2[string, *delivery.CloseBasisEdit] {
	return func(yield func(string, *delivery.CloseBasisEdit) bool) {
		for _, step := range steps {
			if !step.Closes() {
				continue
			}
			var edit *delivery.CloseBasisEdit
			if step.Key == named {
				edit = change.CloseEdit
			}
			if !yield(step.Key, edit) {
				return
			}
		}
	}
}
