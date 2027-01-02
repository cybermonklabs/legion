package delivery

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/checkkit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

type checkStateKey struct {
	repo, head, check string
}

type checkSetKey struct {
	repo, head string
}

type publishedCheckState struct {
	state          string
	reason         string
	roles          []string
	results        []string
	ciCase         string
	ciResult       string
	ciLogURL       string
	ciJobName      string
	failedCIRunIDs []int64
	eventHeld      bool
}

type publishedCheckSet struct {
	checks       []string
	pullRequests []int
	eventSeq     int64
	pullChecks   *workflowstore.PublishedPullChecks
	artifact     string
	unstamped    bool
}

func (p publishedCheckState) sameVerdict(state checkStateAt) bool {
	return p.state == state.state && p.reason == state.reason && p.ciCase == state.ciCase && sameStringSet(p.roles, state.roles)
}

func (p publishedCheckState) sameState(state checkStateAt) bool {
	return p.sameVerdict(state) && slices.Equal(p.failedCIRunIDs, state.failedCIRunIDs)
}

func (p publishedCheckState) published(state checkStateAt) bool {
	if !p.eventHeld {
		return p.sameVerdict(state)
	}
	return p.sameState(state) && sameStringSet(p.results, state.results)
}

func (p publishedCheckSet) sameScope(head headStates) bool {
	return p.pullChecks != nil && p.eventSeq == p.pullChecks.EventSeq &&
		p.pullChecks.VerificationVersion == head.verificationVersion &&
		(p.pullChecks.RevisionChecks == nil) == (head.revisionChecks == nil) &&
		slices.EqualFunc(p.pullChecks.RevisionChecks, head.revisionChecks, func(a, b workflowstore.RevisionCheckScope) bool {
			return a.Check == b.Check && a.State == b.State && a.Reason == b.Reason && slices.Equal(a.Results, b.Results)
		}) &&
		slices.EqualFunc(p.pullChecks.Pulls, head.pullChecks, func(a, b workflowstore.PullCheckScope) bool {
			return a.Repository == b.Repository && a.Number == b.Number &&
				a.Branch == b.Branch && slices.Equal(a.Checks, b.Checks)
		})
}

func unstampCheckStateSets(ctx context.Context, tx pgx.Tx, issue string, untold []headStates) error {
	repos, heads := make([]string, len(untold)), make([]string, len(untold))
	for index, head := range untold {
		repos[index], heads[index] = head.repo, head.head
	}
	if _, err := tx.Exec(ctx, `
		update check_state_sets held set verification_serial = null
		from unnest($2::text[], $3::text[]) as untold (repo, head_sha)
		where held.issue_key = $1 and held.repo = untold.repo and held.head_sha = untold.head_sha`, issue, repos, heads); err != nil {
		return fmt.Errorf("unstamp the %d heads of %s that are still to tell: %w", len(untold), issue, err)
	}
	return nil
}

func deleteCheckStates(ctx context.Context, tx pgx.Tx, issue string, gone []checkStateKey) error {
	if len(gone) == 0 {
		return nil
	}
	repos, heads, checks := make([]string, len(gone)), make([]string, len(gone)), make([]string, len(gone))
	for index, key := range gone {
		repos[index], heads[index], checks[index] = key.repo, key.head, key.check
	}
	if _, err := tx.Exec(ctx, `
		delete from check_states held using unnest($2::text[], $3::text[], $4::text[]) as gone (repo, head_sha, check_block_id)
		where held.issue_key = $1 and held.repo = gone.repo and held.head_sha = gone.head_sha
			and held.check_block_id = gone.check_block_id`, issue, repos, heads, checks); err != nil {
		return fmt.Errorf("delete the %d published states that left %s: %w", len(gone), issue, err)
	}
	return nil
}

func deleteCheckStateSets(ctx context.Context, tx pgx.Tx, issue string, gone []checkSetKey) error {
	if len(gone) == 0 {
		return nil
	}
	repos, heads := make([]string, len(gone)), make([]string, len(gone))
	for index, set := range gone {
		repos[index], heads[index] = set.repo, set.head
	}
	if _, err := tx.Exec(ctx, `
		delete from check_state_sets held using unnest($2::text[], $3::text[]) as gone (repo, head_sha)
		where held.issue_key = $1 and held.repo = gone.repo and held.head_sha = gone.head_sha`, issue, repos, heads); err != nil {
		return fmt.Errorf("delete the %d published sets of checks that left %s: %w", len(gone), issue, err)
	}
	return nil
}

