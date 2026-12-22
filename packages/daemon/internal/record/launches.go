package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// LaunchKey names one launch of an agent: its claim and the generation the launch runs at.
type LaunchKey struct {
	Claim      claim.Token
	Generation uint64
}

// LaunchRead is one read of a launch's totals, as its shim answered, and the moment the daemon
// received the answer. The shim raises Totals.Read at each read, so of two reads of one launch the
// one with the higher Read is the newer.
type LaunchRead struct {
	Totals shimwire.Totals `json:"totals"`
	At     time.Time       `json:"at"`
}

// StartTotals is what a step's start read of its agent.
type StartTotals struct {
	// Generation is the agent claim's generation at the start.
	Generation uint64 `json:"generation"`
	// Live says the claim recorded a process at that generation.
	Live bool `json:"live"`
	// Read is the read the start used. It is nil for a live launch with no usable read.
	Read *LaunchRead `json:"read,omitempty"`
	// FromZero is the first generation whose launch counts from zero (AgentLaunches.StartTotals).
	FromZero uint64 `json:"fromZero"`
}

// Launch is one launch row of a claim: its generation, the newest read a step used, the final
// totals its shim sent when its harness exited, and the role profile the launch ran. Each read is
// nil where the store holds none. Profile is "" where the row names none: a row of a release
// before the profile, or one a final of a launch the daemon did not start inserted (KeepFinal).
type Launch struct {
	Generation    uint64
	Newest, Final *LaunchRead
	Profile       string
}

// AgentLaunches is what the store holds of one agent claim's launches.
type AgentLaunches struct {
	// Generation is the claim's generation now.
	Generation uint64
	// Live says the claim records a process now: its row holds a locator.
	Live bool
	// Launches is each launch row of the claim the read asked for, by generation: from a generation
	// on (Postgres.AgentLaunches), or at its generation now alone (Postgres.AgentLaunchNow).
	Launches []Launch
}

// At is the launch row of generation among a's, nil for none.
func (a AgentLaunches) At(generation uint64) *Launch {
	for i := range a.Launches {
		if a.Launches[i].Generation == generation {
			return &a.Launches[i]
		}
	}
	return nil
}

// StartTotals is what a step's start keeps of the agent a, given the read the start used of a's
// live launch, nil where it has none. A launch after the start counts from zero, and FromZero is
// the first generation whose launch does. A live launch is the start's own, so it is the next
// generation. A claim with no process ran its generation's launch before the step where a launch
// row of that generation exists, so it is the next generation then. With no such row that
// generation has not launched, so it is the generation itself. The rule reads a's launch of its
// own generation, so a must be read from that generation or an earlier one.
func (a AgentLaunches) StartTotals(used *LaunchRead) StartTotals {
	start := StartTotals{Generation: a.Generation, Live: a.Live, Read: used, FromZero: a.Generation}
	if a.Live || a.At(a.Generation) != nil {
		start.FromZero = a.Generation + 1
	}
	return start
}

// AgentLaunches reads the claim agent: its generation now, whether its row records a process, and
// each of its launch rows from the generation since on. A claim the store does not hold has
// generation 0, no process and no launch.
func (s *Postgres) AgentLaunches(ctx context.Context, tx pgx.Tx, agent claim.Token, since uint64) (AgentLaunches, error) {
	launches, err := agentNow(ctx, tx, agent)
	if err != nil {
		return AgentLaunches{}, err
	}
	if since > math.MaxInt64 {
		return launches, nil
	}
	if launches.Launches, err = launchRows(ctx, tx, agent, int64(since), math.MaxInt64); err != nil {
		return AgentLaunches{}, fmt.Errorf("read the launches of %s from %d: %w", agent, since, err)
	}
	return launches, nil
}

