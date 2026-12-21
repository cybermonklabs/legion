// parent_status_rule_test.go holds the tests of R24, the rule between the status of a parent and
// the statuses of its children (rule 1: a closed issue has no open issue below it): the group of
// each status, each writer of a status or a parent, the PATCH's and the create's refusals of a
// write that breaks the rule, a reopen's move of each closed issue above it to in_progress, the
// holds of a parent, which the rule takes, and the projects the rule holds in.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEveryStatusFallsInOneGroup: each status of model.IssueStatuses has its group in the table
// below, each row of the table is a status, and statusGroup gives each status the group of its
// row. A status added to the lifecycle fails this test until it has a row.
func TestEveryStatusFallsInOneGroup(t *testing.T) {
	t.Parallel()
	groups := map[string]group{
		"triage":       groupNotStarted,
		"icebox":       groupNotStarted,
		"backlog":      groupNotStarted,
		"todo":         groupInWork,
		"in_progress":  groupInWork,
		"testing":      groupInWork,
		"needs_review": groupInWork,
		"retro":        groupInWork,
		"done":         groupDone,
	}
	for _, status := range slices.Sorted(maps.Keys(groups)) {
		if !model.IsIssueStatus(status) {
			t.Errorf("the table has a row for %q, which is not a status of model.IssueStatuses", status)
			continue
		}
		if got, want := statusGroup(status), groups[status]; got != want {
			t.Errorf("statusGroup(%q) = %q, want %q", status, got, want)
		}
	}
	for _, status := range model.IssueStatuses {
		if _, listed := groups[status]; !listed {
			t.Errorf("the status %q of model.IssueStatuses has no row in the table: give it its group", status)
		}
	}
	if got := statusGroup("closed"); got != "" {
		t.Errorf(`statusGroup("closed") = %q, want no group for a string that is not a status`, got)
	}
}

func TestEveryWriteOfAStatusOrAParentKeepsTheRule(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRule: true, documentClock: clocktest.Held()})
	agent := newBrokerCaller(t)
	const brokerToken = "a-token-that-writes-statuses"
	rig.broker.Says(brokerToken, liveNamedToken(agent.jkt))
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	minted := rig.asPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "laptop"})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a personal token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	personal := decodeBody[agentTokenResponse](t, minted).Token

	// seed files an issue as the person, under parent when parent is not empty, and moves it
	// to status.
	seed := func(t *testing.T, title, status, parent string) string {
		t.Helper()
		body := map[string]any{"project": brokerTestProject, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)
		if created.Code != http.StatusCreated {
			t.Fatalf("seed %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		key := decodeBody[struct {
			Key string `json:"key"`
		}](t, created).Key
		if status != model.IssueStatusTriage {
			moved := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status})
			if moved.Code != http.StatusOK {
				t.Fatalf("move the seed %s to %s: status=%d body=%s", key, status, moved.Code, moved.Body.String())
			}
		}
		return key
	}

	// breakingWrite is one write that breaks R24, and holds is the key of the issue that its
	// refusal must name.
	type breakingWrite struct {
		method, path string
		body         map[string]any
		holds        string
	}
	type writerCase struct {
		name  string
		write func(t *testing.T, label string) breakingWrite
	}
	closePair := func(t *testing.T, label string) (string, string) {
		t.Helper()
		parent := seed(t, label+" parent", "in_progress", "")
		return parent, seed(t, label+" child", "backlog", parent)
	}
	writers := []writerCase{
		{"v1-status-change", func(t *testing.T, label string) breakingWrite {
			parent, child := closePair(t, label)
			return breakingWrite{http.MethodPost, "/api/v1/issues/" + parent + "/status-change", map[string]any{"status": "done"}, child}
		}},
		{"v1-status-change-open-todo", func(t *testing.T, label string) breakingWrite {
			parent := seed(t, label+" parent", "in_progress", "")
			child := seed(t, label+" child", "todo", parent)
			return breakingWrite{http.MethodPost, "/api/v1/issues/" + parent + "/status-change", map[string]any{"status": "done"}, child}
		}},
		{"v1-patch-status-open-todo", func(t *testing.T, label string) breakingWrite {
			parent := seed(t, label+" parent", "in_progress", "")
			child := seed(t, label+" child", "todo", parent)
			return breakingWrite{http.MethodPatch, "/api/v1/issues/" + parent, map[string]any{"status": "done"}, child}
		}},
	}
	for _, version := range []string{"v1", "v2"} {
		issues := "/api/" + version + "/issues"
		writers = append(writers,
			writerCase{version + "-patch-status", func(t *testing.T, label string) breakingWrite {
				parent, child := closePair(t, label)
				return breakingWrite{http.MethodPatch, issues + "/" + parent, map[string]any{"status": "done"}, child}
			}},
			writerCase{version + "-patch-parent", func(t *testing.T, label string) breakingWrite {
				parent := seed(t, label+" done parent", "done", "")
				child := seed(t, label+" child", "todo", "")
				return breakingWrite{http.MethodPatch, issues + "/" + child, map[string]any{"parent": parent}, parent}
			}},
			writerCase{version + "-patch-status-and-parent", func(t *testing.T, label string) breakingWrite {
				parent := seed(t, label+" done parent", "done", "")
				child := seed(t, label+" child", "todo", "")
				return breakingWrite{http.MethodPatch, issues + "/" + child, map[string]any{"parent": parent, "status": "backlog"}, parent}
			}},
			writerCase{version + "-marked-status-write", func(t *testing.T, label string) breakingWrite {
				parent, child := closePair(t, label)
				return breakingWrite{http.MethodPost, issues + "/" + parent + "/status-writes", map[string]any{
					"status": "done", "write_id": uuid.NewString(), "expected_sequence": issueLastSeq(t, rig.database, parent),
				}, child}
			}},
		)
		for _, importing := range []bool{false, true} {
			name := version + "-create"
			if importing {
				name = version + "-import"
			}
			writers = append(writers, writerCase{name, func(t *testing.T, label string) breakingWrite {
				parent := seed(t, label+" done parent", "done", "")
				body := map[string]any{
					"project": brokerTestProject, "parent": parent, "force": true,
				}
				if importing {
					number, err := strconv.Atoi(strings.TrimPrefix(parent, brokerTestProject+"-"))
					if err != nil {
						t.Fatal(err)
					}
					body["external"] = fmt.Sprintf("example/repo#%d", number)
				} else {
					body["title"] = label + " new child"
				}
				return breakingWrite{http.MethodPost, issues, body, parent}
			}})
		}
	}
	callers := []struct {
		name string
		send func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"a person signed in", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.asPerson(t, method, path, body)
		}},
		{"a personal token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": "ses_personal_token"}
			return rig.serve(brokerRequest(t, method, path, body, "Bearer "+personal, ""))
		}},
		{"a broker token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.serve(agent.presenting(t, method, path, brokerToken, body))
		}},
	}
	for w, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			for c, caller := range callers {
				t.Run(caller.name, func(t *testing.T) {
					t.Parallel()
					write := writer.write(t, fmt.Sprintf("Rule case %d.%d", w+1, c+1))
					requireParentStatusConflict(t, write.method+" "+write.path, caller.send(t, write.method, write.path, write.body), write.holds)
				})
			}
		})
	}
	t.Run("keyed-status-change", func(t *testing.T) {
		parent, child := closePair(t, "Keyed close")
		path := "/api/v1/issues/" + parent + "/status-change"
		body := map[string]any{"status": "done", "expected_sequence": issueLastSeq(t, rig.database, parent)}
		for attempt := range 2 {
			response := keyedRequest(t, rig.handler, http.MethodPost, path, body, brokerTestPerson, "blocked-close")
			requireParentStatusConflict(t, path, response, child)
			if replayed(response) != (attempt == 1) {
				t.Errorf("attempt %d has Idempotency-Replayed = %t", attempt+1, replayed(response))
			}
		}
	})
	t.Run("combined-patch-closes-and-moves-a-leaf", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			parent := seed(t, version+" closed destination", "done", "")
			child := seed(t, version+" open leaf", "todo", "")
			path := "/api/" + version + "/issues/" + child
			written := rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "done", "parent": parent})
			requireTaken(t, "close and move a leaf", written, http.StatusOK)
			read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil)
			requireTaken(t, "read the moved leaf", read, http.StatusOK)
			issue := decodeBody[model.Issue](t, read)
			if issue.Status != "done" || issue.Parent == nil || *issue.Parent != parent {
				t.Errorf("%s left %s in %s with parent %v, want done under %s", version, child, issue.Status, issue.Parent, parent)
			}
		}
	})
	t.Run("reopen", func(t *testing.T) {
		parent := seed(t, "Reopen parent", "in_progress", "")
		child := seed(t, "Reopen child", "done", parent)
		closed := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"status": "done"})
		if closed.Code != http.StatusOK {
			t.Fatalf("close parent: %d %s", closed.Code, closed.Body.String())
		}
		reopened := rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"})
		if reopened.Code != http.StatusOK {
			t.Fatalf("reopen child: %d %s", reopened.Code, reopened.Body.String())
		}
		read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+parent, nil)
		if read.Code != http.StatusOK || decodeBody[model.Issue](t, read).Status != "in_progress" {
			t.Fatalf("reopened ancestor: %d %s, want in_progress", read.Code, read.Body.String())
		}
		parent = seed(t, "Controller reopen parent", "in_progress", "")
		child = seed(t, "Controller reopen child", "done", parent)
		closed = rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"status": "done"})
		requireTaken(t, "close controller's parent", closed, http.StatusOK)
		controller := liveNamedToken(agent.jkt)
		rig.broker.Says("publish-controller", liveDaemonToken(agent.jkt))
		published := rig.serve(agent.presenting(t, http.MethodPut, controllerAPIPath(brokerTestProject), "publish-controller", map[string]any{
			"session": controller.Session, "revision": 1,
		}))
		requireTaken(t, "publish controller", published, http.StatusOK)
		reopened = rig.serve(agent.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, brokerToken, map[string]any{"status": "todo"}))
		requireTaken(t, "reopen child as controller", reopened, http.StatusOK)
		read = rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+parent, nil)
		if read.Code != http.StatusOK || decodeBody[model.Issue](t, read).Status != "in_progress" {
			t.Fatalf("ancestor after controller reopen: %d %s, want in_progress", read.Code, read.Body.String())
		}
		child = seed(t, "Closed child of a replaced controller", "done", parent)
		hold, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
		if _, err := hold.Exec(t.Context(), `update project_controllers set session = $1 where project_key = $2`,
			"replacement-controller", brokerTestProject); err != nil {
			t.Fatal(err)
		}
		handler, pid := oneConnectionHandler(t, rig.deps)
		request := agent.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, brokerToken, map[string]any{"status": "todo"})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
			t.Fatalf("reopen answered %d before checking the unsettled controller binding: %s", response.Code, response.Body.String())
		}
		if err := hold.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		refused := testwait.Receive(t, "the replaced controller's reopen to finish", answered)
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
			t.Errorf("replaced controller: %d %s, want ISSUE_CLOSED", refused.Code, refused.Body.String())
		}
	})
	t.Run("cascade", func(t *testing.T) {
		scoped := newPrivateProjectRig(t, testServerOptions{parentStatusRule: true})
		scoped.makePrivate(t)
		for _, request := range []struct{ name, method, prefix, suffix string }{
			{"v1-include-children", http.MethodPost, "/api/v1/issues/", "/status-change"},
			{"v2-include-children", http.MethodPatch, "/api/v2/issues/", ""},
		} {
			t.Run(request.name, func(t *testing.T) {
				parent := scoped.issue(t, brokerTestProject, request.name+" parent", nil)
				child := scoped.issue(t, privateTestProject, request.name+" child", map[string]any{"parent": parent})
				awaitBackgroundWrites(t, scoped.served)
				before := scoped.written(t, parent, child)
				path := request.prefix + parent + request.suffix
				reply := scoped.send(t, scopedToken, request.method, path, map[string]any{"status": "done", "include_children": true})
				requireParentStatusConflict(t, path, reply, "")
				if after := scoped.written(t, parent, child); after != before {
					t.Errorf("refused cascade changed %s to %s", before, after)
				}
				accepted := scoped.send(t, namingToken, request.method, path, map[string]any{"status": "done", "include_children": true})
				requireTaken(t, "close with the child in scope", accepted, http.StatusOK)
				if status := scoped.cascadeStatus(t, child); status != "done" {
					t.Errorf("cascade left child %s in %s, want done", child, status)
				}
			})
		}
	})
	t.Run("outage-end", func(t *testing.T) {
		rig.broker.Says("outage-daemon", liveDaemonToken(agent.jkt))
		path := "/api/v2/projects/" + brokerTestProject + "/legion-outages"
		opened := rig.serve(agent.presenting(t, http.MethodPost, path, "outage-daemon", outageJoin(1, 1, "dispatch", "start failed")))
		if opened.Code != http.StatusOK {
			t.Fatalf("open outage: %d %s", opened.Code, opened.Body.String())
		}
		parent := decodeBody[legionOutageRecord](t, opened).Issue
		child := seed(t, "Outage child", "backlog", parent)
		ended := rig.serve(agent.presenting(t, http.MethodPost, path, "outage-daemon", map[string]any{"action": "end", "item": 1, "effect": 2}))
		requireParentStatusConflict(t, path, ended, child)
		if _, ended, found, err := readOutageItem(t.Context(), rig.database.Pool, brokerTestProject, 1); err != nil || !found || ended {
			t.Fatalf("read refused outage end: ended=%t found=%t err=%v", ended, found, err)
		}
	})
}

