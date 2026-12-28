package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	judgeFixtureService   = "dispatch-judge"
	judgeFixtureAccount   = serviceTokenSubject
	readerFixtureAccount  = "system:serviceaccount:example:reader"
	judgeExchangeAudience = "example-broker-exchange"
)

type judgeDispatchFixture struct {
	rig          *privateProjectRig
	judge, other *http.Client
	dispatch     ciphertest.JudgeDispatch
	issuer       *serviceTokenIssuer
}

func newJudgeDispatchFixture(t *testing.T) judgeDispatchFixture {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	brokerURL := ciphertest.NewExchangeBroker(t, ciphertest.ExchangeConfig{
		IssuerURL: issuer.URL(), Audience: judgeExchangeAudience,
		Reads: []ciphertest.ExchangeRead{
			{Account: judgeFixtureAccount, Service: judgeFixtureService, Session: judgeFixtureService},
			{Account: readerFixtureAccount, Service: "example-reader", Session: "example-reader"},
		},
		IntrospectAs: serviceTokenSubject,
	})

	dispatchServer := httptest.NewUnstartedServer(nil)
	testcleanup.Add(t, dispatchServer.Close)
	origin := "http://" + dispatchServer.Listener.Addr().String()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}},
		brokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: brokerURL, Origins: []string{origin},
				Account: ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, "fixture-introspection-caller")),
				Replay:  dpopreplay.NewDPoPProofs(database.Pool), ServesReadOnly: true,
				Address: auth.ForwardedAddress,
			})
			if err != nil {
				t.Fatal(err)
			}
			return verifier
		},
	})
	dispatchServer.Config.Handler = handler
	dispatchServer.Start()
	rig := &privateProjectRig{brokerTokenRig: &brokerTokenRig{handler: handler, database: database, deps: deps, served: served}}
	for _, project := range []string{brokerTestProject, privateTestProject} {
		requireTaken(t, "create project "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}), http.StatusCreated)
	}
	client := func(account string) *http.Client {
		claims := issuer.Claims(account, judgeExchangeAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "judge-fixture-pod"}}
		projected := accountTokenFile(t, issuer.Mint(t, issuer.signing, claims))
		key, err := ciphertest.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		trade, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(brokerURL), Key: key, Subject: cipherclient.NewProjectedToken(projected), NoLauncherCredential: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Client{Transport: cipherclient.NewTokenTransport(trade, nil), Timeout: 10 * time.Second}
	}
	judgeHTTP := client(judgeFixtureAccount)
	return judgeDispatchFixture{rig: rig, judge: judgeHTTP, other: client(readerFixtureAccount), issuer: issuer,
		dispatch: ciphertest.JudgeDispatch{BaseURL: dispatchServer.URL, HTTP: judgeHTTP},
	}
}

func (f judgeDispatchFixture) answeredAsk(t *testing.T, issue, question string) string {
	t.Helper()
	ask := createReferenceAPIAsk(t, f.rig.handler, issue, question)
	answerAskForChange(t, f.rig.handler, ask.ID, brokerTestPerson, "Yes", nil)
	return ask.ID
}

func judgeFixturePaths(issue, ask string) []string {
	base := "/api/v1/issues/" + issue
	return []string{base, base + "/artifacts/spec/text", "/api/v1/asks/" + ask}
}

func TestTheJudgeReadsPublicDispatchWithAccessAccountsListed(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const publicTitle, publicSpec = "Public judge fixture", "# Public fixture\n\nThe model may read this."
	public := f.rig.issue(t, brokerTestProject, publicTitle, map[string]any{"spec": publicSpec, "assignee": brokerTestPerson})
	private := f.rig.issue(t, privateTestProject, "Private judge fixture", map[string]any{"spec": "# Hidden fixture\n\nThe model must never see this.", "assignee": brokerTestPerson})
	publicAsk := f.answeredAsk(t, public, "Public question?")
	privateAsk := f.answeredAsk(t, private, "Private question?")
	f.rig.makePrivate(t)

	for _, path := range judgeFixturePaths(private, privateAsk) {
		requireTaken(t, "owner reads "+path, f.rig.asPerson(t, http.MethodGet, path, nil), http.StatusOK)
	}
	issue, err := f.dispatch.Issue(t.Context(), public)
	if err != nil || issue.Key != public || issue.Title != publicTitle || !issue.HasSpec || strings.TrimSpace(issue.Spec) != publicSpec {
		t.Fatalf("public issue = %+v, %v; want its key, title and spec", issue, err)
	}
	ask, err := f.dispatch.Ask(t.Context(), publicAsk)
	if err != nil || ask.ID != publicAsk || ask.IssueKey != public || ask.State != "answered" || ask.Question != "Public question?" {
		t.Fatalf("public ask = %+v, %v; want the issue's answered question", ask, err)
	}
	if assignee, err := f.dispatch.Assignee(t.Context(), public); assignee != brokerTestPerson || err != nil {
		t.Fatalf("public assignee = %q, %v; want %q", assignee, err, brokerTestPerson)
	}
	for _, path := range judgeFixturePaths(private, privateAsk) {
		f.expectStatus(t, f.judge, http.MethodGet, path, http.StatusNotFound)
	}
	if assignee, err := f.dispatch.Assignee(t.Context(), private); assignee != "" || !errors.Is(err, ciphertest.ErrJudgeNoIssue) {
		t.Fatalf("private assignee = %q, %v; want no issue", assignee, err)
	}
	if ask, err := f.dispatch.Ask(t.Context(), privateAsk); ask.ID != "" || !errors.Is(err, ciphertest.ErrJudgeNoAsk) {
		t.Fatalf("private ask = %+v, %v; want no ask", ask, err)
	}
	broker := newContractRig(t)
	assertPrivateAssigneeFallsBack(t, broker, &f.dispatch, private)
	assertJudgeUsesPublicContentOnly(t, broker, f, public, private, privateAsk)
}

