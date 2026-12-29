//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func IssueWithADeclinedAsk(t *testing.T, handler http.Handler, project, session string) (issueKey string, declined displaymodel.AdviceDeclinedAsk, open string) {
	t.Helper()
	apitest.CreateAdviceProject(t, handler, project)
	spec := "# A declined ask\n"
	issueKey = apitest.CreateAdviceIssue(t, handler, project, "An issue with a declined ask", &spec).Key
	declined = displaymodel.AdviceDeclinedAsk{Question: "Which queue should the importer read from?", Note: "Not mine to say."}
	declined.ID = OpenAskAs(t, handler, issueKey, session, declined.Question)
	apitest.DeclineTheAsk(t, handler, declined.ID, declined.Note)
	open = OpenAskAs(t, handler, issueKey, session, "Which region holds the replica?")
	return issueKey, declined, open
}