func TestAnAgentsReopenOfAClosedChildIsRefused(t *testing.T) {
	t.Parallel()
	const unlisted = "OTHR"
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRuleProjects: []string{ruleProject}, documentClock: clocktest.Held()})
	agent := newBrokerCaller(t)
	for _, project := range []string{ruleProject, unlisted} {
		createTestProject(t, rig.handler, project)
		token := liveNamedToken(agent.jkt)
		token.Projects = []string{project}
		rig.broker.Says(project, token)
	}
	file := func(t *testing.T, project, title, parent string) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)
		requireTaken(t, "file issue", created, http.StatusCreated)
		return decodeBody[model.Issue](t, created).Key
	}
	for _, tree := range []struct {
		name, parentProject, childProject, parentStatus string
		refused                                         bool
	}{
		{"listed child of an open parent", ruleProject, ruleProject, "in_progress", true},
		{"listed child of a closed parent", ruleProject, ruleProject, "done", true},
		{"unlisted child below a closed listed ancestor", ruleProject, unlisted, "done", true},
		{"entirely unlisted tree", unlisted, unlisted, "done", false},
	} {
		t.Run(tree.name, func(t *testing.T) {
			for _, door := range []struct{ name, method, version, suffix string }{
				{"v1 patch", http.MethodPatch, "v1", ""},
				{"v2 patch", http.MethodPatch, "v2", ""},
				{"v1 marked write", http.MethodPost, "v1", "/status-writes"},
				{"v2 marked write", http.MethodPost, "v2", "/status-writes"},
				{"v1 status change", http.MethodPost, "v1", "/status-change"},
				{"v2 cascade", http.MethodPatch, "v2", ""},
			} {
				t.Run(door.name, func(t *testing.T) {
					label := door.name + " " + tree.name
					parent := file(t, tree.parentProject, label+" parent", "")
					under := parent
					if tree.parentProject != tree.childProject {
						under = file(t, tree.childProject, label+" middle", parent)
					}
					child := file(t, tree.childProject, label+" child", under)
					setIssueStatus(t, rig.handler, child, "done")
					if under != parent {
						setIssueStatus(t, rig.handler, under, "done")
					}
					setIssueStatus(t, rig.handler, parent, tree.parentStatus)
					body := map[string]any{"status": "todo"}
					if door.suffix == "/status-writes" {
						body["write_id"] = uuid.NewString()
						body["expected_sequence"] = issueLastSeq(t, rig.database, child)
					}
					if door.name == "v2 cascade" {
						body["include_children"] = true
					}
					path := "/api/" + door.version + "/issues/" + child + door.suffix
					got := rig.serve(agent.presenting(t, door.method, path, tree.childProject, body))
					want := "todo"
					if tree.refused {
						want = "done"
						if code, _ := refusalOf(t, got); got.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
							t.Errorf("%s %s: got %d %s, want 409 ISSUE_CLOSED", door.method, path, got.Code, got.Body.String())
						}
					} else {
						requireTaken(t, "reopen outside listed projects", got, http.StatusOK)
					}
					read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil)
					requireTaken(t, "read child status", read, http.StatusOK)
					if status := decodeBody[model.Issue](t, read).Status; status != want {
						t.Errorf("child after %s: %s, want %s", door.name, status, want)
					}
				})
			}
		})
	}
}

