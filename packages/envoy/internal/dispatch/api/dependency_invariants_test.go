package api

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func seedDependencyPatch(t *testing.T, rig *dependencyRaceRig, key string, body map[string]any) {
	t.Helper()
	requireTaken(t, "seed "+key, dependencyPatch("v1", key, body).send(t, rig), http.StatusOK)
}

func TestTwoReparentsThatCloseARingThroughTwoBlockersCommitOneAndRefuseTheOther(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	for _, row := range []struct {
		name     string
		projects int
	}{
		{"one_project", 1},
		{"two_projects", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := dependencyFixture{rig, row.projects, seedCrossingDependencyReparents}
			runDependencyInvariant(t, fixture, [2]string{"C_under_P", "M_under_N"},
				dependencyReparent("v1", "C", "P"), dependencyReparent("v1", "M", "N"), false,
				func(t *testing.T, got dependencyOutcome) {
					requireOneDependencyCommit(t, got, [2]string{"DEPENDENCY_CYCLE", "DEPENDENCY_CYCLE"})
				})
		})
	}
}

func TestAnAcceptanceRacingAChildOfAnotherProjectLeavesNoAcceptedParentWithAnOpenChild(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	for _, row := range []struct {
		name  string
		child dependencyWriteOf
	}{
		{"reopen", func(roles dependencyRoles) dependencyWriteRequest {
			return dependencyPatch("v1", roles["Y"], map[string]any{"status": "in_progress"})
		}},
		{"create", func(roles dependencyRoles) dependencyWriteRequest {
			project, _, _ := strings.Cut(roles["Y"], "-")
			return dependencyCreate("v1", project, roles["Y"], map[string]any{"title": "New foreign child", "parent": roles["X"], "force": true})
		}},
		{"reparent", dependencyReparent("v1", "Y", "X")},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := dependencyFixture{rig, 2, func(t *testing.T, rig *dependencyRaceRig, projects []string) dependencyRoles {
				x := seedDependencyIssue(t, rig, projects[0], "X", "", nil)
				seedDependencyPatch(t, rig, x, map[string]any{"status": "in_progress"})
				var y string
				switch row.name {
				case "reopen":
					y = seedDependencyIssue(t, rig, projects[1], "Y", x, nil)
					seedDependencyPatch(t, rig, y, map[string]any{"status": "done"})
				case "create":
					y = nextDependencyIssueKey(t, rig, projects[1])
				case "reparent":
					y = seedDependencyIssue(t, rig, projects[1], "Y", "", nil)
				}
				return dependencyRoles{"X": x, "Y": y}
			}}
			// Acceptance checks the child when it accepts. With the parent-status rule off,
			// a child may become open later, so the final statuses alone cannot show a violation.
			runDependencyInvariant(t, fixture, [2]string{"acceptance", row.name},
				func(roles dependencyRoles) dependencyWriteRequest {
					return dependencyPatch("v1", roles["X"], map[string]any{"status": "retro", "refuse_open_foreign_children": true})
				}, row.child, false, func(t *testing.T, got dependencyOutcome) {
					acceptance, child := got.answers[0], got.answers[1]
					if !child.success() || (!acceptance.success() && acceptance != (dependencyAnswer{http.StatusConflict, "FOREIGN_CHILD_OPEN"})) {
						t.Fatalf("acceptance and child write answered %+v; want a successful child write and acceptance or 409 FOREIGN_CHILD_OPEN", got.answers)
					}
				})
		})
	}
}

func TestTwoReparentsThatTogetherPassTheDepthCapCommitOne(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	fixture := dependencyFixture{rig, 3, func(t *testing.T, rig *dependencyRaceRig, projects []string) dependencyRoles {
		roles := dependencyRoles{}
		// Use one POST per issue, with its parent already set, to seed the 35 issues without
		// adding a PATCH for every chain link. The writes under test are the two joins.
		for i, chain := range []struct {
			name  string
			depth int
		}{{"T", 10}, {"M", 10}, {"B", 12}} {
			parent := ""
			for depth := 0; depth <= chain.depth; depth++ {
				role := fmt.Sprintf("%s%d", chain.name, depth)
				parent = seedDependencyIssue(t, rig, projects[i], role, parent, nil)
				roles[role] = parent
			}
		}
		return roles
	}}
	// Each move alone fits. Together there are 10 + 1 + 10 + 1 + 12 links. If M moves
	// first, B's move must see it walking up; if B moves first, M's move must see it down.
	runDependencyInvariant(t, fixture, [2]string{"walk_up", "walk_down"},
		dependencyReparent("v2", "M0", "T10"), dependencyReparent("v1", "B0", "M10"), false,
		func(t *testing.T, got dependencyOutcome) {
			requireOneDependencyCommit(t, got, [2]string{"PARENT_TOO_DEEP", "PARENT_INPUT"})
		})
}