func assertPrivateAssigneeFallsBack(t *testing.T, broker *contractRig, dispatch *ciphertest.JudgeDispatch, issue string) {
	t.Helper()
	logged := broker.broker.ReadAssigneesFrom(dispatch)

	project, _, _ := strings.Cut(issue, "-")
	claim := "legion-" + strings.ToLower(project+"-"+issue) + "-planner"
	enrollment, key := broker.broker.NewPodEnrollment(t, claim)
	req := broker.request(t, contractSession{EnrollmentID: enrollment, Key: key}, "Check this shared credential", "SHARED_KEY")
	if req.State != "pending" || req.RecordID == nil {
		t.Fatalf("request state = %q, record = %v; want a pending human decision", req.State, req.RecordID)
	}
	for _, reader := range []string{contractApprover, contractOther} {
		items := broker.pendingFor(t, reader)
		if len(items) != 1 || items[0].RecordID != *req.RecordID {
			t.Errorf("the shared request is not listed for %s after an unreadable assignee", reader)
		}
	}
	if count := strings.Count(logged(), ciphertest.AssigneeUnreadMessage); count != 1 || !strings.Contains(logged(), "issue="+issue) {
		t.Errorf("routing logged %d assignee failures; want one naming the missing issue %s", count, issue)
	}
}

func assertJudgeUsesPublicContentOnly(t *testing.T, broker *contractRig, f judgeDispatchFixture, public, private, privateAsk string) {
	t.Helper()
	account := ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE",
		accountTokenFile(t, f.issuer.mint(t, serviceTokenAudience)))
	broker.broker.ReadProjectsFrom(f.dispatch.BaseURL, account)
	enrollment := broker.newSession(t, brokerTestPerson)
	const key = "SHARED_KEY"
	modelCalls := make(chan []byte, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		modelCalls <- body
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer model.Close()
	runner := broker.broker.NewJudgeRunner(t, ciphertest.JudgeRun{
		Dispatch: f.dispatch, ModelURL: model.URL, EnrollmentID: enrollment.EnrollmentID, Secret: key, Approver: contractApprover,
	})
	reads := runner.Reads
	runner.Consider("Read the decision on " + private)
	row := testwait.Receive(t, "private request handed to a person", runner.Handoffs)
	if row["asked"] != false || !strings.Contains(asJSON(t, row), "belongs to a private project") || len(reads) != 0 || len(modelCalls) != 0 {
		t.Fatalf("private request: row=%v, content reads=%d, model calls=%d; want project handoff before any content read", row, len(reads), len(modelCalls))
	}

	runner.Consider("Read dispatch://" + public + "/ask/" + privateAsk)
	row = testwait.Receive(t, "public request completed after the model call", runner.Handoffs)
	if row["asked"] != true || len(reads) != 3 || len(modelCalls) == 0 {
		t.Fatalf("public reason: row=%v, content reads=%d, model calls=%d; want model input after exactly three content reads", row, len(reads), len(modelCalls))
	}
	body := <-modelCalls
	var last ciphertest.JudgeRead
	for range 3 {
		last = <-reads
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
		var data ciphertest.JudgeData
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

func TestTheJudgeCredentialServesOnlyJudgeReads(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.issue(t, brokerTestProject, "Judge route scope", map[string]any{"spec": "# Scope"})
	ask := f.answeredAsk(t, issue, "Does this route require a separate credential?")
	account := f.issuer.mint(t, serviceTokenAudience)
	membership := "/api/v1/projects/" + brokerTestProject + "/membership"
	requireTaken(t, "the access credential works on membership", agentRequest(t, f.rig.handler, http.MethodGet, membership, nil, account), http.StatusOK)
	for _, path := range judgeFixturePaths(issue, ask) {
		response := agentRequest(t, f.rig.handler, http.MethodGet, path, nil, account)
		if code, _ := refusalOf(t, response); response.Code != http.StatusUnauthorized || code != "UNAUTHORIZED" {
			t.Errorf("access credential on %s answered %d %s; want 401 UNAUTHORIZED", path, response.Code, code)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/me"},
		{http.MethodGet, OpenAPIV2Path},
		{http.MethodGet, "/api/v1/issues"},
		{http.MethodGet, "/api/v1/issues/" + issue + "/artifacts/other/text"},
		{http.MethodPatch, "/api/v1/issues/" + issue},
		{http.MethodHead, "/api/v1/issues/" + issue},
		{http.MethodGet, "/ws/live"},
	} {
		f.expectStatus(t, f.judge, tc.method, tc.path, http.StatusUnauthorized)
	}
	f.expectStatus(t, f.other, http.MethodGet, "/api/v2/me", http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v1/issues/"+issue, http.StatusOK)
}

func (f judgeDispatchFixture) expectStatus(t *testing.T, client *http.Client, method, path string, want int) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, f.dispatch.BaseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		t.Errorf("%s %s: got %d, want %d", method, path, response.StatusCode, want)
	}
}
