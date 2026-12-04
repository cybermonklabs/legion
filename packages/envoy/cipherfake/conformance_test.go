package cipherfake

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// updateBrokerAnswers rewrites testdata/answers/*.json from the real broker's answers, each
// normalized (normalizeAnswer), instead of comparing the real answers with them:
//
//	go test ./cipherfake -run '^TestTheFakeAnswersAsTheBrokerDoes$' -update-broker-answers
var updateBrokerAnswers = flag.Bool("update-broker-answers", false,
	"rewrite testdata/answers/*.json from the real broker (ciphertest.NewRig), volatile values normalized")

// answersDir holds one member-shape capture of the real broker's answer per contract row of
// testdata/answer-inventory.tsv.
const answersDir = "testdata/answers"

// The routes of the broker the harness calls on the fake, each with a request the fake answers
// on that route: the product routes Dispatch's server calls (plan.md, "The four lists": the broker
// fake's routes), GET /healthz, the harness's readiness probe, and the control routes the row
// helpers of e2e/fake-broker-helpers.ts call.
var harnessRoutes = []struct {
	route string
	call  call
}{
	{"GET /v1/pending", call{method: http.MethodGet, path: "/v1/pending?approver=ada%40example.com&state=pending&state=expired"}},
	{"GET /v1/grants", call{method: http.MethodGet, path: "/v1/grants?approver=ada%40example.com"}},
	{"GET /v1/launcher-credentials", call{method: http.MethodGet, path: "/v1/launcher-credentials?approver=ada%40example.com"}},
	{"GET /.well-known/oauth-authorization-server", call{method: http.MethodGet, path: "/.well-known/oauth-authorization-server"}},
	{"POST /v1/oauth/introspect", call{method: http.MethodPost, path: "/v1/oauth/introspect", body: "token=not-a-token"}},
	{"GET /v1/person-signins", call{method: http.MethodGet, path: "/v1/person-signins?person=ada%40example.com"}},
	{"POST /v1/person-signins/{id}/revoke", call{method: http.MethodPost, path: "/v1/person-signins/" + unknownSignInID + "/revoke", body: `{"person":"ada@example.com"}`}},
	{"POST /v1/machine-logins/lookup", call{method: http.MethodPost, path: "/v1/machine-logins/lookup", body: `{"code":"ABCD-EFGH"}`}},
	{"POST /v1/credential-requests/{id}/approve", call{method: http.MethodPost, path: "/v1/credential-requests/" + unknownRecordID + "/approve", body: `{"approver":"ada@example.com","code":"ABCD-EFGH"}`}},
	{"POST /v1/credential-requests/{id}/deny", call{method: http.MethodPost, path: "/v1/credential-requests/" + unknownRecordID + "/deny", body: `{"approver":"ada@example.com","code":"ABCD-EFGH"}`}},
	{"POST /v1/credential-requests/{id}/dismiss", call{method: http.MethodPost, path: "/v1/credential-requests/" + unknownRecordID + "/dismiss", body: `{"approver":"ada@example.com"}`}},
	{"GET /healthz", call{method: http.MethodGet, path: "/healthz"}},
	{"PUT /__fixture/pending", call{method: http.MethodPut, path: "/__fixture/pending", body: `[]`}},
	{"PUT /__fixture/grants", call{method: http.MethodPut, path: "/__fixture/grants", body: `[]`}},
	{"PUT /__fixture/launcher-credentials", call{method: http.MethodPut, path: "/__fixture/launcher-credentials", body: `[]`}},
	{"PUT /__fixture/machine-logins", call{method: http.MethodPut, path: "/__fixture/machine-logins", body: `[]`}},
	{"PUT /__fixture/signins", call{method: http.MethodPut, path: "/__fixture/signins", body: `[]`}},
	{"GET /__fixture/decisions", call{method: http.MethodGet, path: "/__fixture/decisions"}},
	{"PUT /__fixture/device-grant", call{method: http.MethodPut, path: "/__fixture/device-grant", body: `{"served":true}`}},
	{"PUT /__fixture/reset", call{method: http.MethodPut, path: "/__fixture/reset", body: `{}`}},
}

// clientRoutesTheFakeDoesNotServe are the two routes Dispatch's broker client declares that no
// harness row drives, so fake-broker.ts never served them; they answer the fake's 404 as they did.
var clientRoutesTheFakeDoesNotServe = []struct {
	route string
	call  call
}{
	{"POST /v1/grants/{id}/revoke-by-approver", call{method: http.MethodPost, path: "/v1/grants/" + unknownSignInID + "/revoke-by-approver", body: `{"approver":"ada@example.com"}`}},
	{"POST /v1/launcher-credentials/{id}/revoke-by-approver", call{method: http.MethodPost, path: "/v1/launcher-credentials/" + unknownSignInID + "/revoke-by-approver", body: `{"approver":"ada@example.com"}`}},
}

// TestTheFakeServesEveryRouteTheHarnessCalls: each route of the inventory above is one the fake
// serves, which answers anything but the fake's catch-all 404, and the two routes Dispatch's client
// declares that the fake does not serve answer that 404. A route the fake lacks fails by name.
func TestTheFakeServesEveryRouteTheHarnessCalls(t *testing.T) {
	t.Parallel()
	fake := newFakeSide(t)
	for _, route := range harnessRoutes {
		if got := send(t, fake.url, route.call); isCatchAll(got) {
			t.Errorf("the fake does not serve %s: %s %s answered %d %s", route.route, route.call.method, route.call.path, got.status, got.raw)
		}
	}
	for _, route := range clientRoutesTheFakeDoesNotServe {
		if got := send(t, fake.url, route.call); !isCatchAll(got) {
			t.Errorf("%s answered %d %s, want the fake's 404 NOT_FOUND \"not found\": the fake serves no such route", route.route, got.status, got.raw)
		}
	}
}

// isCatchAll reports whether got is the fake's answer to a route it does not serve.
func isCatchAll(got answer) bool {
	refusal, ok := got.body.(map[string]any)
	return got.status == http.StatusNotFound && ok && len(refusal) == 2 && refusal["code"] == "NOT_FOUND" && refusal["error"] == "not found"
}

// The people, accounts and machine the contract rows seed the real broker with. Each row names
// people of its own, so no row's state reaches another row's list on the shared broker.
const (
	personPodAccount = "system:serviceaccount:example-ns:contract-person-pod"
	personPodService = "contract-person-pod"
	personPodPerson  = "lc-person-pod@example.com"
	signInMachine    = "contract-fleet@example-project.iam.gserviceaccount.com"
	notTheApprover   = "mallory@example.com"
	unknownRecordID  = "0000000000000000000000000000000000000000000000000000000000000000"
	unknownSignInID  = "00000000-0000-4000-8000-000000000000"
	// The times the fake's seeds carry: one before the run, one after it.
	seedPast   = "2020-01-01T00:00:00Z"
	seedFuture = "2099-01-01T00:00:00Z"
)

