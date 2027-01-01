package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

// SelectedClaimBaseline is the issue's synthetic presence, role states and claim trees last published on the state lane.
type SelectedClaimBaseline struct {
	Issue      string                              `json:"issue"`
	Unrecorded bool                                `json:"unrecorded"`
	States     map[claim.Role]supervise.ClaimState `json:"states"`
	Trees      []string                            `json:"trees"`
}

// SelectedClaimOwner is the durable identity of a state lane, read under its counter lock.
type SelectedClaimOwner struct {
	Project   string
	Token     string
	Run       string
	Enabled   bool
	VisibleAt time.Time
}

// SelectedClaimWork retains transaction intent and every lane whose deferred state rows take a counter.
type SelectedClaimWork struct {
	Dirty           bool
	BootRun         string
	Disable         bool
	At              time.Time
	Tokens          []string
	Projects        []string
	PendingProjects []string
}

// SelectedClaimWork reads only this transaction's source provenance and pending state rows.
func (s *Postgres) SelectedClaimWork(ctx context.Context, tx pgx.Tx) (SelectedClaimWork, error) {
	var work SelectedClaimWork
	var pending bool
	var at *time.Time
	if err := tx.QueryRow(ctx, `select
		coalesce(current_setting('legion.selected_claims_dirty', true), '') = 'on',
		coalesce(current_setting('legion.selected_claims_boot', true), ''),
		coalesce(current_setting('legion.selected_claims_disable', true), '') = 'on',
		nullif(current_setting('legion.selected_claims_at', true), '')::timestamptz,
		coalesce(current_setting('legion.selected_claims_pending', true), '') = 'on'`).Scan(
		&work.Dirty, &work.BootRun, &work.Disable, &at, &pending); err != nil {
		return work, fmt.Errorf("read selected claim publication work: %w", err)
	}
	if at != nil {
		work.At = at.UTC()
	}
	if pending {
		if err := treelock.ProjectRead(ctx); err != nil {
			return work, err
		}
		if err := tx.QueryRow(ctx, `select array(select distinct issue from outbox where state_seq is null
			and kind in ('state_change', 'state_admission', 'state_boot') order by issue)`).Scan(&work.PendingProjects); err != nil {
			return work, fmt.Errorf("read pending selected claim projects: %w", err)
		}
	}
	if work.Dirty {
		if err := treelock.ProjectRead(ctx); err != nil {
			return work, err
		}
		if err := tx.QueryRow(ctx, `select
			array(select distinct owner from pg_temp.legion_selected_claim_issues where token_owner order by owner),
			array(select distinct project from (
				select owner as project from pg_temp.legion_selected_claim_issues where not token_owner
				union select b.project from pg_temp.legion_selected_claim_issues m
					join selected_claim_states b on b.issue = m.issue
						or (m.descendants and b.trees @> array[m.issue])
			) owners order by project)`).Scan(&work.Tokens, &work.Projects); err != nil {
			return work, fmt.Errorf("read selected claim owners: %w", err)
		}
	}
	work.Projects = append(work.Projects, work.PendingProjects...)
	return work, nil
}

// LockSelectedClaimTokens orders actual token keys, including absent and disabled publishers, before any counter.
func (s *Postgres) LockSelectedClaimTokens(ctx context.Context, tx pgx.Tx, tokens, projects []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct token from (
		select unnest($1::text[]) as token
		union select claim_project from state_publication where project = any($2) and claim_project is not null
	) owners order by token`, tokens, projects)
	if err != nil {
		return nil, fmt.Errorf("read selected claim token keys: %w", err)
	}
	tokens, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.selected_claims.owner'), h)
		from (select distinct hashtext(token) as h from unnest($1::text[]) token) owners order by h`, tokens); err != nil {
		return nil, fmt.Errorf("lock selected claim owner tokens: %w", err)
	}
	return tokens, nil
}

// LockSelectedClaimOwners rereads binding and mode under sorted counters; project-only candidates need no inferred token.
func (s *Postgres) LockSelectedClaimOwners(ctx context.Context, tx pgx.Tx, tokens, projects []string) ([]SelectedClaimOwner, error) {
	rows, err := tx.Query(ctx, `insert into state_publication as counter (project)
		select project from (
			select unnest($2::text[]) as project
			union select project from state_publication where claim_project = any($1)
		) owners order by project
		on conflict (project) do update set last_seq = counter.last_seq
		returning project, coalesce(claim_project, ''), coalesce(claim_run, ''), claims_enabled, claims_visible_at`, tokens, projects)
	if err != nil {
		return nil, fmt.Errorf("order selected claim owner counters: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SelectedClaimOwner, error) {
		var owner SelectedClaimOwner
		var visibleAt *time.Time
		err := row.Scan(&owner.Project, &owner.Token, &owner.Run, &owner.Enabled, &visibleAt)
		if visibleAt != nil {
			owner.VisibleAt = visibleAt.UTC()
		}
		return owner, err
	})
}

