package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ResultsFacts is the results read in its store-only form, as the writers of the facts a results
// answer rests on use it: the GitHub intake, the result write, the history fill and the delivery
// reconcile. It reads what both results routes read, and in place of the one GitHub read a results
// read may make, of a missing comparison of two fixed commits, it reports that comparison missing
// too. With no GitHub App in deps it reports no fact missing, since none could be read.
type ResultsFacts struct{ s *server }

// NewResultsFacts reads through deps: its store, its Docs, its Attributor and Events, and its
// GitHub App for the reads Settle makes.
func NewResultsFacts(deps Deps) *ResultsFacts {
	return &ResultsFacts{s: &server{deps: deps}}
}

// Missing is the facts the store does not hold that issueKey's results answer rests on, each once,
// in the order the read meets them, with pending, where it is not nil, read as a result its check
// already holds. A fact a writer stored unread (delivery.StoreUnread) is among them where
// includeUnread is set, and left out otherwise.
func (f *ResultsFacts) Missing(ctx context.Context, issueKey string, pending *displaymodel.CheckResult, includeUnread bool) ([]delivery.MissingFact, error) {
	missed, err := f.s.missingResultsFacts(ctx, issueKey, pending)
	if err != nil {
		return nil, err
	}
	facts := make([]delivery.MissingFact, 0, len(missed))
	for _, held := range missed {
		if includeUnread || !held.unread {
			facts = append(facts, held.fact)
		}
	}
	return facts, nil
}

// Settle reads from GitHub each fact Missing reports for issueKey and stores its answer, then asks
// Missing again, for at most delivery.SettleRounds rounds, so a fact an answer exposes, such as the
// merge hold of a commit a branch was found to hold, is read in a later round. Each fact is read
// once a settle, within reads: once reads are spent, the facts left of the round are stored unread
// (delivery.UnreadReadBound) and the settle ends. A read GitHub refuses is counted, and Resolve
// stores the refusal in the fact's home (delivery.ReadRefused); a permit refused
// (delivery.ErrSendAllowanceSpent) ends the settle with
// that error and stores nothing for its fact; any other failed read ends it with the error under
// policy.RefuseOnFailure, and is stored unread (delivery.UnreadReadFailed) under policy.FailedBy
// otherwise. A fact already stored unread is read again only under policy.RefuseOnFailure, and
// otherwise counts as unread. Complete is that the store then lacks no fact and nothing is unread.
func (f *ResultsFacts) Settle(ctx context.Context, issueKey string, policy delivery.SettlePolicy, reads *delivery.ReadCap) (delivery.SettleOutcome, error) {
	return f.settleWith(ctx, issueKey, nil, nil, policy, reads)
}

func (f *ResultsFacts) settleWith(
	ctx context.Context, issueKey string, pending *displaymodel.CheckResult, skip func(delivery.MissingFact) bool,
	policy delivery.SettlePolicy, reads *delivery.ReadCap,
) (delivery.SettleOutcome, error) {
	var outcome delivery.SettleOutcome
	reader := f.s.factReads()
	if reader.GitHub == nil {
		outcome.Complete = true
		return outcome, nil
	}
	readCtx := ctx
	if delivery.ReadIDOf(ctx) == "" {
		readCtx = delivery.WithReadID(ctx, policy.FailedBy)
	}
	if policy.Permit != nil {
		readCtx = githubapp.WithRESTRequestPermit(readCtx, policy.Permit)
	}
	tried := map[delivery.MissingFact]bool{}
	left := func() (untried []missedFact, complete bool, err error) {
		missed, err := f.s.missingResultsFacts(ctx, issueKey, pending)
		missed = slices.DeleteFunc(missed, func(held missedFact) bool { return skip != nil && skip(held.fact) })
		complete = len(missed) == 0 && outcome.Unread == 0
		return slices.DeleteFunc(missed, func(held missedFact) bool { return tried[held.fact] }), complete, err
	}
	for range delivery.SettleRounds {
		missed, complete, err := left()
		if err != nil {
			return outcome, err
		}
		if len(missed) == 0 {
			outcome.Complete = complete
			return outcome, nil
		}
		for index, held := range missed {
			tried[held.fact] = true
			if held.unread && !policy.RefuseOnFailure {
				outcome.Unread++
				continue
			}
			if !reads.Take() {
				return outcome, f.s.storeBound(ctx, missed[index:], policy, &outcome)
			}
			sharedDefaultBranch := held.fact.Kind == delivery.FactDefaultBranch && policy.Writer == resultWriteWriter
			var storedUnread bool
			var err error
			if sharedDefaultBranch {
				storedUnread, err = f.s.settleResultDefaultBranch(readCtx, reader, held.fact, policy.FailedBy)
			} else {
				err = reader.Resolve(readCtx, held.fact)
			}
			switch {
			case err == nil:
				outcome.Resolved++
			case errors.Is(err, delivery.ErrSendAllowanceSpent):
				return outcome, err
			case errors.Is(err, delivery.ErrFactRefused):
				outcome.Refused++
			case policy.RefuseOnFailure || sharedDefaultBranch && !storedUnread:
				return outcome, err
			case storedUnread:
				outcome.Unread++
			default:
				if stored := delivery.StoreUnread(ctx, f.s.deps.Store.Pool, held.fact, delivery.UnreadReadFailed, policy.FailedBy, err); stored != nil {
					return outcome, stored
				}
				outcome.Unread++
			}
		}
	}
	_, complete, err := left()
	outcome.Complete = err == nil && complete
	return outcome, err
}