// AgentLaunchNow reads the claim agent as AgentLaunches does, with its launch row of its generation
// now alone: the one row a step's start reads (AgentLaunches.StartTotals). Each launch adds a row,
// and the start reads in its fact's transaction, so it reads no other. A claim with no row at its
// generation has no launch, and a claim the store does not hold has generation 0 and no process.
func (s *Postgres) AgentLaunchNow(ctx context.Context, tx pgx.Tx, agent claim.Token) (AgentLaunches, error) {
	launches, err := agentNow(ctx, tx, agent)
	if err != nil {
		return AgentLaunches{}, err
	}
	generation := int64(launches.Generation)
	if launches.Launches, err = launchRows(ctx, tx, agent, generation, generation); err != nil {
		return AgentLaunches{}, fmt.Errorf("read the launch of %s at %d: %w", agent, generation, err)
	}
	return launches, nil
}

// agentNow is the claim agent's generation now and whether its row records a process, with no
// launch row: generation 0 and no process for a claim the store does not hold.
func agentNow(ctx context.Context, tx pgx.Tx, agent claim.Token) (AgentLaunches, error) {
	var launches AgentLaunches
	var generation int64
	err := tx.QueryRow(ctx, `select generation, locator is not null from claims where token = $1`, string(agent)).Scan(&generation, &launches.Live)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return AgentLaunches{}, fmt.Errorf("read the claim %s: %w", agent, err)
	}
	launches.Generation = uint64(generation)
	return launches, nil
}

