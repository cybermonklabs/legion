package core

import (
	"context"
	"errors"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type designGateRecord struct {
	Gates       []IssueDesignGate `json:"-" dispatch:"private"`
	open        *bool
	openPresent bool
}

func ReadDesignGateRecord(ctx context.Context, tx pgx.Tx, issue string) (designGateRecord, error) {
	var record designGateRecord
	batch := &pgx.Batch{}
	batch.Queue(IssueDesignGatesStatement, issue, model.GatedStepsKnown).Query(func(rows pgx.Rows) error {
		gates, err := ScanIssueDesignGates(rows)
		record.Gates = gates
		return err
	})
	batch.Queue(`select open, open_present from design_gate_publications where issue = $1`, issue).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&record.open, &record.openPresent); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return record, tx.SendBatch(ctx, batch).Close()
}

func (record designGateRecord) equal(other designGateRecord) bool {
	return sameOptionalBool(record.open, other.open) && record.openPresent == other.openPresent &&
		slices.EqualFunc(record.Gates, other.Gates, func(a, b IssueDesignGate) bool {
			return a.Step == b.Step && a.ArtifactID == b.ArtifactID && sameOptionalBool(a.Holds, b.Holds)
		})
}

func sameOptionalBool(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