func (s *server) storeBound(ctx context.Context, missed []missedFact, policy delivery.SettlePolicy, outcome *delivery.SettleOutcome) error {
	for _, held := range missed {
		if !held.unread {
			if err := delivery.StoreUnread(ctx, s.deps.Store.Pool, held.fact, delivery.UnreadReadBound, policy.FailedBy, nil); err != nil {
				return err
			}
		}
		outcome.Unread++
	}
	return nil
}

func (s *server) factReads() *delivery.FactReads {
	return &delivery.FactReads{
		Pool: s.deps.Store.Pool, GitHub: s.deps.resultsGitHub(), Attributor: s.deps.Attributor, Events: s.deps.Events, Clock: s.deps.Clock,
	}
}

func (s *server) missingResultsFacts(ctx context.Context, issueKey string, pending *displaymodel.CheckResult) ([]missedFact, error) {
	if s.deps.resultsGitHub() == nil {
		return nil, nil
	}
	artifact, held, repo, err := s.verificationDocumentOfRead(ctx, issueKey)
	if err != nil || !held {
		return nil, err
	}
	pool := s.deps.Store.Pool
	var checks []displaymodel.CheckBlock
	if pending == nil {
		checks, err = checkBlocksOf(ctx, pool, s.deps.Docs, artifact, nil)
	} else {
		checks, err = savedChecksForResultWrite(ctx, pool, artifact)
	}
	if err != nil {
		return nil, err
	}
	recorded, err := loadCheckResults(ctx, pool, artifact.ID)
	if err != nil {
		return nil, err
	}
	for index := range checks {
		results := recorded[checks[index].BlockID]
		if pending != nil && pending.CheckBlockID == checks[index].BlockID {
			results = append([]displaymodel.CheckResult{*pending}, results...)
		}
		checks[index].Results = results
	}
	reader := newComparisonReader(ctx, s, noCommitNamed, map[string]repositoryAnswer{issueKey: repo}, slog.New(slog.DiscardHandler))
	reader.learn(ctx, checks)
	for index := range checks {
		if err := reader.answer(ctx, &checks[index]); err != nil {
			return nil, err
		}
	}
	return reader.missing, nil
}

// A result write settles facts against saved check words. Reading the live document here would
// reread a check outside the access-checked retry that runs when the resolved words move.
func savedChecksForResultWrite(ctx context.Context, q queryer, artifact model.Artifact) ([]displaymodel.CheckBlock, error) {
	version, err := approvedVerificationVersion(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		version, err = settledVersionNumber(ctx, q, artifact.ID)
		if err != nil || version == 0 {
			return nil, err
		}
	}
	checks, err := approvedCheckBlocks(ctx, q, artifact.ID, version, "", nil)
	if err != nil {
		return nil, err
	}
	addressChecks(checks, artifact)
	return checks, nil
}

// storedHoldsUnread is the unread row a writer left for whether commit holds merge in repo
// (commit_holds_unread), and whether it is a stale refusal: one stored before the repository's
// default branch's stored tip was observed, so the repository has moved and GitHub may answer now.
func storedHoldsUnread(ctx context.Context, q store.Queryer, repo, commit, merge string) (unread delivery.EarlierRead, stale, found bool, err error) {
	var reason string
	var refusal, failure, by *string
	var at time.Time
	err = q.QueryRow(ctx, `
		select unread.unread_reason, unread.refusal, unread.failure, unread.failed_by, unread.failed_at,
			unread.unread_reason = 'read_refused' and exists (
				select from repository_default_branches d
				join branch_tips t on t.repo = d.repo and t.branch = d.branch
				where d.repo = unread.repo and t.observed_at > unread.failed_at
			)
		from commit_holds_unread unread
		where unread.repo = lower($1) and unread.commit_sha = $2 and unread.merge_sha = $3
	`, repo, commit, merge).Scan(&reason, &refusal, &failure, &by, &at, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return delivery.EarlierRead{}, false, false, nil
	}
	if err != nil {
		return delivery.EarlierRead{}, false, false, fmt.Errorf("read whether a writer left %s@%s holding %s unread: %w", repo, commit, merge, err)
	}
	return storedUnreadRow(reason, refusal, failure, by, at), stale, true, nil
}

// storedUnreadRow is the EarlierRead of a fact's unread row: why it is unread, what a refusal
// proves (read only beside delivery.ReadRefused, since an earlier build may leave a refusal on a
// row it later stored unread), the failure, its writer and when.
func storedUnreadRow(reason string, refusal, failure, by *string, at time.Time) delivery.EarlierRead {
	unread := delivery.EarlierRead{At: at, Reason: delivery.UnreadReason(reason)}
	if refusal != nil && unread.Reason == delivery.ReadRefused {
		unread.Refusal = *refusal
	}
	if by != nil {
		unread.By = *by
	}
	if failure != nil {
		unread.Cause = *failure
	}
	return unread
}

func storedPullRequestMergeUnread(ctx context.Context, q store.Queryer, repo string, number int) (delivery.EarlierRead, bool, error) {
	var reason string
	var refusal, failure, by *string
	var at time.Time
	err := q.QueryRow(ctx, `
		select unread_reason, refusal, failure, failed_by, failed_at from pull_request_merge_unread
		where repo = lower($1) and number = $2
	`, repo, number).Scan(&reason, &refusal, &failure, &by, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return delivery.EarlierRead{}, false, nil
	}
	if err != nil {
		return delivery.EarlierRead{}, false, fmt.Errorf("read whether a writer left the merge state of %s#%d unread: %w", repo, number, err)
	}
	return storedUnreadRow(reason, refusal, failure, by, at), true, nil
}
