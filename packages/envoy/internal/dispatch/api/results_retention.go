package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// results_retention.go is the check-result retention (dispatch://INFRA-7337): the pass of the
// maintenance loop (maintenancePass) that bounds check_results, a table every `dispatch result`
// adds a row to and nothing else removed one from. It deletes a result when all of these hold, and
// keeps it otherwise:
//
//  1. its check's issue (check_issue_key) and its recording issue (issue_key) are both done, each
//     closed at least retentionPeriod ago by the database's clock;
//  2. the `when` its result.recorded event recorded (the event at issue_key = check_issue_key,
//     seq = event_seq) is exactly before_merge: an after_merge or default_branch result, and one
//     whose event is missing or names no `when`, is kept whatever its age;
//  3. its commit is the head of no pull request that is open or merged, in any repository and for
//     any issue, and Dispatch knows it rather than merely holding no row: this pass read GitHub's
//     pull requests of the commit in the repository the results read takes it to be of, and
//     that read answered whole on its one page (delivery.CommitPulls.Complete, Pages 1), storing
//     each pull request it named, and the repository's default branch moved only forward around
//     the pass's reads and does not carry the commit (delivery.DefaultBranchBracket), so GitHub's
//     list named every open and merged pull request that holds it;
//  4. a newer result of the same check (check_artifact_id, check_block_id) and role exists, by
//     (created_at, id); the empty role is a role.
//
// So every result at a merged head is kept, and each check's pass_stands at a merged head answers
// as before; each check's newest result for each role is kept, so whether a check has a result
// (docs/ci_check.go) answers as before; and no open issue's result is touched, so the live
// subjects of open issues (delivery/deploys.go) answer as before. A deleted result's retraction
// row goes with it (check_result_retractions cascades), and the retraction route reads the result
// again under the owner lock this pass deletes under (results_retract.go).
//
// Each pass has two parts. The first holds no transaction, since it calls GitHub
// (packages/envoy/AGENTS.md): it picks the issues to judge, their candidate results (clauses 1, 2
// and 4), and the (repository, commit) pair each candidate's read is made in, and reads GitHub for
// at most retentionPairs pairs of at most retentionRepositories repositories. The second is one
// transaction under a statement timeout that takes the owner locks of the judged issues and the
// recording issues of their results, judges each candidate again as the rows then stand, deletes
// at most retentionBatch results, writes the held pairs and moves the cursor.
//
// A pass judges at most retentionHeldIssues held issues (check_results_retention_held), oldest
// held_at first and a never-read pair first among them, and then at most retentionFreshIssues done
// issues after the cursor in (closed_at, key) order (issues_done_closed), so neither kind of work
// starves the other. A candidate kept for a reason that can change, an open pull request's head
// (open_pull_request) or a pair no read has answered whole yet (github_unanswered), holds its pair
// so a later pass judges it again; every pair a pass leaves unread, the ones past its bounds
// among them, is held, so no pair is lost between passes or across a restart. A pair whose
// answer keeps its results for good is not held: a commit the default branch carries, and one
// GitHub answered whole over more than one page, which proves no absence (GitHub numbers the
// pages, so a pull request that closes between two page reads moves each one after it up a page)
// and does not shrink back to one page; each later run reads it again within its bounds. A held pair goes
// once its issue holds neither such a result nor one the rule deletes there. The cursor moves past
// an issue once the pass has deleted all the rule deletes there, held or not.
//
// A run walks the order from its start. It ends at the first pass at which the cursor has no done
// issue left that closed retentionPeriod before, and every pair held for GitHub has had one read
// in the run, whatever GitHub answered: a pair that can never answer whole (an issue with no
// repository, a commit GitHub answers 422 for) is read once and stays held, so it does not keep
// the run from ending. The first run's end is logged once (retentionFirstRunEndedLine), and the
// first pass at least retentionRunInterval after a run's start, once it has ended, starts the next
// run from the start of the order: a result made deletable after its issue was judged (a newer
// result recorded on the closed issue later) is that run's.

// retentionPeriod is how long after both its issues closed a result is kept whatever it is: the
// retro, the merge and the production check read results within hours of the close.
const retentionPeriod = "7 days"

// retentionRunInterval is the least time between the starts of two runs.
const retentionRunInterval = "24 hours"

