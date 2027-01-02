package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type phaseRowsRecords struct {
	record.Store
	rows []record.PhaseRow
}

func (r phaseRowsRecords) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return r.rows, nil
}
