package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	judgeFixtureService     = "dispatch-judge"
	judgeFixtureAccount     = serviceTokenSubject
	publisherFixtureService = "legion-full-suite-publisher"
	publisherFixtureAccount = "system:serviceaccount:example:publisher"
	readerFixtureAccount    = "system:serviceaccount:example:reader"
	judgeExchangeAudience   = "example-broker-exchange"
)

type judgeDispatchFixture struct {
	rig          *privateProjectRig
	judge, other *http.Client
	services     map[string]*cipherclient.Client
	dispatch     judge.Dispatch
	issuer       *serviceTokenIssuer
}

func newJudgeDispatchFixture(t *testing.T) judgeDispatchFixture {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	issuers := []oidc.NamedIssuer{{URL: issuer.URL()}}
	pods, err := kubernetes.New(kubernetes.Config{
		Issuers: issuers, ExchangeIssuers: issuers, ExchangeAudience: judgeExchangeAudience,
		Reads: []kubernetes.ReadEntry{
			{Account: judgeFixtureAccount, Service: judgeFixtureService, Session: judgeFixtureService},
			{Account: publisherFixtureAccount, Service: publisherFixtureService, Session: publisherFixtureService},
			{Account: readerFixtureAccount, Service: "example-reader", Session: "example-reader"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tokens := oauthstore.New(brokerstoretest.Open(t).Pool)
	_, err = tokens.Secret(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	provider, err := oauth.New(oauth.Config{
		DeviceLifetime: time.Minute, RefreshLifetime: time.Hour, AccessLifetime: time.Minute, ProofSkew: time.Minute,
		Exchange: oauth.ExchangeConfig{Registry: registry},
	}, tokens)
	if err != nil {
		t.Fatal(err)
	}
	brokerMux := http.NewServeMux()
	brokerMux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		provider.Token(w, r, oauth.TokenHooks{})
	})
	brokerMux.HandleFunc("POST "+ciphertoken.IntrospectPath, func(w http.ResponseWriter, r *http.Request) {
		answer, err := provider.IntrospectAs(r.Context(), r.FormValue("token"), identity.Account{Kind: kubernetes.Kind, Address: serviceTokenSubject})
		if err != nil {
			http.Error(w, "introspection failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	broker := httptest.NewServer(brokerMux)
	testcleanup.Add(t, broker.Close)

	dispatchServer := httptest.NewUnstartedServer(nil)
	testcleanup.Add(t, dispatchServer.Close)
	origin := "http://" + dispatchServer.Listener.Addr().String()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}},
		brokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: broker.URL, Origins: []string{origin},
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
	exchange := func(account string) *cipherclient.Client {
		claims := issuer.Claims(account, judgeExchangeAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "judge-fixture-pod"}}
		projected := accountTokenFile(t, issuer.Mint(t, issuer.signing, claims))
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		trade, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: cipherclient.NewProjectedToken(projected), NoLauncherCredential: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return trade
	}
	client := func(trade *cipherclient.Client) *http.Client {
		return &http.Client{Transport: cipherclient.NewTokenTransport(trade, nil), Timeout: 10 * time.Second}
	}
	judgeTrade := exchange(judgeFixtureAccount)
	judgeHTTP := client(judgeTrade)
	return judgeDispatchFixture{rig: rig, judge: judgeHTTP, other: client(exchange(readerFixtureAccount)), issuer: issuer,
		services: map[string]*cipherclient.Client{judgeFixtureService: judgeTrade, publisherFixtureService: exchange(publisherFixtureAccount)},
		dispatch: judge.Dispatch{BaseURL: dispatchServer.URL, HTTP: judgeHTTP},
	}
}

func (f judgeDispatchFixture) class(service string) credentialClass {
	client := f.services[service]
	return credentialClass{name: service, session: service, request: func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		token, err := client.Token(t.Context())
		if err != nil {
			t.Fatalf("trade for the broker's %s token: %v", service, err)
		}
		caller := ciphertokentest.NewCallerWith(t, client.Key())
		signed := caller.Signed(t, method, f.dispatch.BaseURL+path, token.AccessToken)
		return brokerRequest(t, method, path, body, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
	}}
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
	if assignee, err := f.dispatch.Assignee(t.Context(), private); assignee != "" || !errors.Is(err, judge.ErrNoIssue) {
		t.Fatalf("private assignee = %q, %v; want no issue", assignee, err)
	}
	if ask, err := f.dispatch.Ask(t.Context(), privateAsk); ask.ID != "" || !errors.Is(err, judge.ErrNoAsk) {
		t.Fatalf("private ask = %+v, %v; want no ask", ask, err)
	}
	broker := newContractRig(t)
	assertPrivateAssigneeFallsBack(t, broker, &f.dispatch, private)
	assertJudgeUsesPublicContentOnly(t, broker, f, public, private, privateAsk)
}

func assertPrivateAssigneeFallsBack(t *testing.T, broker *contractRig, dispatch *judge.Dispatch, issue string) {
	t.Helper()
	broker.requestMachine.Assignees = dispatch
	log := &storetest.LockedLog{}
	broker.requestMachine.Log = slog.New(slog.NewTextHandler(log, nil))

	key := contractSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, credential := uuid.NewString(), uuid.NewString()
	ctx := t.Context()
	if _, err := broker.brokerStore.Pool.Exec(ctx, `insert into launcher_credentials
		(id, host, key_thumbprint, public_jwk, expires_at) values ($1, 'test-host', $2, '{}', now() + interval '1 hour')`,
		credential, thumbprint); err != nil {
		t.Fatal(err)
	}
	project, _, _ := strings.Cut(issue, "-")
	claim := "legion-" + strings.ToLower(project+"-"+issue) + "-planner"
	if _, err := broker.brokerStore.Pool.Exec(ctx, `insert into enrollments
		(id, kind, runtime_id, claim, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'test-pod', $2, $3, $4, now() + interval '1 hour')`, enrollment, claim, thumbprint, credential); err != nil {
		t.Fatal(err)
	}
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
	if count := strings.Count(log.String(), requests.AssigneeUnreadMessage); count != 1 || !strings.Contains(log.String(), "issue="+issue) {
		t.Errorf("routing logged %d assignee failures; want one naming the missing issue %s", count, issue)
	}
}

type judgeReadProbe struct {
	http.RoundTripper
	reads chan judgeReadStatus
}

type judgeReadStatus struct {
	path   string
	status int
}

func (p judgeReadProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := p.RoundTripper.RoundTrip(r)
	read := judgeReadStatus{path: r.URL.Path}
	if response != nil {
		read.status = response.StatusCode
	}
	p.reads <- read
	return response, err
}

type judgeHandoffProbe struct {
	*requests.Machine
	set      *policy.Set
	handoffs chan map[string]any
}

func (p judgeHandoffProbe) JudgeRequestState(context.Context, string) (string, error) {
	return "pending", nil
}

func (p judgeHandoffProbe) RecordScope(context.Context, string) (*policy.Set, string, error) {
	return p.set, "fixture-scope", nil
}

func (p judgeHandoffProbe) LogJudged(_ context.Context, _, _ string, row map[string]any) (requests.JudgedLog, error) {
	p.handoffs <- row
	return requests.JudgedLog{Write: requests.JudgedWritten}, nil
}

func assertJudgeUsesPublicContentOnly(t *testing.T, broker *contractRig, f judgeDispatchFixture, public, private, privateAsk string) {
	t.Helper()
	account := ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE",
		accountTokenFile(t, f.issuer.mint(t, serviceTokenAudience)))
	broker.requestMachine.Projects = projectaccess.New(f.dispatch.BaseURL, account, nil)
	enrollment := broker.newSession(t, brokerTestPerson)
	const key = "SHARED_KEY"
	current := policytest.Current(t, memory.New(policytest.Judged(
		policytest.Secret(key, policy.OwnerShared, policy.TierHuman, "fixture-value"), 900, "Read the cited decision.")))
	probe := judgeHandoffProbe{Machine: broker.requestMachine, set: current.Get(), handoffs: make(chan map[string]any, 1)}
	read := f.dispatch
	client := *read.HTTP
	reads := make(chan judgeReadStatus, 8)
	client.Transport = judgeReadProbe{RoundTripper: client.Transport, reads: reads}
	read.HTTP = &client
	modelCalls := make(chan []byte, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		modelCalls <- body
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer model.Close()
	runner := judge.New(t.Context(), judge.Options{
		Policy: current, Dispatch: read, Requests: probe,
		Model: judge.Model{ID: "test-model", Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: model.URL,
			Token: func(context.Context) (string, error) { return "fixture-model-token", nil },
		}},
	})
	pending := requests.PendingRequest{RecordID: "fixture-request", EnrollmentID: enrollment.EnrollmentID,
		Secrets: []string{key}, Decided: []string{key}, LifetimeSeconds: new(600), Approver: contractApprover}
	pending.Reason = "Read the decision on " + private
	runner.Consider(pending)
	row := testwait.Receive(t, "private request handed to a person", probe.handoffs)
	if row["asked"] != false || !strings.Contains(asJSON(t, row), "belongs to a private project") || len(reads) != 0 || len(modelCalls) != 0 {
		t.Fatalf("private request: row=%v, content reads=%d, model calls=%d; want project handoff before any content read", row, len(reads), len(modelCalls))
	}

	pending.Reason = "Read dispatch://" + public + "/ask/" + privateAsk
	runner.Consider(pending)
	row = testwait.Receive(t, "public request completed after the model call", probe.handoffs)
	if row["asked"] != true || len(reads) != 3 || len(modelCalls) == 0 {
		t.Fatalf("public reason: row=%v, content reads=%d, model calls=%d; want model input after exactly three content reads", row, len(reads), len(modelCalls))
	}
	body := <-modelCalls
	var last judgeReadStatus
	for range 3 {
		last = <-reads
	}
	if last.path != "/api/v1/asks/"+privateAsk || last.status != http.StatusNotFound {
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
		{http.MethodGet, "/api/v1/issues"},
		{http.MethodGet, "/api/v1/issues/" + issue + "/artifacts/other/text"},
		{http.MethodPatch, "/api/v1/issues/" + issue},
		{http.MethodHead, "/api/v1/issues/" + issue},
		{http.MethodGet, "/ws/live"},
	} {
		f.expectStatus(t, f.judge, tc.method, tc.path, http.StatusUnauthorized)
	}
	f.expectStatus(t, f.judge, http.MethodGet, OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v2/me", http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v1/issues/"+issue, http.StatusOK)
}

func serviceTokenRefusal(t *testing.T, served *server, service string) handlerRefusal {
	t.Helper()
	switch service {
	case judgeFixtureService:
		return handlerRefusal{status: http.StatusUnauthorized, code: "UNAUTHORIZED", message: "invalid bearer token"}
	case publisherFixtureService:
		if served.publisherRefusal == "" {
			t.Fatal("the registered server has no publisher refusal")
		}
		return handlerRefusal{status: http.StatusForbidden, code: "READ_ONLY_TOKEN", message: served.publisherRefusal}
	}
	t.Fatalf("no refusal is declared for the service %q", service)
	return handlerRefusal{}
}

func TestAMalformedServiceTokenIsRefusedOnItsReadsAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	targets, policy := titleUpdate(brokerTestProject+"-1", "A malformed service token must not write")
	body := capabilityRequest(credentialClass{}, "dispatch_issue_update", targets, policy)
	type routeProbe struct {
		name, path string
		body       any
	}
	for _, row := range []struct {
		name, service, scope, projectScope string
		projects                           []string
		readOnly                           bool
	}{
		{name: "judge-not-read-only", service: judgeFixtureService, projectScope: ciphertoken.ProjectScopePublic},
		{name: "judge-project-scoped", service: judgeFixtureService, scope: ciphertoken.ScopeRead,
			projectScope: oauthwire.ProjectScopeReadPerson, readOnly: true},
		{name: "judge-named-project", service: judgeFixtureService,
			projectScope: ciphertoken.ProjectScopeNamed, projects: []string{brokerTestProject}},
		{name: "publisher-not-read-only", service: publisherFixtureService, projectScope: ciphertoken.ProjectScopePublic},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := readOnlyToken(caller.jkt)
			answer.Session, answer.Service, answer.Scope = row.name, row.service, row.scope
			answer.ProjectScope, answer.Person, answer.Projects = row.projectScope, "", row.projects
			rig.broker.Says(row.name, answer)
			actor, _, err := rig.served.brokerTokenActor(caller.presenting(t, http.MethodGet, "/api/v2/me", row.name, nil))
			if err != nil || actor.Service == nil || *actor.Service != row.service || actor.Credential == nil {
				t.Fatalf("the verifier resolved %+v (%v), want the %s service before its shape gate", actor, err, row.service)
			}
			if credential := actor.Credential; credential.ReadOnly != row.readOnly ||
				credential.ProjectScope != oauthwire.BaseProjectScope(row.projectScope) || !slices.Equal(credential.Projects, row.projects) {
				t.Fatalf("the verifier resolved credential %+v, not the malformed shape under test", credential)
			}
			routes := []routeProbe{
				{introspectionDocument, OpenAPIV2Path, nil},
				{introspectionCheck, capabilityChecksPath, body},
			}
			if row.service == judgeFixtureService {
				routes = append(routes,
					routeProbe{"GET /api/v1/issues/{key}", "/api/v1/issues/" + brokerTestProject + "-1", nil},
					routeProbe{"GET /api/v1/issues/{key}/artifacts/{slug}/text", "/api/v1/issues/" + brokerTestProject + "-1/artifacts/spec/text", nil},
					routeProbe{"GET /api/v1/asks/{id}", "/api/v1/asks/00000000-0000-0000-0000-000000000001", nil})
			} else {
				routes = append(routes, routeProbe{"GET /api/v2/merge-bot/staging", "/api/v2/merge-bot/staging?day=2026-12-07&repo=cybermonklabs%2Flegion", nil})
			}
			want := serviceTokenRefusal(t, rig.served, row.service)
			judgedCaller := ruleCaller{actor: actor, credential: actor.Credential, broker: true}
			for _, probe := range routes {
				t.Run(probe.name, func(t *testing.T) {
					route := tableRoute(t, probe.name)
					request := caller.presenting(t, route.Method, probe.path, row.name, probe.body)
					response := rig.serve(request)
					refusal := gateRefusalOf(response)
					if got := (handlerRefusal{status: response.Code, code: refusal.Code, message: refusal.Error}); got != want {
						t.Errorf("the mounted route answered %+v, want %+v", got, want)
					}
					judged, err := rig.served.judgeLimitedToken(t.Context(), nil, judgedCaller,
						&ruleStep{route: &route, path: stepPath{"slug": "spec"}}, nil)
					if got := judgeVerdict(t, rig.served, versionedRequest(route, request), judged, err); got != (layerVerdict{refusal: want}) {
						t.Errorf("the step judge answered %+v, want %+v", got, want)
					}
				})
			}
		})
	}
}