func TestADaemonCanOnlyUndoItsOwnFencedAcceptanceClose(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}, documentClock: clocktest.Held()})
	agent := newBrokerCaller(t)
	daemon := liveDaemonToken(agent.jkt)
	claimed := liveNamedToken(agent.jkt)
	claimed.Session = daemon.Session
	rig.broker.Says("proven-daemon", daemon)
	rig.broker.Says("session-without-daemon-scope", claimed)
	createTestProject(t, rig.handler, brokerTestProject)
	issues := ruleRig{handler: rig.handler, database: rig.database}
	parent := issues.fileIn(t, brokerTestProject, "Tree containing closed issues", "in_progress", "")
	fenced := func(key, status string) map[string]any {
		return map[string]any{"status": status, "expected_sequence": issueLastSeq(t, rig.database, key)}
	}
	write := func(key, token string, body map[string]any) *httptest.ResponseRecorder {
		return rig.serve(agent.presenting(t, http.MethodPatch, "/api/v1/issues/"+key, token, body))
	}
	refuse := func(key, token string, body map[string]any) {
		t.Helper()
		got := write(key, token, body)
		if code, _ := refusalOf(t, got); got.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
			t.Errorf("reopen %s: %d %.200s, want 409 ISSUE_CLOSED", key, got.Code, got.Body)
		}
		if status, _ := issues.issue(t, key); status != "done" {
			t.Fatalf("refused reopen left %s %s, want done", key, status)
		}
	}

	closedByPerson := issues.fileIn(t, brokerTestProject, "Filed and closed by a person", "done", parent)
	refuse(closedByPerson, "proven-daemon", fenced(closedByPerson, "in_progress"))
	ordinaryClose := issues.fileIn(t, brokerTestProject, "Workflow completion close", "in_progress", parent)
	requireTaken(t, "write an ordinary completion", write(ordinaryClose, "proven-daemon", fenced(ordinaryClose, "done")), http.StatusOK)
	refuse(ordinaryClose, "proven-daemon", fenced(ordinaryClose, "in_progress"))

	acceptance := issues.fileIn(t, brokerTestProject, "Precondition of an acceptance", "in_progress", parent)
	close := fenced(acceptance, "done")
	close["refuse_open_foreign_children"] = true
	requireTaken(t, "write the daemon's acceptance", write(acceptance, "proven-daemon", close), http.StatusOK)
	refuse(acceptance, "session-without-daemon-scope", fenced(acceptance, "in_progress"))
	refuse(acceptance, "proven-daemon", map[string]any{"status": "in_progress"})
	refuse(acceptance, "proven-daemon", fenced(acceptance, "todo"))
	mixed := fenced(acceptance, "in_progress")
	mixed["external_links"] = []any{}
	refuse(acceptance, "proven-daemon", mixed)
	requireTaken(t, "restore the daemon's accepted status", write(acceptance, "proven-daemon", fenced(acceptance, "in_progress")), http.StatusOK)
	if status, _ := issues.issue(t, acceptance); status != "in_progress" {
		t.Errorf("accepted undo left %s %s, want in_progress", acceptance, status)
	}
	// A subsequent person's close is a new closure. Do not use the old acceptance to reopen it.
	setIssueStatus(t, rig.handler, acceptance, "done")
	refuse(acceptance, "proven-daemon", fenced(acceptance, "in_progress"))
}

// requireParentStatusConflict fails t unless response is 409 PARENT_STATUS_CONFLICT and its
// issues name holds and no other issue.
func requireParentStatusConflict(t *testing.T, request string, response *httptest.ResponseRecorder, holds string) {
	t.Helper()
	var refusal struct {
		Code   string `json:"code"`
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
	}
	// A body that is not the refusal's JSON leaves the code empty, and the check below names it.
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusConflict || refusal.Code != "PARENT_STATUS_CONFLICT" {
		t.Errorf("%s: status=%d body=%.300s, want 409 PARENT_STATUS_CONFLICT naming %s", request, response.Code, response.Body.String(), holds)
		return
	}
	named := make([]string, 0, len(refusal.Issues))
	for _, issue := range refusal.Issues {
		named = append(named, issue.Key)
	}
	slices.Sort(named)
	var want []string
	if holds != "" {
		want = []string{holds}
	}
	if named = slices.Compact(named); !slices.Equal(named, want) {
		t.Errorf("%s: the refusal names %q, want %q", request, named, want)
	}
}

// ruleProject is the project that the rule's tests file their issues in.
const ruleProject = "ACME"

// ruleRig is a server for R24's tests, with the rule in every project or in none (newRuleRig), or
// in ruleProject alone (newListedRuleRig), and its projects. Every write goes as alice, a person
// signed in.
type ruleRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
}

func newRuleRig(t *testing.T, on bool) ruleRig {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{parentStatusRule: on, documentClock: clocktest.Held()})
	createTestProject(t, handler, ruleProject)
	return ruleRig{handler: handler, database: database, deps: deps}
}

// file files an issue titled title under parent, or as a root when parent is empty, and moves it
// to status. A test seeds its issues in an order that keeps the rule, so each seed is taken with
// the rule on.
func (rig ruleRig) file(t *testing.T, title, status, parent string) string {
	t.Helper()
	created := rig.send(t, createUnder(parent, title))
	if created.Code != http.StatusCreated {
		t.Fatalf("file %q: status=%d body=%s", title, created.Code, created.Body.String())
	}
	key := decodeBody[model.Issue](t, created).Key
	if status != model.IssueStatusTriage {
		setIssueStatus(t, rig.handler, key, status)
	}
	return key
}

// send sends write as alice.
func (rig ruleRig) send(t *testing.T, write ruleWrite) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, write.method, write.path, write.body, "alice")
}

// issue reads the status and the parent of key as they are stored.
func (rig ruleRig) issue(t *testing.T, key string) (string, *string) {
	t.Helper()
	var status string
	var parent *string
	if err := rig.database.Pool.QueryRow(context.Background(), `select status, parent_key from issues where key = $1`, key).Scan(&status, &parent); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return status, parent
}

// ruleWrite is one write that a test sends.
type ruleWrite struct {
	method, path string
	body         map[string]any
}

func (write ruleWrite) String() string { return write.method + " " + write.path }

// patchOf is the PATCH of key with body.
func patchOf(key string, body map[string]any) ruleWrite {
	return ruleWrite{http.MethodPatch, "/api/v1/issues/" + key, body}
}

