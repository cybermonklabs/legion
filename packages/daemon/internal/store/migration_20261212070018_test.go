package store

import (
	"context"
	"reflect"
	"testing"
)

// intakeEpochsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const intakeEpochsVersion = 20261212070018

// intakeEpochsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const intakeEpochsRelease = "the release that keeps each intake consumer's epochs"

// 20261212070018 replaces consumer_positions with intake_epochs, carrying each position as its
// consumer's first epoch, opened, with no chain start (the consumer ran before epochs were kept).
// Its way back, the last paragraph of the migration's header (migrations.WayBack), puts each
// consumer's newest checkpoint back in consumer_positions, drops intake_epochs and the failures'
// origin, and deletes the migration's version row, so the roll-forward's Migrate runs the file
// again and the epochs come back. Without the version row's delete the roll-forward would find
// the migration recorded and boot with no intake_epochs table.
func TestTheIntakeEpochsMigrationCarriesEachPositionAndItsWayBackLetsItRunAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, intakeEpochsVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into consumer_positions (consumer, stream_seq, stream_time) values ('legion-go-ACME-dispatch', 41, '2026-12-01T00:00:00Z')`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the intake epochs: %v", err)
	}

	exec(wayBackOf(t, intakeEpochsVersion, intakeEpochsRelease))
	const gone = `select count(*)::text from schema_version where version = 20261212070018
		union all select count(*)::text from information_schema.tables where table_schema = current_schema() and table_name = 'intake_epochs'
		union all select count(*)::text from information_schema.columns where table_name = 'intake_failures' and column_name = 'origin'`
	if got := rowsAsText(t, store, gone); !reflect.DeepEqual(got, []string{"0", "0", "0"}) {
		t.Fatalf("after the way back the version row, intake_epochs and the failures' origin count %v, want none of them", got)
	}
	const positions = `select consumer || ' ' || stream_seq from consumer_positions`
	if got, want := rowsAsText(t, store, positions), []string{"legion-go-ACME-dispatch 41"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("consumer_positions after the way back = %v, want %v", got, want)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	const epochs = `select consumer || ' ' || epoch || ' ' || checkpoint_seq || ' opened ' || (opened_at is not null) ||
		' chain start ' || coalesce(chain_started_at::text, 'none') from intake_epochs`
	if got, want := rowsAsText(t, store, epochs), []string{"legion-go-ACME-dispatch 1 41 opened true chain start none"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("intake_epochs after the roll forward = %v, want %v: the position again, as an opened first epoch with no chain start", got, want)
	}
}
