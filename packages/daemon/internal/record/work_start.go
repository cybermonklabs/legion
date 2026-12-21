package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type WorkStart struct {
	At         time.Time   `json:"at"`
	Generation uint64      `json:"generation,omitempty"`
	Claim      claim.Token `json:"claim,omitempty"`
	Session    string      `json:"session,omitempty"`
	Summary    string      `json:"summary,omitempty"`
	Report     string      `json:"report,omitempty"`
}

// ReportedByArchitect distinguishes an owner report from an earlier start backfilled on upgrade.
func (s *WorkStart) ReportedByArchitect() bool {
	return s != nil && s.Claim != ""
}

func (s *Postgres) RecordWorkStart(ctx context.Context, tx pgx.Tx, key string, generation uint64, start WorkStart) error {
	result, err := tx.Exec(ctx, `update issues set work_start = $3::jsonb where key = $1 and generation = $2 and work_start is null`, key, generation, start)
	if err != nil {
		return fmt.Errorf("record work start of %s: %w", key, err)
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("record work start of %s: no unstarted issue at generation %d", key, generation)
	}
	noteIssueWrite(ctx, key)
	return nil
}
