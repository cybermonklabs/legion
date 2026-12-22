package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ParkedResume keeps the status sequence and the gate wait the live workflow
// clears when the root leaves. Only a controller park can carry a gate wait.
type ParkedResume struct {
	Seq         int64
	At          time.Time
	Gate        string
	GateVersion int
}

func (s *Postgres) PutParkedResume(ctx context.Context, tx pgx.Tx, root Issue, park ParkedResume) error {
	_, at := markValues(EventMark{At: park.At})
	_, err := tx.Exec(ctx, `insert into parked_resumes (issue, generation, park_seq, parked_at, gate_artifact, gate_version)
		values ($1, $2, $3, $4, $5, $6) on conflict (issue) do update set generation = excluded.generation,
		park_seq = excluded.park_seq, parked_at = excluded.parked_at,
		gate_artifact = excluded.gate_artifact, gate_version = excluded.gate_version
		where parked_resumes.park_seq < excluded.park_seq`, root.Key, root.Generation, park.Seq, at, park.Gate, park.GateVersion)
	if err != nil {
		return fmt.Errorf("record the park of %s: %w", root.Key, err)
	}
	return nil
}

func (s *Postgres) ParkedResume(ctx context.Context, tx pgx.Tx, root Issue) (ParkedResume, error) {
	var park ParkedResume
	var at *time.Time
	err := tx.QueryRow(ctx, `select park_seq, parked_at, gate_artifact, gate_version from parked_resumes
		where issue = $1 and generation = $2`, root.Key, root.Generation).Scan(&park.Seq, &at, &park.Gate, &park.GateVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return ParkedResume{}, nil
	}
	if err != nil {
		return ParkedResume{}, fmt.Errorf("read the park of %s: %w", root.Key, err)
	}
	if at != nil {
		park.At = at.UTC()
	}
	return park, nil
}