// The bounds of one pass, each overridden by its field of the server's retentionTestBounds, which
// only a test sets.
const (
	// retentionBatch is the most results one pass deletes.
	retentionBatch = 1000
	// retentionHeldIssues is the most held issues one pass judges again.
	retentionHeldIssues = 25
	// retentionFreshIssues is the most done issues after the cursor one pass judges.
	retentionFreshIssues = 50
	// retentionPairs is the most (repository, commit) pairs one pass reads GitHub for: one
	// pull-request read and one compare read each.
	retentionPairs = 10
	// retentionRepositories is the most repositories one pass reads: two reads of each one's
	// default branch name, two of its tip and one compare read.
	retentionRepositories = 3
	// retentionStatementTimeout bounds each statement of the pass's transaction.
	retentionStatementTimeout = 10 * time.Second
)

// Held reasons (check_results_retention_held.reason).
const (
	heldOpenPullRequest  = "open_pull_request"
	heldGitHubUnanswered = "github_unanswered"
)

// retentionPassLine is the line each pass that deletes, holds or reads GitHub logs, and
// retentionFirstRunEndedLine the line the pass that ends the first run logs, once ever, which the
// production check finds in Cloud Logging.
const (
	retentionPassLine          = "dispatch: check result retention pass"
	retentionFirstRunEndedLine = "dispatch: check result retention finished its first complete run"
)

// retentionCandidateClauses are clauses 1, 2 and 4 of the rule over a result r of the check
// issue ci, recorded by the issue ri: both done retentionPeriod ago, the `when` of r's
// result.recorded event exactly before_merge (events' (issue_key, seq) key), and a newer result of
// r's check and role (check_results_check).
const retentionCandidateClauses = `
       ci.status = 'done' and ci.closed_at <= now() - interval '` + retentionPeriod + `'
   and ri.status = 'done' and ri.closed_at <= now() - interval '` + retentionPeriod + `'
   and exists (
     select 1 from public.events e
      where e.issue_key = r.check_issue_key and e.seq = r.event_seq and e.payload ->> 'when' = 'before_merge')
   and exists (
     select 1 from public.check_results n
      where n.check_artifact_id = r.check_artifact_id and n.check_block_id = r.check_block_id
        and n.role = r.role and (n.created_at, n.id) > (r.created_at, r.id))`

// retentionCandidates is the read of the candidate results of a set of check issues
// (retentionCandidateClauses). It reaches a check issue's results through its documents
// (artifacts_issue_key) and the check's index (check_results_check).
const retentionCandidates = `
select r.id, r.check_issue_key, r.issue_key, r.commit_sha, r.commit_repo
  from public.issues ci
  join public.artifacts a on a.issue_key = ci.key
  join public.check_results r on r.check_artifact_id = a.id and r.check_issue_key = ci.key
  join public.issues ri on ri.key = r.issue_key
 where ci.key = any($1::text[]) and ` + retentionCandidateClauses + `
 order by r.check_issue_key, r.created_at, r.id`

// retentionResultsHeld is how many candidate results the pairs held for GitHub keep: the results
// the first run's end leaves stored because GitHub never answered whole for their pair.
const retentionResultsHeld = `
select count(distinct r.id)
  from public.check_results_retention_held h
  join public.issues ci on ci.key = h.issue_key
  join public.artifacts a on a.issue_key = ci.key
  join public.check_results r on r.check_artifact_id = a.id and r.check_issue_key = ci.key and r.commit_sha = h.commit_sha
  join public.issues ri on ri.key = r.issue_key
 where h.reason = '` + heldGitHubUnanswered + `' and ` + retentionCandidateClauses

// retentionCandidate is one candidate result: what the pass needs to find its pair and lock its
// owners.
type retentionCandidate struct {
	id, checkIssue, recordingIssue, commit string
	commitRepo                             *string
}

// retentionPair is a (repository, commit) pair GitHub is read for: the repository under its
// canonical name in lower case, "" where the result's repository resolves to none.
type retentionPair struct {
	repo, commit string
}

// retentionIssue is a done issue after the cursor, in the walk's order.
type retentionIssue struct {
	key      string
	closedAt time.Time
}

// retentionRun is the cursor row as a pass reads it.
type retentionRun struct {
	cursor       *retentionIssue
	startedAt    time.Time
	ended        bool
	firstRunDone bool
}

