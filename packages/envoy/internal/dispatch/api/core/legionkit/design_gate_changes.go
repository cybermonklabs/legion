package legionkit

import (
	"context"
	"errors"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type DesignGateRecord struct {
	Gates       []core.IssueDesignGate `json:"-" dispatch:"private"`
	Open        *bool                  `json:"-" dispatch:"private"`
	OpenPresent bool                   `json:"-" dispatch:"private"`
}

func ReadDesignGateRecord(ctx context.Context, tx pgx.Tx, issue string) (DesignGateRecord, error) {
	var record DesignGateRecord
	batch := &pgx.Batch{}
	batch.Queue(core.IssueDesignGatesStatement, issue, model.GatedStepsKnown).Query(func(rows pgx.Rows) error {
		gates, err := core.ScanIssueDesignGates(rows)
		record.Gates = gates
		return err
	})
	batch.Queue(`select open, open_present from design_gate_publications where issue = $1`, issue).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&record.Open, &record.OpenPresent); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return record, tx.SendBatch(ctx, batch).Close()
}

func (record DesignGateRecord) Equal(other DesignGateRecord) bool {
	return sameOptionalBool(record.Open, other.Open) && record.OpenPresent == other.OpenPresent &&
		slices.EqualFunc(record.Gates, other.Gates, func(a, b core.IssueDesignGate) bool {
			return a.Step == b.Step && a.ArtifactID == b.ArtifactID && sameOptionalBool(a.Holds, b.Holds)
		})
}

func sameOptionalBool(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
