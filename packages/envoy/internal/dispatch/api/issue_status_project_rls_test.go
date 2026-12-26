package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestChildReopenAuthorityUsesStoredAncestorProjects(t *testing.T) {
	for _, route := range []struct {
		name, method, path string
		cascade            bool
	}{
		{"v1 patch", http.MethodPatch, "/api/v1/issues/PUB-1", false},
		{"v2 patch", http.MethodPatch, "/api/v2/issues/PUB-1", false},
		{"v1 status change", http.MethodPost, "/api/v1/issues/PUB-1/status-change", false},
		{"v2 cascade", http.MethodPatch, "/api/v2/issues/PUB-1", true},
	} {
		for _, governed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/governed=%t", route.name, governed), func(t *testing.T) {
				database := storetest.Open(t)
				seedIssueWriteProjects(t, database)
				parent, project := "PUB-10", "PRIV"
				if !governed {
					parent, project = "PRIV-10", "PUB"
				}
				seedIssueWriteRow(t, database, parent, "", "done", "A", nil)
				seedIssueWriteRow(t, database, "PUB-1", parent, "done", "B", nil)
				seedExec(t, database, "store the ancestor's rule project", `update issues set project_key = $2 where key = $1`, parent, project)
				mounted := newRLSServer(t, database, true, testServerOptions{parentStatusRuleProjects: []string{"PRIV"}})
				takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
				token := personalTokenOwnedBy(t, database, "bob")
				body := map[string]any{"status": "todo", "actor": sessionActor()}
				if route.cascade {
					body["include_children"] = true
				}
				before := issueBoundaryRevisionOf(t, database, "PUB-1")
				response := mounted.serve(t, brokerRequest(t, route.method, route.path, body, "Bearer "+token, ""))
				if governed {
					requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "closed child")
					if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
						t.Fatal("refused agent reopen changed the child or its events")
					}
					person := issueWriteRequest(t, mounted, "alice", route.method, route.path, map[string]any{"status": "todo"})
					requireTaken(t, "person retains authority to reopen through hidden ancestors", person, http.StatusOK)
					if countRows(t, database, `select count(*) from issues where key = $1 and status = 'in_progress' and closed_at is null`, parent) != 1 {
						t.Fatal("person's reopen failed to reopen the governed ancestor")
					}
				} else {
					requireTaken(t, "a listed key prefix grants no rule authority", response, http.StatusOK)
				}
			})
		}
	}
}

