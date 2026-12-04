package cipherfake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// The fake's own rows, the ones no real broker handler writes (testdata/answer-inventory.tsv's
// fake-only rows): each is a case below named by its row's id, which drives the fake over HTTP
// into that answer and checks it, and the status fakeAnswers declares for it.

// requireAnswer fails t unless got is answer id's declared status and its body is want, compared
// as JSON.
func requireAnswer(t *testing.T, id string, got answer, want string) {
	t.Helper()
	if declared := declaredStatus(id); declared == 0 || got.status != declared {
		t.Fatalf("%s: status %d, want %d, the status fakeAnswers declares (body %s)", id, got.status, declared, got.raw)
	}
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("%s: the wanted body does not decode: %v", id, err)
	}
	if !got.isJSON || !jsonEqual(got.body, wanted) {
		t.Fatalf("%s: body %s, want %s", id, got.raw, want)
	}
}

func jsonEqual(a, b any) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}

// put sends body to the fake's control route path, as e2e/fake-broker-helpers.ts sends it.
func (f *fakeSide) put(t *testing.T, path, body string) answer {
	t.Helper()
	return send(t, f.url, call{method: http.MethodPut, path: path, body: body, header: map[string]string{"Content-Type": "application/json"}})
}

func (f *fakeSide) get(t *testing.T, path string) answer {
	t.Helper()
	return send(t, f.url, call{method: http.MethodGet, path: path})
}

func (f *fakeSide) post(t *testing.T, path, body string, header map[string]string) answer {
	t.Helper()
	return send(t, f.url, call{method: http.MethodPost, path: path, body: body, header: header})
}

// mustSeed puts body and fails t unless the fake takes it.
func (f *fakeSide) mustSeed(t *testing.T, path, body string) {
	t.Helper()
	if got := f.put(t, path, body); got.status != http.StatusOK {
		t.Fatalf("PUT %s = %d %s, want 200", path, got.status, got.raw)
	}
}

// The fixture bodies of the cases below, as a harness row writes them.
const (
	seededPendingRow = `{"approver":"ada@example.com","record_id":"rec-1","kind":"agent_secret","identifiers":["DEEL_API_KEY"],` +
		`"requested_at":"2026-01-01T00:00:00Z","session":{"enrollment":null,"request":null},"approve_url":"https://broker.example/approve/rec-1",` +
		`"state":"pending","expires_at":"2099-01-01T00:00:00Z","dispatch_scopes":null,"reason":"deploy"}`
	seededExpiredRow = `{"approver":"ada@example.com","record_id":"rec-2","kind":"agent_secret","identifiers":["DEEL_API_KEY"],` +
		`"requested_at":"2026-01-01T00:00:00Z","session":{"enrollment":null,"request":null},"approve_url":"https://broker.example/approve/rec-2",` +
		`"state":"expired","expires_at":"2020-01-01T00:00:00Z","dispatch_scopes":null,"reason":"deploy"}`
	seededGrant = `{"listedFor":"grace@example.com","grant_id":"00000000-0000-4000-8000-000000000001","granted":"approval","record_id":"rec-1",` +
		`"enrollment":{"kind":"session","runtime_id":"box:1:2","operator":"grace@example.com","slot":null},"names":["DEEL_API_KEY"],` +
		`"approver":"ada@example.com","decided_by":"judge:model","expires_at":"2099-01-01T00:00:00Z","created_at":"2026-01-01T00:00:00Z"}`
	seededCredential = `{"listedFor":"ada@example.com","credential_id":"00000000-0000-4000-8000-000000000002","host":"ada-box","service":null,` +
		`"subject":null,"person":null,"approved_by":"ada@example.com","issued_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z",` +
		`"expired":false,"dispatch_scopes":null,"reason":"laptop"}`
	seededSignIn = `{"person":"ada@example.com","signin_id":"00000000-0000-4000-8000-000000000003","machine":"fleet@example.iam.gserviceaccount.com",` +
		`"thumbprint":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","created_at":"2026-01-01T00:00:00Z","last_used_at":"2026-01-02T00:00:00Z","approve":false}`
	seededLoginRecord = `{"record_id":"rec-login","kind":"launcher_credential","state":"pending","approver":"ada@example.com","machine_account":null,` +
		`"thumbprint":null,"enrollment":null,"session":{"enrollment":null,"request":null},"identifiers":["ada-box"],"service":null,` +
		`"dispatch_scopes":null,"reason":"","lifetime_seconds":900,"rules_version":"v1","expires_at":"2099-01-01T00:00:00Z",` +
		`"requested_at":"2026-01-01T00:00:00Z","decided":null}`
	seededBoxRecord = `{"record_id":"rec-box","kind":"person_signin_approve","state":"pending","approver":"ada@example.com",` +
		`"machine_account":"fleet@example.iam.gserviceaccount.com","thumbprint":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","enrollment":null,` +
		`"session":{"enrollment":null,"request":null},"identifiers":[],"service":null,"dispatch_scopes":null,"reason":"",` +
		`"lifetime_seconds":null,"rules_version":"","expires_at":"2099-01-01T00:00:00Z","requested_at":"2026-01-01T00:00:00Z","decided":null}`
	seededMachineLogins = `[{"code":"ABCD-EFGH","record":` + seededLoginRecord + `},` +
		`{"code":"JKLM-NPQR","record":` + seededBoxRecord + `,"signInId":"00000000-0000-4000-8000-000000000003"}]`
)