// createUnder is the create of an issue titled title under parent, or of a root when parent is
// empty.
func createUnder(parent, title string) ruleWrite {
	body := map[string]any{"project": ruleProject, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	return ruleWrite{http.MethodPost, "/api/v1/issues", body}
}

// ruleHolder is an issue that holds R24 against a write, as the refusal names it: its key, title,
// status and relation in the body's issues, and the sentence about it in the body's error.
type ruleHolder struct {
	key, title, status, relation, sentence string
}

// ruleBreach is a write that breaks R24 over issues that it seeds first, and the issues that the
// rule's refusal of it names, in their order.
type ruleBreach struct {
	name string
	seed func(t *testing.T, rig ruleRig) (ruleWrite, []ruleHolder)
}

// parentDoneBreaches are writes that leave a parent done while a child of it is not done, over
// three levels: a close over an open child, a close over an open child that has an open child of
// its own, and the close of that middle issue.
var parentDoneBreaches = []ruleBreach{
	{"a root closed over its child in todo", func(t *testing.T, rig ruleRig) (ruleWrite, []ruleHolder) {
		root := rig.file(t, "Root over a todo child", "in_progress", "")
		child := rig.file(t, "Todo child", "todo", root)
		return patchOf(root, map[string]any{"status": "done"}), []ruleHolder{
			{child, "Todo child", "todo", "child", child + " (todo) is a child of " + root + " and is not done"},
		}
	}},
	{"a root closed over its child in work, which has an open child", func(t *testing.T, rig ruleRig) (ruleWrite, []ruleHolder) {
		root := rig.file(t, "Root of three levels", "in_progress", "")
		middle := rig.file(t, "Middle in work", "in_progress", root)
		rig.file(t, "Leaf in todo", "todo", middle)
		return patchOf(root, map[string]any{"status": "done"}), []ruleHolder{
			{middle, "Middle in work", "in_progress", "child", middle + " (in_progress) is a child of " + root + " and is not done"},
		}
	}},
	{"a middle issue closed over its open child", func(t *testing.T, rig ruleRig) (ruleWrite, []ruleHolder) {
		root := rig.file(t, "Root of an open middle", "in_progress", "")
		middle := rig.file(t, "Middle over a backlog leaf", "in_progress", root)
		leaf := rig.file(t, "Backlog leaf", "backlog", middle)
		return patchOf(middle, map[string]any{"status": "done"}), []ruleHolder{
			{leaf, "Backlog leaf", "backlog", "child", leaf + " (backlog) is a child of " + middle + " and is not done"},
		}
	}},
}

// reparentAndCreateBreaches are a change of parent and a create that break R24: an open issue
// moved under a done parent, and an issue filed under a done parent.
var reparentAndCreateBreaches = []ruleBreach{
	{"an open issue moved under a done parent", func(t *testing.T, rig ruleRig) (ruleWrite, []ruleHolder) {
		parent := rig.file(t, "Finished parent", "done", "")
		child := rig.file(t, "Open issue to move", "todo", "")
		return patchOf(child, map[string]any{"parent": parent}), []ruleHolder{
			{parent, "Finished parent", "done", "parent", parent + " (done) is the parent of " + child + " and is done"},
		}
	}},
	{"an issue filed under a done parent", func(t *testing.T, rig ruleRig) (ruleWrite, []ruleHolder) {
		parent := rig.file(t, "Shipped parent", "done", "")
		return createUnder(parent, "Late child"), []ruleHolder{
			{parent, "Shipped parent", "done", "parent", parent + " (done) is the parent of the new issue and is done"},
		}
	}},
}

// requireRuleRefusals seeds and sends each breach on rig, whose rule is on, as a subtest, and
// holds each answer to the refusal that names the breach's holders.
func requireRuleRefusals(t *testing.T, rig ruleRig, breaches []ruleBreach) {
	t.Helper()
	for _, breach := range breaches {
		t.Run(breach.name, func(t *testing.T) {
			t.Parallel()
			write, holders := breach.seed(t, rig)
			requireRuleRefusal(t, write.String(), rig.send(t, write), holders)
		})
	}
}

// requireRuleRefusal fails t unless response is 409 PARENT_STATUS_CONFLICT and its whole body is
// the refusal that names holders, in their order, and no other issue.
func requireRuleRefusal(t *testing.T, request string, response *httptest.ResponseRecorder, holders []ruleHolder) {
	t.Helper()
	want := ruleRefusalBody(holders)
	var got any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != http.StatusConflict || !reflect.DeepEqual(got, want) {
		wanted, _ := json.Marshal(want)
		t.Errorf("%s: status=%d body=%s\nwant 409 %s", request, response.Code, strings.TrimSpace(response.Body.String()), wanted)
	}
}

// ruleRefusalBody is the whole 409 PARENT_STATUS_CONFLICT body that names holders, in their order,
// as JSON decodes it. Its error names each holder in a sentence of its own, states the rule, and
// says, for each closed parent it names, the two ways on: reopen that parent first, or put the
// issue under an open parent or none.
func ruleRefusalBody(holders []ruleHolder) map[string]any {
	sentences := make([]string, 0, len(holders))
	issues := make([]any, 0, len(holders))
	var waysOn strings.Builder
	for _, holder := range holders {
		sentences = append(sentences, holder.sentence+".")
		issues = append(issues, map[string]any{"key": holder.key, "title": holder.title, "status": holder.status, "relation": holder.relation})
		if holder.relation == "parent" {
			waysOn.WriteString(" Reopen " + holder.key + " first, or put the issue under an open parent or none.")
		}
	}
	return map[string]any{
		"code": "PARENT_STATUS_CONFLICT",
		"error": "this change would leave a parent's status out of line with its children's. " + strings.Join(sentences, " ") +
			" A closed issue has no open issue below it." + waysOn.String(),
		"issues": issues,
	}
}

// TestAParentIsDoneOnlyWhenEachChildIsDone: with the rule on, a parent's move to done is refused
// while a child of it is not done, over three levels. Each refusal names the issue that holds the
// rule, with its status. Closed from the bottom up, each issue of a chain is closed once each
// child of it is done.
func TestAParentIsDoneOnlyWhenEachChildIsDone(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	requireRuleRefusals(t, rig, parentDoneBreaches)
	root := rig.file(t, "Root closed last", "in_progress", "")
	middle := rig.file(t, "Middle closed second", "in_progress", root)
	leaf := rig.file(t, "Leaf closed first", "todo", middle)
	closeMiddle := patchOf(middle, map[string]any{"status": "done"})
	requireRuleRefusal(t, closeMiddle.String(), rig.send(t, closeMiddle), []ruleHolder{
		{leaf, "Leaf closed first", "todo", "child", leaf + " (todo) is a child of " + middle + " and is not done"},
	})
	if status, _ := rig.issue(t, middle); status != "in_progress" {
		t.Errorf("the refused close left %s %s, want in_progress", middle, status)
	}
	for _, key := range []string{leaf, middle, root} {
		setIssueStatus(t, rig.handler, key, "done")
	}
}

// TestAReparentAndACreateAreCheckedToo: with the rule on, a change of parent that puts an open
// issue under a done parent is refused, and so is a create under a done parent. A create under a
// parent that has not started is taken, since a new issue is in triage.
func TestAReparentAndACreateAreCheckedToo(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	requireRuleRefusals(t, rig, reparentAndCreateBreaches)
	parent := rig.file(t, "Parent still on the backlog", "backlog", "")
	created := rig.send(t, createUnder(parent, "Child of an unstarted parent"))
	if created.Code != http.StatusCreated {
		t.Fatalf("create under a parent on the backlog: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	child := decodeBody[model.Issue](t, created)
	if child.Status != model.IssueStatusTriage || child.Parent == nil || *child.Parent != parent {
		t.Errorf("the create answered status %q under %v, want triage under %s", child.Status, child.Parent, parent)
	}
}

// TestTheRuleJudgesOnlyThePairsAWriteChanges: with the rule on, a write is judged by the pairs it
// changes. Beside a pair that broke the rule before the write (a done parent over a child in
// todo, written straight into the database), a write that leaves that pair as it is, is taken: a
// PATCH that names the status the child already has, a status change of the child's own child,
// which judges only its pair with the child, and the unlink of the child, while an issue in work
// is still under the child.
func TestTheRuleJudgesOnlyThePairsAWriteChanges(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	parent := rig.file(t, "Parent closed before the rule", "in_progress", "")
	child := rig.file(t, "Child left open", "todo", parent)
	grandchild := rig.file(t, "Grandchild in work", "in_progress", child)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update issues set status = 'done', closed_at = now() where key = $1
	`, parent); err != nil {
		t.Fatalf("close %s past the rule: %v", parent, err)
	}
	for _, write := range []ruleWrite{
		patchOf(child, map[string]any{"status": "todo"}),
		patchOf(grandchild, map[string]any{"status": "testing"}),
		patchOf(child, map[string]any{"parent": nil}),
	} {
		if response := rig.send(t, write); response.Code != http.StatusOK {
			t.Errorf("%s %v beside the old breach: status=%d body=%s, want 200", write, write.body, response.Code, response.Body.String())
		}
	}
	if status, parentOf := rig.issue(t, child); status != "todo" || parentOf != nil {
		t.Errorf("%s is %s under %v, want todo with no parent", child, status, parentOf)
	}
	if status, parentOf := rig.issue(t, grandchild); status != "testing" || parentOf == nil || *parentOf != child {
		t.Errorf("%s is %s under %v, want testing under %s", grandchild, status, parentOf, child)
	}
}

// TestTheParentStatusRuleDecidesBeforeTheOpenForeignChildCheck: with the rule in every project,
// the PATCH judges an acceptance write by R24 first, and runs the open-child check that
// refuse_open_foreign_children asks for only on a write that R24 takes. So done over an open child
// of another project is 409 PARENT_STATUS_CONFLICT, since a parent is done only when each child is
// done, and retro over that child, which R24 takes, is 409 FOREIGN_CHILD_OPEN. Done over a child
// in icebox, which the open-child check alone takes, is still R24's refusal.
func TestTheParentStatusRuleDecidesBeforeTheOpenForeignChildCheck(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: clocktest.Held(), parentStatusRule: true})
	rig := ruleRig{handler: handler, database: database, deps: deps}
	parent := createListedIssues(t, handler, "CORE", 1)[0]
	child := createListedIssues(t, handler, "SIDE", 1)[0]
	// The test writes the link itself rather than through the route, so it reads the same at a
	// build whose routes still refuse a parent of another project, as
	// TestAnAcceptanceWriteWaitsForAnOpenChildOfAnotherProject does.
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, parent, child); err != nil {
		t.Fatalf("put %s under %s: %v", child, parent, err)
	}
	for _, row := range []struct{ write, child, code string }{
		{"done", "triage", "PARENT_STATUS_CONFLICT"},
		{"retro", "triage", "FOREIGN_CHILD_OPEN"},
		{"done", "icebox", "PARENT_STATUS_CONFLICT"},
	} {
		t.Run(row.write+" over a child of another project in "+row.child+" is "+row.code, func(t *testing.T) {
			setIssueStatus(t, handler, parent, "in_progress")
			setIssueStatus(t, handler, child, row.child)
			write := patchOf(parent, map[string]any{"status": row.write, "refuse_open_foreign_children": true})
			response := rig.send(t, write)
			if row.code == "PARENT_STATUS_CONFLICT" {
				requireParentStatusConflict(t, write.String(), response, child)
			} else {
				refusal := decodeBody[foreignChildOpenAnswer](t, response)
				named := make([]string, 0, len(refusal.Issues))
				for _, issue := range refusal.Issues {
					named = append(named, issue.Key)
				}
				if response.Code != http.StatusConflict || refusal.Code != row.code || !slices.Equal(named, []string{child}) {
					t.Errorf("%s: status=%d body=%.300s, want 409 %s naming %s", write, response.Code, response.Body.String(), row.code, child)
				}
			}
			if status, _ := rig.issue(t, parent); status != "in_progress" {
				t.Errorf("the refused write left %s %s, want in_progress", parent, status)
			}
		})
	}
}

// TestACreateRacingItsParentsCloseIsRefusedEitherWay: a create under a parent and the close of
// that parent end the same way in either order, with the rule on. Neither holds a row lock or an
// owner lock of the other's issues: both take the deployment dependency lock first
// (lockIssueDependencyWrite), the create because it names a parent and the close because its
// project is one the rule holds in, so one waits for the other and the second reads what the
// first committed. Each order is made by a transaction of the test's own that holds that lock and
// does the first write's work. Each wait is on the backend of the write under test
// (oneConnectionHandler), which pg_locks shows queued behind the test's transaction
// (storetest.QueuedBehind): the dependency lock is a blocking advisory lock, so its waiter queues.
func TestACreateRacingItsParentsCloseIsRefusedEitherWay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// hold begins a transaction of the test's own that holds the deployment dependency lock, as
	// the first of the two writes does. It takes it through the server's own call, so the test
	// holds the lock each write takes and no copy of its key.
	hold := func(t *testing.T, rig ruleRig) pgx.Tx {
		t.Helper()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the first write: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
		if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
			t.Fatalf("take the deployment dependency lock: %v", err)
		}
		return tx
	}
	// Observe the waiter before the first change acquires any row lock.
	race := func(t *testing.T, rig ruleRig, hold pgx.Tx, write ruleWrite, firstWrite func()) *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := oneConnectionHandler(t, rig.deps)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- dispatchRequest(t, handler, write.method, write.path, write.body, "alice") }()
		if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
			t.Fatalf("%s answered %d before it waited on the test's transaction: %s", write, response.Code, response.Body.String())
		}
		firstWrite()
		if err := hold.Commit(ctx); err != nil {
			t.Fatalf("commit the test's transaction: %v", err)
		}
		return testwait.Receive(t, write.String()+" to answer", answered)
	}

	t.Run("the close's update first", func(t *testing.T) {
		t.Parallel()
		rig := newRuleRig(t, true)
		parent := rig.file(t, "Parent closed before the create", "in_progress", "")
		first := hold(t, rig)
		closeFirst := func() {
			if _, err := first.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, parent); err != nil {
				t.Fatalf("run the close's update: %v", err)
			}
		}
		create := createUnder(parent, "Child filed during the close")
		requireRuleRefusal(t, create.String(), race(t, rig, first, create, closeFirst), []ruleHolder{
			{parent, "Parent closed before the create", "done", "parent", parent + " (done) is the parent of the new issue and is done"},
		})
		var children int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from issues where parent_key = $1`, parent).Scan(&children); err != nil || children != 0 {
			t.Errorf("the refused create left %d children under %s (%v), want none", children, parent, err)
		}
	})

	t.Run("the create's insert first", func(t *testing.T) {
		t.Parallel()
		rig := newRuleRig(t, true)
		parent := rig.file(t, "Parent closed after the create", "in_progress", "")
		var number int
		if err := rig.database.Pool.QueryRow(ctx, `
			update projects set next_number = next_number + 1 where key = $1 returning next_number - 1
		`, ruleProject).Scan(&number); err != nil {
			t.Fatalf("take the child's number: %v", err)
		}
		child := fmt.Sprintf("%s-%d", ruleProject, number)
		first := hold(t, rig)
		createFirst := func() {
			if _, err := first.Exec(ctx, `
				insert into issues (key, project_key, number, title, parent_key, created_by, rank)
				values ($1, $2, $3, 'Child filed before the close', $4, '{"kind":"user","id":"alice"}', 'zz')
			`, child, ruleProject, number, parent); err != nil {
				t.Fatalf("insert the create's child: %v", err)
			}
		}
		closeParent := patchOf(parent, map[string]any{"status": "done"})
		requireRuleRefusal(t, closeParent.String(), race(t, rig, first, closeParent, createFirst), []ruleHolder{
			{child, "Child filed before the close", "triage", "child", child + " (triage) is a child of " + parent + " and is not done"},
		})
		if status, _ := rig.issue(t, parent); status != "in_progress" {
			t.Errorf("the refused close left %s %s, want in_progress", parent, status)
		}
	})
}