// retentionCounts are one pass's counts, which its line logs and the run's totals add up.
type retentionCounts struct {
	issuesJudged, resultsDeleted, pairsHeld, pairsRead, pairsIncomplete int
}

// retentionHold is one held pair the transaction writes: its reason, and whether this pass read
// GitHub for it.
type retentionHold struct {
	reason string
	read   bool
}

// retentionBounds are the pass's bounds as this server holds them: the constants above, or a
// test's.
type retentionBounds struct {
	batch, heldIssues, freshIssues, pairs, repositories int
}

func (s *server) retentionBoundsNow() retentionBounds {
	return retentionBounds{
		batch:        cmp.Or(s.retentionTestBounds.batch, retentionBatch),
		heldIssues:   cmp.Or(s.retentionTestBounds.heldIssues, retentionHeldIssues),
		freshIssues:  cmp.Or(s.retentionTestBounds.freshIssues, retentionFreshIssues),
		pairs:        cmp.Or(s.retentionTestBounds.pairs, retentionPairs),
		repositories: cmp.Or(s.retentionTestBounds.repositories, retentionRepositories),
	}
}

// retentionRunEnd is what the pass that ends the first run logs: the run's start and totals, and
// the results the pairs held for GitHub still keep.
type retentionRunEnd struct {
	startedAt   time.Time
	totals      retentionCounts
	resultsHeld int64
}

// retainCheckResults is one pass of the check-result retention, logging to logger. It answers the
// pass's failure; a pass whose transaction fails deletes, holds and moves nothing, and logs
// nothing of a run's end.
func (s *server) retainCheckResults(ctx context.Context, logger *slog.Logger) error {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil
	}
	pool := s.deps.Store.Pool
	bounds := s.retentionBoundsNow()
	run, err := startRetentionRun(ctx, pool)
	if err != nil {
		return err
	}
	held, err := heldRetentionIssues(ctx, pool, bounds.heldIssues)
	if err != nil {
		return err
	}
	fresh, err := freshRetentionIssues(ctx, pool, run.cursor, bounds.freshIssues)
	if err != nil {
		return err
	}
	judged := slices.Clone(held)
	for _, issue := range fresh {
		if !slices.Contains(judged, issue.key) {
			judged = append(judged, issue.key)
		}
	}

	// Part one, holding no transaction: the candidates, their pairs, and GitHub's answers.
	var candidates []retentionCandidate
	var answers retentionAnswers
	if len(judged) > 0 {
		if candidates, err = readRetentionCandidates(ctx, pool, judged); err != nil {
			return err
		}
		repos := map[string]repositoryAnswer{}
		seen := map[retentionPair]bool{}
		var pairs []retentionPair
		for _, candidate := range candidates {
			pair := s.retentionPairOf(ctx, pool, repos, candidate)
			if !seen[pair] {
				seen[pair] = true
				pairs = append(pairs, pair)
			}
		}
		toRead, err := s.retentionReadOrder(ctx, pool, judged, pairs, bounds)
		if err != nil {
			return err
		}
		answers = s.readRetentionPairs(ctx, pool, toRead, logger)
		for _, pair := range pairs {
			// A pair whose repository resolves to no name was read by resolving it again, and so,
			// on a server with no GitHub App, was every pair: nothing more can answer for it.
			if pair.repo == "" || s.deps.GitHub == nil {
				answers.read[pair] = true
			}
		}
	}
	var counts retentionCounts
	counts.pairsRead = len(answers.read)
	for pair := range answers.read {
		if !answers.off[pair] && !answers.settled[pair] {
			counts.pairsIncomplete++
		}
	}

	// Part two: one transaction.
	end, err := s.judgeRetention(ctx, run, judged, fresh, candidates, answers, bounds, &counts)
	if err != nil {
		return err
	}
	if counts.resultsDeleted > 0 || counts.pairsHeld > 0 || counts.pairsRead > 0 {
		logger.Info(retentionPassLine,
			"issues_judged", counts.issuesJudged, "results_deleted", counts.resultsDeleted,
			"pairs_held", counts.pairsHeld, "pairs_read", counts.pairsRead, "pairs_incomplete", counts.pairsIncomplete)
	}
	if end != nil {
		logger.Info(retentionFirstRunEndedLine,
			"started_at", end.startedAt, "issues_judged", end.totals.issuesJudged,
			"results_deleted", end.totals.resultsDeleted, "pairs_held", end.totals.pairsHeld,
			"pairs_read", end.totals.pairsRead, "pairs_incomplete", end.totals.pairsIncomplete,
			"results_held", end.resultsHeld)
	}
	return nil
}

