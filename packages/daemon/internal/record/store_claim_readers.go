package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

func (s *Postgres) SessionClaimsTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error) {
	var claims bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from claims where md5(session) = md5($2) and session = $2 and session <> '' and (tree = $1 or issue = $1))",
		tree, session).Scan(&claims); err != nil {
		return false, fmt.Errorf("read the claims of session %s in %s: %w", session, tree, err)
	}
	return claims, nil
}

func (s *Postgres) ArchitectIssueOfSession(ctx context.Context, tx pgx.Tx, tree, session string) (string, bool, error) {
	var issue string
	err := tx.QueryRow(ctx, `select issue from claims where md5(session) = md5($2) and session = $2 and session <> ''
		and tree = $1 and role = $3 order by (issue = tree) desc, token collate "C" limit 1`,
		tree, session, string(claim.RoleArchitect)).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the architect claim of session %s in %s: %w", session, tree, err)
	}
	return issue, true, nil
}

func (s *Postgres) SessionOfTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error) {
	if session == "" {
		return false, nil
	}
	var ofTree bool
	if err := tx.QueryRow(ctx, `select case
		when exists (select 1 from claims where md5(session) = md5($2) and session = $2 and session <> '' and (tree = $1 or issue = $1)) then true
		when exists (select 1 from claims
			join claim_sessions held on held.project = claims.project and held.kind = 'session' and held.name = $2
			where (claims.tree = $1 or claims.issue = $1) and held.claim = claims.token and claims.session <> $2) then true
		else false end`,
		tree, session).Scan(&ofTree); err != nil {
		return false, fmt.Errorf("read whether session %s is one of %s's: %w", session, tree, err)
	}
	return ofTree, nil
}

func (s *Postgres) SessionClaim(ctx context.Context, tx pgx.Tx, project, session string) (SessionClaim, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return SessionClaim{}, false, err
	}
	if session == "" {
		return SessionClaim{}, false, nil
	}
	var found SessionClaim
	var role string
	err := tx.QueryRow(ctx, `select claims.token, claims.tree, claims.issue, claims.role, claims.session
		from claim_sessions held join claims on claims.token = held.claim
		where held.project = $1 and held.kind = 'session' and held.name = $2 and held.claim <> ''`,
		project, session).Scan(&found.Token, &found.Tree, &found.Issue, &role, &found.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionClaim{}, false, nil
	}
	if err != nil {
		return SessionClaim{}, false, fmt.Errorf("read the claim of %s that holds session %s: %w", project, session, err)
	}
	found.Role = claim.Role(role)
	return found, true, nil
}

