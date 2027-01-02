package sandboxmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// Records keeps the move records in the daemon's store, in sandbox_moves.
type Records struct{ Store *store.Store }

func (r Records) ReadMoves(ctx context.Context, project string) ([]Record, error) {
	rows, err := r.Store.ReadSandboxMoves(ctx, project)
	if err != nil {
		return nil, err
	}
	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		var rec Record
		if err := json.Unmarshal(row.Record, &rec); err != nil {
			return nil, fmt.Errorf("read the move record of %s: %w", row.Sandbox, err)
		}
		// The row's columns are what the store compares; the record agrees with them.
		rec.SandboxUID, rec.Sandbox, rec.Kind, rec.Issue, rec.Phase = row.SandboxUID, row.Sandbox, Kind(row.Kind), row.Issue, Phase(row.Phase)
		records = append(records, rec)
	}
	return records, nil
}

func (r Records) WriteMove(ctx context.Context, rec Record, from Phase) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	err = r.Store.WriteSandboxMove(ctx, store.SandboxMove{SandboxUID: rec.SandboxUID, Project: rec.Project, Sandbox: rec.Sandbox,
		Kind: string(rec.Kind), Issue: rec.Issue, Phase: string(rec.Phase), Record: data}, string(from))
	if errors.Is(err, store.ErrSandboxMoveChanged) {
		return errors.Join(ErrMoveChanged, err)
	}
	return err
}
