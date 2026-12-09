package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

type unrelatedDependencyTree struct {
	project, root, child, grandchild, sibling, next, priority string
}

type unrelatedDependencyKind struct {
	name  string
	write func(unrelatedDependencyTree) dependencyWriteRequest
}

func unrelatedDependencyKinds() []unrelatedDependencyKind {
	// The grandchild can wait on its parent's sibling without closing a cycle: the sibling's
	// done can reach the root's start, but it cannot reach the grandchild's start.
	blockers := func(version string) unrelatedDependencyKind {
		return unrelatedDependencyKind{"blocked_by_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
			return dependencyPatch(version, tree.grandchild, map[string]any{"blocked_by": []string{tree.sibling}})
		}}
	}
	kinds := []unrelatedDependencyKind{blockers("v1"), blockers("v2")}
	for _, version := range []string{"v1", "v2"} {
		kinds = append(kinds, []unrelatedDependencyKind{
			{"reparent_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.grandchild, map[string]any{"parent": tree.root})
			}},
			{"unlink_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.grandchild, map[string]any{"parent": nil})
			}},
			{"priority_set_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.root, map[string]any{"priority": 2})
			}},
			{"priority_clear_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.root, map[string]any{"priority": nil})
			}},
			{"advances_set_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.grandchild, map[string]any{"advances": []string{tree.priority}})
			}},
			{"advances_retract_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.sibling, map[string]any{"advances": []string{}})
			}},
			{"repo_set_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.grandchild, map[string]any{"repo": "example/widget"})
			}},
			{"repo_clear_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.sibling, map[string]any{"repo": nil})
			}},
			{"issue_components_set_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.grandchild, map[string]any{"components": map[string]any{"mode": "none", "reason": "Process work"}})
			}},
			{"issue_components_clear_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.sibling, map[string]any{"components": nil})
			}},
			{"acceptance_" + version, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				return dependencyPatch(version, tree.root, map[string]any{"status": "retro", "refuse_open_foreign_children": true})
			}},
		}...)
	}
	kinds = append(kinds, unrelatedDependencyKind{"status_change_unlink_v1", func(tree unrelatedDependencyTree) dependencyWriteRequest {
		// Target the child so the status change has exactly one unlink transaction.
		return dependencyWriteRequest{http.MethodPost, "/api/v1/issues/" + tree.child + "/status-change",
			map[string]any{"status": "done", "unlink_children": true}, tree.grandchild}
	}})
	for _, kind := range []struct {
		name            string
		parent, blocker bool
	}{
		{"create_under_parent", true, false},
		{"create_under_parent_with_blocker", true, true},
		{"create_with_blocker_only", false, true},
	} {
		for _, route := range []struct {
			name, version string
			external      bool
		}{{"v1", "v1", false}, {"v2", "v2", false}, {"github_import", "v1", true}} {
			kinds = append(kinds, unrelatedDependencyKind{kind.name + "_" + route.name, func(tree unrelatedDependencyTree) dependencyWriteRequest {
				body := map[string]any{"title": "A new issue in " + tree.next, "force": true}
				if kind.parent {
					body["parent"] = tree.root
				}
				if kind.blocker {
					// This blocker is in the same tree and is not the new issue's parent.
					body["blocked_by"] = []string{tree.child}
				}
				if route.external {
					_, number, _ := strings.Cut(tree.next, "-")
					body["external"] = "example/" + strings.ToLower(tree.project) + "#" + number
				}
				return dependencyCreate(route.version, tree.project, tree.next, body)
			}})
		}
	}
	return kinds
}

func seedUnrelatedDependencyTree(t *testing.T, rig *dependencyRaceRig, project, priority string) unrelatedDependencyTree {
	t.Helper()
	root := seedDependencyIssue(t, rig, project, "root", "", new(3))
	child := seedDependencyIssue(t, rig, project, "child", root, nil)
	grandchild := seedDependencyIssue(t, rig, project, "grandchild", child, nil)
	sibling := createAdvancingIssue(t, rig.handler, map[string]any{
		"project": project, "title": "sibling", "parent": root, "force": true,
		"advances": []string{priority}, "repo": "example/widget",
		"components": map[string]any{"mode": "none", "reason": "Process work"},
	}, "alice").Key
	return unrelatedDependencyTree{project, root, child, grandchild, sibling, nextDependencyIssueKey(t, rig, project), priority}
}

func TestDependencyWritesOnUnrelatedTreesInTwoProjectsDoNotWaitOnEachOther(t *testing.T) {
	t.Parallel()
	rig := newDependencyRaceRig(t)
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	priority := createTestPriority(t, rig.handler, map[string]any{"title": "Keep unrelated writes moving"}, "alice").ID
	kinds := unrelatedDependencyKinds()
	for i, first := range kinds {
		// The first entry is the v1 blocked_by PATCH. Its pairing with itself is one row.
		for _, j := range []int{0, i} {
			second := kinds[j]
			t.Run(first.name+"_vs_"+second.name, func(t *testing.T) {
				alpha := seedUnrelatedDependencyTree(t, rig, "ALPHA", priority)
				beta := seedUnrelatedDependencyTree(t, rig, "BETA", priority)
				var distinct bool
				if err := rig.database.Pool.QueryRow(t.Context(), `select hashtext($1) <> hashtext($2)`, alpha.root, beta.root).Scan(&distinct); err != nil {
					t.Fatalf("read both roots' lock hashes: %v", err)
				}
				if !distinct {
					t.Fatalf("fixture roots %s and %s collide in hashtext", alpha.root, beta.root)
				}
				result := raceAtBarrier(t, rig, first.write(alpha), second.write(beta))
				if wait := result.secondWait; wait != nil {
					t.Fatalf("%s backend pid %d waited on %s (%s) held by %s backend pid %d",
						second.name, wait.pid, result.waitName, wait.mode, first.name, result.parks[0].pid)
				}
				for index, park := range result.parks {
					answer := result.answers[index]
					if park.pid == 0 {
						t.Fatalf("write %d answered before both backends parked: status=%d body=%s", index+1, answer.Code, answer.Body)
					}
					if !slices.Equal(park.blockers, []int32{park.holder}) {
						t.Errorf("parked backend pid %d was blocked by %v, want only test holder pid %d", park.pid, park.blockers, park.holder)
					}
					if got := dependencyAnswerOf(t, answer); !got.success() {
						t.Errorf("parked backend pid %d answered %d after release: %s; want 2xx", park.pid, answer.Code, answer.Body)
					}
				}
			})
			if i == 0 {
				break
			}
		}
	}
}