func (s *Postgres) ProjectReleasedClaims(ctx context.Context, tx pgx.Tx, project string) ([]SuspendedClaim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select token, issue, role from claims
		where project = $1 and issue <> '' and state = $2 and release_stopped order by token`,
		project, string(supervise.StateQueued))
	if err != nil {
		return nil, fmt.Errorf("read the claims of project %s the project release stopped: %w", project, err)
	}
	defer rows.Close()
	var claims []SuspendedClaim
	for rows.Next() {
		var held SuspendedClaim
		if err := rows.Scan(&held.Token, &held.Issue, &held.Role); err != nil {
			return nil, fmt.Errorf("read the claims of project %s the project release stopped: %w", project, err)
		}
		claims = append(claims, held)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims of project %s the project release stopped: %w", project, err)
	}
	return claims, nil
}

func (s *Postgres) HolderClaims(ctx context.Context, tx pgx.Tx, projectToken, projectKey string) ([]HolderClaim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return holderClaims(ctx, tx, holderClaimsStatement("o.issue in (select issue from slots)", "c.issue in (select issue from slots)", "$4"),
		projectToken, string(OutboxKindSupervise), supervise.GoneStates(), projectKey)
}

func (s *Postgres) HolderClaimsOfIssue(ctx context.Context, tx pgx.Tx, projectToken, projectKey, issue string) ([]HolderClaim, error) {
	return holderClaims(ctx, tx, holderClaimsStatement("o.issue = $4 and exists (select 1 from slots where issue = $4)",
		"c.issue = $4 and exists (select 1 from slots where issue = $4)", "$5"),
		projectToken, string(OutboxKindSupervise), supervise.GoneStates(), issue, projectKey)
}

func holderClaimsStatement(startsOf, heldOf, projectArg string) string {
	return `with starts as (
			select o.issue,
				coalesce(o.payload->>'claim', 'legion-' || lower(o.project) || '-' || lower(o.issue) || '-' || coalesce(o.payload->>'role', '')) as token,
				(array_agg(coalesce(o.payload->>'role', '') order by o.created_at, o.id))[1] as role,
				min(o.created_at) as queued_at
			from outbox o
			where o.kind = $2 and o.kind = '` + string(OutboxKindSupervise) + `' and o.payload->>'op' = 'start' and o.project = ` + projectArg + `
				and ` + startsOf + `
			group by 1, 2),
		held as materialized (
			select c.token, c.issue, c.role, c.tree, c.state, c.last_turn_start, c.last_turn_end,
				c.starting_since,
				case when c.locator is not null and c.process_ended_generation = c.generation
					and c.process_ended_incarnation = c.locator->>'incarnation' then c.process_ended_at end as process_ended_at,
				case when c.start_owed_generation = c.generation and c.state <> all($3)
					then c.start_owed_since end as start_owed_since
			from claims c
			where c.project = $1 and ` + heldOf + `)
		select h.token, h.issue, h.role, h.tree, h.state, h.last_turn_start, h.last_turn_end,
			case when d.confirmed_at is null then d.queued_at end, h.starting_since, s.queued_at,
			d.claim_token is not null and d.confirmed_at is null,
			h.process_ended_at, h.start_owed_since
		from held h left join pending_task_deliveries d on d.claim_token = h.token
		left join starts s on s.token = h.token
		union all
		select '', s.issue, s.role, '', '', null, null, null, null, s.queued_at, false, null, null
		from starts s
		where not exists (select 1 from held h where h.token = s.token)`
}

func holderClaims(ctx context.Context, tx pgx.Tx, statement string, args ...any) ([]HolderClaim, error) {
	project := args[0]
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the claims of project %s for its slot holders: %w", project, err)
	}
	defer rows.Close()
	claims := []HolderClaim{}
	for rows.Next() {
		var (
			held                                                     HolderClaim
			token, role, state                                       string
			turnStart, turnEnd, queuedAt, startingSince, startQueued *time.Time
			processEnded, startOwed                                  *time.Time
		)
		if err := rows.Scan(&token, &held.Issue, &role, &held.Tree, &state, &turnStart, &turnEnd, &queuedAt, &startingSince,
			&startQueued, &held.Pending, &processEnded, &startOwed); err != nil {
			return nil, fmt.Errorf("read the claims of project %s for its slot holders: %w", project, err)
		}
		held.Token, held.Role = claim.Token(token), claim.Role(role)
		held.State = supervise.ClaimState(state)
		held.LastTurnStart, held.LastTurnEnd = utcOrZero(turnStart), utcOrZero(turnEnd)
		held.QueuedAt, held.StartingSince = utcOrZero(queuedAt), utcOrZero(startingSince)
		held.StartQueuedAt = utcOrZero(startQueued)
		held.ProcessEndedAt, held.StartOwedSince = utcOrZero(processEnded), utcOrZero(startOwed)
		claims = append(claims, held)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims of project %s for its slot holders: %w", project, err)
	}
	return claims, nil
}

func (s *Postgres) ArchitectLaunches(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]uint64, error) {
	if len(trees) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select distinct on (tree) tree, generation from claims
		where (role = $1 or token = 'legion-' || project || '-' || lower(issue) || '-' || $1) and issue = any($2::text[]) and tree = issue
		order by tree, (project = $3) desc, token collate "C"`, string(claim.RoleArchitect), trees, project)
	if err != nil {
		return nil, fmt.Errorf("read the launches of the architects of %v: %w", trees, err)
	}
	defer rows.Close()
	launches := map[string]uint64{}
	for rows.Next() {
		var tree string
		var generation int64
		if err := rows.Scan(&tree, &generation); err != nil {
			return nil, fmt.Errorf("scan the launch of an architect of %v: %w", trees, err)
		}
		launches[tree] = uint64(generation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the launches of the architects of %v: %w", trees, err)
	}
	return launches, nil
}

func (s *Postgres) ArchitectServed(ctx context.Context, tx pgx.Tx, project, tree string) (uint64, int64, error) {
	var served, entry int64
	err := tx.QueryRow(ctx, `select serving_generation, served_entry from claims
		where role = $1 and issue = $2 and tree = $2 order by (project = $3) desc, token collate "C" limit 1`,
		string(claim.RoleArchitect), tree, project).Scan(&served, &entry)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read what the architect of %s last served: %w", tree, err)
	}
	return uint64(served), entry, nil
}

func (s *Postgres) ClaimSession(ctx context.Context, tx pgx.Tx, token claim.Token) (string, plan.AgentID, error) {
	var session, agent string
	if err := tx.QueryRow(ctx, "select session, session_agent from claims where token = $1", string(token)).Scan(&session, &agent); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", nil
		}
		return "", "", fmt.Errorf("read the session of claim %s: %w", token, err)
	}
	return session, plan.AgentID(agent), nil
}

