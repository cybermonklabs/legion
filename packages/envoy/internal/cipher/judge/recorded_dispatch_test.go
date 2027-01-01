package judge_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/brokercontract"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/dispatchread/dispatchreadtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/judge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	recordedApprover = "sami@example.com"
	recordedOther    = "mallory@example.com"
	recordedPerson   = "alice"

	recordedPublic     = "BRK-1"
	recordedPublicAsk  = "00000000-0000-4000-8000-000000000001"
	recordedPrivate    = "PRIV-1"
	recordedPrivateAsk = "00000000-0000-4000-8000-000000000002"
)

func TestTheJudgeReadsPublicDispatchWithAccessAccountsListed(t *testing.T) {
	t.Parallel()
	dispatch := judge.Dispatch{BaseURL: dispatchreadtest.Recorded(t, "dispatch-answers.json"), HTTP: judge.FixtureDispatchHTTP("projected-token")}

	issue, err := dispatch.Issue(t.Context(), recordedPublic)
	if want := (judge.Issue{Key: recordedPublic, Title: "Public judge fixture", Status: "triage",
		Spec: "# Public fixture\n\nThe model may read this.\n", HasSpec: true}); err != nil || issue != want {
		t.Fatalf("public issue = %+v, %v; want %+v", issue, err, want)
	}
	ask, err := dispatch.Ask(t.Context(), recordedPublicAsk)
	if want := (judge.Ask{ID: recordedPublicAsk, IssueKey: recordedPublic, State: "answered", Question: "Public question?",
		Options: []string{"Yes", "No"}, AnsweredBy: recordedPerson, Selected: []string{"Yes"}}); err != nil || !reflect.DeepEqual(ask, want) {
		t.Fatalf("public ask = %+v, %v; want %+v", ask, err, want)
	}
	if assignee, err := dispatch.Assignee(t.Context(), recordedPublic); assignee != recordedPerson || err != nil {
		t.Fatalf("public assignee = %q, %v; want %q", assignee, err, recordedPerson)
	}
	if assignee, err := dispatch.Assignee(t.Context(), recordedPrivate); assignee != "" || !errors.Is(err, judge.ErrNoIssue) {
		t.Fatalf("private assignee = %q, %v; want no issue", assignee, err)
	}
	if ask, err := dispatch.Ask(t.Context(), recordedPrivateAsk); ask.ID != "" || !errors.Is(err, judge.ErrNoAsk) {
		t.Fatalf("private ask = %+v, %v; want no ask", ask, err)
	}
	broker := brokercontract.New(t, brokercontract.Config{
		Approver: recordedApprover, DispatchAccount: "system:serviceaccount:example-ns:example-dispatch",
		DaemonAccount: "system:serviceaccount:example-ns:example-daemon", TokenAudience: "agent-secrets", Lease: 24 * time.Hour,
	})
	assertPrivateAssigneeFallsBack(t, broker, &dispatch, recordedPrivate)
	assertJudgeUsesPublicContentOnly(t, broker, dispatch, recordedPublic, recordedPrivate, recordedPrivateAsk)
}

func assertPrivateAssigneeFallsBack(t *testing.T, broker *brokercontract.Broker, dispatch *judge.Dispatch, issue string) {
	t.Helper()
	logged := broker.ReadAssigneesFrom(dispatch)
	client := ciphertest.NewClient(t, broker.URL, strings.TrimPrefix(broker.URL, "http://"))
	client.UIToken = broker.DispatchToken
	project, _, _ := strings.Cut(issue, "-")
	enrollment, key := broker.NewPodEnrollment(t, "legion-"+strings.ToLower(project+"-"+issue)+"-planner")
	answer := client.AskForAgentSecret(t, key, enrollment, "Check this shared credential", "SHARED_KEY")
	type row struct {
		RecordID string `json:"record_id"`
	}
	var created row
	if err := json.Unmarshal([]byte(answer.Body), &created); err != nil || answer.State != "pending" || created.RecordID == "" {
		t.Fatalf("the request answered %d %s (%v); want a pending human decision", answer.Status, answer.Body, err)
	}
	for _, reader := range []string{recordedApprover, recordedOther} {
		status, body := client.UI(t, http.MethodGet, "/v1/pending?approver="+url.QueryEscape(reader), nil)
		var list struct {
			Pending []row `json:"pending"`
		}
		if err := json.Unmarshal(body, &list); err != nil || status != http.StatusOK {
			t.Fatalf("list what waits for %s = %d %s (%v)", reader, status, body, err)
		}
		if len(list.Pending) != 1 || list.Pending[0] != created {
			t.Errorf("the shared request is not listed for %s after an unreadable assignee: %s", reader, body)
		}
	}
	if log := logged(); strings.Count(log, requests.AssigneeUnreadMessage) != 1 || !strings.Contains(log, "issue="+issue) {
		t.Errorf("routing logged %d assignee failures; want one naming the missing issue %s", strings.Count(log, requests.AssigneeUnreadMessage), issue)
	}
}

func assertJudgeUsesPublicContentOnly(t *testing.T, broker *brokercontract.Broker, dispatch judge.Dispatch, public, private, privateAsk string) {
	t.Helper()
	broker.ReadProjectsFrom(dispatch.BaseURL, projectaccesstest.StaticAccount("fixture-access-token"))
	enrollment, _ := broker.NewSessionEnrollment(t, recordedPerson)
	modelCalls := make(chan []byte, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		modelCalls <- body
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer model.Close()
	runner := broker.NewJudgeRunner(t, brokercontract.JudgeRun{
		Dispatch: dispatch, ModelURL: model.URL, EnrollmentID: enrollment, Secret: "SHARED_KEY", Approver: recordedApprover,
	})
	runner.Consider("Read the decision on " + private)
	row := testwait.Receive(t, "private request handed to a person", runner.Handoffs)
	if row["asked"] != false || !strings.Contains(fmt.Sprint(row), "belongs to a private project") || len(runner.Reads) != 0 || len(modelCalls) != 0 {
		t.Fatalf("private request: row=%v, content reads=%d, model calls=%d; want project handoff before any content read", row, len(runner.Reads), len(modelCalls))
	}

	runner.Consider("Read dispatch://" + public + "/ask/" + privateAsk)
	row = testwait.Receive(t, "public request completed after the model call", runner.Handoffs)
	if row["asked"] != true || len(runner.Reads) != 3 || len(modelCalls) == 0 {
		t.Fatalf("public reason: row=%v, content reads=%d, model calls=%d; want model input after exactly three content reads", row, len(runner.Reads), len(modelCalls))
	}
	var last brokercontract.JudgeRead
	for range 3 {
		last = <-runner.Reads
	}
	if want := (brokercontract.JudgeRead{Path: judge.AskPath(privateAsk), Status: http.StatusNotFound}); last != want {
		t.Fatalf("cited private ask read = %+v; want %+v", last, want)
	}
	data, err := judge.CallData(<-modelCalls)
	if err != nil {
		t.Fatal(err)
	}
	if want := (&judge.AskData{ID: privateAsk, State: "not found"}); data.Issue == nil || data.Issue.Key != public || !data.Issue.Found || !reflect.DeepEqual(data.Ask, want) {
		t.Fatalf("the model was shown the issue %+v and the ask %+v; want the public issue and only the private ask's ID and missing state", data.Issue, data.Ask)
	}
}