// contractRow is one contract row of testdata/answer-inventory.tsv: seed gives the real broker and
// the fake the row's state, each nonempty, and answers the one request sent to both.
type contractRow struct {
	id string
	// options, when given, build the row a real broker of its own; the row's state is then that
	// broker's alone.
	options []ciphertest.Option
	seed    func(t *testing.T, b *broker, f *fakeSide) call
}

// TestTheFakeAnswersAsTheBrokerDoes holds each contract row of testdata/answer-inventory.tsv: the
// same request (method, path, headers and body) sent to the real broker (ciphertest.NewRig, the
// real internal/cipher/api.Register on Postgres) and to the fake, each seeded with the row's state,
// answers the same status and refusal code and the same members, each of the same JSON type, at
// every depth, with the same word for each of vocabularyMembers. A failure names the member's
// path. The real answer is also held to the row's capture under testdata/answers, so a member the
// broker renames fails here even where the fake, which writes the broker's own wire types, renames
// it too; -update-broker-answers rewrites them.
func TestTheFakeAnswersAsTheBrokerDoes(t *testing.T) {
	t.Parallel()
	rows := contractRows()
	captures := map[string]string{}
	for _, row := range readAnswerInventory(t, "testdata/answer-inventory.tsv") {
		if row.kind == "contract" {
			captures[row.id] = row.capture
		}
	}
	for _, row := range rows {
		if _, listed := captures[row.id]; !listed {
			t.Errorf("row %q is no contract row of testdata/answer-inventory.tsv", row.id)
		}
	}
	for id := range captures {
		if !slices.ContainsFunc(rows, func(row contractRow) bool { return row.id == id }) {
			t.Errorf("contract row %q of testdata/answer-inventory.tsv has no row here", id)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	shared := newBroker(t, ciphertest.WithPersonPod(personPodAccount, personPodService, personPodPerson))
	for _, row := range rows {
		t.Run(row.id, func(t *testing.T) {
			b := shared
			if row.options != nil {
				b = newBroker(t, row.options...)
			}
			f := newFakeSide(t)
			c := row.seed(t, b, f)
			real, fake := send(t, b.rig.URL, c), send(t, f.url, c)
			compareWithTheBroker(t, row.id, c, real, fake)
			compareWithTheCapture(t, filepath.Join(answersDir, captures[row.id]), real)
		})
	}
}

// contractRows is one row per contract row of testdata/answer-inventory.tsv, in its order. The
// rows run one after another on one real broker: the launcher-credential rows rely on that order,
// since a service's login is on every person's list from the moment one logs in.
func contractRows() []contractRow {
	return []contractRow{
		{id: "pending-empty", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			_, recordID := b.secretRequest(t, "CONTRACT_PENDING_EMPTY", "pending-empty-owner@example.com", sessionIDs{})
			f.seed(t, "/__fixture/pending", []any{secretRow("pending-empty-owner@example.com", recordID)})
			return b.ui(http.MethodGet, pendingOf("pending-empty-nobody@example.com"), nil)
		}},
		{id: "pending-secret-request", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			_, recordID := b.secretRequest(t, "CONTRACT_PENDING_PAGE", "pending-page@example.com", sessionIDs{})
			f.seed(t, "/__fixture/pending", []any{secretRow("pending-page@example.com", recordID)})
			return b.ui(http.MethodGet, pendingOf("pending-page@example.com"), nil)
		}},
		{id: "pending-machine-login", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			recordID, _ := b.deviceLogin(t, "pending-login@example.com", "pending-login-host")
			f.seed(t, "/__fixture/pending", []any{machineLoginRow("pending-login@example.com", recordID, "pending-login-host")})
			return b.ui(http.MethodGet, pendingOf("pending-login@example.com"), nil)
		}},
		{id: "pending-secret-request-no-page", options: []ciphertest.Option{ciphertest.WithoutSignIn()}, seed: func(t *testing.T, b *broker, f *fakeSide) call {
			_, recordID := b.secretRequest(t, "CONTRACT_PENDING_NO_PAGE", "pending-no-page@example.com", sessionIDs{})
			row := secretRow("pending-no-page@example.com", recordID)
			delete(row, "approve_url")
			f.seed(t, "/__fixture/pending", []any{row})
			return b.ui(http.MethodGet, pendingOf("pending-no-page@example.com"), nil)
		}},
		{id: "pending-expired", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const owner = "pending-expired@example.com"
			_, live := b.secretRequest(t, "CONTRACT_PENDING_LIVE", owner, sessionIDs{})
			lateRequest, late := b.secretRequest(t, "CONTRACT_PENDING_LATE", owner, sessionIDs{})
			b.overdue(t, lateRequest)
			expired := secretRow(owner, late)
			expired["state"], expired["expires_at"] = "expired", seedPast
			// The expired row is seeded first, and listed after the pending one.
			f.seed(t, "/__fixture/pending", []any{expired, secretRow(owner, live)})
			return b.ui(http.MethodGet, pendingOf(owner), nil)
		}},
		{id: "pending-session-both", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const owner = "pending-session-both@example.com"
			_, recordID := b.secretRequest(t, "CONTRACT_PENDING_SESSION_BOTH", owner, sessionIDs{enrollment: "contract-enrolled-session", request: "contract-requested-session"})
			row := secretRow(owner, recordID)
			row["session"] = map[string]any{"enrollment": "contract-enrolled-session", "request": "contract-requested-session"}
			f.seed(t, "/__fixture/pending", []any{row})
			return b.ui(http.MethodGet, pendingOf(owner), nil)
		}},
		{id: "pending-session-request-only", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const owner = "pending-session-request@example.com"
			_, recordID := b.secretRequest(t, "CONTRACT_PENDING_SESSION_REQUEST", owner, sessionIDs{request: "contract-requested-session"})
			row := secretRow(owner, recordID)
			row["session"] = map[string]any{"enrollment": nil, "request": "contract-requested-session"}
			f.seed(t, "/__fixture/pending", []any{row})
			return b.ui(http.MethodGet, pendingOf(owner), nil)
		}},
		{id: "grants-empty", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			b.automaticGrant(t)
			f.seed(t, "/__fixture/grants", []any{grantRow(b.rig.Operator)})
			return b.ui(http.MethodGet, "/v1/grants?approver="+url.QueryEscape("grants-nobody@example.com"), nil)
		}},
		{id: "grants-row", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const operator = "grants-operator@example.com"
			b.approvedGrant(t, operator)
			f.seed(t, "/__fixture/grants", []any{grantRow(operator)})
			return b.ui(http.MethodGet, "/v1/grants?approver="+url.QueryEscape(operator), nil)
		}},
		{id: "launcher-credentials-empty", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			// The person's own machine's login is on that person's list alone. This row runs before
			// launcher-credentials-service logs a service in, whose login is on every list.
			const person = "lc-own@example.com"
			_, code := b.machineLogin(t, person, "lc-own-host", time.Now().Add(time.Hour))
			b.rig.DecideMachineLoginAs(t, person, code, true)
			f.seed(t, "/__fixture/launcher-credentials", []any{credentialRow(person, nil, nil, nil)})
			return b.ui(http.MethodGet, "/v1/launcher-credentials?approver="+url.QueryEscape("lc-nobody@example.com"), nil)
		}},
		{id: "launcher-credentials-person-pod", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			b.pods(t).LogIn(personPodService, personPodAccount)
			f.seed(t, "/__fixture/launcher-credentials", []any{credentialRow(personPodPerson, personPodService, personPodAccount, personPodPerson)})
			return b.ui(http.MethodGet, "/v1/launcher-credentials?approver="+url.QueryEscape(personPodPerson), nil)
		}},
		{id: "launcher-credentials-service", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const reader = "lc-service-reader@example.com"
			b.pods(t).LogIn("legion-daemon", ciphertest.DaemonAccount)
			f.seed(t, "/__fixture/launcher-credentials", []any{credentialRow(reader, "legion-daemon", ciphertest.DaemonAccount, nil)})
			return b.ui(http.MethodGet, "/v1/launcher-credentials?approver="+url.QueryEscape(reader), nil)
		}},
		{id: "metadata-device-grant", seed: func(t *testing.T, _ *broker, f *fakeSide) call {
			f.seed(t, "/__fixture/device-grant", DeviceGrant{Served: true})
			return call{method: http.MethodGet, path: "/.well-known/oauth-authorization-server"}
		}},
		{id: "metadata-no-device-grant", options: []ciphertest.Option{ciphertest.WithoutDeviceGrant()}, seed: func(t *testing.T, _ *broker, f *fakeSide) call {
			f.seed(t, "/__fixture/device-grant", DeviceGrant{Served: false})
			return call{method: http.MethodGet, path: "/.well-known/oauth-authorization-server"}
		}},
		{id: "introspect-active", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			// The token the harness's tokens stand for: a session's, acting for a person. The fake is
			// told the members the harness's writers set (e2e/fake-broker-token.ts's
			// FakeIntrospection, e2e/acceptance/broker-session.ts's mint), with the real token's
			// values, and no other member, so a member the broker renames or drops fails here.
			token, read := b.trade(t)
			f.fake.KnowToken(token, oauthwire.Introspection{
				Active: true, ClientID: read.ClientID, ExpiresAt: read.ExpiresAt, Thumbprint: read.Thumbprint,
				Person: read.Person, ProjectScope: read.ProjectScope, Projects: read.Projects, Session: read.Session,
			})
			return b.introspect(token)
		}},
		{id: "introspect-inactive", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			token, _ := b.trade(t)
			f.fake.KnowToken(token, oauthwire.Introspection{Active: true, Session: "contract-session"})
			return b.introspect("not-a-token-the-broker-ever-issued")
		}},
		{id: "person-signins-person-required", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			signInID, thumbprint, _ := b.signIn(t, "ps-required@example.com", false)
			f.seed(t, "/__fixture/signins", []any{signInRow("ps-required@example.com", signInID, thumbprint)})
			return b.ui(http.MethodGet, "/v1/person-signins", nil)
		}},
		{id: "person-signins-empty", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			signInID, thumbprint, _ := b.signIn(t, "ps-empty-owner@example.com", false)
			f.seed(t, "/__fixture/signins", []any{signInRow("ps-empty-owner@example.com", signInID, thumbprint)})
			return b.ui(http.MethodGet, "/v1/person-signins?person="+url.QueryEscape("ps-nobody@example.com"), nil)
		}},
		{id: "person-signins-row", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			signInID, thumbprint, _ := b.signIn(t, "ps-row@example.com", false)
			f.seed(t, "/__fixture/signins", []any{signInRow("ps-row@example.com", signInID, thumbprint)})
			return b.ui(http.MethodGet, "/v1/person-signins?person="+url.QueryEscape("ps-row@example.com"), nil)
		}},
		{id: "person-signin-revoke-not-found", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "ps-revoke-miss@example.com"
			signInID, thumbprint, _ := b.signIn(t, person, false)
			f.seed(t, "/__fixture/signins", []any{signInRow(person, signInID, thumbprint)})
			return b.ui(http.MethodPost, "/v1/person-signins/"+unknownSignInID+"/revoke", map[string]any{"person": person})
		}},
		{id: "person-signin-revoked", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "ps-revoke@example.com"
			signInID, thumbprint, _ := b.signIn(t, person, false)
			f.seed(t, "/__fixture/signins", []any{signInRow(person, signInID, thumbprint)})
			return b.ui(http.MethodPost, "/v1/person-signins/"+signInID+"/revoke", map[string]any{"person": person})
		}},
		{id: "lookup-code-required", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			b.seedMachineLogin(t, f, "lk-code-required@example.com", "lk-code-required-host", time.Now().Add(time.Hour))
			return b.ui(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": ""})
		}},
		{id: "lookup-no-such-code", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			b.seedMachineLogin(t, f, "lk-no-such-code@example.com", "lk-no-such-code-host", time.Now().Add(time.Hour))
			return b.ui(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": "0000-0000"})
		}},
		{id: "lookup-browser-sign-in-required", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			opened := b.seedBoxApprove(t, f, "lk-box-header@example.com")
			return b.ui(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": opened.Code})
		}},
		{id: "lookup-machine-login-pending", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person, host = "lk-pending@example.com", "lk-pending-host"
			recordID, code := b.deviceLogin(t, person, host)
			f.seed(t, "/__fixture/machine-logins", []any{map[string]any{"code": code, "record": machineRecord(recordID, person, host, seedFuture)}})
			return b.ui(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
		}},
		{id: "lookup-machine-login-expired", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			_, code := b.seedMachineLogin(t, f, "lk-expired@example.com", "lk-expired-host", time.Now().Add(-time.Hour))
			return b.ui(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
		}},
		{id: "lookup-machine-login-approved", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person, host = "lk-approved@example.com", "lk-approved-host"
			recordID, code := b.deviceLogin(t, person, host)
			f.seed(t, "/__fixture/machine-logins", []any{map[string]any{"code": code, "record": machineRecord(recordID, person, host, seedFuture)}})
			bothAnswerOK(t, b, f, b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/approve", map[string]any{"approver": person, "code": code}))
			return b.ui(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
		}},
		{id: "lookup-machine-login-denied", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "lk-denied@example.com"
			recordID, code := b.seedMachineLogin(t, f, person, "lk-denied-host", time.Now().Add(time.Hour))
			bothAnswerOK(t, b, f, b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/deny", map[string]any{"approver": person, "code": code}))
			return b.ui(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
		}},
		{id: "lookup-box-approve-pending", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			opened := b.seedBoxApprove(t, f, "lk-box-pending@example.com")
			return b.browser(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": opened.Code})
		}},
		{id: "lookup-box-approve-revoked", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "lk-box-revoked@example.com"
			opened := b.seedBoxApprove(t, f, person)
			bothAnswerOK(t, b, f, b.ui(http.MethodPost, "/v1/person-signins/"+opened.signInID+"/revoke", map[string]any{"person": person}))
			return b.browser(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": opened.Code})
		}},
		{id: "lookup-box-approve-decided", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "lk-box-decided@example.com"
			opened := b.seedBoxApprove(t, f, person)
			bothAnswerOK(t, b, f, b.browser(http.MethodPost, "/v1/credential-requests/"+opened.ID+"/approve",
				map[string]any{"approver": person, "code": opened.Code, "scopes": []string{oauthwire.ScopeApprove}}))
			return b.browser(http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": opened.Code})
		}},
		{id: "decide-not-found", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			_, code := b.seedMachineLogin(t, f, "dc-not-found@example.com", "dc-not-found-host", time.Now().Add(time.Hour))
			return b.ui(http.MethodPost, "/v1/credential-requests/"+unknownRecordID+"/approve", map[string]any{"approver": "dc-not-found@example.com", "code": code})
		}},
		{id: "decide-browser-sign-in-required", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "dc-box-header@example.com"
			opened := b.seedBoxApprove(t, f, person)
			return b.ui(http.MethodPost, "/v1/credential-requests/"+opened.ID+"/approve",
				map[string]any{"approver": person, "code": opened.Code, "scopes": []string{oauthwire.ScopeApprove}})
		}},
		{id: "decide-code-required", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "dc-box-no-code@example.com"
			opened := b.seedBoxApprove(t, f, person)
			return b.browser(http.MethodPost, "/v1/credential-requests/"+opened.ID+"/approve", map[string]any{"approver": person})
		}},
		{id: "decide-code-mismatch", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "dc-box-mismatch@example.com"
			opened := b.seedBoxApprove(t, f, person)
			return b.browser(http.MethodPost, "/v1/credential-requests/"+opened.ID+"/approve",
				map[string]any{"approver": person, "code": anotherCode(t, opened.Code), "scopes": []string{oauthwire.ScopeApprove}})
		}},
		{id: "decide-not-approver", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			recordID, code := b.seedMachineLogin(t, f, "dc-not-approver@example.com", "dc-not-approver-host", time.Now().Add(time.Hour))
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/approve", map[string]any{"approver": notTheApprover, "code": code})
		}},
		{id: "decide-record-terminal", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "dc-terminal@example.com"
			recordID, code := b.seedMachineLogin(t, f, person, "dc-terminal-host", time.Now().Add(-time.Hour))
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/approve", map[string]any{"approver": person, "code": code})
		}},
		{id: "approve-scopes-required", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "ap-box-no-scopes@example.com"
			opened := b.seedBoxApprove(t, f, person)
			return b.browser(http.MethodPost, "/v1/credential-requests/"+opened.ID+"/approve", map[string]any{"approver": person, "code": opened.Code})
		}},
		{id: "approve-machine-login", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person, host = "ap-login@example.com", "ap-login-host"
			recordID, code := b.deviceLogin(t, person, host)
			f.seed(t, "/__fixture/machine-logins", []any{map[string]any{"code": code, "record": machineRecord(recordID, person, host, seedFuture)}})
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/approve", map[string]any{"approver": person, "code": code})
		}},
		{id: "approve-box-approve", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "ap-box@example.com"
			opened := b.seedBoxApprove(t, f, person)
			return b.browser(http.MethodPost, "/v1/credential-requests/"+opened.ID+"/approve",
				map[string]any{"approver": person, "code": opened.Code, "scopes": []string{oauthwire.ScopeApprove}})
		}},
		{id: "deny", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const person = "dn-login@example.com"
			recordID, code := b.seedMachineLogin(t, f, person, "dn-login-host", time.Now().Add(time.Hour))
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/deny", map[string]any{"approver": person, "code": code})
		}},
		{id: "dismiss-approver-required", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			recordID := b.seedExpiredRequest(t, f, "CONTRACT_DISMISS_REQUIRED", "ds-required@example.com")
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/dismiss", map[string]any{"approver": ""})
		}},
		{id: "dismiss-not-found", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			b.seedExpiredRequest(t, f, "CONTRACT_DISMISS_NOT_FOUND", "ds-not-found@example.com")
			return b.ui(http.MethodPost, "/v1/credential-requests/"+unknownRecordID+"/dismiss", map[string]any{"approver": "ds-not-found@example.com"})
		}},
		{id: "dismiss-not-approver", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			recordID := b.seedExpiredRequest(t, f, "CONTRACT_DISMISS_NOT_APPROVER", "ds-not-approver@example.com")
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/dismiss", map[string]any{"approver": notTheApprover})
		}},
		{id: "dismiss-record-pending", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const owner = "ds-pending@example.com"
			_, recordID := b.secretRequest(t, "CONTRACT_DISMISS_PENDING", owner, sessionIDs{})
			f.seed(t, "/__fixture/pending", []any{secretRow(owner, recordID)})
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/dismiss", map[string]any{"approver": owner})
		}},
		{id: "dismissed", seed: func(t *testing.T, b *broker, f *fakeSide) call {
			const owner = "ds-done@example.com"
			recordID := b.seedExpiredRequest(t, f, "CONTRACT_DISMISSED", owner)
			return b.ui(http.MethodPost, "/v1/credential-requests/"+recordID+"/dismiss", map[string]any{"approver": owner})
		}},
	}
}

