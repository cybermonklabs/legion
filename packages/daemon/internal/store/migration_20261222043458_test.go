package store

import (
	"context"
	"reflect"
	"testing"
)

// The idle-release migration converts released claims first; the following migration converts
// operator and controller suspensions without changing the surviving sources.
func TestSuspensionMigrationsConvertRemovedSourcesAndRefuseThem(t *testing.T) {
	t.Parallel()
	const idleRemoved, suspensionRemoved = 20261222043457, 20261222043458
	st := emptyStore(t)
	migrateThrough(t, st, idleRemoved-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
		session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, 'architect', 1, 'suspended', source, '', '', 0, 0, 0, 0
		from (values ('one', 'LEGION-1', 'released'), ('two', 'LEGION-2', 'operator'),
			('three', 'LEGION-3', 'controller'), ('four', 'LEGION-4', 'exit'),
			('five', 'LEGION-5', 'unknown'), ('six', 'LEGION-6', 'daemon')) seed(token, issue, source)`)
	const sources = `select token || ' ' || suspended_by from claims order by token`
	if got, want := rowsAsText(t, st, sources), []string{"five unknown", "four exit", "one released", "six daemon", "three controller", "two operator"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before the migrations = %q, want %q", got, want)
	}
	migrateThrough(t, st, idleRemoved)
	if got, want := rowsAsText(t, st, sources), []string{"five unknown", "four exit", "one daemon", "six daemon", "three controller", "two operator"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after idle release removal = %q, want %q", got, want)
	}
	migrateThrough(t, st, suspensionRemoved)
	if got, want := rowsAsText(t, st, sources), []string{"five unknown", "four exit", "one daemon", "six daemon", "three daemon", "two daemon"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after suspension removal = %q, want %q", got, want)
	}
	for _, source := range []string{"released", "operator", "controller"} {
		if _, err := st.Pool().Exec(context.Background(), `update claims set suspended_by = $1 where token = 'one'`, source); err == nil {
			t.Errorf("the final schema accepted suspension source %q", source)
		}
	}
}