// awaitNoSettlementOwed waits until no document of the database owes a settlement, so a test that
// then holds an issue's row holds it against the write it sends, not against a settlement.
func awaitNoSettlementOwed(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "every document to settle (the settlements owed)", func() (int, bool) {
		var owed int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&owed); err != nil {
			t.Fatalf("read the settlements owed: %v", err)
		}
		return owed, owed == 0
	})
}

// TestTheParentStatusRuleWaitsForItsSetting: with the rule in no project, each write
// that the rule's tests above see refused is taken, on the PATCH, on the create and on the
// status-change route, whose call with no option writes the status alone and moves no child.
func TestTheParentStatusRuleWaitsForItsSetting(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, false)
	for _, breaches := range [][]ruleBreach{parentDoneBreaches, reparentAndCreateBreaches} {
		for _, breach := range breaches {
			t.Run(breach.name, func(t *testing.T) {
				t.Parallel()
				write, _ := breach.seed(t, rig)
				want := http.StatusOK
				if write.method == http.MethodPost {
					want = http.StatusCreated
				}
				if response := rig.send(t, write); response.Code != want {
					t.Errorf("%s with the rule off: status=%d body=%s, want %d", write, response.Code, response.Body.String(), want)
				}
			})
		}
	}
	t.Run("the status-change route: a parent to done over a child in todo with no option", func(t *testing.T) {
		t.Parallel()
		parent := rig.file(t, "Parent closed through the route", "in_progress", "")
		child := rig.file(t, "Child left in todo", "todo", parent)
		write := statusChangeOf(parent, map[string]any{"status": "done"})
		if response := rig.send(t, write); response.Code != http.StatusOK {
			t.Fatalf("%s with the rule off: status=%d body=%s, want 200", write, response.Code, response.Body.String())
		}
		if status, _ := rig.issue(t, parent); status != "done" {
			t.Errorf("the call left %s %s, want done", parent, status)
		}
		if status, parentOf := rig.issue(t, child); status != "todo" || parentOf == nil || *parentOf != parent {
			t.Errorf("the call left %s %s under %v, want todo under %s", child, status, parentOf, parent)
		}
	})
}