// startRetentionRun reads the cursor row, starting a run first where none has started, or where
// the last one ended and started at least retentionRunInterval ago: the cursor goes back to the
// start of the order and the run's totals to zero.
func startRetentionRun(ctx context.Context, pool *store.Pool) (retentionRun, error) {
	if _, err := pool.Exec(ctx, `
		update public.check_results_retention
		   set run_started_at = now(), run_ended_at = null, cursor_closed_at = null, cursor_issue_key = null,
		       issues_judged = 0, results_deleted = 0, pairs_held = 0, pairs_read = 0, pairs_incomplete = 0
		 where run_started_at is null
		    or (run_ended_at is not null and run_started_at <= now() - interval '`+retentionRunInterval+`')`); err != nil {
		return retentionRun{}, fmt.Errorf("start a check result retention run: %w", err)
	}
	var run retentionRun
	var closedAt *time.Time
	var issueKey *string
	if err := pool.QueryRow(ctx, `
		select cursor_closed_at, cursor_issue_key, run_started_at, run_ended_at is not null, first_run_ended_at is not null
		  from public.check_results_retention`).Scan(&closedAt, &issueKey, &run.startedAt, &run.ended, &run.firstRunDone); err != nil {
		return retentionRun{}, fmt.Errorf("read the check result retention cursor: %w", err)
	}
	if closedAt != nil && issueKey != nil {
		run.cursor = &retentionIssue{key: *issueKey, closedAt: *closedAt}
	}
	return run, nil
}