func TestStatusChangeCommentsUseStoredIssueProjects(t *testing.T) {
	for _, operation := range []string{"cascade", "unlink", "reopen", "repair"} {
		for _, sameProject := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/same-project=%t", operation, sameProject), func(t *testing.T) {
				database := storetest.Open(t)
				seedIssueWriteProjects(t, database)
				parent, project := "PUB-20", "PRIV"
				if sameProject {
					parent, project = "PRIV-20", "PUB"
				}
				status := "triage"
				if operation == "reopen" || operation == "repair" {
					status = "done"
				}
				seedIssueWriteRow(t, database, parent, "", status, "A", nil)
				seedIssueWriteRow(t, database, "PUB-1", parent, status, "B", nil)
				seedExec(t, database, "store the parent's actual project", `update issues set project_key = $2 where key = $1`, parent, project)
				mounted := newRLSServer(t, database, true, testServerOptions{parentStatusRuleProjects: []string{"PUB", "PRIV"}})
				takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
				switch operation {
				case "cascade", "unlink":
					body := map[string]any{"status": "todo"}
					if operation == "cascade" {
						body["include_children"] = true
					} else {
						body["unlink_children"] = true
					}
					response := issueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/v1/issues/"+parent+"/status-change", body)
					requireTaken(t, "status change across a stored-project mismatch", response, http.StatusOK)
				case "reopen":
					response := issueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"status": "todo"})
					requireTaken(t, "reopen the governed ancestor", response, http.StatusOK)
				case "repair":
					seedExec(t, database, "leave an open child for the boot repair", `update issues set status = 'todo', closed_at = null where key = 'PUB-1'`)
					boot, err := runParentStatusRepairAtBoot(t.Context(), mounted.served.deps)
					if err != nil {
						t.Fatal(err)
					}
					if boot != nil {
						boot.detached.Wait()
					}
				}
				var parentComments, childComments string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body, E'\n' order by created_at), '') from comments where issue_key = $1`, parent).Scan(&parentComments); err != nil {
					t.Fatal(err)
				}
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body, E'\n' order by created_at), '') from comments where issue_key = 'PUB-1'`).Scan(&childComments); err != nil {
					t.Fatal(err)
				}
				if parentComments == "" || strings.Contains(parentComments, "PUB-1") != sameProject {
					t.Fatalf("parent comment used the child's prefix: %s", parentComments)
				}
				if operation == "cascade" || operation == "unlink" {
					if childComments == "" || strings.Contains(childComments, parent) != sameProject {
						t.Fatalf("child comment used the parent's prefix: %s", childComments)
					}
					response := issueWriteRequest(t, mounted, "bob", http.MethodGet, "/api/v1/issues/PUB-1/comments", nil)
					requireTaken(t, "read visible child comments", response, http.StatusOK)
					if !sameProject && strings.Contains(response.Body.String(), parent) {
						t.Fatalf("stored child comment disclosed the hidden parent: %s", response.Body)
					}
				}
				if operation == "reopen" {
					var payload model.IssueEventPayload
					if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = $1 and type = 'issue.updated'`, parent).Scan(&payload); err != nil || payload.Status != "in_progress" {
						t.Fatalf("reopened parent lost its status event: %+v, %v", payload, err)
					}
				}
			})
		}
	}
}

func TestUnprovenArchitectRefusalUsesStoredProjectVisibility(t *testing.T) {
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedIssueWriteRow(t, database, "PRIV-10", "", "in_progress", "A", nil)
	seedIssueWriteRow(t, database, "PUB-1", "PRIV-10", "triage", "B", nil)
	seedExec(t, database, "store the visible managing ancestor", `update issues set project_key = 'PUB', labels = array['legion'] where key = 'PRIV-10'`)
	seedExec(t, database, "require proven architects", `update projects set proven_sessions = true where key = 'PUB'`)
	seedExec(t, database, "retain an unproven architect", `insert into issue_role_holders (issue_key, role, session) values ('PRIV-10', 'architect', $1)`, brokerTestSession)
	rig := newBrokerTokenRigOn(t, testServerOptions{store: database, parentStatusRuleProjects: []string{"PUB"}})
	takeProjectFromTheReader(t, database, rig.deps.Events, "PRIV")
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Projects = "bob", []string{"PUB"}
	rig.broker.Says("unproven-architect", answer)
	before := issueBoundaryRevisionOf(t, database, "PUB-1")
	response := rig.serve(caller.presenting(t, http.MethodPatch, "/api/v2/issues/PUB-1", "unproven-architect", map[string]any{"status": "todo"}))
	requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "daemon must republish priv-10")
	if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
		t.Fatal("unproven architect refusal changed the child")
	}
}

func TestRecoveredStatusCommentsUseCurrentStoredProjects(t *testing.T) {
	for _, sameProject := range []bool{false, true} {
		t.Run(fmt.Sprintf("same-project=%t", sameProject), func(t *testing.T) {
			rig := newRepeatRig(t)
			createTestProject(t, rig.handler, "OTHER")
			named := rig.file(t, "A recovered status change", "in_progress", "")
			var child string
			if sameProject {
				rig.fileIn(t, "OTHER", "Reserve number 1 in OTHER", "triage", "")
				child = rig.fileIn(t, "OTHER", "Its recovered child move", "todo", named)
			} else {
				child = rig.file(t, "Its recovered child move", "todo", named)
			}
			const key = "recover-stored-project-comment"
			write := statusChangeOf(named, map[string]any{"status": "done", "unlink_children": true, "expected_sequence": issueLastSeq(t, rig.database, named)})
			resume := rig.stopAfterStep(t, write, key, 0)
			destination := "OTHER"
			if sameProject {
				destination = ruleProject
			}
			seedExec(t, rig.database, "move the committed child without changing its recovery entry", `update issues set project_key = $2 where key = $1`, child, destination)
			rig.lapse(t, key)
			repeated := rig.keyedStatusChange(t, write, key)
			requireTaken(t, "finish the recovered status change", repeated, http.StatusOK)
			requireTaken(t, "refuse the superseded attempt", resume(), http.StatusConflict)
			var body string
			if err := rig.database.Pool.QueryRow(t.Context(), `select body from comments where issue_key = $1 order by created_at desc limit 1`, named).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(body, child) != sameProject {
				t.Fatalf("recovered comment used the key's prefix or old project: %s", body)
			}
		})
	}
}
