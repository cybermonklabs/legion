package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

type LaunchKey struct {
	Claim      claim.Token
	Generation uint64
}

type LaunchRead struct {
	Totals      shimwire.Totals `json:"totals"`
	At          time.Time       `json:"at"`
	StableSince time.Time       `json:"stableSince,omitzero"`
}

// FinalCovers reports whether a terminal read gives the totals at the boundary.
// A later final requires observation of the same stream through that boundary.
func (r LaunchRead) FinalCovers(boundary time.Time) bool {
	return !r.At.IsZero() && (!r.At.After(boundary) ||
		!r.StableSince.IsZero() && !r.StableSince.After(boundary))
}

type StartTotals struct {
	Generation uint64      `json:"generation"`
	Live       bool        `json:"live"`
	Read       *LaunchRead `json:"read,omitempty"`
	FromZero   uint64      `json:"fromZero"`
}

type Launch struct {
	Generation    uint64
	Newest, Final *LaunchRead
	Profile       string
}

type AgentLaunches struct {
	Generation uint64
	Live       bool
	Launches   []Launch
}

func (a AgentLaunches) At(generation uint64) *Launch {
	for i := range a.Launches {
		if a.Launches[i].Generation == generation {
			return &a.Launches[i]
		}
	}
	return nil
}

func (a AgentLaunches) StartTotals(used *LaunchRead) StartTotals {
	start := StartTotals{Generation: a.Generation, Live: a.Live, Read: used, FromZero: a.Generation}
	if a.Live || a.At(a.Generation) != nil {
		start.FromZero = a.Generation + 1
	}
	return start
}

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

func (s *Postgres) KeepLaunch(ctx context.Context, tx pgx.Tx, key LaunchKey, profile string) error {
	if key.Generation == 0 || key.Generation > math.MaxInt64 {
		return fmt.Errorf("record the launch of %s: invalid generation %d", key.Claim, key.Generation)
	}
	_, err := tx.Exec(ctx, `insert into claim_launches (claim, generation, role_profile)
		values ($1, $2, nullif($3::text, '')) on conflict do nothing`, string(key.Claim), int64(key.Generation), profile)
	return err
}

func (s *Postgres) KeepRead(ctx context.Context, tx pgx.Tx, key LaunchKey, read LaunchRead) error {
	return KeepLaunchRead(ctx, tx, key, read, "")
}

// KeepLaunchRead keeps a nonfinal sample and uses profile only when it creates the launch row.
func KeepLaunchRead(ctx context.Context, tx pgx.Tx, key LaunchKey, read LaunchRead, profile string) error {
	return keepLaunchRead(ctx, tx, key, read, profile, "newest", `on conflict (claim, generation) do update set newest = excluded.newest
		where claim_launches.newest is null
		or (claim_launches.newest->'totals'->>'read')::numeric < (excluded.newest->'totals'->>'read')::numeric`)
}

func (s *Postgres) KeepFinal(ctx context.Context, tx pgx.Tx, key LaunchKey, final LaunchRead, profile string) error {
	return keepLaunchRead(ctx, tx, key, final, profile, "final", `on conflict (claim, generation) do update set final = excluded.final
		where claim_launches.final is null`)
}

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

func (s *Postgres) StepAgentClaims(ctx context.Context, tx pgx.Tx, issue string) ([]claim.Token, error) {
	rows, err := tx.Query(ctx, `select c.token, c.over from claims c where c.issue = $1 order by c.token`, issue)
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
