package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	introspectionDocument   = "GET /api/v2/openapi"
	introspectionCheck      = "POST /api/v2/me/capability-checks"
	introspectionInvocation = "GET /api/v2/me/invocations/{id}"
)

func TestCallerIntrospectionAdmissionAndInventory(t *testing.T) {
	t.Parallel()
	table := readOnlyTable()
	var mounted []string
	for _, route := range table {
		if route.CallerIntrospection {
			mounted = append(mounted, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(mounted)
	if want := []string{"GET /api/v2/me/invocations/{id}", "GET /api/v2/openapi"}; !slices.Equal(mounted, want) {
		t.Fatalf("mounted caller-introspection inventory = %v, want %v", mounted, want)
	}
	future := futureIntrospectionRoutes()

	t.Run("fourth-route", func(t *testing.T) {
		getIssues := introspectionRoute(t, table, "GET /api/v2/issues")
		postIssues := introspectionRoute(t, table, "POST /api/v2/issues")
		deletion := mountRow(routeRow{Method: http.MethodDelete, Pattern: "/openapi", Versions: onlyV2})[0]
		bothVersions := future[1].routeRow
		bothVersions.Versions = 0
		bothVersions.Pattern = strings.TrimPrefix(bothVersions.Pattern, "/api/v2")
		credentialRoute := future[0]
		credentialRoute.CreatesCredential = true
		credentialStates := future[0]
		credentialStates.CreatesCredentialStates = []string{"approved"}
		for _, route := range []apiRoute{getIssues, postIssues, deletion, mountRow(bothVersions)[0], credentialRoute, credentialStates} {
			route.CallerIntrospection = true
			name := route.Method + " " + route.Pattern
			faults := readClassRefusals([]apiRoute{route})
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.HasPrefix(fault, name+":") }) {
				t.Errorf("%s: marked row with credential creation=%t or states=%v: wanted a route refusal, got %v", name, route.CreatesCredential, route.CreatesCredentialStates, faults)
			}
		}
	})

	t.Run("future-routes", func(t *testing.T) {
		if faults := readClassRefusals(future); len(faults) != 0 {
			t.Fatalf("the two future introspection routes were refused: %v", faults)
		}
		post := future[0]
		post.Read = readNoHistory
		if faults := readClassRefusals([]apiRoute{post}); len(faults) != 1 || !strings.HasPrefix(faults[0], introspectionCheck+":") {
			t.Errorf("a marked POST stating a read class must be refused by name, got %v", faults)
		}
	})

	t.Run("admission", func(t *testing.T) {
		driveCallerIntrospectionAdmission(t, []apiRoute{
			introspectionRoute(t, table, introspectionDocument),
			future[0],
			introspectionRoute(t, table, introspectionInvocation),
		})
	})

	t.Run("mounted-document", func(t *testing.T) {
		rig := newBrokerTokenRig(t)
		caller := newBrokerCaller(t)
		const token = "document-deploys-only"
		rig.broker.Says(token, deploysOnlyToken(caller.jkt))
		encodings := [2]string{"", "gzip"}
		public := [2]*httptest.ResponseRecorder{
			readServedOpenAPI(t, rig.handler, "", encodings[0]),
			readServedOpenAPI(t, rig.handler, "", encodings[1]),
		}
		if public[0].Header().Get("ETag") == public[1].Header().Get("ETag") {
			t.Fatal("plain and gzip documents have the same ETag")
		}
		for i, coding := range encodings {
			tag, otherTag := public[i].Header().Get("ETag"), public[1-i].Header().Get("ETag")
			request := caller.presenting(t, http.MethodGet, OpenAPIV2Path, token, nil)
			request.Header.Set("Accept-Encoding", coding)
			response := rig.serve(request)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), public[i].Body.Bytes()) {
				t.Fatalf("deploy document with coding %q = %d %d bytes, want the public document's 200 and %d identical bytes", coding, response.Code, response.Body.Len(), public[i].Body.Len())
			}
			requireServedOpenAPIHeaders(t, response, coding)
			for _, header := range []string{"Cache-Control", "ETag", "Vary", "Content-Type", "Content-Encoding"} {
				if !slices.Equal(response.Header().Values(header), public[i].Header().Values(header)) {
					t.Errorf("deploy document with coding %q changed %s: got %q, public %q", coding, header, response.Header().Values(header), public[i].Header().Values(header))
				}
			}
			for _, conditional := range openAPIConditionalReads(tag, otherTag) {
				anonymous := requestServedOpenAPI(t, rig.handler, "", coding, conditional.lines)
				request := caller.presenting(t, http.MethodGet, OpenAPIV2Path, token, nil)
				request.Header.Set("Accept-Encoding", coding)
				for _, line := range conditional.lines {
					request.Header.Add("If-None-Match", line)
				}
				response := rig.serve(request)
				wantStatus := http.StatusOK
				wantBody := public[i].Body.Bytes()
				if conditional.match {
					wantStatus, wantBody = http.StatusNotModified, nil
				}
				if anonymous.Code != wantStatus || response.Code != wantStatus ||
					!bytes.Equal(anonymous.Body.Bytes(), wantBody) || !bytes.Equal(response.Body.Bytes(), wantBody) {
					t.Errorf("coding %q conditional %s: public %d/%d bytes, deploy %d/%d bytes, want %d/%d identical bytes", coding, conditional.name, anonymous.Code, anonymous.Body.Len(), response.Code, response.Body.Len(), wantStatus, len(wantBody))
				}
				for _, header := range []string{"Cache-Control", "ETag", "Vary", "Content-Type", "Content-Encoding"} {
					if !slices.Equal(response.Header().Values(header), anonymous.Header().Values(header)) {
						t.Errorf("coding %q conditional %s changed %s: deploy %q, public %q", coding, conditional.name, header, response.Header().Values(header), anonymous.Header().Values(header))
					}
				}
				if response.Header().Get("ETag") != tag || response.Header().Get("Cache-Control") != "max-age=300" {
					t.Errorf("coding %q conditional %s lost its representation's cache headers: %v", coding, conditional.name, response.Header())
				}
			}
		}
		t.Run("restricted-credentials", func(t *testing.T) {
			const invocation = "/api/v2/me/invocations/restricted"
			unproven := rig.serve(brokerRequest(t, http.MethodGet, invocation, nil, "DPoP "+token, ""))
			if unproven.Code != http.StatusUnauthorized || gateRefusalOf(unproven).Code != "BROKER_TOKEN_PROOF_INVALID" {
				t.Errorf("GET %s with no proof = %d %s, want 401 BROKER_TOKEN_PROOF_INVALID", invocation, unproven.Code, unproven.Body)
			}
			for _, service := range []struct {
				name, code string
				status     int
			}{
				{"dispatch-judge", "UNAUTHORIZED", http.StatusUnauthorized},
				{"legion-full-suite-publisher", "READ_ONLY_TOKEN", http.StatusForbidden},
			} {
				t.Run(service.name, func(t *testing.T) {
					answer := readOnlyToken(caller.jkt)
					answer.Service = service.name
					rig.broker.Says(service.name, answer)
					read := func(path string) *httptest.ResponseRecorder {
						return rig.serve(caller.presenting(t, http.MethodGet, path, service.name, nil))
					}
					if document := read(OpenAPIV2Path); document.Code != http.StatusOK || !bytes.Equal(document.Body.Bytes(), public[0].Body.Bytes()) {
						t.Errorf("GET %s = %d %d bytes, want the public document's 200 and %d identical bytes", OpenAPIV2Path, document.Code, document.Body.Len(), public[0].Body.Len())
					}
					requireInvocationRead(t, read(invocation), "restricted", nil, []string{}, []string{}, []*int{})
					if me := read("/api/v2/me"); me.Code != service.status || gateRefusalOf(me).Code != service.code {
						t.Errorf("GET /api/v2/me = %d %s, want %d %s", me.Code, me.Body, service.status, service.code)
					}
				})
			}
		})
	})

	t.Run("mark-removed", func(t *testing.T) {
		unmarked := slices.Clone(table)
		at := slices.IndexFunc(unmarked, func(route apiRoute) bool { return route.Method+" "+route.Pattern == introspectionDocument })
		if at < 0 {
			t.Fatalf("%s is not mounted", introspectionDocument)
		}
		unmarked[at].CallerIntrospection = false
		if faults := readClassRefusals(unmarked); len(faults) != 0 {
			t.Errorf("the table without the mark must still mount: %v", faults)
		}
		rig := newBrokerTokenRig(t)
		caller := newBrokerCaller(t)
		cut := asof.CutAt(databaseClock(t, rig.database).Add(-time.Hour))
		ran := 0
		route := unmarked[at]
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}
		handler := rig.served.routeHandler(route)
		for _, row := range []struct {
			name, code string
			answer     ciphertoken.Introspection
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", resultsOnlyToken(caller.jkt, resultsTokenProject)},
			{"approve-only", "APPROVE_ONLY_TOKEN", approveOnlyAnswer(caller.jkt)},
			{"deploys-only", "DEPLOYS_ONLY_TOKEN", deploysOnlyToken(caller.jkt)},
			{"cut", "AS_OF_TOKEN_NOT_SERVED", cutTokenAnswer(t, caller.jkt, cut)},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.broker.Says(row.name, row.answer)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, caller.presenting(t, route.Method, route.Pattern, row.name, nil))
				if why := notTheGatesRefusal(response, row.code, cutText(cut.Time())); why != "" {
					t.Fatalf("%s without the mark %s, want 403 %s", introspectionDocument, why, row.code)
				}
				t.Logf("%s without the mark: %d %s", introspectionDocument, response.Code, gateRefusalOf(response).Code)
			})
		}
		if ran != 0 {
			t.Errorf("%s without the mark ran its handler %d times; want none", introspectionDocument, ran)
		}
	})

	t.Run("refusal-codes", func(t *testing.T) {
		_, document := readOpenAPI(t, apiV2)
		operation := func(path string) openAPIOperationForTest {
			row, exists := document.Paths[path]["get"]
			if !exists || row.RefusalCodes == nil {
				t.Fatalf("GET %s has no operation with x-refusal-codes", path)
			}
			return row
		}
		limited := []string{"APPROVE_ONLY_TOKEN", "RESULTS_ONLY_TOKEN", "READ_ONLY_TOKEN", "AS_OF_TOKEN_NOT_SERVED", "DEPLOYS_ONLY_TOKEN"}
		check := func(name string, codes map[string]any, public bool) {
			for _, code := range limited {
				if _, exists := codes[code]; exists {
					t.Errorf("%s lists %s, which the route does not answer", name, code)
				}
			}
			for _, callerCode := range callerCodes {
				if _, exists := codes[callerCode.Name()]; exists == public {
					t.Errorf("%s lists %s: %t, want %t", name, callerCode.Name(), exists, !public)
				}
			}
		}
		check(introspectionDocument, operation("/api/v2/openapi").RefusalCodes, true)
		check(introspectionInvocation, operation("/api/v2/me/invocations/{id}").RefusalCodes, false)
		for _, route := range future[:1] {
			check(route.Method+" "+route.Pattern, openAPIOperationCodes(route), false)
		}
		me := operation("/api/v2/me")
		for _, code := range limited[:2] {
			if got := me.RefusalCodes[code]; got != float64(http.StatusForbidden) {
				t.Errorf("GET /api/v2/me lists %s at %v, want 403", code, got)
			}
		}
		if _, listed := me.RefusalCodes["DEPLOYS_ONLY_TOKEN"]; listed {
			t.Error("GET /api/v2/me lists DEPLOYS_ONLY_TOKEN, which the route does not answer")
		}
		if deploy, exists := document.Paths["/api/v2/deploys"]["post"]; !exists {
			t.Errorf("POST /api/v2/deploys has no operation")
		} else if got := deploy.RefusalCodes["DEPLOYS_ONLY_TOKEN"]; got != float64(http.StatusForbidden) {
			t.Errorf("POST /api/v2/deploys lists DEPLOYS_ONLY_TOKEN at %v, want 403", got)
		}
	})

	t.Run("refusal-texts", func(t *testing.T) {
		rig := newBrokerTokenRig(t)
		caller := newBrokerCaller(t)
		const deployPrefix = "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (POST /api/v1/deploys, GET /api/v1/whoami, POST /api/v2/deploys, GET /api/v2/me)"
		const supportSuffix = " and the caller-introspection routes (GET /api/v2/me/invocations/{id}, GET /api/v2/openapi): nothing ran"
		matches := func(message, prefix string) bool {
			return strings.HasPrefix(message, prefix) && strings.HasSuffix(message, supportSuffix)
		}
		for _, row := range []struct {
			name, code, prefix string
			answer             ciphertoken.Introspection
			listed             func(apiRoute) bool
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", "this request's credential is a results token, which may call only the routes Dispatch's results list names (", resultsOnlyToken(caller.jkt, resultsTokenProject), func(route apiRoute) bool { return route.ResultsScope }},
			{"approve-only", "APPROVE_ONLY_TOKEN", "this request's credential is an approve-only token, which may call only the routes Dispatch's approve list names (", approveOnlyAnswer(caller.jkt), func(route apiRoute) bool { return route.ApproveOnly }},
			{"deploys-only", "DEPLOYS_ONLY_TOKEN", deployPrefix, deploysOnlyToken(caller.jkt), func(route apiRoute) bool { return route.DeploysScope }},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.broker.Says(row.name, row.answer)
				var message string
				for _, path := range []string{"/api/v2/issues", "/api/v1/issues", "/ws/live", "/ws/doc/00000000-0000-0000-0000-000000000001"} {
					response := rig.serve(caller.presenting(t, http.MethodGet, path, row.name, nil))
					if why := notTheGatesRefusal(response, row.code, ""); why != "" {
						t.Errorf("GET %s %s, want 403 %s", path, why, row.code)
					}
					got := gateRefusalOf(response).Error
					if path == "/api/v2/issues" {
						message = got
					} else if got != message {
						t.Errorf("GET %s refusal message %q differs from GET /api/v2/issues's %q", path, got, message)
					}
				}
				if !matches(message, row.prefix) {
					t.Errorf("the live %s refusal = %q, want prefix %q and mounted support suffix %q", row.code, message, row.prefix, supportSuffix)
				}
				for _, route := range table {
					name := route.Method + " " + route.Pattern
					if row.listed(route) && !strings.Contains(message, name) {
						t.Errorf("the shared %s refusal does not name listed route %s", row.code, name)
					}
				}
			})
		}
		t.Run("mounted-route-omitted", func(t *testing.T) {
			rig.broker.Says("deploys-only", deploysOnlyToken(caller.jkt))
			omitted := rig.served.routes()
			at := slices.IndexFunc(omitted, func(route apiRoute) bool {
				return route.Method+" "+route.Pattern == introspectionInvocation
			})
			if at < 0 || !omitted[at].CallerIntrospection {
				t.Fatalf("%s is not mounted as caller introspection", introspectionInvocation)
			}
			omitted[at].CallerIntrospection = false
			rig.served.deploysRefusal = deploysOnlyRefusal(omitted)
			mux := http.NewServeMux()
			for _, route := range omitted {
				mux.HandleFunc(route.Method+" "+route.Pattern, rig.served.routeHandler(route))
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, caller.presenting(t, http.MethodGet, "/api/v2/issues", "deploys-only", nil))
			if why := notTheGatesRefusal(response, "DEPLOYS_ONLY_TOKEN", ""); why != "" {
				t.Fatalf("custom mounted server %s, want 403 DEPLOYS_ONLY_TOKEN", why)
			}
			message := gateRefusalOf(response).Error
			if !strings.HasPrefix(message, deployPrefix) ||
				!strings.HasSuffix(message, " and the caller-introspection routes (GET /api/v2/openapi): nothing ran") {
				t.Fatalf("custom mounted refusal did not omit only invocation support: %q", message)
			}
			if matches(message, deployPrefix) {
				t.Fatalf("the live refusal oracle accepted an omitted mounted invocation route: %q", message)
			}
			response = httptest.NewRecorder()
			mux.ServeHTTP(response, caller.presenting(t, http.MethodGet, "/api/v2/me/invocations/omitted", "deploys-only", nil))
			if why := notTheGatesRefusal(response, "DEPLOYS_ONLY_TOKEN", ""); why != "" {
				t.Fatalf("unmarked mounted invocation route %s, want 403 DEPLOYS_ONLY_TOKEN", why)
			}
		})
	})
}

