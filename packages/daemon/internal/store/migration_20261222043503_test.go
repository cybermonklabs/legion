package store

import (
	"strings"
	"testing"
)

// pauseStopsOfTheControllerVersion is 20261222043503_pause_stops_of_the_controller.
const pauseStopsOfTheControllerVersion = 20261222043503

// Before 20261222043503 a pause stop of no issue is refused; after it the controller's stop of no
// issue is admitted, and a stop of no issue of any other role is still refused, as is a stop
// whose issue is no issue key. A stop of an issue, written before the migration in its own shape,
// is kept.
func TestTheUpgradeAdmitsTheControllersPauseStopAlone(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, pauseStopsOfTheControllerVersion-1)
	execAll(t, st, `insert into project_pauses (id, project, began_at, by_kind, by_session, reason)
		values (1, 'LEGION', now(), 'operator', '', 'the model provider is down')`,
		`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
		values (1, 'LEGION', 'legion-legion-legion-208-implementer', 'LEGION-208', 'implementer', now())`)
	controllerStop := `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
		values (1, 'LEGION', 'legion-legion-controller', '', 'controller', now())`
	if _, err := st.Pool().Exec(t.Context(), controllerStop); err == nil || !strings.Contains(err.Error(), "project_pause_stops_issue_check") {
		t.Fatalf("the controller's stop of no issue before the migration = %v, want the issue check's refusal", err)
	}

	migrateThrough(t, st, pauseStopsOfTheControllerVersion)

	execAll(t, st, controllerStop)
	for name, insert := range map[string]string{
		"a stop of no issue of another role": `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
			values (1, 'LEGION', 'legion-legion-legion-209-tester', '', 'tester', now())`,
		"the controller's stop of a word that is no issue key": `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
			values (1, 'LEGION', 'legion-legion-controller-2', 'legion', 'controller', now())`,
	} {
		if _, err := st.Pool().Exec(t.Context(), insert); err == nil || !strings.Contains(err.Error(), "project_pause_stops_issue_check") {
			t.Errorf("%s after the migration = %v, want the issue check's refusal", name, err)
		}
	}
	got := rowsAsText(t, st, `select claim || ' ' || issue || ' ' || role from project_pause_stops order by claim`)
	want := []string{"legion-legion-controller  controller", "legion-legion-legion-208-implementer LEGION-208 implementer"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("the pause stops after the migration = %q, want %q", got, want)
	}
}
