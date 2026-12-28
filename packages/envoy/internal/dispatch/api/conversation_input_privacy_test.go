package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestHiddenConversationInputsMatchMissingInputsBeforeBodyAndKeyHandling(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Private conversation input ordering", nil)
	comment := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Private comment wording."}))
	message := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "Private message wording."}))
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Private ask wording?"}))
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, version := range []string{"v1", "v2"} {
		for _, source := range []struct{ kind, id string }{{"comments", comment}, {"messages", message}, {"asks", ask}} {
			inside := rig.asPerson(t, http.MethodGet, "/api/"+version+"/"+source.kind+"/"+source.id, nil)
			requireTaken(t, "member reads the input-order control", inside, http.StatusOK)
		}
	}
	type route struct {
		method, path, missing, id string
		body                      any
	}
	var routes []route
	for _, version := range []string{"v1", "v2"} {
		prefix := "/api/" + version
		for _, source := range []struct{ kind, id string }{{"comments", comment}, {"messages", message}, {"asks", ask}} {
			body := map[string]any{"body": ""}
			if source.kind == "asks" {
				body = map[string]any{"question": ""}
			}
			routes = append(routes, route{http.MethodPatch, prefix + "/" + source.kind + "/" + source.id, prefix + "/" + source.kind + "/" + missingResult, source.id, body})
		}
		for _, source := range []struct{ kind, id string }{{"comments", comment}, {"messages", message}} {
			routes = append(routes, route{http.MethodPost, prefix + "/" + source.kind + "/" + source.id + "/deliveries", prefix + "/" + source.kind + "/" + missingResult + "/deliveries", source.id, map[string]any{"delivery": "not-a-mode"}})
		}
		routes = append(routes, route{http.MethodPost, prefix + "/issues/" + issue + "/comments", prefix + "/issues/" + missingIssue + "/comments", issue, map[string]any{"body": ""}})
		routes = append(routes, route{http.MethodPost, prefix + "/issues/" + issue + "/messages", prefix + "/issues/" + missingIssue + "/messages", issue, map[string]any{"body": ""}})
		routes = append(routes, route{http.MethodPost, prefix + "/issues/" + issue + "/asks", prefix + "/issues/" + missingIssue + "/asks", issue, map[string]any{"question": ""}})
	}
	routes = append(routes, route{http.MethodPut, "/api/v2/comments/" + comment + "/body", "/api/v2/comments/" + missingResult + "/body", comment, map[string]any{"body": ""}})
	send := func(row route, path, key string) *httptest.ResponseRecorder {
		request := withPerson(brokerRequest(t, row.method, path, row.body, "", ""), "bob")
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		return rig.serve(request)
	}
	for index, row := range routes {
		t.Run(row.method+" "+row.path, func(t *testing.T) {
			for _, keyed := range []bool{false, true} {
				hiddenKey, missingKey := "", ""
				if keyed {
					hiddenKey = "conversation-input-order-hidden-" + strconv.Itoa(index)
					missingKey = "conversation-input-order-missing-" + strconv.Itoa(index)
				}
				for range 2 {
					hidden := send(row, row.path, hiddenKey)
					missing := send(row, row.missing, missingKey)
					missingID := missingResult
					if row.id == issue {
						missingID = missingIssue
					}
					want := strings.ReplaceAll(missing.Body.String(), missingID, row.id)
					if hidden.Code != missing.Code || hidden.Body.String() != want {
						t.Errorf("hidden input = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
					}
					if strings.Contains(hidden.Body.String(), "Private ") {
						t.Errorf("hidden input disclosed the protected row: %s", hidden.Body)
					}
				}
			}
		})
	}
}

func TestACommentOnAnIssueThatItsCallerCannotSeeIsRefusedInTheMissingIssuesWords(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Private comment target", nil)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	comment := func(version, issue, body, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := withPerson(brokerRequest(t, http.MethodPost, "/api/"+version+"/issues/"+issue+"/comments", map[string]any{"body": body}, "", ""), "bob")
		request.Header.Set("Idempotency-Key", key)
		return rig.serve(request)
	}
	for version, want := range map[string]int{"v1": http.StatusBadRequest, "v2": http.StatusNotFound} {
		key := "sees-every-row-" + version
		response := comment(version, missingIssue, "", key)
		if named := response.Header().Get("Idempotency-Key"); response.Code != want || named != key {
			t.Errorf("%s, a caller who sees every row: an empty comment on a missing issue answered %d %s naming the key %q, want the handler's %d naming %q",
				version, response.Code, response.Body, named, want, key)
		}
	}
	rig.makePrivate(t)
	for _, target := range []string{issue, missingIssue} {
		for version, want := range map[string][2]string{"v1": {"NOT_FOUND", "not found"}, "v2": {"ISSUE_NOT_FOUND", "no issue " + target}} {
			for _, body := range []string{"", "A remark."} {
				response := comment(version, target, body, "sees-some-rows-"+version+target+strconv.Itoa(len(body)))
				code, text := refusalOf(t, response)
				if response.Code != http.StatusNotFound || code != want[0] || text != want[1] {
					t.Errorf("%s comment %q on %s answered %d %s, want 404 %s %q", version, body, target, response.Code, response.Body, want[0], want[1])
				}
				if key := response.Header().Get("Idempotency-Key"); key != "" {
					t.Errorf("%s comment %q on %s claimed the key %q", version, body, target, key)
				}
			}
		}
	}
}