func introspectionRoute(t *testing.T, table []apiRoute, name string) apiRoute {
	t.Helper()
	for _, route := range table {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("%s is not mounted", name)
	return apiRoute{}
}

func futureIntrospectionRoutes() []apiRoute {
	check := mountRow(routeRow{
		Method: http.MethodPost, Pattern: "/me/capability-checks", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Resource: "capability-checks", Kind: kindComputation, CallerIntrospection: true,
	})[0]
	read := mountRow(routeRow{
		Method: http.MethodGet, Pattern: "/me/invocations/{id}", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Resource: "invocations", Kind: kindItem, Key: "{id}", Read: readNoHistory, CallerIntrospection: true,
	})[0]
	return []apiRoute{check, read}
}

func driveCallerIntrospectionAdmission(t *testing.T, routes []apiRoute) {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		store: database, oidc: issuer.verifier(t), identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
	})
	generation, err := sessions.EnsureSession(t.Context(), brokerTestPerson)
	if err != nil {
		t.Fatalf("establish browser session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(brokerTestPerson, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse browser session cookie: %v", err)
	}
	browser := func(method, path string) *http.Request {
		request := brokerRequest(t, method, path, nil, "", "")
		request.AddCookie(cookie)
		return request
	}
	bearer := func(token string) func(string, string) *http.Request {
		return func(method, path string) *http.Request {
			return brokerRequest(t, method, path, nil, "Bearer "+token, "")
		}
	}
	caller := newBrokerCaller(t)
	broker := func(name string, answer ciphertoken.Introspection) func(string, string) *http.Request {
		rig.broker.Says(name, answer)
		return func(method, path string) *http.Request {
			return caller.presenting(t, method, path, name, nil)
		}
	}
	readOnlyMint := brokerRequest(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "introspection reader", "scopes": []string{model.ScopeRead},
	}, "", "")
	readOnlyMint.AddCookie(cookie)
	minted := rig.serve(readOnlyMint)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a read-only personal token: %d %s", minted.Code, minted.Body)
	}
	readOnlyPersonal := decodeBody[agentTokenResponse](t, minted).Token
	cut := asof.CutAt(databaseClock(t, database).Add(-time.Hour))
	for _, credential := range []struct {
		name, refusal string
		request       func(string, string) *http.Request
		want          meV2
	}{
		{name: "browser", request: browser, want: meV2{Kind: "user", Person: new(brokerTestPerson)}},
		{name: "person-broker", request: broker("person", personScopedTokenAnswer(caller.jkt)), want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession)}},
		{name: "service-broker", request: broker("service", serviceOnlyToken(caller.jkt)), want: meV2{Kind: "agent", Service: new(brokerTestService), Session: new(brokerTestSession), SignInRequired: true}},
		{name: "box-sign-in", request: broker("box", signInApproveAnswer(caller.jkt)), want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession), Scopes: []string{"person", "approve"}}},
		{name: "results-only", request: broker("results", resultsOnlyToken(caller.jkt, resultsTokenProject)), refusal: "RESULTS_ONLY_TOKEN"},
		{name: "approve-only", request: broker("approve", approveOnlyAnswer(caller.jkt)), refusal: "APPROVE_ONLY_TOKEN"},
		{name: "deploys-only", request: broker("deploys", deploysOnlyToken(caller.jkt)), want: meV2{Kind: "agent", Service: new(deploysTokenService), Session: new(deploysTokenSession), Scopes: []string{"deploys"}}},
		{name: "read-only-broker", request: broker("reader", readOnlyToken(caller.jkt)), want: meV2{Kind: "agent", Service: new(brokerTestReader), Session: new(brokerTestSession), Scopes: []string{"read"}}},
		{name: "cut", request: broker("cut", cutTokenAnswer(t, caller.jkt, cut)), want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession), Cut: new(cutText(cut.Time())), Scopes: []string{"person", "read"}}},
		{name: "read-only-personal", request: bearer(readOnlyPersonal), want: meV2{Kind: "agent", Person: new(brokerTestPerson), Scopes: []string{"read"}}},
		{name: "writing-personal", request: bearer(personalTokenHolding(t, database, model.ScopePerson)), want: meV2{Kind: "agent", Person: new(brokerTestPerson), Scopes: []string{"person"}}},
		{name: "shared-agent", request: bearer("agent-token"), want: meV2{Kind: "agent"}},
		{name: "service-token", request: bearer(issuer.mint(t, serviceTokenAudience)), want: meV2{Kind: "agent", Service: new(serviceTokenSubject)}},
	} {
		t.Run(credential.name, func(t *testing.T) {
			me := rig.serve(credential.request(http.MethodGet, "/api/v2/me"))
			if credential.refusal != "" {
				if why := notTheGatesRefusal(me, credential.refusal, ""); why != "" {
					t.Fatalf("GET /api/v2/me %s, want 403 %s", why, credential.refusal)
				}
			} else {
				if me.Code != http.StatusOK {
					t.Fatalf("GET /api/v2/me = %d %s, want 200", me.Code, me.Body)
				}
				got := decodeBody[meV2](t, me)
				want := credential.want
				if got.Kind != want.Kind || !stringPointersEqual(got.Person, want.Person) ||
					!stringPointersEqual(got.Service, want.Service) || !stringPointersEqual(got.Session, want.Session) ||
					!stringPointersEqual(got.Cut, want.Cut) || got.SignInRequired != want.SignInRequired ||
					got.Admin != want.Admin ||
					(want.Scopes != nil && !slices.Equal(got.Scopes, want.Scopes)) {
					t.Fatalf("GET /api/v2/me = %s, want kind=%s person=%v service=%v session=%v cut=%v scopes=%v sign_in_required=%t admin=%t",
						me.Body, want.Kind, ptrText(want.Person), ptrText(want.Service), ptrText(want.Session), ptrText(want.Cut), want.Scopes, want.SignInRequired, want.Admin)
				}
			}
			switch credential.name {
			case "cut":
				response := rig.serve(credential.request(http.MethodGet, "/api/v2/block-schema"))
				if why := notTheGatesRefusal(response, "AS_OF_TOKEN_NOT_SERVED", cutText(cut.Time())); why != "" {
					t.Fatalf("GET /api/v2/block-schema %s, want 403 AS_OF_TOKEN_NOT_SERVED", why)
				}
			case "service-broker":
				response := rig.serve(credential.request(http.MethodPost, "/api/v2/issues"))
				if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "SIGN_IN_REQUIRED" {
					t.Fatalf("POST /api/v2/issues = %d %s, want 403 SIGN_IN_REQUIRED", response.Code, response.Body)
				}
			case "deploys-only":
				for _, route := range routes {
					if route.Method != http.MethodPost {
						continue
					}
					request := admitCaller(credential.request(route.Method, route.Pattern), resolvedCaller{actor: model.Actor{
						Kind: "session", ID: deploysTokenSession, Service: new(deploysTokenService),
						Credential: &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys},
					}})
					recorder, response := &cutRecorder{}, httptest.NewRecorder()
					rig.served.writeNeedsASignedInPerson(route, recorder.handler)(response, request)
					if response.Code != http.StatusNoContent || len(recorder.runs) != 1 {
						t.Fatalf("%s %s past the sign-in gate of a write = %d %s, want one handler run", route.Method, route.Pattern, response.Code, response.Body)
					}
				}
			}
			for _, route := range routes {
				assertIntrospectionAdmits(t, rig.served, route, credential.request(route.Method, readOnlyProbePath(route.Pattern)))
			}
		})
	}
	t.Run("anonymous", func(t *testing.T) {
		route := routes[0]
		assertIntrospectionAdmits(t, rig.served, route, brokerRequest(t, route.Method, route.Pattern, nil, "", ""))
	})
}

func assertIntrospectionAdmits(t *testing.T, served *server, route apiRoute, request *http.Request) {
	t.Helper()
	name := route.Method + " " + route.Pattern
	recorder := &cutRecorder{}
	route.Handler = recorder.handler
	var handler http.HandlerFunc
	if route.Method == http.MethodPost {
		admitted := served.refuseLimitedToken(name, route, route.Handler)
		outer := served.decideBrokerToken(routeContext(served.drainBeforeAnswer(route, varyOnDisplayTrees(admitted))))
		handler = withMountedRoute(route, loneCRWarner{callers: &served.loneCRCallers, clock: served.clock()}, accesslog.HandlerFuncOn(route.Pattern, compressAnswers(outer), served.clock(), served.deps.Logger, served.deps.Shares))
	} else {
		handler = served.routeHandler(route)
	}
	mux := http.NewServeMux()
	mux.Handle(name, handler)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !slices.Equal(recorder.runs, []string{""}) || response.Header().Get(contracts.DispatchAsOfHeader) != "" {
		t.Errorf("%s answered %d %s, handler saw cuts %q, %s header %q; want one handler run with no cut and 204",
			name, response.Code, strings.TrimSpace(response.Body.String()), recorder.runs,
			contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader))
	}
}
