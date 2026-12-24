package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEveryWriteOfAStatusOrAParentKeepsTheRule(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}, documentClock: clocktest.Held()})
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

	issues := ruleRig{handler: rig.handler}
	seed := func(t *testing.T, title, status, parent string) string {
		t.Helper()
		return issues.fileIn(t, brokerTestProject, title, status, parent)
	}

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
	t.Run("cascade", func(t *testing.T) {
		scoped := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject, privateTestProject}})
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
	t.Run("outage-end of a protected child", func(t *testing.T) {
		rig.broker.Says("outage-daemon", liveDaemonToken(agent.jkt))
		path := "/api/v2/projects/" + brokerTestProject + "/legion-outages"
		opened := rig.serve(agent.presenting(t, http.MethodPost, path, "outage-daemon", outageJoin(3, 1, "dispatch", "start failed")))
		if opened.Code != http.StatusOK {
			t.Fatalf("open outage: %d %s", opened.Code, opened.Body.String())
		}
		outage := decodeBody[legionOutageRecord](t, opened).Issue
		root := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": "A Legion root", "labels": []string{"legion"},
		})
		if root.Code != http.StatusCreated {
			t.Fatalf("create the Legion root: %d %s", root.Code, root.Body.String())
		}
		moved := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+outage, map[string]any{
			"parent": decodeBody[model.Issue](t, root).Key, "status": "triage",
		})
		if moved.Code != http.StatusOK {
			t.Fatalf("move the outage issue under the Legion root, in triage: %d %s", moved.Code, moved.Body.String())
		}
		ended := rig.serve(agent.presenting(t, http.MethodPost, path, "outage-daemon", map[string]any{"action": "end", "item": 3, "effect": 2}))
		if code := responseCode(t, ended); ended.Code != http.StatusForbidden || code != "STATUS_WRITE_NOT_PERMITTED" {
			t.Fatalf("the daemon's end of a triage child: %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", ended.Code, ended.Body.String())
		}
		if _, ended, found, err := readOutageItem(t.Context(), rig.database.Pool, brokerTestProject, 3); err != nil || !found || ended {
			t.Fatalf("read refused outage end: ended=%t found=%t err=%v", ended, found, err)
		}
		if reopened := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+outage, map[string]any{"status": "todo"}); reopened.Code != http.StatusOK {
			t.Fatalf("move the outage issue to todo: %d %s", reopened.Code, reopened.Body.String())
		}
		if ended := rig.serve(agent.presenting(t, http.MethodPost, path, "outage-daemon", map[string]any{"action": "end", "item": 3, "effect": 3})); ended.Code != http.StatusOK {
			t.Fatalf("the daemon's end of a todo child: %d %s, want 200", ended.Code, ended.Body.String())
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

func requireParentStatusConflict(t *testing.T, request string, response *httptest.ResponseRecorder, holds string) {
	t.Helper()
	var refusal struct {
		Code   string `json:"code"`
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
	}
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