// BindSelectedClaimOwner changes only an identity whose token key and counter the dispatcher already holds.
func (s *Postgres) BindSelectedClaimOwner(ctx context.Context, tx pgx.Tx, owner SelectedClaimOwner) error {
	_, err := tx.Exec(ctx, `update state_publication set claim_project = $2, claim_run = nullif($3, ''),
		claims_enabled = $4 where project = $1`, owner.Project, owner.Token, owner.Run, owner.Enabled)
	return err
}

// BindSelectedClaimsAtBoot defers binding until every source write of the boot has finished.
func (s *Postgres) BindSelectedClaimsAtBoot(ctx context.Context, tx pgx.Tx, run string) error {
	_, err := tx.Exec(ctx, `select set_config('legion.selected_claims_boot', $1, true)`, run)
	return err
}

// DisableSelectedClaims defers the local mode change to the same ordered dispatcher as publication.
func (s *Postgres) DisableSelectedClaims(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('legion.selected_claims_disable', 'on', true)`)
	return err
}

// SetSelectedClaimTime retains a timer's instant until transaction-final publication.
func (s *Postgres) SetSelectedClaimTime(ctx context.Context, tx pgx.Tx, at time.Time) error {
	_, err := tx.Exec(ctx, `select set_config('legion.selected_claims_at',
		greatest(nullif(current_setting('legion.selected_claims_at', true), '')::timestamptz, $1)::text, true)`, at)
	return err
}

// RebindPendingStateRows gives ordinary state rows the enabled lane's own publishing run.
func (s *Postgres) RebindPendingStateRows(ctx context.Context, tx pgx.Tx, project, run string) error {
	_, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{run}', to_jsonb($2::text))
		where issue = $1 and state_seq is null and kind in ('state_change', 'state_admission', 'state_boot')
			and payload->>'run' is distinct from $2`, project, run)
	return err
}

// AdvanceSelectedClaims moves the already-locked lane's cutoff and marks crossed deadlines in the same transaction.
func (s *Postgres) AdvanceSelectedClaims(ctx context.Context, tx pgx.Tx, project string, before, now time.Time) (time.Time, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return time.Time{}, err
	}
	if !before.IsZero() && !before.Before(now) {
		return before, nil
	}
	var cutoff *time.Time
	if !before.IsZero() {
		cutoff = &before
	}
	if _, err := tx.Exec(ctx, `with advanced as (
			update state_publication set claims_visible_at = $2 where project = $1)
		select selected_claims_mark_owner(i.key, true, i.project, false) from issues i
		where i.project = $1 and i.key = i.tree and ($3::timestamptz is null or i.linger_until > $3)
			and i.linger_until <= $2`, project, now, cutoff); err != nil {
		return time.Time{}, fmt.Errorf("advance the shown claims of %s: %w", project, err)
	}
	return now, nil
}

// MarkSelectedClaimTree refreshes the root and issues whose claim visibility depends on it.
func (s *Postgres) MarkSelectedClaimTree(ctx context.Context, tx pgx.Tx, root string) error {
	_, err := tx.Exec(ctx, `select selected_claims_mark_issue($1, true)`, root)
	return err
}