// TestTheFakeListsARowSeededWithNoStateAsPending: a pending row seeded with neither state nor
// expires_at, as a broker from before records had a state sent one, is listed as pending with
// neither member, under ?state=pending and under no ?state= at all, and not under ?state=expired.
func TestTheFakeListsARowSeededWithNoStateAsPending(t *testing.T) {
	t.Parallel()
	t.Run("pending-no-state", func(t *testing.T) {
		f := newFakeSide(t)
		f.mustSeed(t, "/__fixture/pending", `[{"approver":"ada@example.com","record_id":"rec-old","kind":"agent_secret",`+
			`"identifiers":["DEEL_API_KEY"],"requested_at":"2026-01-01T00:00:00Z","session":{"enrollment":null,"request":null},`+
			`"dispatch_scopes":null,"reason":""}]`)
		want := `{"pending":[{"record_id":"rec-old","kind":"agent_secret","identifiers":["DEEL_API_KEY"],"requested_at":"2026-01-01T00:00:00Z",` +
			`"session":{"request":null,"enrollment":null},"dispatch_scopes":null,"reason":""}]}`
		for _, query := range []string{"&state=pending&state=expired", "&state=pending", ""} {
			requireAnswer(t, "pending-no-state", f.get(t, "/v1/pending?approver=ada%40example.com"+query), want)
		}
		requireAnswer(t, "pending-empty", f.get(t, "/v1/pending?approver=ada%40example.com&state=expired"), `{"pending":[]}`)
	})
}