// TestAStepAndItsCommentCommitTogether: a write of an issue that carries a comment (writeIssue's
// issueWriteCall.comment) writes the comment in its own transaction, after its own events. Refused
// under its locks, here by R24 with the rule on, the write leaves no comment and no event. The same
// call, taken once the child that refused it is done, leaves exactly one comment: written by
// Dispatch's system actor with the body given, with the reference that the body makes, and with
// its comment.created event on the issue after the issue's own event. One transaction wrote each
// of those rows (their xmin), and the write answers the comment's event as its last on the issue.
// The event of a system author wakes nobody.
func TestAStepAndItsCommentCommitTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRuleRig(t, true)
	parent := rig.file(t, "Parent closed with a comment", "in_progress", "")
	child := rig.file(t, "Child that holds the close", "todo", parent)
	body := "Dispatch closed this issue once " + child + " was done."
	alice := model.Actor{Kind: "user", ID: "alice"}
	call := issueWriteCall{
		writer:      issueWriter{actor: alice},
		key:         parent,
		fields:      updateIssueInput{Status: new("done")},
		outliving:   ctx,
		adviceRoute: "PATCH /api/v1/issues/{key}",
		comment:     &issueComment{author: parentStatusRuleActor, words: func(model.Issue) string { return body }},
	}
	served := directServer(rig.deps)

	// storedRow is a row of the comment as stored: a comment, an event or a reference, with the
	// transaction that wrote it.
	type storedRow struct {
		id, kind string
		actor    model.Actor
		text     string
		seq      int
		notify   bool
		xmin     string
	}
	read := func(t *testing.T, what, query string, args ...any) []storedRow {
		t.Helper()
		rows, err := rig.database.Pool.Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRow, error) {
			var got storedRow
			err := row.Scan(&got.id, &got.kind, &got.actor.Kind, &got.actor.ID, &got.text, &got.seq, &got.notify, &got.xmin)
			return got, err
		})
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return stored
	}
	comments := func(t *testing.T) []storedRow {
		return read(t, "the comments", `
			select id, '', author ->> 'kind', author ->> 'id', body, 0, false, xmin::text
			from comments where issue_key = $1 order by created_at
		`, parent)
	}
	eventsAfter := func(t *testing.T, seq int) []storedRow {
		return read(t, "the events", `
			select id::text, type, actor ->> 'kind', actor ->> 'id', coalesce(payload ->> 'id', ''), seq, notify, xmin::text
			from events where issue_key = $1 and seq > $2 order by seq
		`, parent, seq)
	}

	refusedAt := issueLastSeq(t, rig.database, parent)
	if _, err := served.writeIssue(ctx, call); !errors.As(err, new(*parentStatusConflict)) {
		t.Fatalf("the close of %s with a comment over its open child answered %v, want the rule's conflict", parent, err)
	}
	if stored := comments(t); len(stored) != 0 {
		t.Errorf("the refused close left the comments %+v on %s, want none", stored, parent)
	}
	if stored := eventsAfter(t, refusedAt); len(stored) != 0 {
		t.Errorf("the refused close left the events %+v on %s, want none", stored, parent)
	}
	if status, _ := rig.issue(t, parent); status != "in_progress" {
		t.Errorf("the refused close left %s %s, want in_progress", parent, status)
	}

	setIssueStatus(t, rig.handler, child, "done")
	written, err := served.writeIssue(ctx, call)
	if err != nil {
		t.Fatalf("the close of %s with a comment once its child is done: %v", parent, err)
	}
	stored := comments(t)
	if len(stored) != 1 {
		t.Fatalf("the close left the comments %+v on %s, want exactly one", stored, parent)
	}
	comment := stored[0]
	if comment.actor != parentStatusRuleActor || comment.text != body {
		t.Errorf("the comment is %q by %+v, want %q by %+v", comment.text, comment.actor, body, parentStatusRuleActor)
	}
	appended := eventsAfter(t, written.previousLastSeq)
	if len(appended) != 2 ||
		appended[0].kind != "issue.closed" || appended[0].actor != alice ||
		appended[1].kind != "comment.created" || appended[1].actor != parentStatusRuleActor || appended[1].text != comment.id {
		t.Fatalf("the close appended %+v on %s, want issue.closed by %+v, then comment.created of %s by %+v",
			appended, parent, alice, comment.id, parentStatusRuleActor)
	}
	created := appended[1]
	if created.notify {
		t.Errorf("the comment.created of Dispatch's system actor notifies, want it to wake nobody")
	}
	references := read(t, "the comment's references", `
		select to_id, to_kind, '', '', '', 0, false, xmin::text from refs where from_kind = 'comment' and from_id = $1
	`, comment.id)
	if len(references) != 1 || references[0].id != child || references[0].kind != "issue" {
		t.Errorf("the comment's references are %+v, want one to the issue %s", references, child)
	}
	for _, row := range append([]storedRow{appended[0], created}, references...) {
		if row.xmin != comment.xmin {
			t.Errorf("the %s %s was written by transaction %s, and the comment by %s: want one transaction", row.kind, row.id, row.xmin, comment.xmin)
		}
	}
	last := written.appended[len(written.appended)-1]
	if last.Type != "comment.created" || strconv.FormatInt(last.ID, 10) != created.id || written.issue.LastSeq != created.seq {
		t.Errorf("the write answered its last event %s %d and last_seq %d, want the comment.created %s at %d",
			last.Type, last.ID, written.issue.LastSeq, created.id, created.seq)
	}
}

// ruleStatusWriters are the writers of a status alone: the PATCH and the status-change route with
// no option.
var ruleStatusWriters = []struct {
	name  string
	write func(key, status string) ruleWrite
}{
	{"the PATCH", func(key, status string) ruleWrite { return patchOf(key, map[string]any{"status": status}) }},
	{"the status-change route with no option", func(key, status string) ruleWrite {
		return statusChangeOf(key, map[string]any{"status": status})
	}},
}

// TestAChildsReopenUnderAClosedParentMovesEachClosedAncestorToInProgress: rule 1, a closed issue
// has no open issue below it. With the rule on, a status write that reopens an issue under a
// closed parent is taken, and in the same write each closed issue above it moves to in_progress,
// as a reopen of it would: its closed_at is cleared, the ask its close withdrew is open again, and
// its issue.updated (status in_progress, changed status and closed_at) commits in the one
// transaction that wrote the reopened issue's own. The open issue above the closed ones keeps its
// status and gets no event, and no link moves. Each writer of a status alone reopens them.
func TestAChildsReopenUnderAClosedParentMovesEachClosedAncestorToInProgress(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	for _, writer := range ruleStatusWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			top := rig.file(t, writer.name+": the open top", "in_progress", "")
			upper := rig.file(t, writer.name+": the closed upper issue", "in_progress", top)
			lower := rig.file(t, writer.name+": the closed lower issue", "in_progress", upper)
			ask := createSessionAsk(t, rig.handler, lower, "Is the lower issue still needed?")
			leaf := rig.file(t, writer.name+": the closed leaf", "done", lower)
			setIssueStatus(t, rig.handler, lower, "done")
			setIssueStatus(t, rig.handler, upper, "done")
			seq := map[string]int{}
			for _, key := range []string{leaf, lower, upper, top} {
				seq[key] = issueLastSeq(t, rig.database, key)
			}
			write := writer.write(leaf, "backlog")
			if response := rig.send(t, write); response.Code != http.StatusOK {
				t.Fatalf("%s under a closed parent: status=%d body=%.400s, want it taken", write, response.Code, response.Body.String())
			}
			rig.requireIssue(t, leaf, "backlog", lower)
			rig.requireIssue(t, lower, "in_progress", upper)
			rig.requireIssue(t, upper, "in_progress", top)
			rig.requireIssue(t, top, "in_progress", "")
			var stillClosed []string
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(key order by key), '{}') from issues where key = any($1) and closed_at is not null
			`, []string{leaf, lower, upper}).Scan(&stillClosed); err != nil {
				t.Fatalf("read closed_at: %v", err)
			}
			if len(stillClosed) != 0 {
				t.Errorf("%v still hold a closed_at after the reopen, want none", stillClosed)
			}
			if got := readBlockAsk(t, rig.handler, ask); got.State != "open" {
				t.Errorf("the ask %s that the close of %s withdrew is %s, want it open again", ask, lower, got.State)
			}
			written := map[string][]ruleStatusEvent{}
			for _, key := range []string{leaf, lower, upper, top} {
				written[key] = ruleStatusEvents(t, rig.database, key, seq[key])
			}
			if len(written[top]) != 0 {
				t.Errorf("the reopen appended %+v on the open top %s, want nothing", written[top], top)
			}
			for _, key := range []string{leaf, lower, upper} {
				want := "in_progress"
				if key == leaf {
					want = "backlog"
				}
				events := written[key]
				if len(events) != 1 || events[0].status != want || !events[0].reopens {
					t.Errorf("the reopen appended %+v on %s, want one issue.updated to %s that changed its status and its closed_at", events, key, want)
					continue
				}
				if len(written[leaf]) == 1 && events[0].xmin != written[leaf][0].xmin {
					t.Errorf("the issue.updated of %s was written by transaction %s, and %s's by %s: want one transaction",
						key, events[0].xmin, leaf, written[leaf][0].xmin)
				}
			}
		})
	}
}

// ruleStatusEvent is an issue.updated as the rule's tests read it: the status it carries, whether
// it changed the status and closed_at alone, as a reopen does, and the transaction that wrote it.
type ruleStatusEvent struct {
	status  string
	reopens bool
	xmin    string
}

// ruleStatusEvents is each issue.updated on key after seq, oldest first.
func ruleStatusEvents(t *testing.T, database *store.Store, key string, seq int) []ruleStatusEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(payload ->> 'status', ''), coalesce(payload -> 'changed' = '["status", "closed_at"]'::jsonb, false), xmin::text
		from events where issue_key = $1 and seq > $2 and type = 'issue.updated' order by seq
	`, key, seq)
	if err != nil {
		t.Fatalf("read the events of %s: %v", key, err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ruleStatusEvent, error) {
		var event ruleStatusEvent
		err := row.Scan(&event.status, &event.reopens, &event.xmin)
		return event, err
	})
	if err != nil {
		t.Fatalf("read the events of %s: %v", key, err)
	}
	return events
}

