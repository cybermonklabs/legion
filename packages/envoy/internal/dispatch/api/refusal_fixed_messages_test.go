package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	brokerFixedRows  = "broker-fixed"
	keptUpstreamRows = "kept-upstream"
)

func fixedMessageCodeName(code apicode.Code) string {
	if name := code.Name(); name != "" {
		return name
	}
	return code.V1Name()
}

func fixedMessageRowName(version apiVersion, table string, code apicode.Code) string {
	return strings.TrimPrefix(versionPrefix(version), "/api/") + "/" + table + "/" + fixedMessageCodeName(code)
}

type fixedMessageTable struct {
	rows     string
	messages map[apicode.Code]string
	variants map[apicode.Code]map[string]string
	answer   func(routes []apiRoute, version apiVersion, code apicode.Code) (name, unanswered string)
}

func fixedMessageTables() []fixedMessageTable {
	return []fixedMessageTable{
		{brokerFixedRows, brokerFixedMessages, brokerFixedVariants, brokerFixedAnswer},
		{keptUpstreamRows, upstreamRefusalMessages, nil, keptUpstreamAnswer},
	}
}

type fixedMessageCase struct {
	code    apicode.Code
	version apiVersion
	variant string
	want    string
	name    string
}

func fixedMessageCases(routes []apiRoute, table fixedMessageTable) (cases []fixedMessageCase, unanswered []string) {
	for _, code := range sortedCodes(table.messages) {
		for _, version := range []apiVersion{apiV2, apiV1} {
			name := fixedMessageRowName(version, table.rows, code)
			want, why := table.answer(routes, version, code)
			if why != "" {
				unanswered = append(unanswered, fmt.Sprintf("%s needs no row: %s", name, why))
				continue
			}
			cases = append(cases, fixedMessageCase{code, version, "", want, name})
			for _, variant := range slices.Sorted(maps.Keys(table.variants[code])) {
				cases = append(cases, fixedMessageCase{code, version, variant, want, name + "/" + variant})
			}
		}
	}
	return cases, unanswered
}

func sortedCodes(messages map[apicode.Code]string) []apicode.Code {
	return slices.SortedFunc(maps.Keys(messages), func(a, b apicode.Code) int { return strings.Compare(fixedMessageCodeName(a), fixedMessageCodeName(b)) })
}

func declaresCode(route apiRoute, code apicode.Code) bool {
	return slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == code })
}

func brokerAnswerOf(call brokerCall, code apicode.Code) (status int, name string, declared bool) {
	if call.Missing.Code == code {
		return http.StatusNotFound, apicode.NotFound.Name(), true
	}
	if slices.ContainsFunc(call.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == code }) {
		return code.Status(), code.Name(), true
	}
	for _, account := range brokerAccountRefusals {
		if account.Refusal.Code == code {
			return account.BrokerStatus, code.Name(), true
		}
	}
	return 0, "", false
}

// /api/v1 relays the broker's own status and code, so it answers an entry under the name the broker
// gives it: an entry for a missing object is the broker's 404 NOT_FOUND there.
func brokerFixedAnswer(routes []apiRoute, version apiVersion, code apicode.Code) (name, unanswered string) {
	declaring := map[string]bool{}
	for _, route := range servedAt(apiV2, routes) {
		if route.BrokerRelay && declaresCode(route, code) {
			declaring[route.Method+" "+strings.TrimPrefix(route.Pattern, versionPrefix(apiV2))] = true
		}
	}
	if len(declaring) == 0 {
		return "", "no /api/v2 route that relays the secrets broker declares it"
	}
	if version == apiV2 {
		return code.Name(), ""
	}
	if !slices.ContainsFunc(servedAt(apiV1, routes), func(route apiRoute) bool {
		return route.BrokerRelay && declaring[route.Successor.Method+" "+route.Successor.Pattern]
	}) {
		return "", "no /api/v1 route relays a call of the secrets broker that answers it"
	}
	for _, call := range brokerCalls {
		if _, named, declared := brokerAnswerOf(call, code); declared {
			return named, ""
		}
	}
	return "", "no call of the secrets broker answers it"
}

