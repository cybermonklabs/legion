package waysback

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func plantedMigration(version int, name string, header ...string) migrations.Migration {
	lines := []string{"-- " + name + ".up.sql — a migration of the runner's tests.", "--"}
	for _, line := range header {
		lines = append(lines, strings.TrimRight("-- "+line, " "))
	}
	return migrations.Migration{Version: version, Name: name + ".up.sql", SQL: strings.Join(append(lines, "select 1;"), "\n") + "\n"}
}

func withWayBack(version int, name string, statements ...string) migrations.Migration {
	return plantedMigration(version, name, slices.Concat([]string{"begin;"}, statements, []string{"commit;"})...)
}

func withNoWayBack(version int, name string, prose ...string) migrations.Migration {
	return plantedMigration(version, name, append(prose, "", "It carries no way back.")...)
}

func stepNames(steps []step) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Migration.Name
	}
	return names
}

func TestTheRunnerSelectsBySetsAndOrdersByWhatTheStoreApplied(t *testing.T) {
	t.Parallel()
	newer := []migrations.Migration{
		withWayBack(1, "0001_a", "drop table a;", "delete from schema_version where version = 1;"),
		withNoWayBack(2, "0002_b"),
		withWayBack(3, "0003_c", "drop table c;", "delete from schema_version where version = 3;"),
		withWayBack(4, "0004_d", "drop table d;", "delete from schema_version where version = 4;"),
		withNoWayBack(5, "0005_e"),
		withWayBack(6, "0006_f", "drop table f;", "delete from schema_version where version = 6;"),
	}
	at := func(minute int) time.Time { return time.Date(2026, 12, 30, 12, minute, 0, 0, time.UTC) }
	// The earlier release held 1, 2 and 4. 3 landed late, under the newer release, below 4; 5 and 6 came
	// with it, 3 and 5 in one moment.
	recorded := []recordedVersion{{4, at(2)}, {1, at(1)}, {5, at(3)}, {6, at(4)}, {2, at(1)}, {3, at(3)}}
	steps, refusals := selectSteps(recorded, []int{1, 2, 4}, newer)
	if len(refusals) != 0 {
		t.Fatalf("the selection refused %q", refusals)
	}
	if got, want := stepNames(steps), []string{"0006_f.up.sql", "0005_e.up.sql", "0003_c.up.sql"}; !slices.Equal(got, want) {
		t.Fatalf("the selection ran %q, want %q: the late 3 by the sets, and 5 before 3 at one moment", got, want)
	}
	if steps[1].WayBack != "" || steps[0].WayBack != "drop table f;\ndelete from schema_version where version = 6;" {
		t.Fatalf("the ways back read %q and %q; want 0006_f's without begin and commit, and none for 0005_e", steps[0].WayBack, steps[1].WayBack)
	}
}

func TestTheRunnerRefusesASelectionThatIsNotAnEarlierRelease(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	newer := []migrations.Migration{withWayBack(1, "0001_a", "drop table a;"), withWayBack(2, "0002_b", "drop table b;")}
	for _, tc := range []struct {
		name     string
		recorded []recordedVersion
		target   []int
		says     string
	}{
		{"a store of a newer release", []recordedVersion{{1, at}, {2, at}, {9, at}}, []int{1}, "9"},
		{"a target this release does not hold", []recordedVersion{{1, at}, {2, at}}, []int{1, 8}, "8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, refusals := selectSteps(tc.recorded, tc.target, newer)
			if !slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, tc.says) }) {
				t.Fatalf("the selection refused %q, want a refusal naming %s", refusals, tc.says)
			}
		})
	}
}

func TestTheRunnerRefusesTheBlockAThatStep4OfTheGuideAdds(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	newer := []migrations.Migration{
		withWayBack(doneByChecks, "20261201223437_done_by_checks", "drop table done;"),
		withWayBack(treeRun, "20261204000400_tree_run", "drop table runs;"),
	}
	_, refusals := selectSteps([]recordedVersion{{doneByChecks, at}, {treeRun, at}}, []int{doneByChecks}, newer)
	if !slices.ContainsFunc(refusals, func(refusal string) bool {
		return strings.Contains(refusal, "20261201223437_done_by_checks") && strings.Contains(refusal, "step 4")
	}) {
		t.Fatalf("the selection refused %q, want step 4's block A of 20261201223437_done_by_checks refused by name", refusals)
	}
}

func TestTheRunnerMarksEachStepItCannotRun(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	newer := []migrations.Migration{
		withWayBack(1, "0001_a", "drop table a;"),
		withWayBack(2, "0002_placeholder", "update outbox set payload = '{}' where project = '<PROJECT>';"),
		withNoWayBack(3, "0003_restore", "A rollback past it needs the database restored from a backup."),
		withNoWayBack(4, "0004_kept", "Earlier daemons ignore the column."),
	}
	steps, refusals := selectSteps([]recordedVersion{{1, at}, {2, at}, {3, at}, {4, at}}, []int{1}, newer)
	if len(refusals) != 0 {
		t.Fatalf("the selection refused %q", refusals)
	}
	refused := map[string]string{}
	for _, s := range steps {
		refused[s.Migration.Name] = s.Refusal
	}
	if !strings.Contains(refused["0002_placeholder.up.sql"], "<PROJECT>") {
		t.Errorf("0002_placeholder is refused for %q, want its <PROJECT>", refused["0002_placeholder.up.sql"])
	}
	if !strings.Contains(refused["0003_restore.up.sql"], "restored from a backup") {
		t.Errorf("0003_restore is refused for %q, want the header's restore quoted", refused["0003_restore.up.sql"])
	}
	if refused["0004_kept.up.sql"] != "" {
		t.Errorf("0004_kept, which carries no way back and asks for no restore, is refused for %q", refused["0004_kept.up.sql"])
	}
}
