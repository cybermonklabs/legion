package textcheck

import (
	"strings"
	"testing"
)

// migrationReadersExempt names the functions of test code that read shipped migration text and
// run none of it, by file and function, each with what it does with the text instead. A listed
// function that answers a value answers nothing its callers could run as the migration: a name, a
// version, or the way back a migration's header comment holds, an operator's rollback.
var migrationReadersExempt = map[string]string{
	"internal/admit/architect_upgrade_test.go headerWayBack": "answers the way back the header comment of a migration holds, " +
		"the transaction an operator runs to roll back, which its callers run or compare; it answers no statement of the migration",
	"internal/admit/architect_upgrade_test.go leftStanding": "reads the embedded set for its versions, the ones the ways back " +
		"leave recorded, and runs none",
	"internal/daemon/state_fixtures_test.go withNoSchemaVersion": "reads the embedded set for its newest version, which it writes " +
		"over the state body's schema version; it answers that JSON body and runs no migration",
	"internal/daemon/step_records_test.go stepRecordsRig.wayBackEnding": "looks a migration up by the end of its name and answers " +
		"the way back its header comment holds (migrations.WayBack), which the rig runs as an operator's rollback; it answers no " +
		"statement of the migration",
	"internal/daemon/upgrade_phase_entry_test.go migrationsAbove": "counts the embedded migrations preEntryStore withholds " +
		"(withheldByFixture), and runs none",
	"internal/daemon/upgrade_phase_entry_way_back_test.go wayBackBlockOfTheHeader": "answers the way back block the header comment " +
		"of a migration holds, which its callers compare with the guide's extract or run as an operator's rollback; it answers no " +
		"statement of the migration",
	"internal/daemon/upgrade_phase_entry_way_back_test.go upgradeRecoveryReadsAnswer": "runs the ways back the headers' comments " +
		"hold (wayBackBlockOfTheHeader), an operator's rollback, and reads the embedded set only to count the versions they leave " +
		"recorded; it runs no migration",
	"internal/store/migration_20261118073048_test.go headerWayBack": "answers the way back the header comment of a migration holds, " +
		"the transaction an operator runs to roll back, which its callers run; it answers no statement of the migration",
	"internal/store/migrations/embed_test.go TestTheEmbeddedMigrationsKeepTheIdentifierRule": "loads the embedded set to hold it " +
		"to Load's identifier rule, and runs none",
	"internal/store/migrations/next_number_test.go TestLoadRefusesANewMigrationNumberedAfterTheShippedSet": "copies the embedded set " +
		"into an fstest.MapFS beside one more numbered file for Load to refuse, and runs none",
	"internal/store/migrations/outbox_kind_check_test.go TestNoMigrationButTheBasesWritersWritesTheKindCheck": "reads each " +
		"migration's text for the writes of outbox_kind_check (refusedKindCheckWriters), and runs none",
	"internal/store/migrations/way_back_test.go TestTheStepRecordsRollForwardCarriesItsWayBack": "reads the roll forward's name " +
		"and the lines of the way back its header comment holds (WayBack), and runs neither",
	"internal/store/store_test.go latestMigration": "answers how many migrations the store embeds and the newest one's version, " +
		"which Migrate's tests compare with what it applied; it runs none",
	"internal/textcheck/phase_entry_migrations_doc_test.go embeddedMigrationsAboveThePhaseEntry": "answers the names of the " +
		"embedded migrations, which the guide's list is held to; it runs none",
	"internal/textcheck/step_records_way_back_doc_test.go migrationNames": "answers the names of the embedded migrations of the " +
		"versions given, which the guides' entries are held to; it runs none",
}

// Every migration a test runs is timed, whoever runs it. The store applies one through its Report
// point, apply (internal/store/store.go), which reports it to migrationtime and so to testdbcost's
// observer; test code that runs a migration's statements itself runs them inside
// testdbcost.Migration. Two rules over every Go file of the module hold that:
//
//   - an Exec(<ctx>, <x>.SQL), with no argument after the statement, outside the Report point's
//     file runs inside a testdbcost.Migration call (a call that passes arguments runs a statement
//     of its own, not a migration);
//   - a function of a test file, or of a test helper package, that reads shipped migration text
//     (migrations.All, or a ReadFile whose path names a migrations directory, by a literal or a
//     constant of its package) calls testdbcost.Migration, hands the text to a runner that reports
//     it (the store's Migrate, migrate or apply, or the store tests' migrateThrough), or answers
//     it to callers judged the same way (admit's embeddedMigration), or is listed in
//     migrationReadersExempt with what it does with the text instead.
//
// The Report point's file calls reportMigration, which keeps its Exec out of the first rule.
func TestEveryShippedMigrationATestRunsIsTimed(t *testing.T) {
	t.Parallel()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	if offences := inventory.untimedMigration; len(offences) > 0 {
		t.Fatalf("%d migrations a test runs are not timed:\n\t%s\n"+
			"run each inside testdbcost.Migration(t, database, version, name, func() error { ... }), or hand it to the store's runner (packages/envoy/testdbcost)",
			len(offences), strings.Join(offences, "\n\t"))
	}
}