func (s *Postgres) ClaimGeneration(ctx context.Context, tx pgx.Tx, token claim.Token) (uint64, error) {
	var generation int64
	if err := tx.QueryRow(ctx, "select generation from claims where token = $1 for share", string(token)).Scan(&generation); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("read the generation of claim %s: %w", token, err)
	}
	return uint64(generation), nil
}

type IssueClaim struct {
	Token        claim.Token
	Role         claim.Role
	SessionAgent plan.AgentID
	Over         bool
	Turned       bool
}

func (s *Postgres) IssueClaims(ctx context.Context, tx pgx.Tx, project, issue string) ([]IssueClaim, error) {
	rows, err := tx.Query(ctx, `select token, role, session_agent, over, (last_turn_start is not null or turn_started_at is not null)
		from claims where project = $1 and issue = $2 order by token`, project, issue)
	if err != nil {
		return nil, fmt.Errorf("read the claims of %s: %w", issue, err)
	}
	defer rows.Close()
	var claims []IssueClaim
	for rows.Next() {
		var token, role, sessionAgent string
		var over, turned bool
		if err := rows.Scan(&token, &role, &sessionAgent, &over, &turned); err != nil {
			return nil, fmt.Errorf("read the claims of %s: %w", issue, err)
		}
		claims = append(claims, IssueClaim{Token: claim.Token(token), Role: claim.Role(role), SessionAgent: plan.AgentID(sessionAgent), Over: over, Turned: turned})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims of %s: %w", issue, err)
	}
	return claims, nil
}

// TaskWorker is the claim of a worker that stands on Issue, the issue of its team, and holds an open task.
type TaskWorker struct {
	Issue string
	Claim claim.Token
}

// LiveTaskWorkers reads the workers that stand on issues and hold an open task in a session that runs now. The task can
// be one of another issue, which the team took: its worker asks the architect of its team. A worker that starts,
// ended or failed is none of them, because a message to its role finds no holder. Nor is one whose task is settled: its
// process can stay, but it asks nothing more about the task. The delivery of a task is no sign of either: it outlives an
// accepted report until the turn ends, and a worker that reads its task by command, or that was started again, has none.
func LiveTaskWorkers(ctx context.Context, tx pgx.Tx, issues []string) ([]TaskWorker, error) {
	rows, err := tx.Query(ctx, `with live as materialized (
			select c.issue, c.token, c.generation from claims c
			where c.issue = any($1) and c.role <> $2 and c.session <> '' and c.state = any($3)
				and c.process_ended_generation is distinct from c.generation
		)
		select live.issue, live.token from live
		where exists (select 1 from task_agent_launches l where l.claim_token = live.token
			and l.process_generation = live.generation and l.ended_at is null and not l.settled)
		order by live.issue, live.token`, issues, string(claim.RoleArchitect),
		[]string{string(supervise.StateReady), string(supervise.StateIdle), string(supervise.StateWorking)})
	if err != nil {
		return nil, fmt.Errorf("read the live workers of the open tasks of %v: %w", issues, err)
	}
	workers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[TaskWorker])
	if err != nil {
		return nil, fmt.Errorf("read the live workers of the open tasks of %v: %w", issues, err)
	}
	return workers, nil
}

func (s *Postgres) ControllerSession(ctx context.Context, tx pgx.Tx, project string) (string, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return "", err
	}
	var session string
	err = tx.QueryRow(ctx, "select session from controllers where project = $1", token).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the session of %s's registered controller: %w", project, err)
	}
	return session, nil
}

type RoleHolder struct {
	Role      claim.Role
	Session   string
	Claim     claim.Token
	WorksStep bool
}

