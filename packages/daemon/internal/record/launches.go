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

type LaunchKey struct {
	Claim      claim.Token
	Generation uint64
}

type StartLaunch struct {
	Generation uint64 `json:"generation"`
	Live       bool   `json:"live"`
	FromZero   uint64 `json:"fromZero"`
}

type Launch struct {
	Generation uint64
	Profile    string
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

func (a AgentLaunches) StartLaunch() StartLaunch {
	start := StartLaunch{Generation: a.Generation, Live: a.Live, FromZero: a.Generation}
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
	rows, err := tx.Query(ctx, `select generation, coalesce(role_profile, '') from claim_launches
		where claim = $1 and generation between $2 and $3 order by generation`, string(agent), from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var launches []Launch
	for rows.Next() {
		var launch Launch
		var launched int64
		if err := rows.Scan(&launched, &launch.Profile); err != nil {
			return nil, fmt.Errorf("read a launch: %w", err)
		}
		launch.Generation = uint64(launched)
		launches = append(launches, launch)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return launches, nil
}

func (s *Postgres) KeepLaunch(ctx context.Context, tx pgx.Tx, key LaunchKey, profile string) error {
	if key.Generation == 0 || key.Generation > math.MaxInt64 {
		return fmt.Errorf("record the launch of %s: invalid generation %d", key.Claim, key.Generation)
	}
	_, err := tx.Exec(ctx, `insert into claim_launches (claim, generation, role_profile)
		values ($1, $2, nullif($3::text, '')) on conflict do nothing`, string(key.Claim), int64(key.Generation), profile)
	return err
}
