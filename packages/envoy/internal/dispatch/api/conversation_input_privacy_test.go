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