func keptRefusalForm(version apiVersion) apirefusal.Form {
	if version == apiV2 {
		return apirefusal.V2Problem
	}
	return apirefusal.V1
}

// A kept refusal is rewritten whatever keyed route replays it. On /api/v2 the route policy holds a
// replay to the codes its route declares; on /api/v1 a route declared before /api/v2 declares no
// code, so every keyed /api/v1 route can replay any code /api/v1 names.
func keptUpstreamAnswer(routes []apiRoute, version apiVersion, code apicode.Code) (name, unanswered string) {
	name, _, answers := apirefusal.VersionPair(keptRefusalForm(version), code)
	if !answers {
		return "", versionPrefix(version) + " names no such code"
	}
	if version == apiV1 {
		if !slices.ContainsFunc(servedAt(apiV1, routes), keyedMethod) {
			return "", "no /api/v1 route takes an Idempotency-Key"
		}
		return name, ""
	}
	if !slices.ContainsFunc(servedAt(apiV2, routes), func(route apiRoute) bool { return keyedMethod(route) && declaresCode(route, code) }) {
		return "", "no /api/v2 route that takes an Idempotency-Key declares it"
	}
	return name, ""
}

func fixedMessageCensus(rows apiRefusalRows, routes []apiRoute, tables []fixedMessageTable) (mismatches, unanswered []string) {
	for _, table := range tables {
		cases, why := fixedMessageCases(routes, table)
		unanswered = append(unanswered, why...)
		counted, answered := map[string]bool{}, map[apicode.Code]bool{}
		for _, c := range cases {
			counted[c.name], answered[c.code] = true, true
			row, held := rows[c.name]
			if !held {
				mismatches = append(mismatches, fmt.Sprintf("%s of %s has no row %s", fixedMessageCodeName(c.code), table.rows, c.name))
				continue
			}
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal([]byte(row.Body), &body); err != nil || body.Code != c.want {
				mismatches = append(mismatches, fmt.Sprintf("%s answers %s, want %s", c.name, row.Body, c.want))
			}
		}
		for _, code := range sortedCodes(table.messages) {
			if !answered[code] {
				mismatches = append(mismatches, fmt.Sprintf("%s of %s: no route of either version answers it", fixedMessageCodeName(code), table.rows))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(rows)) {
			_, rest, _ := strings.Cut(name, "/")
			if strings.HasPrefix(rest, table.rows+"/") && !counted[name] {
				mismatches = append(mismatches, fmt.Sprintf("%s answers no entry of %s", name, table.rows))
			}
		}
	}
	return mismatches, unanswered
}

func TestEachFixedMessageHasARefusalRow(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/refusal-bytes.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows apiRefusalRows
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	routes := (&server{}).routes()
	mismatches, unanswered := fixedMessageCensus(rows, routes, fixedMessageTables())
	for _, line := range unanswered {
		t.Log(line)
	}
	for _, mismatch := range mismatches {
		t.Error(mismatch)
	}

	t.Run("an entry or a variant with no row, and a row of no entry, fail it", func(t *testing.T) {
		t.Parallel()
		tables := fixedMessageTables()
		broker, upstream := maps.Clone(tables[0].messages), maps.Clone(tables[1].messages)
		broker[apicode.FeatureOff] = "a scratch entry"
		delete(upstream, apicode.SourceAccess)
		upstream[apicode.CheckRunUnreadable] = "a scratch entry"
		variants := maps.Clone(tables[0].variants)
		variants[apicode.ApproverAccountInput] = map[string]string{"scratch": "a scratch text"}
		tables[0].messages, tables[0].variants, tables[1].messages = broker, variants, upstream
		mismatches, _ := fixedMessageCensus(rows, routes, tables)
		for _, want := range []string{
			"FEATURE_OFF of broker-fixed has no row v2/broker-fixed/FEATURE_OFF",
			"APPROVER_ACCOUNT_INPUT of broker-fixed has no row v1/broker-fixed/APPROVER_ACCOUNT_INPUT/scratch",
			"CHECK_RUN_UNREADABLE of kept-upstream has no row v1/kept-upstream/CHECK_RUN_UNREADABLE",
			"v2/kept-upstream/SOURCE_ACCESS answers no entry of kept-upstream",
		} {
			if !slices.Contains(mismatches, want) {
				t.Errorf("the census reported %q, want %q among them", mismatches, want)
			}
		}
	})
}

const (
	brokerFixedRecord      = "141afefe64bc472323f12b9b50d6449185a7d59252bf5b4601fa48083fbedfbb"
	brokerFixedGrant       = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	brokerFixedLogin       = "8c1d5a52-1d6e-4c55-9a43-2f0a7f7b6a10"
	brokerFixedSignIn      = "b9f2a6e4-07c3-4d7e-8e51-6d2f1c4a9e83"
	brokerFixedMachineCode = "ABCD-2345"
	brokerFixedAnswerID    = "0123456789abcdef0123456789abcdef"
	brokerFixedPageURL     = "https://secrets.example.test/approve/" + brokerFixedRecord
)

type brokerRelayRequest struct {
	route  string
	target string
	body   any
	call   brokerCall
}

var brokerRelayRequests = []brokerRelayRequest{
	{"GET /api/v1/credential-grants", "/api/v1/credential-grants?approver=me", nil, brokerGrantsCall},
	{"POST /api/v1/credential-grants/{id}/revoke", "/api/v1/credential-grants/" + brokerFixedGrant + "/revoke", nil, brokerRevokeGrantCall},
	{"GET /api/v1/credential-requests", "/api/v1/credential-requests?approver=me", nil, brokerPendingCall},
	{"POST /api/v1/credential-requests/machine-lookup", "/api/v1/credential-requests/machine-lookup", map[string]any{"code": brokerFixedMachineCode}, brokerLookupCall},
	{"POST /api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/" + brokerFixedRecord + "/approve", nil, brokerDecisionCall},
	{"POST /api/v1/credential-requests/{id}/dismiss", "/api/v1/credential-requests/" + brokerFixedRecord + "/dismiss", nil, brokerDismissalCall},
	{"GET /api/v1/machine-logins", "/api/v1/machine-logins", nil, brokerMachineLoginsCall},
	{"POST /api/v1/machine-logins/{id}/revoke", "/api/v1/machine-logins/" + brokerFixedLogin + "/revoke", nil, brokerRevokeMachineLoginCall},
	{"GET /api/v1/signins", "/api/v1/signins", nil, brokerSignInsCall},
	{"POST /api/v1/signins/{id}/revoke", "/api/v1/signins/" + brokerFixedSignIn + "/revoke", nil, brokerRevokeSignInCall},
	{"GET /api/v2/credential-grants", "/api/v2/credential-grants", nil, brokerGrantsCall},
	{"DELETE /api/v2/credential-grants/{id}", "/api/v2/credential-grants/" + brokerFixedGrant, nil, brokerRevokeGrantCall},
	{"GET /api/v2/credential-requests", "/api/v2/credential-requests", nil, brokerPendingCall},
	{"PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/" + brokerFixedRecord + "/state", map[string]any{"state": "approved"}, brokerDecisionCall},
	{"PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/" + brokerFixedRecord + "/state", map[string]any{"state": "dismissed"}, brokerDismissalCall},
	{"POST /api/v2/machine-login-lookups", "/api/v2/machine-login-lookups", map[string]any{"code": brokerFixedMachineCode}, brokerLookupCall},
	{"GET /api/v2/machine-logins", "/api/v2/machine-logins", nil, brokerMachineLoginsCall},
	{"DELETE /api/v2/machine-logins/{id}", "/api/v2/machine-logins/" + brokerFixedLogin, nil, brokerRevokeMachineLoginCall},
	{"GET /api/v2/me/signins", "/api/v2/me/signins", nil, brokerSignInsCall},
	{"DELETE /api/v2/me/signins/{id}", "/api/v2/me/signins/" + brokerFixedSignIn, nil, brokerRevokeSignInCall},
}

var brokerFixedWords = map[apicode.Code]string{
	apicode.AccountLacksPower:         `the caller "dispatch" may not call GET /v1/grants`,
	apicode.AccountNotListed:          "this account is not in BROKER_API_ACCOUNTS",
	apicode.AccountTokenExpired:       "the caller's identity token has expired",
	apicode.AccountTokenInvalid:       "the caller's identity token does not verify",
	apicode.AccountTokenTooLongLived:  "the caller's identity token lives longer than an hour from its issue",
	apicode.AccountTokensOff:          "this broker trusts no token issuer for its API callers, so no caller authenticates with an identity token",
	apicode.IssuerUnavailable:         "the broker could not check the token, because its issuer's discovery document or key set could not be read: send it again after Retry-After",
	apicode.RateLimited:               "too many requests with a ServiceAccount token; try again later",
	apicode.ApproverAccountInput:      "approver_issuer and approver_subject name one account, so both are given or neither is",
	apicode.ApproverIsGroup:           "approver names a person, not a group",
	apicode.ApproverReplaced:          "the account approving this machine login no longer holds its approver's address: another account holds it now",
	apicode.ApproverRequired:          "approver is required",
	apicode.BrowserSignInRequired:     "sign in to Dispatch in a browser to confirm or deny this box sign-in",
	apicode.CodeMismatch:              "confirmation code does not match",
	apicode.CodeRequired:              "code is required to decide a machine login",
	apicode.CredentialIDInput:         "launcher credential ids are UUIDs",
	apicode.DatabaseUnavailable:       "decide machine login failed: a dependency the broker needs is unavailable",
	apicode.DecideOnBrokerPage:        "a secret request is decided only on the secrets broker's own page, by a person signed in to the broker: " + brokerFixedPageURL,
	apicode.DispatchSigninOff:         "this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off",
	apicode.GrantIDInput:              "grant ids are UUIDs",
	apicode.GrantMoving:               "the grant moved to another box each time this revoke read it, so nothing was revoked; run the same revoke again",
	apicode.InternalError:             "list grants for approver failed",
	apicode.InvalidDecision:           `body must be one valid JSON object: json: unknown field "approver_login"`,
	apicode.InvalidDismissal:          `body must be one valid JSON object: json: unknown field "approver_login"`,
	apicode.InvalidLookup:             `body must be one valid JSON object: json: unknown field "machine_code"`,
	apicode.InvalidRevoke:             `body must be one valid JSON object: json: unknown field "approver_login"`,
	apicode.JudgeDecides:              "the model judge is deciding this secret request; no person approves or denies it unless the judge cannot decide it",
	apicode.KeyBindsReadToken:         "a live read token is bound to this machine login's key, and a key that signs launcher proofs is bound to no read token: make a new key and log in with it",
	apicode.KeyHoldsLiveCredential:    "this machine login's key already holds a live launcher credential",
	apicode.MemberKindUncheckable:     "whether Dispatch calls alice a restricted member cannot be read: the broker could not ask Dispatch",
	apicode.NoSuchCode:                "no pending machine login has this code",
	apicode.NotApprover:               "only the grant's approver or the person its session acts for may revoke it",
	apicode.PersonRequired:            "person is required",
	apicode.ProjectAccessUnavailable:  "the broker could not ask Dispatch about the project of a requested secret, so nothing was decided or released; ask again once Dispatch answers",
	apicode.RecordIDInput:             "record ids are lowercase-hex sha256 hashes",
	apicode.RecordPending:             "request has not expired; it can still be decided",
	apicode.RecordTerminal:            "this machine login has already been decided",
	apicode.RequestEnded:              "the request ended before the revoke finished; send it again",
	apicode.RequestTooLarge:           "request body exceeds 1048576 bytes",
	apicode.ScopeNotAsked:             "the decision names a scope the sign-in did not ask for",
	apicode.ScopeNotConsentable:       `the scope "settings" is not consentable; a Dispatch sign-in may approve only person, p0, issue-create`,
	apicode.ScopesOnDenial:            "a denial takes no scopes",
	apicode.ScopesRequired:            "a Dispatch sign-in approval requires scopes",
	apicode.ServiceLogsInWithToken:    "a service logs in with its own projected Kubernetes ServiceAccount token at POST /v1/launcher-credentials/token, never through a code a person approves",
	apicode.SigninIDInput:             "sign-in ids are UUIDs",
	apicode.StateInput:                `state is "pending" or "expired", and is repeated to list both`,
	apicode.CredentialGrantNotFound:   "no such grant",
	apicode.CredentialRequestNotFound: "no such credential request",
	apicode.MachineLoginNotFound:      "no such machine login",
	apicode.SigninNotFound:            "no sign-in of that person has that id",
}

// One broker text can equal Dispatch's fixed message while another text under the same code
// changes, so each such text needs a row.
var brokerFixedVariants = map[apicode.Code]map[string]string{
	apicode.ScopeNotAsked:  {"machine-login": "a machine login takes no scopes"},
	apicode.ScopesRequired: {"box-approve": `a box-approve approval requires scopes: ["approve"]`},
}

var brokerFixedRetryAfter = map[apicode.Code]string{apicode.IssuerUnavailable: "5", apicode.RateLimited: "1"}

// The broker writes each refusal with json.NewEncoder, and its answer middleware appends
// answer_id to a 4xx refusal (internal/cipher/answer).
func brokerRefusalBody(status int, name, words string) string {
	member := func(key, value string) string {
		encoded, _ := json.Marshal(value)
		return fmt.Sprintf("%q:%s", key, encoded)
	}
	members := []string{member("code", name), member("error", words)}
	if name == apicode.DecideOnBrokerPage.Name() {
		members = append(members, member("approve_url", brokerFixedPageURL))
	}
	if status < http.StatusInternalServerError {
		members = append(members, member("answer_id", brokerFixedAnswerID))
	}
	return "{" + strings.Join(members, ",") + "}\n"
}

func brokerFixedRequest(routes []apiRoute, version apiVersion, code apicode.Code, want string, call *brokerCall) (brokerRelayRequest, bool) {
	for _, route := range servedAt(version, routes) {
		if !route.BrokerRelay || (version == apiV2 && !declaresCode(route, code)) {
			continue
		}
		for _, request := range brokerRelayRequests {
			_, name, declared := brokerAnswerOf(request.call, code)
			switch {
			case request.route != route.Method+" "+route.Pattern, !declared:
			case call != nil && !slices.Equal(call.Routes, request.call.Routes):
			case version == apiV1 && name != want:
			default:
				return request, true
			}
		}
	}
	return brokerRelayRequest{}, false
}

func apiBrokerFixedMessageRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	routes := (&server{}).routes()
	for _, request := range brokerRelayRequests {
		if !slices.ContainsFunc(routes, func(route apiRoute) bool {
			return route.BrokerRelay && request.route == route.Method+" "+route.Pattern
		}) {
			t.Errorf("brokerRelayRequests names %s, which is no route of the table that relays the secrets broker", request.route)
		}
	}
	broker := newRefusingBroker(t)
	handler, _, _ := newTestServer(t, testServerOptions{agentSecretsURL: broker.server.URL, clock: clocktest.New(refusalFixtureTime)})
	cases, _ := fixedMessageCases(routes, fixedMessageTables()[0])
	reached := map[string]*brokerCall{}
	for _, c := range cases {
		words := brokerFixedWords[c.code]
		if c.variant != "" {
			words = brokerFixedVariants[c.code][c.variant]
		}
		if words == "" {
			t.Errorf("%s: brokerFixedWords holds no words of the broker's for it", c.name)
			continue
		}
		request, found := brokerFixedRequest(routes, c.version, c.code, c.want, reached[fixedMessageCodeName(c.code)])
		if !found {
			t.Errorf("%s: no request of brokerRelayRequests reaches a call of the secrets broker that answers it", c.name)
			continue
		}
		reached[fixedMessageCodeName(c.code)] = &request.call
		status, brokerName, _ := brokerAnswerOf(request.call, c.code)
		broker.refuse(status, brokerRefusalBody(status, brokerName, words), brokerFixedRetryAfter[c.code])
		method, _, _ := strings.Cut(request.route, " ")
		response := dispatchRequest(t, handler, method, request.target, request.body, "alice")
		if calls := broker.calls(); len(calls) != 1 || !brokerRouteOf(request.call.Routes, calls[0]) {
			t.Errorf("%s: %s called the broker at %q, want once at one of %q", c.name, request.route, calls, request.call.Routes)
		}
		wantStatus := c.code.Status()
		if c.version == apiV1 {
			wantStatus = status
		}
		var change *messageChange
		if _, text := refusalOf(t, response); text != words {
			change = &upstreamTextReplaced
		}
		rows.record(t, c.name, c.want, wantStatus, response, change)
	}
}