func TestAServiceTokenGetsAdviceButStillCannotWrite(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	public := f.rig.issue(t, brokerTestProject, "Public service-token fixture", nil)
	private := f.rig.issue(t, privateTestProject, "Private service-token fixture", nil)
	privateComment := createThreadComment(t, f.rig.handler, private,
		map[string]any{"body": "Private service-token comment."}, brokerTestPerson)
	f.rig.makePrivate(t)
	requireTaken(t, "the owner reads the private issue", f.rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+private, nil), http.StatusOK)
	rig := capabilityRig{check: f.rig.brokerTokenRig, call: f.rig.brokerTokenRig}
	const renamed = "Renamed by a service token"
	for _, service := range []string{judgeFixtureService, publisherFixtureService} {
		class, refusal := f.class(service), serviceTokenRefusal(t, f.rig.served, service)
		advice := func(t *testing.T, issue string) string {
			t.Helper()
			targets, policy := titleUpdate(issue, renamed)
			answered := rig.ask(t, class, "dispatch_issue_update", targets, policy)
			want := capabilityStepForTest{
				Method: http.MethodPatch, Route: "/api/v2/issues/{key}", Path: "/api/v2/issues/" + issue,
				Verdict: "denied", Code: refusal.code, Message: refusal.message,
			}
			if step := oneStep(t, issue, answered.answer); step != want || answered.answer.Decision != "denied" || len(answered.answer.Gaps) != 0 {
				t.Errorf("%s's advice on %s is %+v, want the one step %+v and no gap", service, issue, answered.answer, want)
			}
			call := rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refused refusalAnswer
			if err := json.Unmarshal([]byte(call.body), &refused); err != nil {
				t.Fatalf("%s's PATCH of %s answered %d %s, which is no refusal: %v", service, issue, call.status, call.body, err)
			}
			if got := (handlerRefusal{status: call.status, code: refused.Code, message: refused.Error}); got != refusal ||
				call.method != want.Method || call.path != want.Path {
				t.Errorf("%s's %s %s answered %+v, want PATCH %s refused %+v", service, call.method, call.path, got, want.Path, refusal)
			}
			return strings.ReplaceAll(answered.response.Body.String(), issue, "<supplied-issue>")
		}
		t.Run(service, func(t *testing.T) {
			t.Run("openapi", func(t *testing.T) {
				requireTaken(t, service+" reads the API document", f.rig.serve(class.request(t, http.MethodGet, OpenAPIV2Path, nil)), http.StatusOK)
			})
			t.Run("title-update", func(t *testing.T) {
				advice(t, public)
			})
			t.Run("hidden-and-missing-issue", func(t *testing.T) {
				if hidden, missing := advice(t, private), advice(t, missingIssue); hidden != missing {
					t.Errorf("the advice differs beyond the supplied key:\nhidden  %s\nmissing %s", hidden, missing)
				}
			})
			t.Run("hidden-and-missing-reply-to-only", func(t *testing.T) {
				var answers [2]string
				for i, replyTo := range []string{privateComment.ID, capabilityMissingID} {
					answered := rig.ask(t, class, "dispatch_comment", nil,
						map[string]any{"reply_to": replyTo})
					if answered.answer.Decision != "at-call" || len(answered.answer.Steps) != 0 ||
						len(answered.answer.Gaps) != 1 || answered.answer.Gaps[0].Reason != "ROUTE_NOT_CHOSEN" {
						t.Errorf("reply_to-only advice %+v, want at-call, no steps and one ROUTE_NOT_CHOSEN gap", answered.answer)
					}
					answers[i] = strings.ReplaceAll(answered.response.Body.String(), replyTo, "<supplied-comment>")
				}
				if answers[0] != answers[1] {
					t.Errorf("hidden and missing reply_to-only advice differs beyond the supplied identifier:\n%s\n%s", answers[0], answers[1])
				}
				for _, hidden := range []string{private, privateTestProject, "Private service-token fixture", privateComment.Body, brokerTestPerson} {
					if strings.Contains(answers[0], hidden) {
						t.Errorf("reply_to-only advice disclosed %q: %s", hidden, answers[0])
					}
				}
			})
		})
	}
	if written := countRows(t, f.rig.database, `select count(*) from issues where title = $1`, renamed); written != 0 {
		t.Errorf("the refused title updates renamed %d issues, want none", written)
	}
}