// TestEachSeedReplacesItsRowsAndAnswersOK: each seeding control route answers {ok: true} and
// replaces the rows it seeds wholesale, which its product route then lists, each without the
// fixture's own member (approver, listedFor, person).
func TestEachSeedReplacesItsRowsAndAnswersOK(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id, path, seed, read, want string
	}{
		{"control-put-pending", "/__fixture/pending", `[` + seededExpiredRow + `,` + seededPendingRow + `]`,
			"/v1/pending?approver=ada%40example.com&state=pending&state=expired",
			`{"pending":[` + strings.Replace(seededPendingRow, `"approver":"ada@example.com",`, "", 1) + `,` +
				strings.Replace(seededExpiredRow, `"approver":"ada@example.com",`, "", 1) + `]}`},
		{"control-put-grants", "/__fixture/grants", `[` + seededGrant + `]`, "/v1/grants?approver=grace%40example.com",
			`{"grants":[` + strings.Replace(seededGrant, `"listedFor":"grace@example.com",`, "", 1) + `]}`},
		{"control-put-launcher-credentials", "/__fixture/launcher-credentials", `[` + seededCredential + `]`,
			"/v1/launcher-credentials?approver=ada%40example.com",
			`{"credentials":[` + strings.Replace(seededCredential, `"listedFor":"ada@example.com",`, "", 1) + `]}`},
		{"control-put-signins", "/__fixture/signins", `[` + seededSignIn + `]`, "/v1/person-signins?person=ada%40example.com",
			`{"signins":[` + strings.Replace(seededSignIn, `"person":"ada@example.com",`, "", 1) + `]}`},
	} {
		t.Run(c.id, func(t *testing.T) {
			f := newFakeSide(t)
			f.mustSeed(t, c.path, `[]`)
			requireAnswer(t, c.id, f.put(t, c.path, c.seed), `{"ok":true}`)
			if got := f.get(t, c.read); got.status != http.StatusOK || !jsonEqual(got.body, decoded(t, c.want)) {
				t.Fatalf("GET %s after the seed = %d %s, want 200 %s", c.read, got.status, got.raw, c.want)
			}
			requireAnswer(t, c.id, f.put(t, c.path, `[]`), `{"ok":true}`)
			if got := f.get(t, c.read); strings.Contains(string(got.raw), "00000000-0000-4000-8000") || strings.Contains(string(got.raw), "rec-") {
				t.Fatalf("GET %s after seeding none = %s, want the seeded rows gone", c.read, got.raw)
			}
		})
	}
	t.Run("control-put-machine-logins", func(t *testing.T) {
		f := newFakeSide(t)
		requireAnswer(t, "control-put-machine-logins", f.put(t, "/__fixture/machine-logins", seededMachineLogins), `{"ok":true}`)
		// A person types the code in any case and with spaces for its hyphen.
		requireAnswer(t, "lookup-machine-login-pending", f.post(t, "/v1/machine-logins/lookup", `{"code":"abcd efgh"}`, nil), seededLoginRecord)
		requireAnswer(t, "control-put-machine-logins", f.put(t, "/__fixture/machine-logins", `[]`), `{"ok":true}`)
		requireAnswer(t, "lookup-no-such-code", f.post(t, "/v1/machine-logins/lookup", `{"code":"ABCD-EFGH"}`, nil),
			`{"code":"NO_SUCH_CODE","error":"no pending machine login has this code"}`)
	})
	t.Run("seeding the pending rows again forgets their dismissals", func(t *testing.T) {
		f := newFakeSide(t)
		f.mustSeed(t, "/__fixture/pending", `[`+seededExpiredRow+`]`)
		first := f.post(t, "/v1/credential-requests/rec-2/dismiss", `{"approver":"ada@example.com"}`, nil)
		if first.status != http.StatusOK {
			t.Fatalf("dismiss = %d %s, want 200", first.status, first.raw)
		}
		requireAnswer(t, "pending-empty", f.get(t, "/v1/pending?approver=ada%40example.com"), `{"pending":[]}`)
		again := f.post(t, "/v1/credential-requests/rec-2/dismiss", `{"approver":"grace@example.com"}`, nil)
		if again.status != http.StatusForbidden {
			t.Fatalf("a second dismissal by another login = %d %s, want 403: the record's approver alone dismisses it", again.status, again.raw)
		}
		repeat := f.post(t, "/v1/credential-requests/rec-2/dismiss", `{"approver":"ada@example.com"}`, nil)
		if !jsonEqual(repeat.body, first.body) {
			t.Fatalf("a second dismissal = %s, want the first one's values %s", repeat.raw, first.raw)
		}
		f.mustSeed(t, "/__fixture/pending", `[`+seededExpiredRow+`]`)
		if got := f.get(t, "/v1/pending?approver=ada%40example.com&state=expired"); !strings.Contains(string(got.raw), `"rec-2"`) {
			t.Fatalf("the reseeded row is not listed: %s", got.raw)
		}
	})
}