// pendingOf is GET /v1/pending for approver, asking for both states, as Dispatch asks.
func pendingOf(approver string) string {
	return "/v1/pending?approver=" + url.QueryEscape(approver) + "&state=pending&state=expired"
}

// The rows the fake is seeded with, as a harness row writes them: secretRow a secret request's
// pending row, machineLoginRow a machine login's, machineRecord and boxRecord the record a lookup
// answers, signInRow a person's sign-in, grantRow a live grant and credentialRow a live machine
// login.

func secretRow(approver, recordID string) map[string]any {
	return map[string]any{
		"approver": approver, "record_id": recordID, "kind": "agent_secret", "identifiers": []string{"SEEDED_SECRET"},
		"requested_at": "2026-01-01T00:00:00Z", "session": map[string]any{"enrollment": nil, "request": nil},
		"approve_url": "http://broker.example/approve/" + recordID, "state": "pending", "expires_at": seedFuture,
		"dispatch_scopes": nil, "reason": "a row the harness seeds",
	}
}

func machineLoginRow(approver, recordID, host string) map[string]any {
	return map[string]any{
		"approver": approver, "record_id": recordID, "kind": "launcher_credential", "identifiers": []string{host},
		"requested_at": "2026-01-01T00:00:00Z", "session": map[string]any{"enrollment": nil, "request": nil},
		"state": "pending", "expires_at": seedFuture, "dispatch_scopes": nil, "reason": "",
	}
}

