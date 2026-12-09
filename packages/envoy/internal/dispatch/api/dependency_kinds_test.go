package api

import "testing"

func TestEveryDependencyWriteKindHasARowOfEachRaceTest(t *testing.T) {
	t.Parallel()
	unrelatedRows := make(map[string]bool)
	for _, row := range unrelatedDependencyKinds() {
		unrelatedRows[row.name] = true
	}
	heldRows := make(map[string]bool)
	for _, row := range dependencyHeldTreeRows() {
		heldRows[row.name] = true
	}
	earlierRows := make(map[string]bool)
	for _, row := range earlierDependencyRows() {
		earlierRows[row.name] = true
	}
	propertyRows := make(map[string]bool)
	for _, op := range dependencyPropertyOperations {
		if op.kind != 0 {
			propertyRows[op.kind.String()] = true
		}
	}
	for _, race := range []struct {
		name        string
		rows        map[string]bool
		rowsForKind func(dependencyKind) []string
	}{
		{"unrelated trees", unrelatedRows, unrelatedRaceRows},
		{"held tree locks", heldRows, nil},
		{"earlier protocol", earlierRows, unrelatedRaceRows},
		{"property", propertyRows, nil},
	} {
		t.Run(race.name, func(t *testing.T) {
			for _, kind := range allDependencyKinds {
				want := []string{kind.String()}
				if race.rowsForKind != nil {
					want = race.rowsForKind(kind)
				}
				for _, name := range want {
					if !race.rows[name] {
						t.Errorf("dependency write kind %q has no row %q", kind, name)
					}
				}
			}
		})
	}
}

// The unrelated-trees table covers each route and also distinguishes unlink from reparent and
// clear from set, even though each pair takes the same locks.
func unrelatedRaceRows(kind dependencyKind) []string {
	name := kind.String()
	switch kind {
	case dependencyReparentKind:
		return []string{name + "_v1", name + "_v2", "unlink_v1", "unlink_v2", "status_change_unlink_v1"}
	case dependencyPriority:
		return []string{name + "_set_v1", name + "_set_v2", name + "_clear_v1", name + "_clear_v2"}
	case dependencyAdvances:
		return []string{name + "_set_v1", name + "_set_v2", name + "_retract_v1", name + "_retract_v2"}
	case dependencyRepo, dependencyComponents:
		return []string{name + "_set_v1", name + "_set_v2", name + "_clear_v1", name + "_clear_v2"}
	case dependencyCreateUnderParentWithBlocker, dependencyCreateUnderParent, dependencyCreateWithBlockerOnly:
		return []string{name + "_v1", name + "_v2", name + "_github_import"}
	default:
		return []string{name + "_v1", name + "_v2"}
	}
}