func decoded(t *testing.T, body string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

// TestTheDeviceGrantRouteTurnsTheMetadatasDeviceGrantOnAndOff: PUT /__fixture/device-grant
// {served} answers {ok: true}, and the RFC 8414 document at the fake's own origin names the device
// grant, its endpoint and the machine scope while it is served, and none of them once it is not.
func TestTheDeviceGrantRouteTurnsTheMetadatasDeviceGrantOnAndOff(t *testing.T) {
	t.Parallel()
	t.Run("control-put-device-grant", func(t *testing.T) {
		f := newFakeSide(t)
		served := `{"issuer":"` + f.url + `","token_endpoint":"` + f.url + `/v1/oauth/token",` +
			`"device_authorization_endpoint":"` + f.url + `/v1/oauth/device_authorization",` +
			`"introspection_endpoint":"` + f.url + `/v1/oauth/introspect","revocation_endpoint":"` + f.url + `/v1/oauth/revoke",` +
			`"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:token-exchange","urn:ietf:params:oauth:grant-type:device_code"],` +
			`"scopes_supported":["machine"],"response_types_supported":[],"token_endpoint_auth_methods_supported":["none"],` +
			`"dpop_signing_alg_values_supported":["ES256"],"subject_token_types_supported":["urn:ietf:params:oauth:token-type:access_token"]}`
		notServed := `{"issuer":"` + f.url + `","token_endpoint":"` + f.url + `/v1/oauth/token",` +
			`"introspection_endpoint":"` + f.url + `/v1/oauth/introspect","revocation_endpoint":"` + f.url + `/v1/oauth/revoke",` +
			`"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:token-exchange"],` +
			`"response_types_supported":[],"token_endpoint_auth_methods_supported":["none"],` +
			`"dpop_signing_alg_values_supported":["ES256"],"subject_token_types_supported":["urn:ietf:params:oauth:token-type:access_token"]}`
		const metadata = "/.well-known/oauth-authorization-server"
		requireAnswer(t, "metadata-device-grant", f.get(t, metadata), served)
		requireAnswer(t, "control-put-device-grant", f.put(t, "/__fixture/device-grant", `{"served":false}`), `{"ok":true}`)
		requireAnswer(t, "metadata-no-device-grant", f.get(t, metadata), notServed)
		requireAnswer(t, "control-put-device-grant", f.put(t, "/__fixture/device-grant", `{"served":true}`), `{"ok":true}`)
		requireAnswer(t, "metadata-device-grant", f.get(t, metadata), served)
	})
}

// TestResetForgetsEverySeedEveryDecisionAndEveryToken: PUT /__fixture/reset, with the {} the
// harness sends or with no body, answers {ok: true} and leaves the fake as New made it: every list
// empty, the decisions log empty, the device grant served, and no token KnowToken told it.
func TestResetForgetsEverySeedEveryDecisionAndEveryToken(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"the {} the harness sends": `{}`, "no body": ``} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSide(t)
			f.mustSeed(t, "/__fixture/pending", `[`+seededPendingRow+`]`)
			f.mustSeed(t, "/__fixture/grants", `[`+seededGrant+`]`)
			f.mustSeed(t, "/__fixture/launcher-credentials", `[`+seededCredential+`]`)
			f.mustSeed(t, "/__fixture/signins", `[`+seededSignIn+`]`)
			f.mustSeed(t, "/__fixture/machine-logins", seededMachineLogins)
			f.mustSeed(t, "/__fixture/device-grant", `{"served":false}`)
			f.post(t, "/v1/credential-requests/rec-login/deny", `{"approver":"ada@example.com"}`, nil)
			f.fake.KnowToken("known-token", oauthwire.Introspection{Active: true, Session: "s"})

			requireAnswer(t, "control-put-reset", f.put(t, "/__fixture/reset", body), `{"ok":true}`)

			requireAnswer(t, "pending-empty", f.get(t, "/v1/pending?approver=ada%40example.com"), `{"pending":[]}`)
			requireAnswer(t, "grants-empty", f.get(t, "/v1/grants?approver=grace%40example.com"), `{"grants":[]}`)
			requireAnswer(t, "launcher-credentials-empty", f.get(t, "/v1/launcher-credentials?approver=ada%40example.com"), `{"credentials":[]}`)
			requireAnswer(t, "person-signins-empty", f.get(t, "/v1/person-signins?person=ada%40example.com"), `{"signins":[]}`)
			requireAnswer(t, "lookup-no-such-code", f.post(t, "/v1/machine-logins/lookup", `{"code":"ABCD-EFGH"}`, nil),
				`{"code":"NO_SUCH_CODE","error":"no pending machine login has this code"}`)
			requireAnswer(t, "control-get-decisions-empty", f.get(t, "/__fixture/decisions"), `[]`)
			requireAnswer(t, "introspect-inactive", f.post(t, "/v1/oauth/introspect", "token=known-token", nil), `{"active":false}`)
			if got := f.get(t, "/.well-known/oauth-authorization-server"); !strings.Contains(string(got.raw), "device_authorization_endpoint") {
				t.Fatalf("the metadata after a reset = %s, want the device grant served again", got.raw)
			}
		})
	}
}