// TestAHoldOfAParentIsTakenAndChangesNoChild: with the rule on, a parent's move to a hold - backlog,
// icebox or triage - over children in work is taken, and changes no child: each child keeps its
// status and its parent. Each writer of a status alone takes it.
func TestAHoldOfAParentIsTakenAndChangesNoChild(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	for _, hold := range []string{"backlog", "icebox", model.IssueStatusTriage} {
		for _, writer := range ruleStatusWriters {
			label := hold + " through " + writer.name
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				parent := rig.file(t, label+": the parent", "in_progress", "")
				children := map[string]string{}
				for _, status := range []string{"todo", "in_progress", "testing", "backlog"} {
					children[rig.file(t, label+": a child in "+status, status, parent)] = status
				}
				write := writer.write(parent, hold)
				if response := rig.send(t, write); response.Code != http.StatusOK {
					t.Fatalf("%s to %s over children in work: status=%d body=%.400s, want it taken", write, hold, response.Code, response.Body.String())
				}
				rig.requireIssue(t, parent, hold, "")
				for child, status := range children {
					rig.requireIssue(t, child, status, parent)
				}
			})
		}
	}
}

// TestAWriteUnderAHeldParentIsTaken: with the rule on, a parent held on the backlog over a child
// still in work, as a person's hold of a running tree leaves it, takes every status write of its
// children: the child in work moves on to testing, and its siblings on the backlog move into work,
// through each writer of a status alone. The parent stays held. The hold is written straight into
// the database, so the test reads only what the children's writes do.
func TestAWriteUnderAHeldParentIsTaken(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	parent := rig.file(t, "Parent held over a running child", "in_progress", "")
	running := rig.file(t, "Child running under the hold", "in_progress", parent)
	waiting := rig.file(t, "Child waiting under the hold", "backlog", parent)
	second := rig.file(t, "Second child waiting under the hold", "backlog", parent)
	if _, err := rig.database.Pool.Exec(context.Background(), `update issues set status = 'backlog' where key = $1`, parent); err != nil {
		t.Fatalf("hold %s: %v", parent, err)
	}
	for _, write := range []ruleWrite{
		patchOf(running, map[string]any{"status": "testing"}),
		patchOf(waiting, map[string]any{"status": "todo"}),
		statusChangeOf(second, map[string]any{"status": "in_progress"}),
	} {
		if response := rig.send(t, write); response.Code != http.StatusOK {
			t.Errorf("%s %v under the held %s: status=%d body=%.400s, want it taken", write, write.body, parent, response.Code, response.Body.String())
		}
	}
	rig.requireIssue(t, parent, "backlog", "")
	rig.requireIssue(t, running, "testing", parent)
	rig.requireIssue(t, waiting, "todo", parent)
	rig.requireIssue(t, second, "in_progress", parent)
}

// ruleUnlistedProject is a project the rule's tests leave out of
// DISPATCH_PARENT_STATUS_RULE_PROJECTS, beside ruleProject, which they list.
const ruleUnlistedProject = "OTHR"

// newListedRuleRig is a server whose DISPATCH_PARENT_STATUS_RULE_PROJECTS lists ruleProject alone,
// with ruleProject and ruleUnlistedProject created.
func newListedRuleRig(t *testing.T) ruleRig {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{parentStatusRuleProjects: []string{ruleProject}, documentClock: clocktest.Held()})
	createTestProject(t, handler, ruleProject)
	createTestProject(t, handler, ruleUnlistedProject)
	return ruleRig{handler: handler, database: database, deps: deps}
}

// fileIn files an issue of project titled title under parent, or as a root when parent is empty,
// and moves it to status.
func (rig ruleRig) fileIn(t *testing.T, project, title, status, parent string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	created := rig.send(t, ruleWrite{http.MethodPost, "/api/v1/issues", body})
	if created.Code != http.StatusCreated {
		t.Fatalf("file %q in %s: status=%d body=%s", title, project, created.Code, created.Body.String())
	}
	key := decodeBody[model.Issue](t, created).Key
	if status != model.IssueStatusTriage {
		setIssueStatus(t, rig.handler, key, status)
	}
	return key
}

