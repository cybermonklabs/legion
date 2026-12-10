package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// SessionClaimsTree reads the claims that record session, through claims_session (the digest
// md5(session) is its key, and a session that is not empty its predicate), and asks whether one
// stands in tree; `session = $2` keeps the answer exact where two sessions shared a digest.
func (s *Postgres) SessionClaimsTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error) {
	var claims bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from claims where md5(session) = md5($2) and session = $2 and session <> '' and tree = $1)",
		tree, session).Scan(&claims); err != nil {
		return false, fmt.Errorf("read the claims of session %s in %s: %w", session, tree, err)
	}
	return claims, nil
}

// ArchitectIssueOfSession reads the architect claim of tree that records session, through
// claims_session as SessionClaimsTree does. Where two architect claims of the tree record the
// session, the root's architect answers, then the lowest token in byte order.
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

// SessionOfTree reads both halves in one statement, a case that asks the current half first and
// the left half only where the current one finds no claim: PostgreSQL evaluates a case's branches
// in order, where a select list of two exists would compute both. The current half is
// SessionClaimsTree's read, the claims of the session by claims_session. The left half joins the tree's claims
// to their holds of the name, each under the claim's own project, so it needs no project argument.
// Neither half may scan a table whole: claim_sessions holds every name each claim of every project
// sharing the database recorded, so the statement reads by claims_session, claims_tree,
// claim_sessions' primary key and claims' own.
func (s *Postgres) SessionOfTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error) {
	if session == "" {
		return false, nil
	}
	var ofTree bool
	if err := tx.QueryRow(ctx, `select case
		when exists (select 1 from claims where md5(session) = md5($2) and session = $2 and session <> '' and tree = $1) then true
		when exists (select 1 from claims
			join claim_sessions held on held.project = claims.project and held.kind = 'session' and held.name = $2
			where claims.tree = $1 and held.claim = claims.token and claims.session <> $2) then true
		else false end`,
		tree, session).Scan(&ofTree); err != nil {
		return false, fmt.Errorf("read whether session %s is one of %s's: %w", session, tree, err)
	}
	return ofTree, nil
}

// SessionClaim reads the hold by claim_sessions' primary key and its claim by claims' own, in one
// statement. A hold of no claim (an empty claim, a name two claims recorded) joins no row, and
// neither does a hold whose claim's row is gone: a hold outlives its claim's row, with no foreign
// key between them.
func (s *Postgres) SessionClaim(ctx context.Context, tx pgx.Tx, project, session string) (SessionClaim, bool, error) {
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

// ProjectClaims reads the claims of the named issues of one project as the quiet measure reads
// them, in one statement through claims_issue and no order: the five columns TreeClaim holds. The
// two step columns are nullable — a claim whose agent has made no call has no step_at, one whose
// agent has begun no turn has no turn_started_at — and each reads back as the zero time, which
// moves no tree (QuietTrees). No issue named reads nothing and sends no statement.
//
// project is the claim project token, the spelling `claims.project` holds, which the caller
// converts to (the interface's own doc).
func (s *Postgres) ProjectClaims(ctx context.Context, tx pgx.Tx, project string, issues []string) ([]TreeClaim, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, "select token, issue, state, step_at, turn_started_at from claims where issue = any($1) and project = $2",
		issues, project)
	if err != nil {
		return nil, fmt.Errorf("read the claims of project %s: %w", project, err)
	}
	defer rows.Close()
	var claims []TreeClaim
	for rows.Next() {
		var (
			held                TreeClaim
			token, state        string
			stepAt, turnStarted *time.Time
		)
		if err := rows.Scan(&token, &held.Issue, &state, &stepAt, &turnStarted); err != nil {
			return nil, fmt.Errorf("read the claims of project %s: %w", project, err)
		}
		held.Token = claim.Token(token)
		held.State = supervise.ClaimState(state)
		if stepAt != nil {
			held.StepAt = *stepAt
		}
		if turnStarted != nil {
			held.TurnStartedAt = *turnStarted
		}
		claims = append(claims, held)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims of project %s: %w", project, err)
	}
	return claims, nil
}