// TestTheDecisionsLogHoldsEachDecisionAsSent: GET /__fixture/decisions lists each approve and deny
// of a seeded record in the order it came, the refused ones too, each {action, browserHeader,
// recordId, scopes}: the browser header's value or null, and the body's scopes or null. A decision
// of a record the fake does not hold is refused before anything is logged.
func TestTheDecisionsLogHoldsEachDecisionAsSent(t *testing.T) {
	t.Parallel()
	browser := map[string]string{wire.HeaderApproverBrowser: "true"}
	for _, c := range []struct {
		id, path, body string
		header         map[string]string
		answer, logged string
	}{
		{id: "control-get-decisions-plain", path: "/v1/credential-requests/rec-login/approve", body: `{"approver":"ada@example.com","code":"ABCD-EFGH"}`,
			answer: `{"credential_id":"cred-rec-login","state":"approved"}`,
			logged: `[{"action":"approve","browserHeader":null,"recordId":"rec-login","scopes":null}]`},
		{id: "control-get-decisions-browser-and-scopes", path: "/v1/credential-requests/rec-box/approve", header: browser,
			body: `{"approver":"ada@example.com","code":"JKLM-NPQR","scopes":["approve"]}`, answer: `{"credential_id":null,"state":"approved"}`,
			logged: `[{"action":"approve","browserHeader":"true","recordId":"rec-box","scopes":["approve"]}]`},
		{id: "control-get-decisions-browser-only", path: "/v1/credential-requests/rec-box/approve", header: browser,
			body:   `{"approver":"ada@example.com","code":"JKLM-NPQR"}`,
			answer: `{"code":"SCOPES_REQUIRED","error":"a box-approve approval requires scopes: [\"approve\"]"}`,
			logged: `[{"action":"approve","browserHeader":"true","recordId":"rec-box","scopes":null}]`},
		{id: "control-get-decisions-scopes-only", path: "/v1/credential-requests/rec-box/deny",
			body:   `{"approver":"ada@example.com","code":"JKLM-NPQR","scopes":[]}`,
			answer: `{"code":"BROWSER_SIGN_IN_REQUIRED","error":"sign in to Dispatch in your browser"}`,
			logged: `[{"action":"deny","browserHeader":null,"recordId":"rec-box","scopes":[]}]`},
	} {
		t.Run(c.id, func(t *testing.T) {
			f := newFakeSide(t)
			f.mustSeed(t, "/__fixture/signins", `[`+seededSignIn+`]`)
			f.mustSeed(t, "/__fixture/machine-logins", seededMachineLogins)
			requireAnswer(t, "control-get-decisions-empty", f.get(t, "/__fixture/decisions"), `[]`)
			if got := f.post(t, "/v1/credential-requests/rec-unknown/approve", `{"approver":"ada@example.com"}`, c.header); got.status != http.StatusNotFound {
				t.Fatalf("approve an unknown record = %d %s, want 404", got.status, got.raw)
			}
			if got := f.post(t, c.path, c.body, c.header); !got.isJSON || !jsonEqual(got.body, decoded(t, c.answer)) {
				t.Fatalf("POST %s = %d %s, want %s", c.path, got.status, got.raw, c.answer)
			}
			requireAnswer(t, c.id, f.get(t, "/__fixture/decisions"), c.logged)
		})
	}
}

// TestHealthzAnswersEveryMethod: /healthz, the harness's readiness probe, answers {ok: true} to
// any method.
func TestHealthzAnswersEveryMethod(t *testing.T) {
	t.Parallel()
	t.Run("healthz", func(t *testing.T) {
		f := newFakeSide(t)
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
			got := send(t, f.url, call{method: method, path: "/healthz"})
			if method == http.MethodHead {
				if got.status != http.StatusOK {
					t.Fatalf("HEAD /healthz = %d, want 200", got.status)
				}
				continue
			}
			requireAnswer(t, "healthz", got, `{"ok":true}`)
		}
	})
}

