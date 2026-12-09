package store

import "testing"

// TestTheRollForwardReadsNoEntryARollbackPastTheEntriesNumberedAgain's scenario on a store that
// emptyStore and migrateThrough through the newest version make: the roll forward's
// 20261117064152_step_starts_roll_forward.up.sql reads the applied_at of 20261111225552 against the
// rollback's taken_at, and keeps its verdict.
//
// Control: invert that comparison (v.applied_at < r.taken_at) in a copy of the migration, and the
// roll forward reads the entries numbered again: LEGION-361 step 3, which the earlier release did
// not move, is ended as uncounted.
func TestTheRollForwardReadsNoEntryARollbackPastTheEntriesOnAClonedTemplate(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	_, latest := latestMigration(t)
	migrateThrough(t, store, latest)
	s := rollBackStore{t: t, store: store}
	s.issue("LEGION-361", "LEGION-361", "testing", "", 1)
	s.entry("LEGION-361", "tester")
	s.entry("LEGION-361", "tester")
	s.row("LEGION-361", "step", 3, "open")
	s.issue("LEGION-362", "LEGION-362", "accepting", "", 1)
	s.entry("LEGION-362", "reviewer")
	s.entry("LEGION-362", "reviewer")
	s.row("LEGION-362", "step", 4, "ended")
	s.wayBack()
	s.exec(`update issues set phase = 'retro' where key = 'LEGION-362'`)
	s.exec(`update phases set entry = 1 where entry > 0`)
	s.exec(`update schema_version set applied_at = now() + interval '1 minute' where version = 20261111225552`)
	s.rollForward()
	starts, ends := s.starts(), s.ends()
	if got := starts["LEGION-361 step 3"]; got.run != "open" || len(ends["LEGION-361"]) != 0 {
		t.Errorf("after the roll forward LEGION-361 step 3 = %+v with ends %+v, want its run open: the earlier release did not move it", got, ends["LEGION-361"])
	}
	if got := starts["LEGION-362 step 4"]; got.run != "uncounted" {
		t.Errorf("after the roll forward LEGION-362 step 4 = %+v, want uncounted: no entry says the earlier release ran no review", got)
	}
}