func (s *Postgres) RoleHolders(ctx context.Context, tx pgx.Tx, issue string) ([]RoleHolder, error) {
	type candidate struct {
		token, project, file string
		holder               RoleHolder
	}
	rows, err := tx.Query(ctx, `select c.token, c.project, c.role, c.session, c.session_file from claims c
		where c.issue = $1 and c.session <> ''
			and c.state = any($2) and not c.over
		order by c.role`, issue, roleHoldingStates)
	if err != nil {
		return nil, fmt.Errorf("read the role holders of %s: %w", issue, err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.token, &c.project, &c.holder.Role, &c.holder.Session, &c.file)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the role holders of %s: %w", issue, err)
	}
	var claims, projects, kinds, names []string
	for _, c := range candidates {
		for _, h := range supervise.RecordedHolds(c.holder.Session, c.file) {
			claims, projects, kinds, names = append(claims, c.token), append(projects, c.project), append(kinds, string(h.Kind)), append(names, h.Name)
		}
	}
	held := map[string]map[supervise.Hold]bool{}
	if len(names) > 0 {
		rows, err := tx.Query(ctx, `select h.claim, h.kind, h.name from claim_sessions h
			join unnest($1::text[], $2::text[], $3::text[], $4::text[]) as want(claim, project, kind, name)
				on h.project = want.project and h.kind = want.kind and h.name = want.name and h.claim = want.claim`,
			claims, projects, kinds, names)
		if err != nil {
			return nil, fmt.Errorf("read the holds of %s's role holders: %w", issue, err)
		}
		for rows.Next() {
			var token, kind, name string
			if err := rows.Scan(&token, &kind, &name); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read the holds of %s's role holders: %w", issue, err)
			}
			if held[token] == nil {
				held[token] = map[supervise.Hold]bool{}
			}
			held[token][supervise.Hold{Kind: supervise.HoldKind(kind), Name: name}] = true
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the holds of %s's role holders: %w", issue, err)
		}
	}
	runs, err := s.OpenRuns(ctx, tx, []string{issue})
	if err != nil {
		return nil, fmt.Errorf("read the open runs of %s's live role holders: %w", issue, err)
	}
	var holders []RoleHolder
	for _, c := range candidates {
		names := supervise.RecordedHolds(c.holder.Session, c.file)
		if len(supervise.UnholdableNames(c.holder.Session, c.file)) > 0 || len(names) == 0 {
			continue
		}
		holds := true
		for _, h := range names {
			holds = holds && held[c.token][h]
		}
		if !holds {
			continue
		}
		c.holder.Claim = claim.Token(c.token)
		c.holder.WorksStep = ClaimWorksStep(runs, issue, c.project, c.holder.Role, c.holder.Claim)
		holders = append(holders, c.holder)
	}
	return holders, nil
}

func ClaimWorksStep(runs []Run, issue, project string, role claim.Role, token claim.Token) bool {
	ran := false
	for _, run := range runs {
		if run.Ref.Issue() != issue || run.Role != role {
			continue
		}
		if worker, ofProject := run.ClaimOf(project); ofProject {
			if worker == token {
				return true
			}
			ran = true
		}
	}
	if ran {
		return false
	}
	own, err := claim.NewToken(project, issue, role)
	return err == nil && own == token
}

func SessionHeld(ctx context.Context, tx pgx.Tx, project string, token claim.Token, session, sessionFile string) (bool, error) {
	names := supervise.RecordedHolds(session, sessionFile)
	if len(names) == 0 || len(supervise.UnholdableNames(session, sessionFile)) > 0 {
		return false, nil
	}
	var kinds, values []string
	distinct := map[supervise.Hold]bool{}
	for _, h := range names {
		if !distinct[h] {
			distinct[h] = true
			kinds, values = append(kinds, string(h.Kind)), append(values, h.Name)
		}
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("read whether %s holds session %s: %w", token, session, err)
	}
	defer sp.Rollback(ctx)
	var held int
	if err := sp.QueryRow(ctx, `select count(distinct (h.kind, h.name)) from claim_sessions h
		join unnest($3::text[], $4::text[]) as want(kind, name) on h.kind = want.kind and h.name = want.name
		where h.project = $1 and h.claim = $2`, project, string(token), kinds, values).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether %s holds session %s: %w", token, session, err)
	}
	if err := sp.Commit(ctx); err != nil {
		return false, fmt.Errorf("read whether %s holds session %s: %w", token, session, err)
	}
	return held == len(distinct), nil
}

func (s *Postgres) RecentClaimIssues(ctx context.Context, tx pgx.Tx, dispatchProject string, since, now time.Time) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `with roots as materialized (select distinct key from (`+storetext.ShownRoots+`) selected_roots),
			live_issues as materialized (
				select c.issue from claims c
				where not c.over and strpos(c.issue, '-') > 0 and c.issue collate "C" >= ($2 || '-') collate "C"
					and c.issue collate "C" < ($2 || '.') collate "C"
					and (c.updated_at >= $4 or c.state = any($5))
				order by c.issue collate "C"
			)
			select distinct issue from (
				select issue from live_issues
				union all
				select c.issue from roots cross join lateral (
					select key from issues where tree = roots.key and project = $2 offset 0
				) i cross join lateral (
					select issue, updated_at from claims where issue collate "C" = i.key collate "C"
						and strpos(issue, '-') > 0 and over offset 0
				) c where starts_with(c.issue, $2 || '-') and c.updated_at >= $4
				union all
				select c.issue from tree_lifecycles l cross join lateral (
					select issue, updated_at from claims where tree = l.tree and over offset 0
				) c where l.project = $1 and l.authority = 'operator' and l.cleanup_confirmed_at is null
					and starts_with(c.issue, $2 || '-') and c.updated_at >= $4
			) shown order by issue`, project, dispatchProject, now, since, roleHoldingStates)
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s with a recent claim: %w", dispatchProject, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s with a recent claim: %w", dispatchProject, err)
	}
	return issues, nil
}