const (
	keptUpstreamIssue  = "FIXD-1"
	keptUpstreamCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
)

type keptUpstreamKey struct {
	version apiVersion
	code    apicode.Code
}

type keptUpstreamRequest struct {
	route  string
	target string
	body   any
}

var (
	keptUpstreamBroadcast = keptUpstreamRequest{"POST /api/v1/broadcasts", "/api/v1/broadcasts", map[string]any{
		"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"},
	}}
	keptUpstreamSync = keptUpstreamRequest{
		"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync", "/api/v1/projects/FIXD/architecture-sources/acme/widgets/sync", nil,
	}
)

var keptUpstreamRequests = map[keptUpstreamKey]keptUpstreamRequest{
	{apiV1, apicode.GitHubUnreadable}: {"POST /api/v1/issues/{key}/results", "/api/v1/issues/" + keptUpstreamIssue + "/results", map[string]any{
		"check": "k1", "role": "implementer", "verdict": "pass", "commit": keptUpstreamCommit,
		"negative_control": "Broke what the check proves and the run failed.",
	}},
	{apiV1, apicode.SourceAccess}:           keptUpstreamSync,
	{apiV1, apicode.DeliverySettingsAccess}: keptUpstreamSync,
	{apiV1, apicode.CheckRunNotShown}: {"POST /api/v1/issues/{key}/results", "/api/v1/issues/" + keptUpstreamIssue + "/results", map[string]any{
		"check": "k1", "role": "implementer", "verdict": "pass", "commit": keptUpstreamCommit,
		"negative_control": "Broke what the check proves and the run failed.",
	}},
	{apiV1, apicode.EnvoyUnavailable}:        keptUpstreamBroadcast,
	{apiV1, apicode.EnvoyUnsubscribeFailed}:  keptUpstreamBroadcast,
	{apiV1, apicode.AgentSecretsUnavailable}: {"POST /api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/" + brokerFixedRecord + "/approve", nil},
	{apiV2, apicode.GitHubUnreadable}: {"POST /api/v2/issues/{key}/results", "/api/v2/issues/" + keptUpstreamIssue + "/results", map[string]any{
		"check": "k1", "verdict": "pass", "commit": keptUpstreamCommit,
	}},
	{apiV2, apicode.SourceAccess}: {
		"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}", "/api/v2/projects/FIXD/architecture-sources/acme/widgets", map[string]any{"branch": "main"},
	},
	{apiV2, apicode.EnvoyUnavailable}: {"POST /api/v2/broadcasts", "/api/v2/broadcasts", map[string]any{
		"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"},
	}},
	{apiV2, apicode.EnvoyUnsubscribeFailed}: {
		"DELETE /api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/" + keptUpstreamIssue + "/subscribers/planner", nil,
	},
	{apiV2, apicode.AgentSecretsRefusalUndeclared}: {"DELETE /api/v2/credential-grants/{id}", "/api/v2/credential-grants/" + brokerFixedGrant, nil},
	{apiV2, apicode.AgentSecretsUnavailable}:       {"DELETE /api/v2/credential-grants/{id}", "/api/v2/credential-grants/" + brokerFixedGrant, nil},
}