func machineRecord(recordID, approver, host, expiresAt string) map[string]any {
	return map[string]any{
		"record_id": recordID, "kind": "launcher_credential", "state": "pending", "approver": approver,
		"machine_account": nil, "thumbprint": nil, "enrollment": nil, "session": map[string]any{"enrollment": nil, "request": nil},
		"identifiers": []string{host}, "service": nil, "dispatch_scopes": nil, "reason": "", "lifetime_seconds": 900,
		"rules_version": "rules-v1", "expires_at": expiresAt, "requested_at": "2026-01-01T00:00:00Z", "decided": nil,
	}
}

func boxRecord(recordID, approver, thumbprint string) map[string]any {
	return map[string]any{
		"record_id": recordID, "kind": wire.KindPersonSignInApprove, "state": "pending", "approver": approver,
		"machine_account": signInMachine, "thumbprint": thumbprint, "enrollment": nil,
		"session": map[string]any{"enrollment": nil, "request": nil}, "identifiers": []string{}, "service": nil,
		"dispatch_scopes": nil, "reason": "", "lifetime_seconds": nil, "rules_version": "", "expires_at": seedFuture,
		"requested_at": "2026-01-01T00:00:00Z", "decided": nil,
	}
}

func signInRow(person, signInID, thumbprint string) map[string]any {
	return map[string]any{
		"person": person, "signin_id": signInID, "machine": signInMachine, "thumbprint": thumbprint,
		"created_at": "2026-01-01T00:00:00Z", "last_used_at": "2026-01-02T00:00:00Z", "approve": false,
	}
}