// heldRetentionIssues is the held issues the pass judges again, at most limit: a never-read pair
// first, then the oldest held_at.
func heldRetentionIssues(ctx context.Context, pool *store.Pool, limit int) ([]string, error) {
	rows, err := pool.Query(ctx, `
		select issue_key from public.check_results_retention_held
		 group by issue_key
		 order by bool_or(read_at is null) desc, min(held_at), issue_key
		 limit $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("read the held issues of the check result retention: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// retentionFreshIssuesSQL is the read of the done issues after the cursor ($1, $2, null at the
// start of the order) that closed retentionPeriod ago, at most $3, through issues_done_closed.
const retentionFreshIssuesSQL = `
select key, closed_at from public.issues
 where status = 'done' and closed_at <= now() - interval '` + retentionPeriod + `'
   and (closed_at, key) > (coalesce($1::timestamptz, '-infinity'), coalesce($2::text, ''))
 order by closed_at, key
 limit $3`

// retentionRunEndsSQL reads whether the run in progress ends at this pass, and whether it is the
// first run: no done issue after the cursor closed retentionPeriod ago (issues_done_closed), and
// every pair held for GitHub was read at or after the run's start.
const retentionRunEndsSQL = `
select c.run_ended_at is null
   and not exists (
         select 1 from public.issues i
          where i.status = 'done' and i.closed_at <= now() - interval '` + retentionPeriod + `'
            and (i.closed_at, i.key) > (coalesce(c.cursor_closed_at, '-infinity'), coalesce(c.cursor_issue_key, '')))
   and not exists (
         select 1 from public.check_results_retention_held h
          where h.reason = '` + heldGitHubUnanswered + `' and (h.read_at is null or h.read_at < c.run_started_at)),
       c.first_run_ended_at is null
  from public.check_results_retention c`

// freshRetentionIssues is the done issues after cursor that closed retentionPeriod ago, in
// (closed_at, key) order, at most limit (issues_done_closed).
func freshRetentionIssues(ctx context.Context, pool *store.Pool, cursor *retentionIssue, limit int) ([]retentionIssue, error) {
	var closedAt *time.Time
	var key *string
	if cursor != nil {
		closedAt, key = &cursor.closedAt, &cursor.key
	}
	rows, err := pool.Query(ctx, retentionFreshIssuesSQL, closedAt, key, limit)
	if err != nil {
		return nil, fmt.Errorf("read the done issues after the check result retention's cursor: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (retentionIssue, error) {
		var issue retentionIssue
		err := row.Scan(&issue.key, &issue.closedAt)
		return issue, err
	})
}

// readRetentionCandidates is the candidate results of the issues (retentionCandidates).
func readRetentionCandidates(ctx context.Context, q refs.Queryer, issues []string) ([]retentionCandidate, error) {
	rows, err := q.Query(ctx, retentionCandidates, issues)
	if err != nil {
		return nil, fmt.Errorf("read the candidate results of the check result retention: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (retentionCandidate, error) {
		var candidate retentionCandidate
		err := row.Scan(&candidate.id, &candidate.checkIssue, &candidate.recordingIssue, &candidate.commit, &candidate.commitRepo)
		return candidate, err
	})
}

// retentionPairOf is the pair candidate's read is made in: the repository the results read takes
// its commit to be of (resultRepository), whether or not the App can read it, in lower case; ""
// where it resolves to none, or the resolve did not answer, which the next pass resolves again.
// repos is the caller's memo of each check issue's resolve, which reads through q.
func (s *server) retentionPairOf(ctx context.Context, q refs.Queryer, repos map[string]repositoryAnswer, candidate retentionCandidate) retentionPair {
	repo := s.resultRepository(ctx, q, repos, candidate.checkIssue, candidate.commitRepo)
	return retentionPair{repo: strings.ToLower(repo), commit: candidate.commit}
}

// retentionReadOrder is the pairs this pass reads GitHub for, in order, at most bounds.pairs of at
// most bounds.repositories repositories: the pairs no stored head of an open or merged pull
// request settles already, and that no commit_pull_reads row whose moment has not passed holds
// off. A held pair never read comes first, so a run's every pair is read; then the pairs held by
// no row, in the walk's order; then the held pairs read before, the longest unread first. A pair
// GitHub can never answer whole for (a commit it answers 422 for, a repository the App cannot
// read) stays held, so it is read again in turn, and it never takes a fresh issue's read. A pair
// whose repository resolves to none is never asked of GitHub.
func (s *server) retentionReadOrder(
	ctx context.Context, pool *store.Pool, judged []string, ordered []retentionPair, bounds retentionBounds,
) ([]retentionPair, error) {
	if s.deps.GitHub == nil || len(ordered) == 0 {
		return nil, nil
	}
	repos := make([]string, len(ordered))
	commits := make([]string, len(ordered))
	for i, pair := range ordered {
		repos[i], commits[i] = pair.repo, pair.commit
	}
	rows, err := pool.Query(ctx, `
		with pairs as (select * from unnest($1::text[], $2::text[]) with ordinality as p(repo, sha, place))
		select p.repo, p.sha
		  from pairs p
		  left join public.check_results_retention_held h
		    on h.issue_key = any($3::text[]) and h.repository = p.repo and h.commit_sha = p.sha
		 where p.repo <> ''
		   and not exists (select 1 from public.pull_request_heads ph
		                    where ph.head_sha = p.sha and (ph.state = 'open' or (ph.state = 'merged' and not $4)))
		   and not exists (select 1 from public.commit_pull_reads c
		                    where lower(c.repo) = p.repo and c.sha = p.sha and c.not_before > now())
		 group by p.repo, p.sha, p.place
		 order by case when bool_or(h.issue_key is not null and h.read_at is null) then 0
		               when bool_and(h.issue_key is null) then 1 else 2 end,
		          min(h.read_at) nulls first, min(h.held_at) nulls last, p.place`, repos, commits, judged, s.retentionDeletesMergedHeads)
	if err != nil {
		return nil, fmt.Errorf("order the pairs the check result retention reads: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (retentionPair, error) {
		var pair retentionPair
		err := row.Scan(&pair.repo, &pair.commit)
		return pair, err
	})
	if err != nil {
		return nil, fmt.Errorf("order the pairs the check result retention reads: %w", err)
	}
	var chosen []retentionPair
	var chosenRepos []string
	for _, pair := range candidates {
		if len(chosen) == bounds.pairs {
			break
		}
		if !slices.Contains(chosenRepos, pair.repo) {
			if len(chosenRepos) == bounds.repositories {
				continue
			}
			chosenRepos = append(chosenRepos, pair.repo)
		}
		chosen = append(chosen, pair)
	}
	return chosen, nil
}

// retentionAnswers is what one pass's reads of GitHub answered: the pairs read, a repository the
// App cannot read included (its bracket's first read is that pair's read); of them, the pairs
// whose read answered whole on one page and whose commit was off the default branch (off), which
// the rule deletes the results of; and the pairs whose answer keeps their results for good, which
// no pair needs held for (settled): GitHub answered whole over more than one page, which proves
// no absence and does not shrink back to one page, or the default branch carries the commit.
type retentionAnswers struct {
	read, off, settled map[retentionPair]bool
}

// readRetentionPairs reads GitHub for each pair, repository by repository: the default branch's
// name and tip before the repository's first pull-request read and after its last
// (delivery.DefaultBranchBracket), each pair's pull requests between them, stored as the results
// read stores them (delivery.Attributor.ReadCommitPulls, StoreCommitPulls), and each pair's
// compare read. Each read that fails is logged to logger, the pass's own.
func (s *server) readRetentionPairs(ctx context.Context, pool *store.Pool, pairs []retentionPair, logger *slog.Logger) retentionAnswers {
	answers := retentionAnswers{read: map[retentionPair]bool{}, off: map[retentionPair]bool{}, settled: map[retentionPair]bool{}}
	byRepo := map[string][]retentionPair{}
	var repos []string
	for _, pair := range pairs {
		if _, seen := byRepo[pair.repo]; !seen {
			repos = append(repos, pair.repo)
		}
		byRepo[pair.repo] = append(byRepo[pair.repo], pair)
	}
	for _, repo := range repos {
		bracket := delivery.OpenDefaultBranchBracket(ctx, s.deps.GitHub, repo)
		opened := bracket.Err() == nil
		complete := map[retentionPair]bool{}
		for _, pair := range byRepo[repo] {
			answers.read[pair] = true
			if !opened {
				continue
			}
			now := s.resultsNow()
			pulls, err := s.deps.Attributor.ReadCommitPulls(ctx, pool, s.deps.GitHub, repo, pair.commit, now)
			if _, storeErr := delivery.StoreCommitPulls(ctx, pool, s.deps.Events, pulls); err == nil {
				err = storeErr
			}
			if err != nil {
				logger.Info("dispatch: the check result retention read no whole answer for a commit",
					"repo", repo, "commit", pair.commit, "error", err)
				continue
			}
			if pulls.Complete && pulls.Pages > 1 {
				answers.settled[pair] = true
				continue
			}
			if pulls.Complete && pulls.Pages == 1 {
				complete[pair] = true
			}
		}
		if !opened {
			logger.Info("dispatch: the check result retention could not read a repository's default branch",
				"repo", repo, "error", bracket.Err())
			continue
		}
		// Close's reads serve only the commits the loop below places against the default branch.
		if len(complete) == 0 {
			continue
		}
		bracket.Close(ctx)
		for _, pair := range byRepo[repo] {
			if !complete[pair] {
				continue
			}
			answer, err := bracket.Commit(ctx, pair.commit)
			if err != nil {
				logger.Info("dispatch: the check result retention could not place a commit against the default branch",
					"repo", repo, "commit", pair.commit, "error", err)
			}
			answers.off[pair] = answer == delivery.OffDefaultBranch
			answers.settled[pair] = answer == delivery.OnDefaultBranch
		}
	}
	return answers
}

// judgeRetention is the pass's transaction: under the owner locks of the judged issues and the
// recording issues of their candidates, read (part one's candidates) and read again under those
// locks, it judges each candidate again as the rows then stand, deletes at most bounds.batch
// results, writes and removes the held pairs, moves the cursor past each fresh issue it has
// finished, adds counts to the run's totals, and ends the run where its invariant holds. It fills
// counts in, and answers the first run's end where this pass ended it.
func (s *server) judgeRetention(
	ctx context.Context, run retentionRun, judged []string, fresh []retentionIssue, read []retentionCandidate,
	answers retentionAnswers, bounds retentionBounds, counts *retentionCounts,
) (*retentionRunEnd, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", retentionStatementTimeout.Milliseconds())); err != nil {
		return nil, fmt.Errorf("bound the check result retention's statements: %w", err)
	}
	if len(judged) > 0 {
		if err := s.judgeRetentionIssues(ctx, tx, run, judged, fresh, read, answers, bounds, counts); err != nil {
			return nil, err
		}
	}
	// A pass that counted nothing adds nothing to the run's totals, so it writes no row for them.
	if *counts != (retentionCounts{}) {
		if _, err := tx.Exec(ctx, `
			update public.check_results_retention
			   set issues_judged = issues_judged + $1, results_deleted = results_deleted + $2,
			       pairs_held = pairs_held + $3, pairs_read = pairs_read + $4, pairs_incomplete = pairs_incomplete + $5`,
			counts.issuesJudged, counts.resultsDeleted, counts.pairsHeld, counts.pairsRead, counts.pairsIncomplete); err != nil {
			return nil, fmt.Errorf("add to the check result retention run's totals: %w", err)
		}
	}
	end, err := endRetentionRun(ctx, tx)
	if err != nil {
		return nil, err
	}
	if s.retentionBeforeCommit != nil {
		if err := s.retentionBeforeCommit(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the check result retention's pass: %w", err)
	}
	return end, nil
}

// judgeRetentionIssues judges the issues in tx, as judgeRetention says: it locks the judged issues
// and the recording issues of read, part one's candidates, and judges only the candidates it reads
// under those locks.
func (s *server) judgeRetentionIssues(
	ctx context.Context, tx pgx.Tx, run retentionRun, judged []string, fresh []retentionIssue, read []retentionCandidate,
	answers retentionAnswers, bounds retentionBounds, counts *retentionCounts,
) error {
	owners := make([]store.Owner, 0, len(judged)+len(read))
	for _, key := range judged {
		owners = append(owners, store.IssueOwner(key))
	}
	for _, candidate := range read {
		owners = append(owners, store.IssueOwner(candidate.recordingIssue))
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return fmt.Errorf("lock the owners the check result retention judges: %w", err)
	}
	// Read again under the locks: a result recorded or retracted since part one's read is judged as
	// it now stands. A recording issue that first came in now is locked too.
	candidates, err := readRetentionCandidates(ctx, tx, judged)
	if err != nil {
		return err
	}
	locked := make(map[store.Owner]bool, len(owners))
	for _, owner := range owners {
		locked[owner] = true
	}
	var late []store.Owner
	for _, candidate := range candidates {
		if owner := store.IssueOwner(candidate.recordingIssue); !locked[owner] {
			locked[owner] = true
			late = append(late, owner)
		}
	}
	if err := store.LockOwners(ctx, tx, late...); err != nil {
		return fmt.Errorf("lock the owners the check result retention judges: %w", err)
	}
	heads, err := storedRetentionHeads(ctx, tx, candidates)
	if err != nil {
		return err
	}

	repos := map[string]repositoryAnswer{}
	var deleted []string
	holds := map[retentionHeldKey]retentionHold{}
	unfinished := map[string]bool{}
	for _, candidate := range candidates {
		pair := s.retentionPairOf(ctx, tx, repos, candidate)
		state := heads[candidate.commit]
		if s.retentionDeletesMergedHeads && state == "merged" {
			state = ""
		}
		reason := heldGitHubUnanswered
		switch {
		case state == "merged":
			continue
		case state == "open":
			reason = heldOpenPullRequest
		case answers.off[pair] && len(deleted) < bounds.batch:
			deleted = append(deleted, candidate.id)
			continue
		case answers.off[pair]:
			unfinished[candidate.checkIssue] = true
		case answers.settled[pair]:
			continue
		}
		key := retentionHeldKey{issue: candidate.checkIssue, pair: pair}
		hold := holds[key]
		if hold.reason != heldOpenPullRequest {
			hold.reason = reason
		}
		hold.read = answers.read[pair]
		holds[key] = hold
	}

	if len(deleted) > 0 {
		if _, err := tx.Exec(ctx, `delete from public.check_results where id = any($1::uuid[])`, deleted); err != nil {
			return fmt.Errorf("delete the results the check result retention names: %w", err)
		}
	}
	var issues, heldRepos, heldCommits, reasons []string
	var reads []bool
	for key, hold := range holds {
		issues, heldRepos, heldCommits = append(issues, key.issue), append(heldRepos, key.pair.repo), append(heldCommits, key.pair.commit)
		reasons, reads = append(reasons, hold.reason), append(reads, hold.read)
	}
	if len(holds) > 0 {
		if _, err := tx.Exec(ctx, `
			insert into public.check_results_retention_held (issue_key, repository, commit_sha, held_at, reason, read_at)
			select h.issue_key, h.repository, h.commit_sha, now(), h.reason, case when h.read then now() end
			  from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::bool[]) as h(issue_key, repository, commit_sha, reason, read)
			on conflict (issue_key, repository, commit_sha) do update
			   set held_at = now(), reason = excluded.reason,
			       read_at = case when excluded.read_at is not null then now() else check_results_retention_held.read_at end`,
			issues, heldRepos, heldCommits, reasons, reads); err != nil {
			return fmt.Errorf("hold the pairs of the judged issues: %w", err)
		}
	}
	// Every other held pair of a judged issue holds no result left to judge again.
	if _, err := tx.Exec(ctx, `
		delete from public.check_results_retention_held h
		 where h.issue_key = any($1::text[])
		   and (h.issue_key, h.repository, h.commit_sha) not in (
		         select * from unnest($2::text[], $3::text[], $4::text[]))`,
		judged, issues, heldRepos, heldCommits); err != nil {
		return fmt.Errorf("release the held pairs of the judged issues: %w", err)
	}

	cursor := run.cursor
	for _, issue := range fresh {
		if unfinished[issue.key] {
			break
		}
		cursor = &issue
	}
	if cursor != run.cursor {
		if _, err := tx.Exec(ctx, `update public.check_results_retention set cursor_closed_at = $1, cursor_issue_key = $2`,
			cursor.closedAt, cursor.key); err != nil {
			return fmt.Errorf("move the check result retention's cursor: %w", err)
		}
	}
	counts.issuesJudged = len(judged)
	counts.resultsDeleted = len(deleted)
	counts.pairsHeld = len(holds)
	return nil
}

// retentionHeldKey is a held row's key: a check issue and one of its pairs.
type retentionHeldKey struct {
	issue string
	pair  retentionPair
}

// endRetentionRun ends the run in progress in tx where its invariant holds: the cursor has no done
// issue left that closed retentionPeriod ago, and every pair held for GitHub was read at or after
// the run's start. It answers the first run's end where this is the first run, nil otherwise.
func endRetentionRun(ctx context.Context, tx pgx.Tx) (*retentionRunEnd, error) {
	var ends, first bool
	if err := tx.QueryRow(ctx, retentionRunEndsSQL).Scan(&ends, &first); err != nil {
		return nil, fmt.Errorf("read whether the check result retention's run ended: %w", err)
	}
	if !ends {
		return nil, nil
	}
	var end retentionRunEnd
	if err := tx.QueryRow(ctx, `
		update public.check_results_retention
		   set run_ended_at = now(), first_run_ended_at = coalesce(first_run_ended_at, now())
		returning run_started_at, issues_judged, results_deleted, pairs_held, pairs_read, pairs_incomplete`).Scan(
		&end.startedAt, &end.totals.issuesJudged, &end.totals.resultsDeleted, &end.totals.pairsHeld,
		&end.totals.pairsRead, &end.totals.pairsIncomplete); err != nil {
		return nil, fmt.Errorf("end the check result retention's run: %w", err)
	}
	if !first {
		return nil, nil
	}
	if err := tx.QueryRow(ctx, retentionResultsHeld).Scan(&end.resultsHeld); err != nil {
		return nil, fmt.Errorf("count the results the check result retention holds for GitHub: %w", err)
	}
	return &end, nil
}

// storedRetentionHeads is, for each commit of the candidates, whether a stored pull request has it
// as its head and is merged ("merged") or open ("open"), in any repository and for any issue;
// merged wins, since it cannot change. A commit no such row heads is absent.
func storedRetentionHeads(ctx context.Context, q refs.Queryer, candidates []retentionCandidate) (map[string]string, error) {
	commits := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		commits = append(commits, candidate.commit)
	}
	rows, err := q.Query(ctx, `
		select head_sha, case when bool_or(state = 'merged') then 'merged' else 'open' end
		  from public.pull_request_heads
		 where head_sha = any($1::text[]) and state in ('open', 'merged')
		 group by head_sha`, commits)
	if err != nil {
		return nil, fmt.Errorf("read the stored heads of the candidates' commits: %w", err)
	}
	defer rows.Close()
	heads := map[string]string{}
	for rows.Next() {
		var sha, state string
		if err := rows.Scan(&sha, &state); err != nil {
			return nil, err
		}
		heads[sha] = state
	}
	return heads, rows.Err()
}
