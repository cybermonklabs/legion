package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const historyOutsider = "outsider@example.com"

var hiddenIssueKey = regexp.MustCompile(`\b` + answersHiddenProject + `-\d+\b`)

func historyIssue(t *testing.T, handler http.Handler) func(project, parent string) model.Issue {
	return func(project, parent string) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": project + " work under its parent", "spec": "A spec", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"))
	}
}

func makeHiddenProjectPrivate(t *testing.T, database *store.Store, deps Deps) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make HUSH private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, answersHiddenProject, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, answersHiddenProject, model.ProjectPrivate, by)
		return err
	})
}

func TestTheV2AnswersReadNamesNoHiddenAncestor(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, answersOpenProject, answersHiddenProject)
	issue := historyIssue(t, handler)
	hiddenRoot := issue(answersHiddenProject, "")
	openUnder := issue(answersOpenProject, hiddenRoot.Key)
	openLeaf := issue(answersOpenProject, openUnder.Key)
	openTop := issue(answersOpenProject, "")
	hiddenMiddle := issue(answersHiddenProject, openTop.Key)
	openBelow := issue(answersOpenProject, hiddenMiddle.Key)
	makeHiddenProjectPrivate(t, database, deps)
	seedMember(t, database, deps, historyOutsider, "full", "")
	for _, issueKey := range []string{openLeaf.Key, openBelow.Key} {
		ask := openAskAs(t, handler, issueKey, answersAskingSession, "Which way under "+issueKey+"?")
		browserAnswer(t, handler, ask, historyOutsider, "Yes", nil)
		agreeWith(t, handler, historyOutsider, ask, answerEventIDsOf(t, database, ask)[0], true)
	}
	outsider := answersBrowser(handler, historyOutsider)
	items, total := answersAccessPage(t, outsider, answersAccessPath+"?limit=200")
	joined, _ := json.Marshal(items)
	if keys := hiddenIssueKey.FindAllString(string(joined), -1); len(keys) != 0 || len(items) != 2 || total != 2 {
		t.Errorf("the outsider reads %d items with total %d naming HUSH issues %v, want its 2 and none: %s",
			len(items), total, keys, joined)
	}
}

func TestTheHistoryReadsAreServedToNoRestrictedMember(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, answersOpenProject)
	const restricted = "restricted@example.com"
	seedMember(t, database, deps, restricted, "restricted", answersOpenProject)
	response := dispatchRequest(t, handler, http.MethodGet, answersAccessPath, nil, restricted)
	if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "RESTRICTED_MEMBER" {
		t.Errorf("GET %s as a restricted member answered %d %s, want 403 RESTRICTED_MEMBER",
			answersAccessPath, response.Code, response.Body.String())
	}
}