// HolderClaims reads the roles of one project's slot holders as a slot holder's state reads them
// (HolderClaim), in one statement and no order. For every claim of the project that stands on an
// issue holding a slot, it reads the claim's identity, its state and who suspended it, its two
// turn times, the queued time of the task it holds or else of its handshake's first queue, when
// its start began — starting_since, which the claim store writes on the move into a state of a
// start that has not reached its agent's ready and clears on any other state — whether it holds a
// task, when it stopped — failed_at for a failed claim, stopped_at, which the claim store writes
// on the move into suspended or retired, for the other two — and what of its claim is on its way:
// the oldest start that names the claim the outbox holds, and the wake of a released pod coming
// back for it, both keyed by the claim so a second claim of a role reads its own. For every claim
// a start names that the project holds no claims row of, it reads the issue, the role and the
// oldest of those starts.
//
// A start is a supervise row of op `start` keyed by the issue that names the claim it starts
// (payload->>'claim', the role's own token where it names none), read whatever
// its lease, its due time or the pause that holds it, since each is on its way
// (HolderClaim.StartQueuedAt). A row is the project's where its key's project is
// (claim.KeyOfProject), which project, a project token, spells lowercased. The wake is the claim's
// one open resume (pod_resumes_one_open_per_claim: no first turn and no close) that no stuck pass
// has marked (HolderClaim.WakeAt).
//
// Every time column is nullable and reads back as the zero time, a time the record does not
// hold. The slots are read in the statement itself, so they are the ones the caller's transaction
// holds: both callers read their slots in that same transaction, with no write of a slot between
// (admit's tickRead, and the state route's read-only repeatable-read snapshot). The answer is
// never nil, a project no slot holder of which has a claim or a start included.
//
// project is the claim project token, the spelling `claims.project` holds, which the caller
// converts to (the interface's own doc).
//
// The statement reads the slot holders' claims once, through claims_issue, in a materialized
// common table both arms read: the claims arm joins it, and the starts arm tests it, so a start
// that names a claim with no row probes no claim a second time.
func (s *Postgres) HolderClaims(ctx context.Context, tx pgx.Tx, project string) ([]HolderClaim, error) {
	return holderClaims(ctx, tx, holderClaimsStatement("o.issue in (select issue from slots)", "c.issue in (select issue from slots)"),
		project, string(OutboxKindSupervise))
}

// HolderClaimsOfIssue is HolderClaims' statement for the one issue: its claims, through
// claims_issue, and its start-only claims, where it holds a slot, and nothing where it holds none.
func (s *Postgres) HolderClaimsOfIssue(ctx context.Context, tx pgx.Tx, project, issue string) ([]HolderClaim, error) {
	return holderClaims(ctx, tx, holderClaimsStatement("o.issue = $3 and exists (select 1 from slots where issue = $3)",
		"c.issue = $3 and exists (select 1 from slots where issue = $3)"), project, string(OutboxKindSupervise), issue)
}

// holderClaimsStatement is HolderClaims' statement, with startsOf the issues whose outbox starts it
// reads (over outbox o) and heldOf the issues whose claims it reads (over claims c). A start is
// matched to the claim it names by token, and a start-only row is a start whose token no claim
// the statement read holds: a claim token names its issue, so the claim a start of one of startsOf
// names stands on that issue, which heldOf reads.
//
// The own-token expression below (coalesce over the start's claim) is a copy of store's
// startOwnTokenSQL: this package cannot import store, so a no-claim start's own token is spelled
// here once more, the way the claims table holds it.
func holderClaimsStatement(startsOf, heldOf string) string {
	return `with starts as (
			select o.issue,
				coalesce(o.payload->>'claim', 'legion-' || lower(split_part(o.issue, '-', 1)) || '-' || lower(o.issue) || '-' || coalesce(o.payload->>'role', '')) as token,
				coalesce(o.payload->>'role', '') as role, min(o.created_at) as queued_at
			from outbox o
			where o.kind = $2 and o.payload->>'op' = 'start' and lower(split_part(o.issue, '-', 1)) = $1
				and ` + startsOf + `
			group by 1, 2, 3),
		held as materialized (
			select c.token, c.issue, c.role, c.tree, c.state, c.suspended_by, c.last_turn_start, c.last_turn_end,
				c.handshake_queued_at, c.starting_since, case when c.state = 'failed' then c.failed_at else c.stopped_at end as stopped
			from claims c
			where c.project = $1 and ` + heldOf + `)
		select h.token, h.issue, h.role, h.tree, h.state, h.suspended_by, h.last_turn_start, h.last_turn_end,
			coalesce(d.queued_at, h.handshake_queued_at), h.starting_since, s.queued_at, r.at, d.claim_token is not null, h.stopped
		from held h left join pending_task_deliveries d on d.claim_token = h.token
		left join starts s on s.token = h.token
		left join pod_resumes r on r.project = $1 and r.issue = h.issue and r.claim = h.token
			and r.first_turn_at is null and r.closed_at is null and not r.stuck
		union all
		select '', s.issue, s.role, '', '', '', null, null, null, null, s.queued_at, null, false, null
		from starts s
		where not exists (select 1 from held h where h.token = s.token)`
}

