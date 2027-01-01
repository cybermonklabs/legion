package judge_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/brokercontract"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread/dispatchreadtest"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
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

// recordedCaller presents its name as the credential of each request, by which the sample tells the
// judge from the broker's account.
type recordedCaller string

func (c recordedCaller) RoundTrip(r *http.Request) (*http.Response, error) {
	named := r.Clone(r.Context())
	named.Header.Set("Authorization", "DPoP "+string(c))
	return http.DefaultTransport.RoundTrip(named)
}

func TestTheJudgeReadsPublicDispatchWithAccessAccountsListed(t *testing.T) {
	t.Parallel()
	url := dispatchreadtest.Recorded(t, "dispatch-answers.json")
	dispatch := judge.Dispatch{BaseURL: url, HTTP: &http.Client{Transport: recordedCaller("judge")}}

	issue, err := dispatch.Issue(t.Context(), recordedPublic)
	if err != nil || issue.Key != recordedPublic || issue.Title != "Public judge fixture" || !issue.HasSpec ||
		strings.TrimSpace(issue.Spec) != "# Public fixture\n\nThe model may read this." {
		t.Fatalf("public issue = %+v, %v; want its key, title and spec", issue, err)
	}
	ask, err := dispatch.Ask(t.Context(), recordedPublicAsk)
	if err != nil || ask.ID != recordedPublicAsk || ask.IssueKey != recordedPublic || ask.State != "answered" || ask.Question != "Public question?" {
		t.Fatalf("public ask = %+v, %v; want the issue's answered question", ask, err)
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
	project, _, _ := strings.Cut(issue, "-")
	enrollment, key := broker.NewPodEnrollment(t, "legion-"+strings.ToLower(project+"-"+issue)+"-planner")
	recordID := requestSharedKey(t, broker, enrollment, key)
	approver := ciphercontrol.NewApprover(broker.URL, func() (string, error) { return broker.DispatchToken, nil }, http.DefaultClient)
	for _, reader := range []string{recordedApprover, recordedOther} {
		answer, err := approver.Pending(t.Context(), reader, ciphercontrol.Page{})
		if err != nil {
			t.Fatal(err)
		}
		list, err := answer.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Pending) != 1 || list.Pending[0].RecordID != recordID {
			t.Errorf("the shared request is not listed for %s after an unreadable assignee", reader)
		}
	}
	if log := logged(); strings.Count(log, requests.AssigneeUnreadMessage) != 1 || !strings.Contains(log, "issue="+issue) {
		t.Errorf("routing logged %d assignee failures; want one naming the missing issue %s", strings.Count(log, requests.AssigneeUnreadMessage), issue)
	}
}

// requestSharedKey asks the broker for SHARED_KEY as enrollment, and requires it to wait on a person.
func requestSharedKey(t *testing.T, broker *brokercontract.Broker, enrollment string, key *ecdsa.PrivateKey) (recordID string) {
	t.Helper()
	target := broker.URL + "/v1/requests"
	signed, err := record.Sign(key, broker.URL,
		[]record.AuthorizationDetail{{Type: "agent_secret", Identifier: "SHARED_KEY", Actions: []string{"inject"}}},
		"Check this shared credential", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	signature, err := proof.Sign(key, enrollment, http.MethodPost, target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body := strings.NewReader(asJSON(t, map[string]any{"request": signed, "session_id": nil}))
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Proof", signature)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/requests = %d: %s (%v)", response.StatusCode, answer, err)
	}
	var created struct {
		State    string  `json:"state"`
		RecordID *string `json:"record_id"`
	}
	if err := json.Unmarshal(answer, &created); err != nil {
		t.Fatalf("decode create-request response: %v (body: %s)", err, answer)
	}
	if created.State != "pending" || created.RecordID == nil {
		t.Fatalf("request state = %q, record = %v; want a pending human decision", created.State, created.RecordID)
	}
	return *created.RecordID
}

func assertJudgeUsesPublicContentOnly(t *testing.T, broker *brokercontract.Broker, dispatch judge.Dispatch, public, private, privateAsk string) {
	t.Helper()
	broker.ReadProjectsFrom(dispatch.BaseURL, projectaccesstest.StaticAccount("project-access"))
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
	if row["asked"] != false || !strings.Contains(asJSON(t, row), "belongs to a private project") || len(runner.Reads) != 0 || len(modelCalls) != 0 {
		t.Fatalf("private request: row=%v, content reads=%d, model calls=%d; want project handoff before any content read", row, len(runner.Reads), len(modelCalls))
	}

	runner.Consider("Read dispatch://" + public + "/ask/" + privateAsk)
	row = testwait.Receive(t, "public request completed after the model call", runner.Handoffs)
	if row["asked"] != true || len(runner.Reads) != 3 || len(modelCalls) == 0 {
		t.Fatalf("public reason: row=%v, content reads=%d, model calls=%d; want model input after exactly three content reads", row, len(runner.Reads), len(modelCalls))
	}
	body := <-modelCalls
	var last brokercontract.JudgeRead
	for range 3 {
		last = <-runner.Reads
	}
	if last.Path != "/api/v1/asks/"+privateAsk || last.Status != http.StatusNotFound {
		t.Fatalf("cited private ask read = %+v; want the actual private UUID and 404", last)
	}
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &call); err != nil {
		t.Fatal(err)
	}
	for _, message := range call.Messages {
		if message.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) != nil {
			var parts []struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(message.Content, &parts); err != nil || len(parts) != 1 {
				t.Fatalf("cannot read the model's user message: %v", err)
			}
			text = parts[0].Text
		}
		var data judge.Data
		if err := json.Unmarshal([]byte(text), &data); err != nil {
			t.Fatal(err)
		}
		if data.Issue == nil || data.Issue.Key != public || !data.Issue.Found ||
			data.Ask == nil || data.Ask.ID != privateAsk || data.Ask.State != "not found" ||
			data.Ask.Question != "" || data.Ask.Text != "" || data.Ask.AnsweredBy != "" ||
			data.Ask.IssueKey != "" || len(data.Ask.Options) != 0 || len(data.Ask.Selected) != 0 {
			t.Fatalf("the model did not receive the public issue and only the private ask's ID and missing state: %s", text)
		}
		return
	}
	t.Fatal("the model received no user message")
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(data)
}