func grantRow(listedFor string) map[string]any {
	return map[string]any{
		"listedFor": listedFor, "grant_id": "00000000-0000-4000-8000-000000000001", "granted": "approval",
		"record_id": strings.Repeat("a", 64), "names": []string{"SEEDED_SECRET"}, "approver": "ada@example.com",
		"decided_by": "ada@example.com", "expires_at": seedFuture, "created_at": "2026-01-01T00:00:00Z",
		"enrollment": map[string]any{"kind": "session", "runtime_id": "seeded-box:1:2", "operator": listedFor, "slot": nil},
	}
}

func credentialRow(listedFor string, service, subject, person any) map[string]any {
	return map[string]any{
		"listedFor": listedFor, "credential_id": "00000000-0000-4000-8000-000000000002", "host": "seeded-host",
		"service": service, "subject": subject, "person": person, "approved_by": "", "issued_at": "2026-01-01T00:00:00Z",
		"expires_at": seedFuture, "expired": false, "dispatch_scopes": nil, "reason": "",
	}
}

// broker is one real broker of the contract rows (ciphertest.NewRig) and a client of it that makes
// a machine's device login.
type broker struct {
	rig    *ciphertest.Rig
	client *ciphertest.Client
}

func newBroker(t *testing.T, options ...ciphertest.Option) *broker {
	t.Helper()
	rig := ciphertest.NewRig(t, options...)
	client := ciphertest.NewClient(t, rig.URL, strings.TrimPrefix(rig.URL, "http://"))
	client.UIToken, client.DPoP = rig.UIToken, cipherclient.NewDPoPTransport
	return &broker{rig: rig, client: client}
}

// ui is a call of a route Dispatch's server relays, as that server makes it: with the listed
// caller's ServiceAccount token, and body as JSON.
func (b *broker) ui(method, path string, body any) call {
	c := call{method: method, path: path, header: map[string]string{"Authorization": "Bearer " + b.rig.UIToken}}
	if body != nil {
		// Every body a row sends is a map of strings, lists of strings and nil, which marshals.
		encoded, _ := json.Marshal(body)
		c.body, c.header["Content-Type"] = string(encoded), "application/json"
	}
	return c
}

// browser is ui with Dispatch's word that a person signed in to it in a browser made the call
// (wire.HeaderApproverBrowser), which a box-approve record's lookup and decisions take.
func (b *broker) browser(method, path string, body any) call {
	c := b.ui(method, path, body)
	c.header[wire.HeaderApproverBrowser] = "true"
	return c
}

// introspect is the introspection of token, asked as the Envoy listener asks it.
func (b *broker) introspect(token string) call {
	return call{method: http.MethodPost, path: "/v1/oauth/introspect", body: url.Values{"token": {token}}.Encode(), header: map[string]string{
		"Authorization": "Bearer " + b.rig.ListenerToken, "Content-Type": "application/x-www-form-urlencoded",
	}}
}

// sessionIDs are the two session ids a secret request may name: the one its session's enrollment
// stated, and the one the request stated in its body; "" for none.
type sessionIDs struct {
	enrollment, request string
}

// secretRequest has a session of its own ask for the human-tier secret name, which owner owns, so
// its request waits on a record whose approver is owner, and answers the request's and the
// record's ids. Each name is a secret of its own, put in the broker's store here.
func (b *broker) secretRequest(t *testing.T, name, owner string, ids sessionIDs) (requestID, recordID string) {
	t.Helper()
	b.rig.Secrets.Put(policytest.Secret(name, owner, policy.TierHuman, "contract-value"))
	if err := b.rig.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("reload the policy with %s: %v", name, err)
	}
	return b.ask(t, name, "contract-requester@example.com", ids)
}