// holderClaims runs statement, one of holderClaimsStatement's, binding args ($1 the claim project
// token, $2 the supervise outbox kind), and reads its holder claims, never nil.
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
			held                                                                    HolderClaim
			token, role, state, by                                                  string
			turnStart, turnEnd, queuedAt, startingSince, startQueued, wake, stopped *time.Time
		)
		if err := rows.Scan(&token, &held.Issue, &role, &held.Tree, &state, &by, &turnStart, &turnEnd, &queuedAt, &startingSince,
			&startQueued, &wake, &held.Pending, &stopped); err != nil {
			return nil, fmt.Errorf("read the claims of project %s for its slot holders: %w", project, err)
		}
		held.Token, held.Role = claim.Token(token), claim.Role(role)
		held.State, held.SuspendedBy = supervise.ClaimState(state), supervise.SuspendSource(by)
		held.LastTurnStart, held.LastTurnEnd = utcOrZero(turnStart), utcOrZero(turnEnd)
		held.QueuedAt, held.StartingSince = utcOrZero(queuedAt), utcOrZero(startingSince)
		held.StartQueuedAt, held.WakeAt = utcOrZero(startQueued), utcOrZero(wake)
		held.StoppedAt = utcOrZero(stopped)
		claims = append(claims, held)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims of project %s for its slot holders: %w", project, err)
	}
	return claims, nil
}

// ArchitectLaunches reads the root architect claims of the named roots through claims_issue, so it
// reads no claim of those roots' children. Where two claim projects hold a root architect claim
// of one root, as an operator's spawn can make, the claim of project, the reading daemon's own
// claim project, answers, then the lowest token in byte order.
func (s *Postgres) ArchitectLaunches(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]uint64, error) {
	if len(trees) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select distinct on (tree) tree, generation from claims
		where role = $1 and issue = any($2::text[]) and tree = issue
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

// ArchitectServed reads the root architect claim of tree through claims_issue. Where two claim
// projects hold one, the claim of project, the reading daemon's own claim project, answers, then
// the lowest token in byte order.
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

func (s *Postgres) ClaimSession(ctx context.Context, tx pgx.Tx, token claim.Token) (string, error) {
	var session string
	if err := tx.QueryRow(ctx, "select session from claims where token = $1", string(token)).Scan(&session); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("read the session of claim %s: %w", token, err)
	}
	return session, nil
}

// IssueClaim is one stored claim of an issue: its token, which names its agent, and its stored
// role, the role of the step its agent runs or ran last.
type IssueClaim struct {
	Token        claim.Token
	Role         claim.Role
	SessionAgent plan.AgentID
}