func TestTheJudgeTokenIsRefusedOnEveryRouteButItsReadsAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.issue(t, brokerTestProject, "Judge route walk", map[string]any{"spec": "# Walk"})
	ask := f.answeredAsk(t, issue, "Which routes answer this token?")
	requireServiceTokenHeldToItsRoutes(t, f, judgeFixtureService, map[string]string{
		"GET /api/v1/issues/{key}":                       "/api/v1/issues/" + issue,
		"GET /api/v1/issues/{key}/artifacts/{slug}/text": "/api/v1/issues/" + issue + "/artifacts/spec/text",
		"GET /api/v1/asks/{id}":                          "/api/v1/asks/" + ask,
	})
	text := introspectionRoute(t, readOnlyTable(), "GET /api/v1/issues/{key}/artifacts/{slug}/text")
	mux := http.NewServeMux()
	mux.Handle(text.Method+" "+text.Pattern, f.rig.served.routeHandler(text))
	request := f.class(judgeFixtureService).request(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/other/text", nil)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	got := gateRefusalOf(response)
	if want := serviceTokenRefusal(t, f.rig.served, judgeFixtureService); (handlerRefusal{status: response.Code, code: got.Code, message: got.Error}) != want {
		t.Errorf("another artifact's text answered the judge's token %d %s, want %+v", response.Code, response.Body.String(), want)
	}
}