// launchRows is each launch row of agent from generation from to generation to, by generation.
func launchRows(ctx context.Context, tx pgx.Tx, agent claim.Token, from, to int64) ([]Launch, error) {
	rows, err := tx.Query(ctx, `select generation, newest, final, coalesce(role_profile, '') from claim_launches
		where claim = $1 and generation between $2 and $3 order by generation`, string(agent), from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var launches []Launch
	for rows.Next() {
		var launch Launch
		var launched int64
		var newest, final []byte
		if err := rows.Scan(&launched, &newest, &final, &launch.Profile); err != nil {
			return nil, fmt.Errorf("read a launch: %w", err)
		}
		launch.Generation = uint64(launched)
		if launch.Newest, err = launchReadOf(newest); err != nil {
			return nil, fmt.Errorf("read the newest read at %d: %w", launch.Generation, err)
		}
		if launch.Final, err = launchReadOf(final); err != nil {
			return nil, fmt.Errorf("read the final totals at %d: %w", launch.Generation, err)
		}
		launches = append(launches, launch)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return launches, nil
}

// launchReadOf is the read a launch column holds, nil for SQL null.
func launchReadOf(column []byte) (*LaunchRead, error) {
	if column == nil {
		return nil, nil
	}
	var read LaunchRead
	if err := json.Unmarshal(column, &read); err != nil {
		return nil, err
	}
	return &read, nil
}

// KeepLaunch records an actual launch's immutable profile, leaving any existing row unchanged.
// The process-start fact and the independent final-totals keeper can arrive in either order.
func (s *Postgres) KeepLaunch(ctx context.Context, tx pgx.Tx, key LaunchKey, profile string) error {
	if key.Generation == 0 || key.Generation > math.MaxInt64 {
		return fmt.Errorf("record the launch of %s: invalid generation %d", key.Claim, key.Generation)
	}
	_, err := tx.Exec(ctx, `insert into claim_launches (claim, generation, role_profile)
		values ($1, $2, nullif($3::text, '')) on conflict do nothing`, string(key.Claim), int64(key.Generation), profile)
	return err
}

// KeepRead keeps read as the newest read of the launch key where its Read is above the one the
// store holds, or the store holds none. Two facts can read one launch in either order, so the read
// that commits later can be the older. A launch with no row, one that started under the release
// before, gets its row with read and no profile: a step keeps a read only of the generation its
// claim's row records a process at (workflow's keepStartTotals and writeCounts), and the claim
// write that records a process adds that launch's row with its profile in the same statement
// (store's upsertClaim), so a launch of this release always has its row before a read is kept.
func (s *Postgres) KeepRead(ctx context.Context, tx pgx.Tx, key LaunchKey, read LaunchRead) error {
	return keepLaunchRead(ctx, tx, key, read, "", "newest", `on conflict (claim, generation) do update set newest = excluded.newest
		where claim_launches.newest is null
		or (claim_launches.newest->'totals'->>'read')::numeric < (excluded.newest->'totals'->>'read')::numeric`)
}

// KeepFinal keeps final as the final totals of the launch key where the store holds none. The shim
// sends them once, when its harness exits, so the first one kept stands. The shim says hello once
// the try's write of the launch's boot token commits, before the runtime has answered the start,
// so a harness that exits at once, or a launch whose write of its process the store did not take,
// can send its final totals before any claim write adds the launch's row. Such a launch gets its
// row here, with profile, the role profile the daemon started that launch on, which upsertClaim's
// later insert then leaves as it stands: "" where the daemon does not know it, as for a launch an
// earlier daemon or release started, which writes none rather than a guess. That unknown launch
// still keeps its totals; the recorded transcript's own profile is kept separately in
// supervise.Claim.SessionRun, never inferred from this launch's unknown profile.
func (s *Postgres) KeepFinal(ctx context.Context, tx pgx.Tx, key LaunchKey, final LaunchRead, profile string) error {
	return keepLaunchRead(ctx, tx, key, final, profile, "final", `on conflict (claim, generation) do update set final = excluded.final
		where claim_launches.final is null`)
}

// keepLaunchRead writes read into column of the launch key's row, inserting the row where it is
// missing with profile as its role profile (null for ""). Where the row stands, onConflict decides
// whether read replaces what column holds, and its profile stays as the statement that added the
// row wrote it.
func keepLaunchRead(ctx context.Context, tx pgx.Tx, key LaunchKey, read LaunchRead, profile, column, onConflict string) error {
	if key.Generation == 0 || key.Generation > math.MaxInt64 {
		return fmt.Errorf("keep the %s totals of %s: generation %d names no launch", column, key.Claim, key.Generation)
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		return fmt.Errorf("keep the %s totals of %s at %d: %w", column, key.Claim, key.Generation, err)
	}
	if _, err := tx.Exec(ctx, `insert into claim_launches (claim, generation, `+column+`, role_profile) values ($1, $2, $3, nullif($4::text, '')) `+onConflict,
		string(key.Claim), int64(key.Generation), encoded, profile); err != nil {
		return fmt.Errorf("keep the %s totals of %s at %d: %w", column, key.Claim, key.Generation, err)
	}
	return nil
}

// StepAgentClaims is each live claim whose agent a fact of issue can start or end a step of: the
// issue's own claims and every architect of its tree, a queued claim among them, since a claim
// whose session ended still holds its role, but no over claim (the store's mark over). The two
// are two keyed reads in one union: the issue's claims through claims_issue, and the tree's live
// architects through claims_architect, which holds them alone, where claims_tree would read every
// claim the tree ever held. The daemon builds claims_architect while it serves
// (store.Store.BuildClaimIndexes); until that build ends, the planner reads the arm through
// claims_tree. The architect arm names no project, since an operator's spawn makes an architect of
// another project's root under this daemon's claim project; it says `not over`, the predicate of
// claims_architect, so the planner can use it.
func (s *Postgres) StepAgentClaims(ctx context.Context, tx pgx.Tx, issue string) ([]claim.Token, error) {
	// The over mark is read beside each token of the issue's own arm, not named in its condition, so
	// that arm keeps claims_issue rather than the partial claims_live; the architect arm says
	// `not over`, the predicate of claims_architect.
	rows, err := tx.Query(ctx, `select c.token, c.over from claims c where c.issue = $1
		union
		select token, over from claims where tree = (select tree from issues where key = $1) and role = 'architect' and not over
		order by token`, issue)
	if err != nil {
		return nil, fmt.Errorf("read the agents of the steps of %s: %w", issue, err)
	}
	type agentRow struct {
		Token string
		Over  bool
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[agentRow])
	if err != nil {
		return nil, fmt.Errorf("read the agents of the steps of %s: %w", issue, err)
	}
	agents := make([]claim.Token, 0, len(found))
	for _, row := range found {
		if !row.Over {
			agents = append(agents, claim.Token(row.Token))
		}
	}
	return agents, nil
}