func TestRingsThroughThreeAndFourTreesEachInAProjectOfItsOwnCommitNone(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	for _, count := range []int{3, 4} {
		t.Run(fmt.Sprintf("%d_trees", count), func(t *testing.T) {
			fixture := dependencyFixture{rig, count, func(t *testing.T, rig *dependencyRaceRig, projects []string) dependencyRoles {
				roles := dependencyRoles{}
				for i, project := range projects {
					child := string(rune('A' + i))
					root := child + "_root"
					roles[root] = seedDependencyIssue(t, rig, project, root, "", nil)
					roles[child] = seedDependencyIssue(t, rig, project, child, roles[root], nil)
				}
				seedDependencyPatch(t, rig, roles["B"], map[string]any{"blocked_by": []string{roles["C"]}})
				if count == 4 {
					seedDependencyPatch(t, rig, roles["D"], map[string]any{"blocked_by": []string{roles["A"]}})
				}
				return roles
			}}
			target := "A"
			if count == 4 {
				target = "D"
			}
			runDependencyInvariant(t, fixture, [2]string{"A_blocked_by_B", "C_blocked_by_" + target},
				dependencyBlock("v1", "A", "B"), dependencyBlock("v1", "C", target), false,
				func(t *testing.T, got dependencyOutcome) {
					requireOneDependencyCommit(t, got, [2]string{"DEPENDENCY_CYCLE", "DEPENDENCY_CYCLE"})
				})
		})
	}
}

func TestAPriorityWriteRacingAReparentUnderItGivesTheEventsOfOneSerialOrder(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	for _, row := range []struct {
		name string
		move dependencyWriteOf
	}{
		{"into_the_tree", dependencyReparent("v1", "Y", "X1")},
		{"out_of_the_tree", dependencyReparent("v1", "X1", "")},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := dependencyFixture{rig, 1, func(t *testing.T, rig *dependencyRaceRig, projects []string) dependencyRoles {
				project := projects[0]
				x := seedDependencyIssue(t, rig, project, "X", "", nil)
				y := seedDependencyIssue(t, rig, project, "Y", "", nil)
				return dependencyRoles{
					"X": x, "X1": seedDependencyIssue(t, rig, project, "X1", x, nil),
					"X2": seedDependencyIssue(t, rig, project, "X2", x, nil),
					"Y":  y, "Y1": seedDependencyIssue(t, rig, project, "Y1", y, nil),
				}
			}}
			runDependencyInvariant(t, fixture, [2]string{"priority", "reparent"},
				func(roles dependencyRoles) dependencyWriteRequest {
					return dependencyPatch("v1", roles["X"], map[string]any{"priority": 2})
				}, row.move, true, func(t *testing.T, got dependencyOutcome) {
					if !got.answers[0].success() || !got.answers[1].success() {
						t.Fatalf("priority and reparent answered %+v; want two successful writes", got.answers)
					}
				})
		})
	}
}

func seedCrossingDependencyReparents(t *testing.T, rig *dependencyRaceRig, projects []string) dependencyRoles {
	t.Helper()
	roles := dependencyRoles{}
	for i, root := range []string{"C", "P", "M", "N"} {
		project := projects[i/2%len(projects)]
		roles[root] = seedDependencyIssue(t, rig, project, root, "", nil)
		roles[root+"1"] = seedDependencyIssue(t, rig, project, root+"1", roles[root], nil)
	}
	seedDependencyPatch(t, rig, roles["C"], map[string]any{"blocked_by": []string{roles["N"]}})
	seedDependencyPatch(t, rig, roles["M"], map[string]any{"blocked_by": []string{roles["P"]}})
	return roles
}