// TestEveryOtherRouteIsTheFakesNotFound: any path the fake does not serve, and a served path
// under another method, answers 404 {code: NOT_FOUND, error: "not found"}, among them an action
// of a credential request other than approve, deny and dismiss, and a sign-in's path without
// /revoke.
func TestEveryOtherRouteIsTheFakesNotFound(t *testing.T) {
	t.Parallel()
	t.Run("catch-all-404", func(t *testing.T) {
		f := newFakeSide(t)
		for _, c := range []call{
			{method: http.MethodGet, path: "/v1/no-such-route"},
			{method: http.MethodPost, path: "/v1/pending"},
			{method: http.MethodPut, path: "/v1/grants"},
			{method: http.MethodPost, path: "/v1/credential-requests/rec-1/cancel", body: `{}`},
			{method: http.MethodPost, path: "/v1/credential-requests/rec-1", body: `{}`},
			{method: http.MethodPost, path: "/v1/person-signins/" + unknownSignInID, body: `{}`},
			{method: http.MethodGet, path: "/__fixture/pending"},
			{method: http.MethodPost, path: "/__fixture/reset", body: `{}`},
			{method: http.MethodPut, path: "/__fixture/no-such-fixture", body: `{}`},
		} {
			requireAnswer(t, "catch-all-404", send(t, f.url, c), `{"code":"NOT_FOUND","error":"not found"}`)
		}
	})
}

// TestEveryControlBodyRefusesWhatItDoesNotKnow: each control route that takes a body refuses, 400
// INVALID_FIXTURE, a member it does not know, at any depth, naming the member, and a body that is
// not JSON, or holds a second value; the state the fake held before stays as it was.
func TestEveryControlBodyRefusesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	t.Run("control-invalid-body", func(t *testing.T) {
		f := newFakeSide(t)
		f.mustSeed(t, "/__fixture/pending", `[`+seededPendingRow+`]`)
		for _, c := range []struct{ path, body, member string }{
			{"/__fixture/pending", `[{"approver":"ada@example.com","approverr":"ada@example.com"}]`, "approverr"},
			{"/__fixture/pending", `[{"approver":"ada@example.com","session":{"enrollment":null,"requested":"s"}}]`, "requested"},
			{"/__fixture/grants", `[{"listedFor":"ada@example.com","listed_for":"ada@example.com"}]`, "listed_for"},
			{"/__fixture/launcher-credentials", `[{"listedFor":"ada@example.com","credentialId":"c"}]`, "credentialId"},
			{"/__fixture/machine-logins", `[{"code":"ABCD-EFGH","record":{"record_id":"r","recordId":"r"}}]`, "recordId"},
			{"/__fixture/machine-logins", `[{"code":"ABCD-EFGH","sign_in_id":"s"}]`, "sign_in_id"},
			{"/__fixture/signins", `[{"person":"ada@example.com","signinId":"s"}]`, "signinId"},
			{"/__fixture/device-grant", `{"served":false,"device_grant":false}`, "device_grant"},
			{"/__fixture/reset", `{"everything":true}`, "everything"},
		} {
			got := f.put(t, c.path, c.body)
			refusal, _ := got.body.(map[string]any)
			message, _ := refusal["error"].(string)
			if got.status != declaredStatus("control-invalid-body") || refusal["code"] != "INVALID_FIXTURE" || !strings.Contains(message, `"`+c.member+`"`) ||
				!strings.Contains(message, c.path) || len(refusal) != 2 {
				t.Errorf("PUT %s %s = %d %s, want 400 {code: INVALID_FIXTURE, error} naming the route and the member %q", c.path, c.body, got.status, got.raw, c.member)
			}
		}
		for _, c := range []struct{ path, body string }{
			{"/__fixture/pending", `not json`},
			{"/__fixture/pending", `{"approver":"ada@example.com"}`},
			{"/__fixture/grants", `[] []`},
			{"/__fixture/device-grant", `{"served":"yes"}`},
			{"/__fixture/signins", ``},
		} {
			got := f.put(t, c.path, c.body)
			if refusal, _ := got.body.(map[string]any); got.status != http.StatusBadRequest || refusal["code"] != "INVALID_FIXTURE" {
				t.Errorf("PUT %s %q = %d %s, want 400 INVALID_FIXTURE", c.path, c.body, got.status, got.raw)
			}
		}
		if got := f.get(t, "/v1/pending?approver=ada%40example.com"); !strings.Contains(string(got.raw), `"rec-1"`) {
			t.Fatalf("the pending rows after the refused bodies = %s, want the row seeded before them", got.raw)
		}
	})
}