func publishedCheckStates(ctx context.Context, tx pgx.Tx, issue string) (map[checkStateKey]publishedCheckState, map[checkSetKey]publishedCheckSet, error) {
	rows, err := tx.Query(ctx, `
		select s.repo, s.head_sha, s.check_block_id, s.state, s.reason, s.roles, s.ci_case,
		       coalesce(s.ci_result_id, ''), coalesce(s.ci_log_url, ''), coalesce(s.ci_job_name, ''),
		       e.id is not null, e.payload->'results', e.payload->'failed_ci_run_ids'
		from check_states s
		left join events e on e.issue_key = s.issue_key and e.seq = s.event_seq and e.type = $2
		where s.issue_key = $1`, issue, model.CheckStateChangedEventType)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	published := map[checkStateKey]publishedCheckState{}
	for rows.Next() {
		var key checkStateKey
		var row publishedCheckState
		if err := rows.Scan(&key.repo, &key.head, &key.check, &row.state, &row.reason, &row.roles, &row.ciCase,
			&row.ciResult, &row.ciLogURL, &row.ciJobName, &row.eventHeld, &row.results, &row.failedCIRunIDs); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
		}
		published[key] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	setRows, err := tx.Query(ctx, `
		select repo, head_sha, checks, pull_requests, event_seq, verification_serial is null, pull_checks,
		       coalesce(check_artifact_id::text, '')
		from check_state_sets where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	defer setRows.Close()
	sets := map[checkSetKey]publishedCheckSet{}
	for setRows.Next() {
		var key checkSetKey
		var row publishedCheckSet
		if err := setRows.Scan(&key.repo, &key.head, &row.checks, &row.pullRequests, &row.eventSeq,
			&row.unstamped, &row.pullChecks, &row.artifact); err != nil {
			return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
		}
		sets[key] = row
	}
	if err := setRows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	return published, sets, nil
}

type checkStateRefusal struct {
	key checkStateKey
	pg  *pgconn.PgError
	err error
}

func (r *checkStateRefusal) Error() string { return r.err.Error() }
func (r *checkStateRefusal) Unwrap() error { return r.err }

func refusedForGood(err error, key checkStateKey) error {
	if state := store.ReadSQLState(err); state.Is(pgerrcode.CheckViolation) || state.DataException() {
		return &checkStateRefusal{key: key, pg: state.PgError(), err: err}
	}
	return err
}

func upsertCheckState(ctx context.Context, tx pgx.Tx, issue string, key checkStateKey, artifact *string, state checkStateAt, seq int64) error {
	if _, err := tx.Exec(ctx, `
		insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state,
			reason, roles, ci_case, event_seq, ci_result_id, ci_log_url, ci_job_name)
		values ($1, $2, $3, $4, $5::uuid, $6, $7, $8, $9, $10, $11, nullif($12, ''), nullif($13, ''), nullif($14, ''))
		on conflict (issue_key, repo, head_sha, check_block_id) do update set
			check_artifact_id = excluded.check_artifact_id, check_version = excluded.check_version,
			state = excluded.state, reason = excluded.reason, roles = excluded.roles, ci_case = excluded.ci_case,
			event_seq = excluded.event_seq, ci_result_id = excluded.ci_result_id, ci_log_url = excluded.ci_log_url, ci_job_name = excluded.ci_job_name`,
		issue, key.repo, key.head, key.check, artifact, state.version, state.state, state.reason, checkkit.NonNilStrings(state.roles),
		state.ciCase, seq, state.ciResult, state.ciLogURL, state.ciJobName); err != nil {
		return refusedForGood(fmt.Errorf("store the published state of %s at %s of %s: %w", key.check, key.head, issue, err), key)
	}
	return nil
}

func upsertCheckStateSet(ctx context.Context, tx pgx.Tx, issue string, set checkSetKey, artifact *string, head headStates, seq int64, stamp *int64) error {
	if _, err := tx.Exec(ctx, `
		with unlisted as (
			delete from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and not check_block_id = any($5::text[]))
		insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq, verification_serial, pull_checks)
		values ($1, $2, $3, $4::uuid, $5, $6, $7, $8, $9)
		on conflict (issue_key, repo, head_sha) do update set
			check_artifact_id = excluded.check_artifact_id, checks = excluded.checks,
			pull_requests = excluded.pull_requests, event_seq = excluded.event_seq, pull_checks = excluded.pull_checks,
			verification_serial = coalesce(check_state_sets.verification_serial, excluded.verification_serial)`,
		issue, set.repo, set.head, artifact, checkkit.NonNilStrings(head.checks), nonNilInts(head.pullRequests), seq, stamp,
		workflowstore.PublishedPullChecks{EventSeq: seq, VerificationVersion: head.verificationVersion,
			Pulls: head.pullChecks, RevisionChecks: head.revisionChecks}); err != nil {
		return refusedForGood(fmt.Errorf("store the published set of checks at %s of %s: %w", set.head, issue, err), checkStateKey{repo: set.repo, head: set.head})
	}
	return nil
}

func nonNilInts(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}

func sameStringSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