func TestAReparentThatMovesATreesRootWhileAWalkReadsThatTreeCommitsOnlyASerialOutcome(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	fixture := dependencyFixture{rig, 3, func(t *testing.T, rig *dependencyRaceRig, projects []string) dependencyRoles {
		r := seedDependencyIssue(t, rig, projects[0], "R", "", nil)
		r1 := seedDependencyIssue(t, rig, projects[0], "R1", r, nil)
		s := seedDependencyIssue(t, rig, projects[1], "S", "", nil)
		s1 := seedDependencyIssue(t, rig, projects[1], "S1", s, nil)
		w := seedDependencyIssue(t, rig, projects[2], "W", "", nil)
		x := seedDependencyIssue(t, rig, projects[2], "X", "", nil)
		seedDependencyPatch(t, rig, x, map[string]any{"blocked_by": []string{r1}})
		seedDependencyPatch(t, rig, s1, map[string]any{"blocked_by": []string{w}})
		return dependencyRoles{"R": r, "R1": r1, "S": s, "S1": s1, "W": w, "X": x}
	}}
	// The blocker walk reaches R through X and R1. It can reach S1, which waits on W,
	// only when R's start also waits on S1's start.
	runDependencyInvariant(t, fixture, [2]string{"blocker_walk", "root_move"},
		dependencyBlock("v1", "W", "X"), dependencyReparent("v1", "R", "S1"), false,
		func(t *testing.T, got dependencyOutcome) {
			requireOneDependencyCommit(t, got, [2]string{"DEPENDENCY_CYCLE", "DEPENDENCY_CYCLE"})
		})
}

func dependencyReparent(version, child, parent string) dependencyWriteOf {
	return func(roles dependencyRoles) dependencyWriteRequest {
		var newParent any
		if parent != "" {
			newParent = roles[parent]
		}
		return dependencyPatch(version, roles[child], map[string]any{"parent": newParent})
	}
}

func dependencyBlock(version, issue, blocker string) dependencyWriteOf {
	return func(roles dependencyRoles) dependencyWriteRequest {
		return dependencyPatch(version, roles[issue], map[string]any{"blocked_by": []string{roles[blocker]}})
	}
}

func requireOneDependencyCommit(t *testing.T, got dependencyOutcome, refusalCodes [2]string) {
	t.Helper()
	first, second := got.answers[0], got.answers[1]
	if first.success() && second == (dependencyAnswer{http.StatusConflict, refusalCodes[1]}) ||
		second.success() && first == (dependencyAnswer{http.StatusConflict, refusalCodes[0]}) {
		return
	}
	t.Fatalf("writes answered %+v; want one success and one 409 with the refused write's code %v", got.answers, refusalCodes)
}

func dependencyUpdatedEvents(outcome dependencyOutcome) map[dependencyIssueEvent]int {
	// Count duplicate events so a missing or extra append cannot disappear in a set comparison.
	updates := map[dependencyIssueEvent]int{}
	for _, event := range outcome.events {
		if event.kind == "issue.updated" {
			updates[event]++
		}
	}
	return updates
}

func runDependencyInvariant(t *testing.T, fixture dependencyFixture, names [2]string, first, second dependencyWriteOf, compareEvents bool, assert func(*testing.T, dependencyOutcome)) {
	t.Helper()
	serial := serialReplay(t, fixture, first, second)
	for order, name := range names {
		t.Run(name+"_parks_first", func(t *testing.T) {
			projects, roles := fixture.seed(t)
			writes := [2]dependencyWriteRequest{first(roles), second(roles)}
			mark := dependencyEventMark(t, fixture.rig)
			result := raceAtBarrier(t, fixture.rig, writes[order], writes[1-order])
			var answers [2]dependencyAnswer
			for i, answer := range result.answers {
				answers[order^i] = dependencyAnswerOf(t, answer)
				if answers[order^i] == (dependencyAnswer{http.StatusServiceUnavailable, "DEPENDENCY_CONTENDED"}) {
					t.Fatalf("%s answered 503 DEPENDENCY_CONTENDED: %s", names[order^i], answer.Body)
				}
			}
			got := readDependencyOutcome(t, fixture.rig, projects, roles, mark, answers)
			assert(t, got)
			matches := 0
			for _, want := range serial {
				if got.answers == want.answers && reflect.DeepEqual(got.graph, want.graph) &&
					(!compareEvents || maps.Equal(dependencyUpdatedEvents(got), dependencyUpdatedEvents(want))) {
					matches++
				}
			}
			if matches != 1 {
				t.Fatalf("race must match exactly one serial order; matched %d\nrace: %+v\n%s then %s: %+v\n%s then %s: %+v",
					matches, got, names[0], names[1], serial[0], names[1], names[0], serial[1])
			}
		})
	}
}