// ask has a fresh session of operator's ask for name, naming ids, and answers the pending
// request's and its record's ids.
func (b *broker) ask(t *testing.T, name, operator string, ids sessionIDs) (requestID, recordID string) {
	t.Helper()
	enrollmentID, key := b.rig.NewSession(t, operator)
	if ids.enrollment != "" {
		if _, err := b.rig.Store.Pool.Exec(t.Context(), `update enrollments set session_id = $1 where id = $2`, ids.enrollment, enrollmentID); err != nil {
			t.Fatalf("name the enrollment's session %s: %v", ids.enrollment, err)
		}
	}
	signed, err := record.Sign(key, b.rig.URL, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}},
	}, "contract row "+name, "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request for %s: %v", name, err)
	}
	var sessionID any
	if ids.request != "" {
		sessionID = ids.request
	}
	status, body := b.client.Session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": signed, "session_id": sessionID})
	var created struct {
		RequestID string  `json:"request_id"`
		State     string  `json:"state"`
		RecordID  *string `json:"record_id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests for %s = %d %s, want 200 and a pending request on a record", name, status, body)
	}
	return created.RequestID, *created.RecordID
}

// overdue moves request requestID's deadline an hour into the past, as time does, with no sweep
// run, so its record lists as expired.
func (b *broker) overdue(t *testing.T, requestID string) {
	t.Helper()
	if _, err := b.rig.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at = now() - interval '1 hour' where id = $1`, requestID); err != nil {
		t.Fatalf("move request %s past its deadline: %v", requestID, err)
	}
}

// seedExpiredRequest is a secret request of owner's whose deadline passed undecided, on the real
// broker and as the fake's pending row, and answers its record's id.
func (b *broker) seedExpiredRequest(t *testing.T, f *fakeSide, name, owner string) string {
	t.Helper()
	requestID, recordID := b.secretRequest(t, name, owner, sessionIDs{})
	b.overdue(t, requestID)
	row := secretRow(owner, recordID)
	row["state"], row["expires_at"] = "expired", seedPast
	f.seed(t, "/__fixture/pending", []any{row})
	return recordID
}

// deviceLogin is a machine of person's on host logging in through the device grant, as `machine
// login` does, and answers its record's id and the code its machine prints.
func (b *broker) deviceLogin(t *testing.T, person, host string) (recordID, code string) {
	t.Helper()
	code = b.client.DeviceLogin(t, ciphertest.NewSigningKey(t), person, host).UserCode
	if err := b.rig.Store.Pool.QueryRow(t.Context(), `select id from credential_requests where code = $1`, oauth.NormalizeUserCode(code)).Scan(&recordID); err != nil {
		t.Fatalf("read the record of %s's machine login: %v", person, err)
	}
	return recordID, code
}

// machineLogin writes a machine login of person's on host whose deadline is expiresAt, as
// machine.Service.LoginDevice writes one, with no device code beside it, and answers its record's
// id and its code. The record is append-only, so a login past its deadline is written with it
// already past; one written this way spends none of the broker's per-address bucket of device
// logins, which ten logins drain.
func (b *broker) machineLogin(t *testing.T, person, host string, expiresAt time.Time) (recordID, code string) {
	t.Helper()
	signed, err := record.Sign(ciphertest.NewSigningKey(t), b.rig.URL, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: host},
	}, "", person, nil, time.Now())
	if err != nil {
		t.Fatalf("sign %s's machine-login request: %v", person, err)
	}
	if code, err = oauth.NewUserCode(); err != nil {
		t.Fatal(err)
	}
	body := record.Body{
		Request: signed, Approver: person, Enrollment: record.Enrollment{Kind: "-", RuntimeID: "-"},
		LifetimeSeconds: new(900), RulesVersion: "rules-v1", ExpiresAt: expiresAt.UTC().Truncate(time.Second), Code: code,
	}
	if _, err := b.rig.Store.Pool.Exec(t.Context(), `insert into credential_requests (id, body, kind, approver, code, expires_at)
		values ($1, $2, 'launcher_credential', $3, $4, $5)`, body.ID(), body.Canonical(), body.Approver, body.Code, body.ExpiresAt); err != nil {
		t.Fatalf("write %s's machine login: %v", person, err)
	}
	return body.ID(), code
}

// seedMachineLogin is machineLogin on the real broker and the same login on the fake.
func (b *broker) seedMachineLogin(t *testing.T, f *fakeSide, person, host string, expiresAt time.Time) (recordID, code string) {
	t.Helper()
	recordID, code = b.machineLogin(t, person, host, expiresAt)
	f.seed(t, "/__fixture/machine-logins", []any{map[string]any{"code": code, "record": machineRecord(recordID, person, host, expiresAt.UTC().Format(time.RFC3339))}})
	return recordID, code
}