// IssueClaims is every stored claim of issue in project, the claims' project token as
// claims.project holds it, in any state, with its stored role and the agent of its session. Two
// claims of one issue can hold one role (WorkerClaim), so a walk over every claim of an issue reads
// them here rather than one claim for each role.
func (s *Postgres) IssueClaims(ctx context.Context, tx pgx.Tx, project, issue string) ([]IssueClaim, error) {
	rows, err := tx.Query(ctx, `select token, role, session_agent from claims where project = $1 and issue = $2 order by token`, project, issue)
	if err != nil {
		return nil, fmt.Errorf("read the claims of %s: %w", issue, err)
	}
	defer rows.Close()
	var claims []IssueClaim
	for rows.Next() {
		var token, role, sessionAgent string
		if err := rows.Scan(&token, &role, &sessionAgent); err != nil {
			return nil, fmt.Errorf("read the claims of %s: %w", issue, err)
		}
		claims = append(claims, IssueClaim{Token: claim.Token(token), Role: claim.Role(role), SessionAgent: plan.AgentID(sessionAgent)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims of %s: %w", issue, err)
	}
	return claims, nil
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

func roleHoldingPairs() (states, sources []string) {
	bys := append([]supervise.SuspendSource{""}, supervise.SuspendSources()...)
	for _, state := range supervise.States() {
		for _, by := range bys {
			if supervise.HoldsRole(state, by) {
				states, sources = append(states, string(state)), append(sources, string(by))
			}
		}
	}
	return states, sources
}

// RoleHolder is one role of an issue and the session that holds it.
type RoleHolder struct {
	Role    claim.Role
	Session string
	// Claim is the token of the claim that holds the role, and WorksStep whether that claim works
	// the role's step as the record gives it (WorkerClaim).
	Claim     claim.Token
	WorksStep bool
}

// RoleHolders is the session of each claim of issue that holds its role, one for each claim: a claim whose
// state and suspension source hold it (supervise.HoldsRole, roleHoldingStates) and that records a
// session it holds. It is what a role-holder publication sends. A claim the idle release suspended
// is in it, so the release of an idle pod and the wake that brings it back leave Dispatch's set as
// it was.
//
// A claim holds its session when claim_sessions holds every name its record gives the session
// (supervise.RecordedHolds: the id, the file's name, the id an Oh My Pi file name gives, and the
// Claude Code session a `<uuid>.jsonl` file names) for it, in its own project (internal/store's
// HoldSessions, plan E's t-e-54), and none of those names is one no hold can cover
// (supervise.UnholdableNames). Every session a registration records is held first, and the boot
// holds every recorded name no row held before any machine exists. So a claim that holds its role
// is left out only where it records a session it does not hold, which the boot suspends: a
// name two claims recorded under a daemon from before the hold, or one past the bound, while that
// claim's suspension waits for the end of its turn, or after a suspension the runtime refused.
// Published, such a session would name the claim's role as the holder of another claim's session,
// or of one no claim holds. The names are the supervise package's one rule, read here rather than
// spelled again in SQL, and the holds of an issue's few claims are read in one statement.
func (s *Postgres) RoleHolders(ctx context.Context, tx pgx.Tx, issue string) ([]RoleHolder, error) {
	type candidate struct {
		token, project, file string
		holder               RoleHolder
	}
	rows, err := tx.Query(ctx, `select c.token, c.project, c.role, c.session, c.session_file from claims c
		where c.issue = $1 and c.session <> ''
			and (c.state, c.suspended_by) in (select * from unnest($2::text[], $3::text[]))
		order by c.role`, issue, roleHoldingStates, roleHoldingSources)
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
	phases, err := s.Phases(ctx, tx, issue)
	if err != nil {
		return nil, fmt.Errorf("read the phases rows of %s's live role holders: %w", issue, err)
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
		worker, err := WorkerClaim(c.project, issue, c.holder.Role, phases)
		c.holder.WorksStep = err == nil && worker == claim.Token(c.token)
		holders = append(holders, c.holder)
	}
	return holders, nil
}

// SessionHeld reports whether claim_sessions holds, for token in project, every name its record
// gives session and sessionFile, by RoleHolders' rule: every name supervise.RecordedHolds
// gives, none of them one supervise.UnholdableNames refuses. It only reads, in tx, which may be a
// fact's transaction holding the fact lock (the daemon's step record): a savepoint, one select and
// the savepoint's release, all on that transaction's own connection, so it waits on no other
// connection and writes nothing. The savepoint is what makes a failure of the read leave tx usable;
// such a read answers false with the error.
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

// RecentClaimIssues is every issue of the Dispatch project whose key starts `<project>-` and
// that has a claim that holds its role (roleHoldingStates), or a claim that changed at or after
// since (claims.updated_at, which every claim write sets), in key order. The boot publishes each
// of them, for what a release that published nothing, or published another set, left: the ones
// whose role is held because a daemon that starts over their sessions has not published them yet,
// a claim the idle release suspended under a release that left it out of the set among them, and
// the recent ones because that release ended claims and published none of those ends.
func (s *Postgres) RecentClaimIssues(ctx context.Context, tx pgx.Tx, dispatchProject string, since time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct issue from claims
		where starts_with(issue, $1 || '-')
			and (updated_at >= $2 or (state, suspended_by) in (select * from unnest($3::text[], $4::text[])))
		order by issue`, dispatchProject, since, roleHoldingStates, roleHoldingSources)
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s with a recent claim: %w", dispatchProject, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s with a recent claim: %w", dispatchProject, err)
	}
	return issues, nil
}