// TestTokenMintsWhatTheFakeIntrospects: a token Token mints answers, at POST /v1/oauth/introspect,
// the introspection it carries, as e2e/fake-broker-token.ts's fakeBrokerToken minted it (base64url
// JSON with no padding, which the fake also takes padded); a token KnowToken told answers what it
// was told; any other token, one that does not decode, and one carrying a member the broker's
// answer does not have answer {active: false} alone.
func TestTokenMintsWhatTheFakeIntrospects(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t)
	carried := oauthwire.Introspection{
		Active: true, ClientID: oauthwire.ExchangeClientID, ExpiresAt: 4102444800, Thumbprint: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"EXAMPLE"}, Session: "ada-session",
	}
	const carriedJSON = `{"active":true,"session":"ada-session","person":"ada@example.com","project_scope":"person","projects":["EXAMPLE"],` +
		`"exp":4102444800,"client_id":"dispatch-token-exchange","jkt":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`
	token := Token(carried)
	if !strings.HasPrefix(token, TokenPrefix) || strings.ContainsAny(token, "=+/") {
		t.Fatalf("Token = %q, want %s and base64url with no padding", token, TokenPrefix)
	}
	introspect := func(token string) answer {
		return f.post(t, "/v1/oauth/introspect", "token="+strings.NewReplacer("=", "%3D").Replace(token), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	}
	t.Run("introspect-active", func(t *testing.T) {
		requireAnswer(t, "introspect-active", introspect(token), carriedJSON)
		// fake-broker-token.ts's Buffer decoding takes padding, and so does the fake.
		requireAnswer(t, "introspect-active", introspect(token+strings.Repeat("=", (4-len(strings.TrimPrefix(token, TokenPrefix))%4)%4)), carriedJSON)
		told := oauthwire.Introspection{Active: true, Session: "told-session"}
		f.fake.KnowToken("an-opaque-token", told)
		requireAnswer(t, "introspect-active", introspect("an-opaque-token"), `{"active":true,"session":"told-session"}`)
	})
	t.Run("introspect-inactive", func(t *testing.T) {
		for _, other := range []string{
			"",
			"not-a-token-of-the-fake",
			TokenPrefix + "!!!",
			TokenPrefix + "eyJhY3RpdmUiOnRydWUsInNlc3Npb25faWQiOiJ4In0", // {"active":true,"session_id":"x"}
			TokenPrefix + "W10", // []
		} {
			requireAnswer(t, "introspect-inactive", introspect(other), `{"active":false}`)
		}
	})
}

// TestAMachineLoginExpiresByTheFakesClock: a machine login nobody decided reads as expired once the
// fake's clock (Config.Now) passes its expires_at, and is then refused both decisions, 409
// RECORD_TERMINAL; before that it reads pending.
func TestAMachineLoginExpiresByTheFakesClock(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	now := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).Add(-time.Minute)
	fake := New(Config{Now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }})
	serve := func(method, path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		fake.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader(body)))
		return recorder
	}
	if got := serve(http.MethodPut, "/__fixture/machine-logins", seededMachineLogins); got.Code != http.StatusOK {
		t.Fatalf("seed = %d %s", got.Code, got.Body)
	}
	if got := serve(http.MethodPost, "/v1/machine-logins/lookup", `{"code":"ABCD-EFGH"}`); !strings.Contains(got.Body.String(), `"state":"pending"`) {
		t.Fatalf("lookup before the deadline = %s, want pending", got.Body)
	}
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	if got := serve(http.MethodPost, "/v1/machine-logins/lookup", `{"code":"ABCD-EFGH"}`); !strings.Contains(got.Body.String(), `"state":"expired"`) {
		t.Fatalf("lookup at the deadline = %s, want expired", got.Body)
	}
	for _, action := range []string{"approve", "deny"} {
		got := serve(http.MethodPost, "/v1/credential-requests/rec-login/"+action, `{"approver":"ada@example.com","code":"ABCD-EFGH"}`)
		if got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "RECORD_TERMINAL") {
			t.Fatalf("%s at the deadline = %d %s, want 409 RECORD_TERMINAL", action, got.Code, got.Body)
		}
	}
	fake.Close()
	fake.Close()
}