// signIn writes a sign-in of person's on signInMachine with a box key of its own, as the token
// exchange records one, opening its approve request when askApprove, and answers the sign-in's
// id, the key's thumbprint and the request it opened.
func (b *broker) signIn(t *testing.T, person string, askApprove bool) (signInID, thumbprint string, opened *store.ApproveRequest) {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tx, err := b.rig.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	state, err := store.RecordPersonSignIn(ctx, tx, store.SignInTrade{
		Person: person, Thumbprint: thumbprint, MachineAccount: signInMachine,
		Account:    store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "109" + person},
		AskApprove: askApprove, NewCode: oauth.NewUserCode,
	})
	if err != nil {
		t.Fatalf("record %s's sign-in: %v", person, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.rig.Store.Pool.QueryRow(ctx, `select id::text from person_signins where person = $1 and thumbprint = $2`, person, thumbprint).Scan(&signInID); err != nil {
		t.Fatalf("read %s's sign-in: %v", person, err)
	}
	return signInID, thumbprint, state.Request
}

// boxApprove is a box-approve request as seedBoxApprove opened it: its record id and code, and the
// sign-in it changes.
type boxApprove struct {
	store.ApproveRequest
	signInID string
}

// seedBoxApprove opens a box-approve request of person's on the real broker, its sign-in's first
// trade asking for approve, and seeds the fake with the same sign-in and record, under the real
// ids and code.
func (b *broker) seedBoxApprove(t *testing.T, f *fakeSide, person string) boxApprove {
	t.Helper()
	signInID, thumbprint, opened := b.signIn(t, person, true)
	if opened == nil || opened.ID == "" || opened.Code == "" {
		t.Fatalf("%s's sign-in opened no approve request: %+v", person, opened)
	}
	f.seed(t, "/__fixture/signins", []any{signInRow(person, signInID, thumbprint)})
	f.seed(t, "/__fixture/machine-logins", []any{map[string]any{"code": opened.Code, "record": boxRecord(opened.ID, person, thumbprint), "signInId": signInID}})
	return boxApprove{ApproveRequest: *opened, signInID: signInID}
}

// anotherCode is a well-formed confirmation code that is not code.
func anotherCode(t *testing.T, code string) string {
	t.Helper()
	for {
		other, err := oauth.NewUserCode()
		if err != nil {
			t.Fatal(err)
		}
		if other != code {
			return other
		}
	}
}

// automaticGrant is a grant the policy gives at once: the Rig's Operator's own session asking for
// TEST_AUTO_SECRET, an agent-tier secret that person owns.
func (b *broker) automaticGrant(t *testing.T) {
	t.Helper()
	enrollmentID, key := b.rig.NewSession(t, b.rig.Operator)
	b.client.RequestAgentSecret(t, key, enrollmentID, "contract row grants-empty", "TEST_AUTO_SECRET")
}

// approvedGrant is a grant on a session of operator's that a person approved: the session asks for
// TEST_SECRET, human-tier, and its owner, the Rig's Operator, approves it on the broker's page. A
// grant an approval gives lasts until its session ends; it is given an expiry here, so each of the
// list's nullable members has a value, as every seed of a harness row gives one.
func (b *broker) approvedGrant(t *testing.T, operator string) {
	t.Helper()
	requestID, recordID := b.ask(t, "TEST_SECRET", operator, sessionIDs{})
	b.rig.Decide(t, recordID, true)
	if _, err := b.rig.Store.Pool.Exec(t.Context(), `update grants set expires_at = now() + interval '1 hour'
		where request_id = $1 and expires_at is null`, requestID); err != nil {
		t.Fatalf("give the grant of request %s an expiry: %v", requestID, err)
	}
}

// pods logs services in on the real broker with their own ServiceAccount tokens, as a Legion
// daemon and a person's pod do.
func (b *broker) pods(t *testing.T) podclient.Pods {
	return podclient.Pods{T: t, Base: b.rig.URL, Token: func(account, podUID string) string {
		if podUID == "" {
			return b.rig.MintAccountToken(t, account, time.Hour)
		}
		return b.rig.MintAccountPodToken(t, account, podUID, time.Hour)
	}}
}

// trade is one trade at the broker's token endpoint (RFC 8693) as a pod of ExchangeAccount makes
// it, as internal/cipher/ciphertest's tradeAs trades: a session acting for its entry's person. It
// answers the access token and what the broker's introspection reads it back as.
func (b *broker) trade(t *testing.T) (string, oauthwire.Introspection) {
	t.Helper()
	form := url.Values{
		"grant_type":         {cipherclient.GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {b.rig.MintSubjectToken(t, ciphertest.ExchangeAccount, "contract-pod")},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, b.rig.URL+cipherclient.TokenPath, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	proved := &http.Client{Transport: cipherclient.NewDPoPTransport(ciphertest.NewSigningKey(t), http.DefaultTransport)}
	response, err := proved.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", cipherclient.TokenPath, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var traded struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &traded); err != nil || response.StatusCode != http.StatusOK || traded.AccessToken == "" {
		t.Fatalf("the trade = %d %s, want 200 and an access token", response.StatusCode, body)
	}
	return traded.AccessToken, b.rig.Introspect(t, traded.AccessToken)
}

// fakeSide is a fake broker of the test's own, served on a loopback listener of its own
// (testport.ListenLoopback) until the test ends.
type fakeSide struct {
	fake *Fake
	url  string
}

func newFakeSide(t *testing.T) *fakeSide {
	t.Helper()
	fake := New(Config{})
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the fake broker: %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: fake}}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(fake.Close)
	return &fakeSide{fake: fake, url: server.URL}
}

// seed puts body on the fake's control route path, as a harness row's helper does, and fails t
// unless the fake takes it. The row goes on: the broker's answer is still held to its capture,
// which says whether the member the fake refused is still the broker's.
func (f *fakeSide) seed(t *testing.T, path string, body any) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	got := send(t, f.url, call{method: http.MethodPut, path: path, body: string(encoded), header: map[string]string{"Content-Type": "application/json"}})
	if got.status != http.StatusOK || string(bytes.TrimSpace(got.raw)) != `{"ok":true}` {
		t.Errorf("PUT %s on the fake = %d %s, want 200 {\"ok\":true}", path, got.status, got.raw)
	}
}

// bothAnswerOK sends c to the real broker and to the fake, a step a row takes before the request
// it compares, and fails t unless each answers 200.
func bothAnswerOK(t *testing.T, b *broker, f *fakeSide, c call) {
	t.Helper()
	for _, side := range []struct{ name, url string }{{"the broker", b.rig.URL}, {"the fake", f.url}} {
		if got := send(t, side.url, c); got.status != http.StatusOK {
			t.Fatalf("%s %s on %s = %d %s, want 200", c.method, c.path, side.name, got.status, got.raw)
		}
	}
}

// call is one request, sent the same to the real broker and to the fake.
type call struct {
	method, path string
	header       map[string]string
	body         string
}

// answer is one answer: its status, its body as sent, and that body decoded (nil when it is no
// JSON).
type answer struct {
	status int
	raw    []byte
	body   any
	isJSON bool
}

func send(t *testing.T, base string, c call) answer {
	t.Helper()
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), c.method, base+c.path, body)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range c.header {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s%s: %v", c.method, base, c.path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s%s: %v", c.method, base, c.path, err)
	}
	got := answer{status: response.StatusCode, raw: raw}
	got.isJSON = json.Unmarshal(raw, &got.body) == nil
	return got
}

// compareWithTheBroker fails t for each way the fake's answer differs from the real broker's: its
// status, the status fakeAnswers declares for row, its refusal code, and each member, by path,
// that one has and the other has not or that the two give JSON values of different types.
func compareWithTheBroker(t *testing.T, row string, c call, real, fake answer) {
	t.Helper()
	var differences []string
	if real.status != fake.status {
		differences = append(differences, fmt.Sprintf("status: the broker answers %d, the fake %d", real.status, fake.status))
	}
	if declared := declaredStatus(row); declared != fake.status {
		differences = append(differences, fmt.Sprintf("status: fakeAnswers declares %d for %s, the fake answers %d", declared, row, fake.status))
	}
	if !real.isJSON || !fake.isJSON {
		differences = append(differences, fmt.Sprintf("body: the broker's is JSON %t, the fake's is JSON %t", real.isJSON, fake.isJSON))
	} else {
		if realCode, fakeCode := codeOf(real.body), codeOf(fake.body); realCode != fakeCode {
			differences = append(differences, fmt.Sprintf("code: the broker answers %q, the fake %q", realCode, fakeCode))
		}
		differences = append(differences, shapeDifferences("$", real.body, fake.body, "the broker", "the fake")...)
	}
	if len(differences) > 0 {
		t.Errorf("%s %s: the fake answers otherwise than the broker:\n  %s\nthe broker: %d %s\nthe fake:   %d %s",
			c.method, c.path, strings.Join(differences, "\n  "), real.status, bytes.TrimSpace(real.raw), fake.status, bytes.TrimSpace(fake.raw))
	}
}