var keptUpstreamWords = map[apicode.Code]string{
	apicode.GitHubUnreadable: "GitHub could not be read for whether acme/tools, a repository the issue links a pull request in, holds commit " +
		keptUpstreamCommit + ": GET https://api.github.com/repos/acme/tools/pulls/7: 500 Internal Server Error: Server Error. Nothing was recorded: record the result again",
	apicode.SourceAccess:           "the GitHub App is not installed on acme/widgets: GET https://api.github.com/repos/acme/widgets/installation: 404 Not Found",
	apicode.DeliverySettingsAccess: "the installation lacks Contents: read on acme/deploys: GET https://api.github.com/repos/acme/deploys/contents/.github/workflows/deploy.yml: 403 Resource not accessible by integration",
	apicode.CheckRunNotShown: "GitHub refuses Dispatch the read of check run 61 of acme/widgets: GET https://api.github.com/repos/acme/widgets/check-runs/61: 404 Not Found, " +
		"as it refuses a check run the App cannot see or that does not exist, so this token's run is not proven",
	apicode.EnvoyUnavailable:              "envoy listener unavailable: GET /v1/registry/tester returned 503: the listener is draining",
	apicode.EnvoyUnsubscribeFailed:        "envoy listener: POST /v1/interests/unsubscribe returned 503: the listener is draining",
	apicode.AgentSecretsRefusalUndeclared: "the secrets broker answered 503 DATABASE_UNAVAILABLE: revoke grant failed: a dependency the broker needs is unavailable",
	apicode.AgentSecretsUnavailable:       "the secrets broker is unreachable: dial tcp 10.0.0.7:8080: connect: connection refused",
}

func apiKeptUpstreamRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	if key := createTestIssue(t, handler, "FIXD", "Kept refusals of an earlier build"); key != keptUpstreamIssue {
		t.Fatalf("created %s, want %s", key, keptUpstreamIssue)
	}
	routes := (&server{}).routes()
	cases, _ := fixedMessageCases(routes, fixedMessageTables()[1])
	for _, c := range cases {
		request, listed := keptUpstreamRequests[keptUpstreamKey{c.version, c.code}]
		words, worded := keptUpstreamWords[c.code]
		if !listed || !worded {
			t.Errorf("%s: keptUpstreamRequests or keptUpstreamWords holds nothing for it", c.name)
			continue
		}
		if !slices.ContainsFunc(routes, func(route apiRoute) bool {
			return request.route == route.Method+" "+route.Pattern && keyedMethod(route) && (c.version != apiV2 || declaresCode(route, c.code))
		}) {
			t.Errorf("%s: %s is no route of the table that takes an Idempotency-Key and can write it", c.name, request.route)
			continue
		}
		_, status, _ := apirefusal.VersionPair(keptRefusalForm(c.version), c.code)
		stored, err := json.Marshal(map[string]string{"code": c.want, "error": words})
		if err != nil {
			t.Fatal(err)
		}
		key := strings.NewReplacer("/", "-", "_", "-").Replace(c.name)
		response := replayKeptUpstream(t, handler, database, request, key, status, append(stored, '\n'))
		if !replayed(response) {
			t.Errorf("%s: %s ran its handler, where its key holds a kept refusal", c.name, request.route)
		}
		var change *messageChange
		if _, text := refusalOf(t, response); text != words {
			change = &upstreamTextReplaced
		}
		rows.record(t, c.name, c.want, status, response, change)
	}
}

func replayKeptUpstream(t *testing.T, handler http.Handler, database *store.Store, request keptUpstreamRequest, key string, status int, stored []byte) *httptest.ResponseRecorder {
	t.Helper()
	method, pattern, _ := strings.Cut(request.route, " ")
	var data []byte
	if request.body != nil {
		encoded, err := json.Marshal(request.body)
		if err != nil {
			t.Fatal(err)
		}
		data = encoded
	}
	held := httptest.NewRequest(method, request.target, bytes.NewReader(data))
	held.Header.Set("Content-Type", "application/json")
	for name, value := range keptReplayPathValues(pattern, request.target) {
		held.SetPathValue(name, value)
	}
	holdRequestKey(t, database, heldKey{login: "alice", key: key, status: &status, pattern: pattern, request: held})
	seedExec(t, database, "a refusal an earlier build kept",
		`update request_keys set response = $2, headers = $3 where login = 'alice' and idempotency_key = $1`,
		key, stored, []byte(`{"Content-Type":["application/json"]}`))
	return keyedRequest(t, handler, method, request.target, request.body, "alice", key)
}
