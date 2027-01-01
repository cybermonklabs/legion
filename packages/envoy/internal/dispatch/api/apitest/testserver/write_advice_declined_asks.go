//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func IssueWithADeclinedAsk(t *testing.T, handler http.Handler, project, session string) (issueKey string, declined displaymodel.AdviceDeclinedAsk, open string) {
	t.Helper()
	apitest.CreateAdviceProject(t, handler, project)
	spec := "# A declined ask\n"
	issueKey = CreateAdviceIssue(t, handler, project, "An issue with a declined ask", &spec).Key
	declined = displaymodel.AdviceDeclinedAsk{Question: "Which queue should the importer read from?", Note: "Not mine to say."}
	declined.ID = OpenAskAs(t, handler, issueKey, session, declined.Question)
	apitest.DeclineTheAsk(t, handler, declined.ID, declined.Note)
	open = OpenAskAs(t, handler, issueKey, session, "Which region holds the replica?")
	return issueKey, declined, open
}

func DeclinedAsksOf(t *testing.T, what, responseBody string) ([]displaymodel.AdviceDeclinedAsk, bool) {
	t.Helper()
	raw, carried := apitest.RawAdviceFields(t, what, responseBody)["declined_asks"]
	if !carried {
		return nil, false
	}
	var items []displaymodel.AdviceDeclinedAsk
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode %s declined_asks: %v body=%s", what, err, responseBody)
	}
	return items, true
}

func RequireNamesTheDeclinedAsk(t *testing.T, what, responseBody string, want displaymodel.AdviceDeclinedAsk) {
	t.Helper()
	items, carried := DeclinedAsksOf(t, what, responseBody)
	if !carried {
		t.Fatalf("%s carried no declined_asks: %s", what, responseBody)
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("%s declined_asks = %#v, want the one declined ask %#v", what, items, want)
	}
}