// declaredStatus is the status fakeAnswers declares for the answer id.
func declaredStatus(id string) int {
	for _, a := range fakeAnswers {
		if a.ID == id {
			return a.Status
		}
	}
	return 0
}

// codeOf is a refusal's code, "" for a body that names none.
func codeOf(body any) string {
	if object, ok := body.(map[string]any); ok {
		if code, ok := object["code"].(string); ok {
			return code
		}
	}
	return ""
}

// shapeDifferences is each member at path or below it that one of a and b has and the other has
// not, or that the two give values of different JSON types, named by its path ($.pending[0].kind),
// and each member of vocabularyMembers whose strings differ. An empty list and one that lists
// something differ. Otherwise each element of one list is held to the other's element at its
// index, or to the other's last element past its end: a list's length is a value, as a string's
// is, so two lists of one shape and of different lengths (the broker's eleven DPoP algorithms and
// the fake's one) differ in nothing.
func shapeDifferences(path string, a, b any, aName, bName string) []string {
	if typeA, typeB := jsonType(a), jsonType(b); typeA != typeB {
		return []string{fmt.Sprintf("%s: %s gives %s, %s gives %s", path, aName, typeA, bName, typeB)}
	}
	var differences []string
	switch a := a.(type) {
	case map[string]any:
		b := b.(map[string]any)
		names := make([]string, 0, len(a)+len(b))
		for name := range a {
			names = append(names, name)
		}
		for name := range b {
			if _, both := a[name]; !both {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			valueA, inA := a[name]
			valueB, inB := b[name]
			switch {
			case !inB:
				differences = append(differences, fmt.Sprintf("%s.%s: %s answers it (%s), %s does not", path, name, aName, jsonType(valueA), bName))
			case !inA:
				differences = append(differences, fmt.Sprintf("%s.%s: %s answers it (%s), %s does not", path, name, bName, jsonType(valueB), aName))
			default:
				differences = append(differences, shapeDifferences(path+"."+name, valueA, valueB, aName, bName)...)
				if slices.Contains(vocabularyMembers, name) && jsonType(valueA) == "a string" && valueA != valueB {
					differences = append(differences, fmt.Sprintf("%s.%s: %s answers %q, %s %q", path, name, aName, valueA, bName, valueB))
				}
			}
		}
	case []any:
		b := b.([]any)
		if (len(a) == 0) != (len(b) == 0) {
			differences = append(differences, fmt.Sprintf("%s: %s lists %d, %s lists %d", path, aName, len(a), bName, len(b)))
			break
		}
		for i := range max(len(a), len(b)) {
			differences = append(differences, shapeDifferences(fmt.Sprintf("%s[%d]", path, i),
				a[min(i, len(a)-1)], b[min(i, len(b)-1)], aName, bName)...)
		}
	}
	return differences
}

// vocabularyMembers are the members whose value is a word of a closed set that a reader branches
// on: a row's or a record's state and kind, a decision's event, and how a grant was granted. Their
// values are held too, so a fake that lists an expired row before a pending one, or answers a
// decided record in another state, differs.
var vocabularyMembers = []string{"state", "kind", "event", "granted"}

// jsonType is the JSON type of a value json.Unmarshal decoded into an any.
func jsonType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case float64:
		return "a number"
	case string:
		return "a string"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", value)
}

// capture is a file of testdata/answers: the real broker's status and its body, normalized.
type capture struct {
	Status int `json:"status"`
	Body   any `json:"body"`
}

// compareWithTheCapture holds the real broker's answer to the capture at path: the same status,
// refusal code and members of the same JSON types, by path. With -update-broker-answers it writes
// the capture from the answer instead.
func compareWithTheCapture(t *testing.T, path string, real answer) {
	t.Helper()
	if !real.isJSON {
		t.Fatalf("the broker's answer is no JSON: %d %s", real.status, real.raw)
	}
	if *updateBrokerAnswers {
		encoded, err := json.MarshalIndent(capture{Status: real.status, Body: normalizeAnswer("", real.body)}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the capture %s (go test ./cipherfake -run '^TestTheFakeAnswersAsTheBrokerDoes$' -update-broker-answers writes it): %v", path, err)
	}
	var captured capture
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatalf("decode the capture %s: %v", path, err)
	}
	var differences []string
	if captured.Status != real.status {
		differences = append(differences, fmt.Sprintf("status: the capture holds %d, the broker answers %d", captured.Status, real.status))
	}
	if capturedCode, realCode := codeOf(captured.Body), codeOf(real.body); capturedCode != realCode {
		differences = append(differences, fmt.Sprintf("code: the capture holds %q, the broker answers %q", capturedCode, realCode))
	}
	differences = append(differences, shapeDifferences("$", captured.Body, real.body, "the capture", "the broker")...)
	if len(differences) > 0 {
		t.Errorf("the broker's answer is not the shape of %s:\n  %s\nthe broker: %d %s", path, strings.Join(differences, "\n  "), real.status, bytes.TrimSpace(real.raw))
	}
}

// The volatile values of a real answer, which normalizeAnswer writes as one fixed value each, so a
// capture written again differs only where a member's name or its JSON type changed.
var (
	loopbackOrigin = regexp.MustCompile(`http://127\.\d+\.\d+\.\d+:\d+`)
	anyUUID        = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	anySHA256      = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	aThumbprint    = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// normalizeAnswer is body with each volatile value replaced, keeping every member and its JSON
// type: the broker's own origin, which the test's server chose, is http://broker.example; a time
// is 2026-01-01T00:00:00Z; a UUID is all zeros, as is a SHA-256 in hex (a record id, a rules
// version); a JWK thumbprint (43 base64url characters) is 43 A's; and a token's exp is
// 1767225600. name is the member value is the value of.
func normalizeAnswer(name string, value any) any {
	switch value := value.(type) {
	case map[string]any:
		normalized := make(map[string]any, len(value))
		for member, inner := range value {
			normalized[member] = normalizeAnswer(member, inner)
		}
		return normalized
	case []any:
		normalized := make([]any, len(value))
		for i, inner := range value {
			normalized[i] = normalizeAnswer(name, inner)
		}
		return normalized
	case float64:
		if name == "exp" {
			return float64(1767225600)
		}
		return value
	case string:
		if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return "2026-01-01T00:00:00Z"
		}
		if aThumbprint.MatchString(value) {
			return strings.Repeat("A", 43)
		}
		value = loopbackOrigin.ReplaceAllString(value, "http://broker.example")
		value = anyUUID.ReplaceAllString(value, "00000000-0000-0000-0000-000000000000")
		return anySHA256.ReplaceAllString(value, strings.Repeat("0", 64))
	}
	return value
}