func TestTheLegionPublisherTokenIsRefusedOnEveryRouteButItsStagingAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	admitted, refusal := requireServiceTokenHeldToItsRoutes(t, newJudgeDispatchFixture(t), publisherFixtureService, map[string]string{
		"GET /api/v2/merge-bot/staging": "/api/v2/merge-bot/staging?day=2026-12-07&repo=cybermonklabs%2Flegion",
	})
	routeNames := regexp.MustCompile(`(?:GET|POST|PUT|PATCH|DELETE) /[^ ,;)]+`)
	gotRoutes := routeNames.FindAllString(refusal.message, -1)
	slices.Sort(gotRoutes)
	slices.Sort(admitted)
	if !slices.Equal(gotRoutes, admitted) {
		t.Errorf("publisher refusal %q names %v, want the admitted routes %v", refusal.message, gotRoutes, admitted)
	}
}

func requireServiceTokenHeldToItsRoutes(t *testing.T, f judgeDispatchFixture, service string, own map[string]string) ([]string, handlerRefusal) {
	t.Helper()
	served, class := f.rig.served, f.class(service)
	expectedRefusal := serviceTokenRefusal(t, served, service)
	admitted, refused := layerVerdict{passed: true}, layerVerdict{refusal: expectedRefusal}
	actor, _, err := served.brokerTokenActor(class.request(t, http.MethodGet, "/api/v2/me", nil))
	if err != nil || actor.Service == nil || *actor.Service != service {
		t.Fatalf("the broker's %s token resolved to %+v (%v), want that service", service, actor, err)
	}
	caller := ruleCaller{actor: actor, credential: actor.Credential, broker: true}

	ran := 0
	standIn := func(w http.ResponseWriter, _ *http.Request) {
		ran++
		w.WriteHeader(http.StatusNoContent)
	}
	answer := func(handler http.Handler, request *http.Request) layerVerdict {
		ran = 0
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if ran == 1 && response.Code == http.StatusNoContent {
			return admitted
		}
		refusal := gateRefusalOf(response)
		return layerVerdict{passed: ran != 0, refusal: handlerRefusal{status: response.Code, code: refusal.Code, message: refusal.Error}}
	}

	table := readOnlyTable()
	if mounted := len(served.routeIndex) + len(served.routeIndexV2); mounted == 0 || len(table) < mounted {
		t.Fatalf("the walk holds %d rows, want every one of the %d the server mounts", len(table), mounted)
	}
	reads := 0
	var admittedRoutes, introspection []string
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		want, path := refused, readOnlyProbePath(route.Pattern)
		if target, reader := own[name]; reader {
			want, path = admitted, target
			admittedRoutes = append(admittedRoutes, name)
			reads++
		} else if route.CallerIntrospection {
			want = admitted
			admittedRoutes = append(admittedRoutes, name)
			introspection = append(introspection, name)
		}
		route.Handler = standIn
		mux := http.NewServeMux()
		mux.Handle(name, served.routeHandler(route))
		request := class.request(t, route.Method, path, routeProbeBodyValue(route))
		if got := answer(mux, request); got != want {
			t.Errorf("%s answered the %s token %+v, want %+v", name, service, got, want)
		}
		judged, err := served.judgeLimitedToken(t.Context(), nil, caller, &ruleStep{route: &route, path: stepPath{"slug": "spec"}}, nil)
		if got := judgeVerdict(t, served, versionedRequest(route, request), judged, err); got != want {
			t.Errorf("the step judge of %s answered the %s token %+v, want %+v", name, service, got, want)
		}
	}
	if reads != len(own) {
		t.Errorf("the walk met %d of the %s token's own reads, want %d", reads, service, len(own))
	}
	for _, name := range []string{introspectionDocument, introspectionCheck} {
		if !slices.Contains(introspection, name) {
			t.Errorf("the walk met no caller-introspection route %s, only %v", name, introspection)
		}
	}

	sockets := http.NewServeMux()
	liveSocketPath.Handle(sockets, served.liveSocketHandler(standIn))
	documentSocketPath.Handle(sockets, served.documentSocketHandler(socketStandIn(standIn)))
	for _, path := range []string{liveSocketPattern, "/ws/doc/00000000-0000-0000-0000-000000000001"} {
		for _, chain := range []struct {
			name    string
			handler http.Handler
		}{{"its chain around a stand-in", sockets}, {"the mounted server", f.rig.handler}} {
			if got := answer(chain.handler, class.request(t, http.MethodGet, path, nil)); got != refused {
				t.Errorf("GET %s on %s answered the %s token %+v, want %+v", path, chain.name, service, got, refused)
			}
		}
	}
	t.Logf("%s: walked %d rows and both sockets: %d own reads, %d for caller introspection, %d rows refused",
		service, len(table), reads, len(introspection), len(table)-reads-len(introspection))
	return admittedRoutes, expectedRefusal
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