// SelectedClaimIssues expands source marks only after the owning lane's counter has been locked.
func (s *Postgres) SelectedClaimIssues(ctx context.Context, tx pgx.Tx, project, token string) ([]string, error) {
	var dirty bool
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('legion.selected_claims_dirty', true), '') = 'on'`).Scan(&dirty); err != nil || !dirty {
		return nil, err
	}
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `with marked as materialized (
		select m.issue as key, bool_or(m.descendants) as descendants from pg_temp.legion_selected_claim_issues m
		where (m.token_owner and m.owner = $2) or (not m.token_owner and m.owner = $1)
			or exists (select 1 from selected_claim_states b where b.project = $1
				and (b.issue = m.issue or (m.descendants and b.trees @> array[m.issue])))
		group by m.issue)
		select key from marked
		union select i.key from marked m join issues i on i.tree = m.key where m.descendants and i.project = $1
		union select b.issue from marked m join selected_claim_states b on b.project = $1
			and b.trees @> array[m.key] where m.descendants
		order by 1`, project, token)
	if err != nil {
		return nil, fmt.Errorf("read changed selected claims of %s: %w", project, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SelectedClaimProjectIssues reads the project's issues and every other issue that has a publication baseline.
func (s *Postgres) SelectedClaimProjectIssues(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select key from issues where project = $1
		union select issue from selected_claim_states where project = $1`, project)
	if err != nil {
		return nil, fmt.Errorf("read the issues whose claims %s publishes: %w", project, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SelectedClaimRecordedIssues reads exact owning-lane membership, including hidden keys and keys without claims.
func (s *Postgres) SelectedClaimRecordedIssues(ctx context.Context, tx pgx.Tx, project string, issues []string) (map[string]bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	recorded := make(map[string]bool, len(issues))
	if len(issues) == 0 {
		return recorded, nil
	}
	rows, err := tx.Query(ctx, `select key from issues where project = $1 and key = any($2)`, project, issues)
	if err != nil {
		return nil, fmt.Errorf("read the recorded issues whose claims %s publishes: %w", project, err)
	}
	var issue string
	if _, err := pgx.ForEachRow(rows, []any{&issue}, func() error {
		recorded[issue] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the recorded issues whose claims %s publishes: %w", project, err)
	}
	return recorded, nil
}

// SelectedClaimBaselines locks and reads, in issue order, the baseline of each issue that has one.
func (s *Postgres) SelectedClaimBaselines(ctx context.Context, tx pgx.Tx, project string, issues []string) (map[string]SelectedClaimBaseline, error) {
	rows, err := tx.Query(ctx, `select issue, unrecorded, states, trees from selected_claim_states
		where project = $1 and issue = any($2) order by issue for update`, project, issues)
	if err != nil {
		return nil, fmt.Errorf("order the selected claims of %s: %w", project, err)
	}
	baselines := make(map[string]SelectedClaimBaseline, len(issues))
	var issue string
	var unrecorded bool
	var states []byte
	var trees []string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &unrecorded, &states, &trees}, func() error {
		baseline := SelectedClaimBaseline{Issue: issue, Unrecorded: unrecorded, Trees: trees}
		if err := json.Unmarshal(states, &baseline.States); err != nil {
			return fmt.Errorf("decode the selected claims of %s: %w", issue, err)
		}
		baselines[issue] = baseline
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the selected claims of %s: %w", project, err)
	}
	return baselines, nil
}

// PutSelectedClaimBaselines saves the last projected synthetic presence and role values in their source transaction.
// The caller must hold the project's state_publication row and name each issue once, because no unique key keeps one
// baseline for each project and issue: a key on both texts would refuse an issue key that the issues table stores.
func (s *Postgres) PutSelectedClaimBaselines(ctx context.Context, tx pgx.Tx, project string, baselines []SelectedClaimBaseline) error {
	raw, err := json.Marshal(baselines)
	if err != nil {
		return fmt.Errorf("encode the selected claims of %s: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `with next as (
			select issue, unrecorded, coalesce(states, '{}') as states, coalesce(trees, '{}') as trees
			from jsonb_to_recordset($2::jsonb) as given(issue text, unrecorded boolean, states jsonb, trees text[])),
		updated as (
			update selected_claim_states b set unrecorded = next.unrecorded, states = next.states, trees = next.trees
			from next where b.project = $1::text and b.issue = next.issue
			returning b.issue)
		insert into selected_claim_states (project, issue, unrecorded, states, trees)
		select $1::text, next.issue, next.unrecorded, next.states, next.trees from next
		where not exists (select 1 from updated where updated.issue = next.issue)`, project, raw); err != nil {
		return fmt.Errorf("save the selected claims of %s: %w", project, err)
	}
	return nil
}

// ClearSelectedClaimMarks clears only this transaction's selector marks.
func (s *Postgres) ClearSelectedClaimMarks(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('legion.selected_claims_dirty', '', true)`)
	return err
}

// SelectedClaimRefresh schedules a visibility read without changing any source state.
type SelectedClaimRefresh struct {
	DueAt time.Time `json:"dueAt"`
}

func (SelectedClaimRefresh) OutboxKind() OutboxKind { return OutboxKindSelectedClaimRefresh }

// ScheduleSelectedClaimRefresh keeps one pending timer for each root's linger deadline that is after shownAt, and answers the roots it gave one.
func (s *Postgres) ScheduleSelectedClaimRefresh(ctx context.Context, tx pgx.Tx, project string, issues []string, shownAt time.Time) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select key from issues
		where project = $1 and key = tree and key = any($3) and linger_until > $2`, project, shownAt, issues)
	if err != nil {
		return nil, fmt.Errorf("read the selected claim refresh roots of %s: %w", project, err)
	}
	roots, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the selected claim refresh roots of %s: %w", project, err)
	}
	if len(roots) == 0 {
		return nil, nil
	}
	rows, err = tx.Query(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'selected_claims_refresh', i.key, jsonb_build_object('dueAt', i.linger_until), 0, i.linger_until, ''
		from issues i where i.project = $1 and i.key = i.tree and i.key = any($3) and i.linger_until > $2
		and not exists (select 1 from outbox o where o.kind = 'selected_claims_refresh' and o.issue = i.key
			and o.payload = jsonb_build_object('dueAt', i.linger_until))
		returning issue`, project, shownAt, roots)
	if err != nil {
		return nil, fmt.Errorf("schedule the selected claim refreshes of %s: %w", project, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
