package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/pgdsn"
)

var checkedEmbeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return pgmigrate.Load(migrationFiles, "migrations")
})

func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	migrations, err := checkedEmbeddedMigrations()
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	if err := pgdsn.Refusal(DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	config, err := ConnConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	defer conn.Close(ctx)
	check, err := pgmigrate.CheckVersions(ctx, conn, migrations, versionTable)
	if err != nil {
		return check, err
	}
	for _, refusalErr := range check.Refusals {
		var refusal *pgmigrate.Refusal
		if errors.As(refusalErr, &refusal) {
			refusal.File.Replaces = slices.Clone(refusal.File.Replaces)
			if refusal.File.Baseline != nil {
				baseline := *refusal.File.Baseline
				baseline.Covers = slices.Clone(baseline.Covers)
				refusal.File.Baseline = &baseline
			}
		}
	}
	return check, nil
}

// UnappliedMigrations is the versions that the database does not record, in order: those of this
// build's files, and those that its baseline covers and it holds no file of (pgmigrate.MissingCovers).
func UnappliedMigrations(ctx context.Context, tx pgx.Tx) ([]int, error) {
	migrations, err := EmbeddedMigrations()
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	recorded, err := pgmigrate.RecordedVersions(ctx, tx, versionTable)
	if err != nil {
		return nil, err
	}
	unapplied := pgmigrate.MissingCovers(migrations, recorded)
	for _, migration := range pgmigrate.Unrecorded(migrations, recorded) {
		unapplied = append(unapplied, migration.Version)
	}
	slices.Sort(unapplied)
	return unapplied, nil
}
