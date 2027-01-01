package api_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const (
	signInAda        = "ada@example.com"
	signInGrace      = "grace@example.com"
	adaBoxOne        = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	adaBoxTwo        = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	graceBox         = "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
	signInFleetOne   = "example-fleet@example-project.iam.gserviceaccount.com"
	signInFleetTwo   = "example-pool@example-project.iam.gserviceaccount.com"
	unknownSignInID  = "00000000-0000-4000-8000-000000000000"
	notAUUIDSignInID = "not-a-uuid"
)

type wirePersonSignIn struct {
	SignInID   string    `json:"signin_id"`
	Machine    string    `json:"machine"`
	Thumbprint string    `json:"thumbprint"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	Approve    *bool     `json:"approve"`
}

func (ts *testServer) signIn(t *testing.T, person, thumbprint, machine string) {
	t.Helper()
	ts.signInAs(t, person, thumbprint, machine, accountOf(person))
}

func (ts *testServer) signInAs(t *testing.T, person, thumbprint, machine string, account store.IssuerSubject) {
	t.Helper()
	ctx := context.Background()
	tx, err := ts.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := store.RecordPersonSignIn(ctx, tx, store.SignInTrade{
		Person: person, Thumbprint: thumbprint, MachineAccount: machine, Account: account, EndUnrecorded: true,
	}); err != nil {
		t.Fatalf("record the sign-in of %s on %s: %v", person, machine, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func (ts *testServer) personSignIns(t *testing.T, person string) []wirePersonSignIn {
	t.Helper()
	status, body := ts.ui(t, http.MethodGet, "/v1/person-signins?person="+url.QueryEscape(person), nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/person-signins?person=%s = %d: %s", person, status, body)
	}
	return decode[struct {
		SignIns []wirePersonSignIn `json:"signins"`
	}](t, body).SignIns
}

// If this test fails because it is brittle, delete it.
func TestThePersonSignInsListIsThatPersonsLiveSignIns(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	opened := ts.openBoxApprove(t, adaBoxOne, false)
	ctx := t.Context()
	tx, err := ts.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := store.DecideSignInApproveTx(ctx, tx, opened.ID, signInAda, opened.Code, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ts.signIn(t, signInAda, adaBoxTwo, signInFleetTwo)
	ts.signIn(t, signInGrace, graceBox, signInFleetOne)

	rows := ts.personSignIns(t, signInAda)
	if len(rows) != 2 {
		t.Fatalf("GET /v1/person-signins = %+v, want the two boxes %s signed in on", rows, signInAda)
	}
	byKey := map[string]wirePersonSignIn{}
	for _, row := range rows {
		byKey[row.Thumbprint] = row
	}
	for thumbprint, machine := range map[string]string{adaBoxOne: signInFleetOne, adaBoxTwo: signInFleetTwo} {
		row, listed := byKey[thumbprint]
		if !listed {
			t.Fatalf("the list %+v carries no sign-in on %s", rows, thumbprint)
		}
		if row.Machine != machine {
			t.Errorf("the sign-in on %s names the machine %s, want %s", thumbprint, row.Machine, machine)
		}
		if row.SignInID == "" || row.CreatedAt.IsZero() || row.LastUsedAt.IsZero() {
			t.Errorf("the sign-in on %s = %+v, want an id and both times", thumbprint, row)
		}
		if want := thumbprint == adaBoxOne; row.Approve == nil || *row.Approve != want {
			t.Errorf("the sign-in on %s = %+v; want approve: %t", thumbprint, row, want)
		}
	}
	if grace := ts.personSignIns(t, signInGrace); len(grace) != 1 || grace[0].Thumbprint != graceBox {
		t.Fatalf("GET /v1/person-signins for %s = %+v, want their one sign-in and nobody else's", signInGrace, grace)
	}
	if upper := ts.personSignIns(t, "Ada@Example.com"); len(upper) != 2 {
		t.Fatalf("GET /v1/person-signins for the address in capitals = %+v, want the same two sign-ins", upper)
	}
	if spaced := ts.personSignIns(t, " Ada@Example.com\t"); len(spaced) != 2 {
		t.Fatalf("GET /v1/person-signins for the address with space around it = %+v, want the same two sign-ins", spaced)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestRevokingASignInEndsItAndLeavesThePersonsOthers(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServer(t)
	ts.signIn(t, signInAda, adaBoxOne, signInFleetOne)
	ts.signIn(t, signInAda, adaBoxTwo, signInFleetTwo)
	ts.signIn(t, signInGrace, graceBox, signInFleetOne)
	var target string
	for _, row := range ts.personSignIns(t, signInAda) {
		if row.Thumbprint == adaBoxOne {
			target = row.SignInID
		}
	}
	if target == "" {
		t.Fatal("the list carries no sign-in to revoke")
	}

	for i := range 2 {
		status, body := ts.ui(t, http.MethodPost, "/v1/person-signins/"+target+"/revoke", map[string]any{"person": signInAda})
		if status != http.StatusOK {
			t.Fatalf("revoke %d = %d: %s", i, status, body)
		}
		answer := decode[struct {
			State       string `json:"state"`
			TokensEnded int    `json:"tokens_ended"`
		}](t, body)
		if answer.State != "revoked" || answer.TokensEnded != 0 {
			t.Fatalf("revoke %d answered %+v, want revoked with no token ended: nothing was minted under it", i, answer)
		}
	}
	theirs := ts.personSignIns(t, signInGrace)[0].SignInID
	if status, body := ts.ui(t, http.MethodPost, "/v1/person-signins/"+theirs+"/revoke", map[string]any{"person": signInAda}); status != http.StatusNotFound || strings.Contains(string(body), graceBox) {
		t.Fatalf("%s's revoke of %s's sign-in = %d: %s, want 404 naming no key", signInAda, signInGrace, status, body)
	}
	logged := loggedAs(capture, "person sign-in revoked")
	if len(logged) != 2 || logged[0]["thumbprint"] != adaBoxOne || logged[1]["thumbprint"] != adaBoxOne {
		t.Errorf("the revoke, its repeat and the refused one logged %v, want two lines, each with the thumbprint %s", logged, adaBoxOne)
	}
	left := ts.personSignIns(t, signInAda)
	if len(left) != 1 || left[0].Thumbprint != adaBoxTwo {
		t.Fatalf("after the revoke %s holds %+v, want their other box alone", signInAda, left)
	}
	if grace := ts.personSignIns(t, signInGrace); len(grace) != 1 {
		t.Fatalf("after the revoke %s holds %+v, want their sign-in untouched", signInGrace, grace)
	}
}

func TestThePersonSignInRoutesRefuseWhatTheyCannot(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	ts.signIn(t, signInGrace, graceBox, signInFleetOne)
	theirs := ts.personSignIns(t, signInGrace)[0].SignInID

	for _, c := range []struct {
		name   string
		method string
		path   string
		body   any
		status int
		code   string
	}{
		{name: "a list naming no person", method: http.MethodGet, path: "/v1/person-signins",
			status: http.StatusBadRequest, code: "PERSON_REQUIRED"},
		{name: "a list naming a blank person", method: http.MethodGet, path: "/v1/person-signins?person=%20%20",
			status: http.StatusBadRequest, code: "PERSON_REQUIRED"},
		{name: "a revoke naming no person", method: http.MethodPost, path: "/v1/person-signins/" + unknownSignInID + "/revoke",
			body: map[string]any{}, status: http.StatusBadRequest, code: "PERSON_REQUIRED"},
		{name: "a revoke of an id that is no UUID", method: http.MethodPost, path: "/v1/person-signins/" + notAUUIDSignInID + "/revoke",
			body: map[string]any{"person": signInAda}, status: http.StatusBadRequest, code: "SIGNIN_ID_INPUT"},
		{name: "a revoke of an id nothing has", method: http.MethodPost, path: "/v1/person-signins/" + unknownSignInID + "/revoke",
			body: map[string]any{"person": signInAda}, status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "a revoke of another person's sign-in", method: http.MethodPost, path: "/v1/person-signins/" + theirs + "/revoke",
			body: map[string]any{"person": signInAda}, status: http.StatusNotFound, code: "NOT_FOUND"},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := ts.ui(t, c.method, c.path, c.body)
			if status != c.status {
				t.Fatalf("%s %s = %d, want %d: %s", c.method, c.path, status, c.status, body)
			}
			if got := decode[struct {
				Code string `json:"code"`
			}](t, body).Code; got != c.code {
				t.Fatalf("%s %s answered the code %q, want %q", c.method, c.path, got, c.code)
			}
		})
	}
	if grace := ts.personSignIns(t, signInGrace); len(grace) != 1 {
		t.Fatalf("%s holds %+v after those refusals, want their sign-in untouched", signInGrace, grace)
	}
}

func withOperator(t *testing.T, issuer string) func(*api.Deps) {
	return func(d *api.Deps) {
		t.Helper()
		pool := d.Enroll.Store.Pool
		var schema string
		if err := pool.QueryRow(t.Context(), `select current_schema()`).Scan(&schema); err != nil {
			t.Fatal(err)
		}
		tokens := natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{
			kubernetesCaller(t, cmp.Or(issuer, d.Enroll.Issuers[0].URL), holdNATSAudience),
		}}
		d.NATSHold = api.NATSHold{Store: natshold.Store{Pool: pool, Schema: schema}, OperatorToken: tokens.Verify, OperatorAccount: inCluster(holdOperatorAccount)}
		d.NATSEnds = api.NATSEnds{Store: ends.Store{Pool: pool, Schema: schema}, On: true, Account: parseEndedAccount}
	}
}

func (ts *testServer) operatorToken(t *testing.T, podUID string) string {
	t.Helper()
	return ts.audienceToken(t, holdOperatorAccount, podUID, holdNATSAudience, 10*time.Minute)
}

func TestTheRoutesOfDispatchAndTheOperatorJudgeEachTokenByWhatItNames(t *testing.T) {
	t.Parallel()
	plain, operated := newTestServer(t), newTestServerWith(t, withOperator(t, ""))
	if status, body := operated.req(t, http.MethodPost, natsEndsRoute, map[string]string{"Authorization": "Bearer " + operated.operatorToken(t, "")},
		map[string]any{"pod_uid": endedPodUID, "reason": "example"}); status != http.StatusOK {
		t.Fatalf("the end of the operator's pod = %d %s, want 200", status, body)
	}
	away := oidctest.New(t)
	awayKey := away.PublishKey(t, "operator-key")
	away.FailKeys(http.StatusServiceUnavailable)
	unread := newTestServerWith(t, withOperator(t, away.URL()))

	for _, row := range []struct {
		name         string
		ts           *testServer
		token        string
		list, revoke string
	}{
		{"another service's token for the NATS audience", operated, operated.audienceToken(t, holdListenerAccount, "", holdNATSAudience, 10*time.Minute),
			"401 ACCOUNT_TOKEN_INVALID", "401 ACCOUNT_TOKEN_INVALID"},
		{"the operator's token where the broker names no operator", plain, plain.operatorToken(t, ""),
			"401 ACCOUNT_TOKEN_INVALID", "401 ACCOUNT_TOKEN_INVALID"},
		{"the token of a pod that the operator ended", operated, operated.operatorToken(t, endedPodUID),
			"403 service_ended", "403 service_ended"},
		{"the operator's token while its issuer cannot be read", unread, issuerToken(t, away, awayKey, holdOperatorAccount, "", holdNATSAudience),
			"503 ISSUER_UNAVAILABLE", "503 ISSUER_UNAVAILABLE"},
		{"Dispatch's token while the operator's issuer cannot be read", unread, unread.uiToken,
			"200 ", "404 NOT_FOUND"},
	} {
		t.Run(row.name, func(t *testing.T) {
			bearer := map[string]string{"Authorization": "Bearer " + row.token}
			answered := func(method, path string, body any) string {
				status, answer := row.ts.req(t, method, path, bearer, body)
				refusal := decode[wireError](t, answer)
				return fmt.Sprintf("%d %s", status, cmp.Or(refusal.Code, refusal.Error))
			}
			for _, of := range []struct{ path, person, revoke string }{
				{"/v1/person-signins", "person", "/revoke"},
				{"/v1/launcher-credentials", "approver", "/revoke-by-approver"},
			} {
				if got := answered(http.MethodGet, of.path+"?"+of.person+"="+signInAda, nil); got != row.list {
					t.Errorf("GET %s answered %q, want %q", of.path, got, row.list)
				}
				if got := answered(http.MethodPost, of.path+"/"+unknownSignInID+of.revoke, map[string]any{of.person: signInAda}); got != row.revoke {
					t.Errorf("POST %s of an id that nothing has answered %q, want %q", of.path, got, row.revoke)
				}
			}
		})
	}
}

func TestTheOperatorReachesFourRoutesOfAListedCallerAlone(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withOperator(t, ""))
	bearer := map[string]string{"Authorization": "Bearer " + ts.operatorToken(t, "")}
	var reached []string
	for _, route := range api.KeySetRoutes() {
		if route.Class != api.KeySetAccount {
			continue
		}
		if status, body := ts.req(t, route.Method, concretePath(route.Pattern), bearer, nil); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "ACCOUNT_TOKEN_INVALID" {
			reached = append(reached, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(reached)
	if want := []string{
		"GET /v1/launcher-credentials", "GET /v1/person-signins",
		"POST /v1/launcher-credentials/{id}/revoke-by-approver", "POST /v1/person-signins/{id}/revoke",
	}; !slices.Equal(reached, want) {
		t.Errorf("the operator's token is taken on %q, want %q", reached, want)
	}
}

func (ts *testServer) openBoxApprove(t *testing.T, thumbprint string, expired bool) store.ApproveRequest {
	t.Helper()
	ctx := t.Context()
	tx, err := ts.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	state, err := store.RecordPersonSignIn(ctx, tx, store.SignInTrade{
		Person: signInAda, Thumbprint: thumbprint, MachineAccount: signInFleetOne, Account: accountOf(signInAda),
		AskApprove: !expired, NewCode: oauth.NewUserCode,
	})
	if err != nil {
		t.Fatal(err)
	}
	if expired {
		code, err := oauth.NewUserCode()
		if err != nil {
			t.Fatal(err)
		}
		state.Request = &store.ApproveRequest{ID: fmt.Sprintf("%x", sha256.Sum256([]byte(thumbprint))), Code: code}
		_, err = tx.Exec(ctx, `insert into person_signin_approve_requests (id, person, thumbprint, code, expires_at)
			values ($1, $2, $3, $4, now() - interval '1 minute')`, state.Request.ID, signInAda, thumbprint, code)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return *state.Request
}

func browserHeaders(token, value string) map[string]string {
	h := map[string]string{"Authorization": "Bearer " + token}
	if value != "" {
		h[wire.HeaderApproverBrowser] = value
	}
	return h
}

// If this test fails because it is brittle, delete it.
func TestABoxApproveRequestIsLookedUpAndDecidedOnlyWithTheBrowserHeader(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	opened := ts.openBoxApprove(t, adaBoxOne, false)
	refused := ts.openBoxApprove(t, adaBoxTwo, false)
	expired := ts.openBoxApprove(t, graceBox, true)
	revoked := ts.openBoxApprove(t, strings.Repeat("D", 43), false)
	path := func(req store.ApproveRequest, action string) string {
		return "/v1/credential-requests/" + req.ID + "/" + action
	}
	lookup := func(t *testing.T, req store.ApproveRequest, header string) (int, []byte) {
		t.Helper()
		typed := strings.ToLower(strings.ReplaceAll(req.Code, "-", " "))
		return ts.req(t, http.MethodPost, "/v1/machine-logins/lookup", browserHeaders(ts.uiToken, header), map[string]any{"code": typed})
	}
	post := func(t *testing.T, path, header string, body any) (int, []byte) {
		t.Helper()
		return ts.req(t, http.MethodPost, path, browserHeaders(ts.uiToken, header), body)
	}
	decision := func(req store.ApproveRequest) map[string]any {
		return map[string]any{"approver": signInAda, "code": req.Code, "scopes": []string{"approve"}}
	}
	checkLookup := func(t *testing.T, req store.ApproveRequest, thumbprint, state string, decided bool) {
		t.Helper()
		status, body := lookup(t, req, "true")
		got := decode[struct {
			wireRecord
			MachineAccount string    `json:"machine_account"`
			Thumbprint     string    `json:"thumbprint"`
			RequestedAt    time.Time `json:"requested_at"`
			ExpiresAt      time.Time `json:"expires_at"`
		}](t, body)
		if status != http.StatusOK || got.RecordID != req.ID || got.Kind != "person_signin_approve" || got.State != state ||
			got.Approver != signInAda || got.MachineAccount != signInFleetOne || got.Thumbprint != thumbprint ||
			got.ExpiresAt.IsZero() || got.RequestedAt.IsZero() {
			t.Fatalf("browser lookup = %d %s; want the %s box-approve request for %s", status, body, state, thumbprint)
		}
		if !req.CreatedAt.IsZero() && (!got.RequestedAt.Equal(req.CreatedAt) || !got.ExpiresAt.Equal(req.ExpiresAt)) {
			t.Errorf("browser lookup times = %s, %s; want %s, %s", got.RequestedAt, got.ExpiresAt, req.CreatedAt, req.ExpiresAt)
		}
		raw := decode[map[string]json.RawMessage](t, body)
		for _, name := range []string{"dispatch_scopes", "service", "enrollment"} {
			if string(raw[name]) != "null" {
				t.Errorf("lookup's %s = %s, want null", name, raw[name])
			}
		}
		if string(raw["identifiers"]) != "[]" {
			t.Errorf("lookup's identifiers = %s, want []", raw["identifiers"])
		}
		if !decided {
			if string(raw["decided"]) != "null" {
				t.Errorf("lookup's decided = %s, want null", raw["decided"])
			}
		} else {
			event := decode[struct {
				Event        string          `json:"event"`
				At           time.Time       `json:"at"`
				CredentialID json.RawMessage `json:"credential_id"`
			}](t, raw["decided"])
			if event.Event != state || event.At.IsZero() || string(event.CredentialID) != "null" {
				t.Errorf("lookup's decided = %s, want %s with a time and null credential_id", raw["decided"], state)
			}
		}
	}

	for _, header := range []string{"", "false", "True"} {
		t.Run("invalid browser flag "+header, func(t *testing.T) {
			status, body := lookup(t, opened, header)
			requireAnswered(t, "lookup", answerOf(t, status, body), http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED")
			for _, action := range []string{"approve", "deny"} {
				status, body := post(t, path(opened, action), header, nil)
				requireAnswered(t, action+" before reading its body", answerOf(t, status, body), http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED")
			}
		})
	}
	t.Run("pending lookup and no pending entry or dismiss route", func(t *testing.T) {
		checkLookup(t, opened, adaBoxOne, "pending", false)
		if pendingFor(t, ts, signInAda, opened.ID) {
			t.Fatal("the pending list contains the box-approve request")
		}
		status, body := post(t, path(opened, "dismiss"), "true", map[string]any{"approver": signInAda})
		requireAnswered(t, "dismiss", answerOf(t, status, body), http.StatusNotFound, "NOT_FOUND")
	})
	for _, row := range []struct {
		name, action string
		req          store.ApproveRequest
		person, code *string
		scopes       any
		status       int
		errCode      string
	}{
		{name: "no code", action: "approve", req: opened, code: new(""), status: http.StatusBadRequest, errCode: "CODE_REQUIRED"},
		{name: "wrong code before wrong person", action: "approve", req: opened, code: &refused.Code, person: new(signInGrace), status: http.StatusForbidden, errCode: "CODE_MISMATCH"},
		{name: "empty approver", action: "approve", req: opened, person: new(""), scopes: []string{"approve"}, status: http.StatusBadRequest, errCode: "APPROVER_REQUIRED"},
		{name: "group approver", action: "approve", req: opened, person: new("group:team@example.com"), scopes: []string{"approve"}, status: http.StatusBadRequest, errCode: "APPROVER_IS_GROUP"},
		{name: "wrong person", action: "approve", req: opened, person: new(signInGrace), status: http.StatusForbidden, errCode: "NOT_APPROVER"},
		{name: "no scopes", action: "approve", req: opened, status: http.StatusBadRequest, errCode: "SCOPES_REQUIRED"},
		{name: "empty scopes", action: "approve", req: opened, scopes: []string{}, status: http.StatusBadRequest, errCode: "SCOPES_REQUIRED"},
		{name: "scopes on denial", action: "deny", req: refused, scopes: []string{}, status: http.StatusBadRequest, errCode: "SCOPES_ON_DENIAL"},
		{name: "expired before scopes", action: "approve", req: expired, status: http.StatusConflict, errCode: "RECORD_TERMINAL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := decision(row.req)
			if row.person != nil {
				input["approver"] = *row.person
			}
			if row.code != nil {
				input["code"] = *row.code
			}
			input["scopes"] = row.scopes
			status, body := post(t, path(row.req, row.action), "true", input)
			requireAnswered(t, row.action, answerOf(t, status, body), row.status, row.errCode)
		})
	}
	t.Run("revoked before scopes", func(t *testing.T) {
		var id string
		if err := ts.Store.Pool.QueryRow(t.Context(), `select id from person_signins where person=$1 and thumbprint=$2`,
			signInAda, strings.Repeat("D", 43)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if status, body := post(t, "/v1/person-signins/"+id+"/revoke", "", map[string]any{"person": signInAda}); status != http.StatusOK {
			t.Fatalf("revoke = %d %s; want 200", status, body)
		}
		status, body := post(t, path(revoked, "approve"), "true", map[string]any{"approver": signInAda, "code": revoked.Code})
		requireAnswered(t, "approve of a revoked sign-in", answerOf(t, status, body), http.StatusConflict, "RECORD_TERMINAL")
		checkLookup(t, revoked, strings.Repeat("D", 43), "revoked", false)
	})
	checkLookup(t, expired, graceBox, "expired", false)
	for _, thumbprint := range []string{adaBoxOne, adaBoxTwo, graceBox, strings.Repeat("D", 43)} {
		ts.requireBoxApprove(t, thumbprint, false)
	}
	t.Run("approve then look up the decision", func(t *testing.T) {
		status, body := post(t, path(opened, "approve"), "true", decision(opened))
		got := decode[map[string]json.RawMessage](t, body)
		if status != http.StatusOK || len(got) != 2 || string(got["state"]) != `"approved"` || string(got["credential_id"]) != "null" {
			t.Fatalf("approve = %d %s, want 200 approved and null credential_id", status, body)
		}
		checkLookup(t, opened, adaBoxOne, "approved", true)
		status, body = post(t, path(opened, "deny"), "true", decision(opened))
		requireAnswered(t, "second decision", answerOf(t, status, body), http.StatusConflict, "RECORD_TERMINAL")
		rows := ts.personSignIns(t, signInAda)
		if !slices.ContainsFunc(rows, func(row wirePersonSignIn) bool {
			return row.Thumbprint == adaBoxOne && row.Approve != nil && *row.Approve
		}) {
			t.Error("the confirmed box does not list approve: true")
		}
		ts.requireBoxApprove(t, adaBoxTwo, false)
	})
	t.Run("deny then look up the decision", func(t *testing.T) {
		status, body := post(t, path(refused, "deny"), "true", map[string]any{"approver": signInAda, "code": refused.Code})
		got := decode[map[string]json.RawMessage](t, body)
		if status != http.StatusOK || len(got) != 1 || string(got["state"]) != `"denied"` {
			t.Fatalf("deny = %d %s, want 200 denied", status, body)
		}
		checkLookup(t, refused, adaBoxTwo, "denied", true)
		ts.requireBoxApprove(t, adaBoxTwo, false)
	})
}

func (ts *testServer) requireBoxApprove(t *testing.T, thumbprint string, want bool) {
	t.Helper()
	var got bool
	if err := ts.Store.Pool.QueryRow(t.Context(), `select approve from person_signins where person=$1 and thumbprint=$2`,
		signInAda, thumbprint).Scan(&got); err != nil || got != want {
		t.Fatalf("the stored approve on %s is %t, %v; want %t", thumbprint, got, err, want)
	}
}

func TestOnlyARelayingCallerReachesTheBoxApproveRoutes(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
	})
	opened := ts.openBoxApprove(t, adaBoxOne, false)
	lookup := "/v1/machine-logins/lookup"
	decisions := "/v1/credential-requests/" + opened.ID
	for _, caller := range []struct {
		name, token, header, want string
	}{
		{"listener with header", ts.accountToken(t, listenerAccount, "", time.Hour), "true", "ACCOUNT_LACKS_POWER"},
		{"listener without header", ts.accountToken(t, listenerAccount, "", time.Hour), "", "ACCOUNT_LACKS_POWER"},
		{"dispatch without header", ts.uiToken, "", "BROWSER_SIGN_IN_REQUIRED"},
	} {
		t.Run(caller.name, func(t *testing.T) {
			headers := browserHeaders(caller.token, caller.header)
			status, body := ts.req(t, http.MethodPost, lookup, headers, map[string]any{"code": opened.Code})
			requireAnswered(t, "lookup", answerOf(t, status, body), http.StatusForbidden, caller.want)
			for _, action := range []string{"approve", "deny"} {
				status, body = ts.req(t, http.MethodPost, decisions+"/"+action, headers, nil)
				requireAnswered(t, action, answerOf(t, status, body), http.StatusForbidden, caller.want)
			}
			ts.requireBoxApprove(t, adaBoxOne, false)
		})
	}
}

func TestAMachineLoginAndADispatchSignInAreDecidedAlikeWithOrWithoutTheHeader(t *testing.T) {
	t.Parallel()
	for _, header := range []string{"", "true"} {
		for _, dispatchSignIn := range []bool{false, true} {
			for _, action := range []string{"approve", "deny"} {
				t.Run(fmt.Sprintf("header=%q dispatch=%t %s", header, dispatchSignIn, action), func(t *testing.T) {
					rig := ciphertest.NewRig(t)
					m := newDeviceMachine(t, rig)
					compact := m.request(t, rig.Operator, "")
					if dispatchSignIn {
						m.config.Scopes = []string{oauthwire.ScopeDispatch}
						compact = m.dispatchSignInRequest(t, []string{oauthwire.ScopePerson})
					}
					da, err := m.authorize(compact, m.thumbprint(t))
					if err != nil {
						t.Fatal(err)
					}
					headers := browserHeaders(rig.UIToken, header)
					status, body := rig.Req(t, http.MethodPost, "/v1/machine-logins/lookup", headers, map[string]any{"code": da.UserCode})
					got := decode[wireRecord](t, body)
					if status != http.StatusOK || got.Kind != record.KindLauncherCredential || got.State != "pending" || (got.DispatchScopes != nil) != dispatchSignIn {
						t.Fatalf("lookup = %d %s, want pending launcher credential", status, body)
					}
					input := map[string]any{"approver": rig.Operator, "code": da.UserCode}
					if dispatchSignIn && action == "approve" {
						input["scopes"] = []string{oauthwire.ScopePerson}
					}
					status, body = rig.Req(t, http.MethodPost, "/v1/credential-requests/"+got.RecordID+"/"+action, headers, input)
					answer := decode[struct {
						State        string  `json:"state"`
						CredentialID *string `json:"credential_id"`
					}](t, body)
					want := "denied"
					if action == "approve" {
						want = "approved"
					}
					if status != http.StatusOK || answer.State != want ||
						(answer.CredentialID != nil) != (action == "approve") {
						t.Fatalf("%s = %d %s; want 200 with a credential only on approval", action, status, body)
					}
				})
			}
		}
	}
}