// requireRefusedByTheRule fails t unless response is 409 PARENT_STATUS_CONFLICT.
func requireRefusedByTheRule(t *testing.T, write ruleWrite, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"PARENT_STATUS_CONFLICT"`) {
		t.Errorf("%s %v: status=%d body=%.400s, want 409 PARENT_STATUS_CONFLICT", write, write.body, response.Code, response.Body.String())
	}
}

// requireTakenByTheRule fails t unless response is the write's success: 201 for a create, 200 for
// every other write.
func requireTakenByTheRule(t *testing.T, write ruleWrite, response *httptest.ResponseRecorder) {
	t.Helper()
	want := http.StatusOK
	if write.method == http.MethodPost && write.path == "/api/v1/issues" {
		want = http.StatusCreated
	}
	if response.Code != want {
		t.Errorf("%s %v: status=%d body=%.400s, want %d", write, write.body, response.Code, response.Body.String(), want)
	}
}

// TestTheRuleHoldsOnlyInTheProjectsItLists: DISPATCH_PARENT_STATUS_RULE_PROJECTS lists the
// projects the rule holds in. A close over an open child is refused in a listed project and taken
// in a project the setting does not list, through each writer of a status alone.
func TestTheRuleHoldsOnlyInTheProjectsItLists(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	for _, writer := range ruleStatusWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			listedParent := rig.fileIn(t, ruleProject, writer.name+": a listed project's parent", "in_progress", "")
			listedChild := rig.fileIn(t, ruleProject, writer.name+": its open child", "todo", listedParent)
			closing := writer.write(listedParent, "done")
			requireRefusedByTheRule(t, closing, rig.send(t, closing))
			rig.requireIssue(t, listedParent, "in_progress", "")
			rig.requireIssue(t, listedChild, "todo", listedParent)

			unlistedParent := rig.fileIn(t, ruleUnlistedProject, writer.name+": an unlisted project's parent", "in_progress", "")
			unlistedChild := rig.fileIn(t, ruleUnlistedProject, writer.name+": its open child", "todo", unlistedParent)
			closing = writer.write(unlistedParent, "done")
			requireTakenByTheRule(t, closing, rig.send(t, closing))
			rig.requireIssue(t, unlistedParent, "done", "")
			rig.requireIssue(t, unlistedChild, "todo", unlistedParent)
		})
	}
}

// TestARelationshipWhoseParentIsListedHoldsTheRuleOverAChildOfAnUnlistedProject: a tree can cross
// projects, and the rule judges a parent and its child by the parent's project. Under a parent of
// a listed project, a child of an unlisted project holds the rule: the parent's close over that
// open child is refused, the child's reopen under the closed parent moves the parent to
// in_progress, and a create or a move of an open issue of the unlisted project under the closed
// parent is refused.
func TestARelationshipWhoseParentIsListedHoldsTheRuleOverAChildOfAnUnlistedProject(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)

	t.Run("the parent's close over the open child is refused", func(t *testing.T) {
		t.Parallel()
		parent := rig.fileIn(t, ruleProject, "Listed parent over an unlisted open child", "in_progress", "")
		child := rig.fileIn(t, ruleUnlistedProject, "Unlisted open child", "todo", parent)
		closing := patchOf(parent, map[string]any{"status": "done"})
		requireRefusedByTheRule(t, closing, rig.send(t, closing))
		rig.requireIssue(t, parent, "in_progress", "")
		rig.requireIssue(t, child, "todo", parent)
	})

	t.Run("the child's reopen moves the closed parent to in_progress", func(t *testing.T) {
		t.Parallel()
		parent := rig.fileIn(t, ruleProject, "Closed listed parent", "in_progress", "")
		child := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted child", "done", parent)
		setIssueStatus(t, rig.handler, parent, "done")
		reopen := patchOf(child, map[string]any{"status": "todo"})
		requireTakenByTheRule(t, reopen, rig.send(t, reopen))
		rig.requireIssue(t, child, "todo", parent)
		rig.requireIssue(t, parent, "in_progress", "")
	})

	t.Run("a create or a move of an open issue under the closed parent is refused", func(t *testing.T) {
		t.Parallel()
		parent := rig.fileIn(t, ruleProject, "Closed listed parent of no new child", "done", "")
		moved := rig.fileIn(t, ruleUnlistedProject, "Unlisted open issue kept off it", "todo", "")
		for _, write := range []ruleWrite{
			{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleUnlistedProject, "title": "Unlisted child filed under it", "parent": parent, "force": true}},
			patchOf(moved, map[string]any{"parent": parent}),
		} {
			requireRefusedByTheRule(t, write, rig.send(t, write))
		}
		rig.requireIssue(t, moved, "todo", "")
		rig.requireIssue(t, parent, "done", "")
	})
}

// TestARelationshipWhoseParentIsUnlistedIsOutsideTheRule: under a root of a project the setting
// does not list, a child of a listed project is outside the rule until the parent's project is
// listed: the parent's close over that open child is taken, the child's reopen under the closed
// parent is taken and leaves the parent closed, since no issue of an unlisted project is
// reopened, and a create or a move of an open issue of the listed project under the closed parent
// is taken, since no closed issue of a listed project stands above it.
func TestARelationshipWhoseParentIsUnlistedIsOutsideTheRule(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)

	t.Run("the parent's close over the open child is taken", func(t *testing.T) {
		t.Parallel()
		parent := rig.fileIn(t, ruleUnlistedProject, "Unlisted parent over a listed open child", "in_progress", "")
		child := rig.fileIn(t, ruleProject, "Listed open child", "todo", parent)
		closing := patchOf(parent, map[string]any{"status": "done"})
		requireTakenByTheRule(t, closing, rig.send(t, closing))
		rig.requireIssue(t, parent, "done", "")
		rig.requireIssue(t, child, "todo", parent)
	})

	t.Run("the child's reopen leaves the closed parent closed", func(t *testing.T) {
		t.Parallel()
		parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent", "in_progress", "")
		child := rig.fileIn(t, ruleProject, "Closed listed child", "done", parent)
		setIssueStatus(t, rig.handler, parent, "done")
		reopen := patchOf(child, map[string]any{"status": "todo"})
		requireTakenByTheRule(t, reopen, rig.send(t, reopen))
		rig.requireIssue(t, child, "todo", parent)
		rig.requireIssue(t, parent, "done", "")
	})

	t.Run("a create or a move of an open issue under the closed parent is taken", func(t *testing.T) {
		t.Parallel()
		parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent of new children", "done", "")
		moved := rig.fileIn(t, ruleProject, "Listed open issue moved under it", "todo", "")
		for _, write := range []ruleWrite{
			{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleProject, "title": "Listed child filed under it", "parent": parent, "force": true}},
			patchOf(moved, map[string]any{"parent": parent}),
		} {
			requireTakenByTheRule(t, write, rig.send(t, write))
		}
		rig.requireIssue(t, moved, "todo", parent)
		rig.requireIssue(t, parent, "done", "")
	})
}

// TestACreateOrMoveUnderAClosedParentIsRefusedWhileAListedClosedIssueAboveWouldGainAnOpenOne: rule
// 1 holds for each closed issue of a listed project over every issue below it, not only over its
// children. Under a closed parent of an unlisted project that stands under a closed issue of a
// listed project, a create of an issue of either project, and a move of an open issue under that
// parent, are refused 409 PARENT_STATUS_CONFLICT, since the listed grandparent would gain an open
// issue below it. A create reopens nothing: the parent and the grandparent stay closed, and the
// moved issue keeps no new parent.
func TestACreateOrMoveUnderAClosedParentIsRefusedWhileAListedClosedIssueAboveWouldGainAnOpenOne(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	grandparent := rig.fileIn(t, ruleProject, "Listed grandparent closed over a closed unlisted parent", "in_progress", "")
	parent := rig.fileIn(t, ruleUnlistedProject, "Unlisted parent closed under it", "done", grandparent)
	setIssueStatus(t, rig.handler, grandparent, "done")
	moved := rig.fileIn(t, ruleProject, "Listed open issue kept off the closed parent", "todo", "")
	for _, write := range []ruleWrite{
		{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleProject, "title": "Listed child filed under the closed parent", "parent": parent, "force": true}},
		{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleUnlistedProject, "title": "Unlisted child filed under the closed parent", "parent": parent, "force": true}},
		patchOf(moved, map[string]any{"parent": parent}),
	} {
		requireRefusedByTheRule(t, write, rig.send(t, write))
	}
	rig.requireIssue(t, grandparent, "done", "")
	rig.requireIssue(t, parent, "done", grandparent)
	rig.requireIssue(t, moved, "todo", "")
	var children int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from issues where parent_key = $1`, parent).Scan(&children); err != nil || children != 0 {
		t.Errorf("the refused writes left %d issues under %s (%v), want none", children, parent, err)
	}
}

// TestAStatusChangeThatReopensNamesTheClosedIssuesItMoves: a status change that reopens an issue
// under closed issues of a listed project answers each issue it changed, the closed ones its
// reopen moved to in_progress among them, nearest first after the named issue's own entry: a
// person, whose credential names no project, is told of every one. Its dry run lists the same
// keys and statuses before anything is written, and a repeat under the same request key answers
// the same entries as the first answer, read back from the call's recovery point.
func TestAStatusChangeThatReopensNamesTheClosedIssuesItMoves(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	top := rig.file(t, "Closed top", "in_progress", "")
	upper := rig.file(t, "Closed upper issue", "in_progress", top)
	leaf := rig.file(t, "Closed leaf", "done", upper)
	setIssueStatus(t, rig.handler, upper, "done")
	setIssueStatus(t, rig.handler, top, "done")
	want := []string{leaf + " todo", upper + " in_progress", top + " in_progress"}
	changed := func(t *testing.T, label string, response *httptest.ResponseRecorder) []string {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%.400s, want 200", label, response.Code, response.Body.String())
		}
		var answer struct {
			Changed []struct{ Key, Status string } `json:"changed"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: decode %s: %v", label, response.Body.String(), err)
		}
		got := make([]string, 0, len(answer.Changed))
		for _, entry := range answer.Changed {
			got = append(got, entry.Key+" "+entry.Status)
		}
		return got
	}
	path := "/api/v1/issues/" + leaf + "/status-change"
	if got := changed(t, "the dry run", dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo", "dry_run": true}, "alice")); !slices.Equal(got, want) {
		t.Errorf("the dry run lists %q, want %q", got, want)
	}
	rig.requireIssue(t, top, "done", "")
	const key = "reopen-under-closed-issues"
	first := changed(t, "the call", keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key))
	if !slices.Equal(first, want) {
		t.Errorf("the call's answer lists %q, want %q", first, want)
	}
	rig.requireIssue(t, upper, "in_progress", top)
	rig.requireIssue(t, top, "in_progress", "")
	if again := changed(t, "the repeat", keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key)); !slices.Equal(again, first) {
		t.Errorf("the repeat under the same key lists %q, want the first answer's %q", again, first)
	}
}
