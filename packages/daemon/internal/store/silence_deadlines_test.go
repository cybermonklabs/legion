package store

import (
	"reflect"
	"testing"
)

// The migration that adds the silence deadlines gives each claim of an issue that rests between
// turns at the roll forward a deadline due at once, so the first wake judges it; a working claim
// and a claim of no issue get none.
func TestTheSilenceDeadlinesMigrationGivesEachRestingClaimADeadlineDueAtOnce(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, silenceDeadlinesVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-209-implementer', 'legion', 'LEGION-208', 'LEGION-209', 'implementer', 1, '', '', 'idle', 0, 0, 0, 0),
		('legion-legion-legion-209-tester', 'legion', 'LEGION-208', 'LEGION-209', 'tester', 1, '', '', 'ready', 0, 0, 0, 0),
		('legion-legion-legion-209-reviewer', 'legion', 'LEGION-208', 'LEGION-209', 'reviewer', 1, '', '', 'working', 0, 0, 0, 0),
		('legion-legion-controller', 'legion', '', '', 'controller', 1, '', '', 'ready', 0, 0, 0, 0)`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := rowsAsText(t, st, `select token || ' ' || project || ' ' || issue || ' ' || (due = 'epoch')::text from silence_deadlines order by token`)
	want := []string{
		"legion-legion-legion-209-implementer legion LEGION-209 true",
		"legion-legion-legion-209-tester legion LEGION-209 true",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the roll forward wrote the deadlines %v, want %v", got, want)
	}
}
