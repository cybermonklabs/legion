package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/approval"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

var theAdapters = []string{
	"public", "launcherAuth", "launcherEndAuth", "sessionAuth", "sessionEndAuth", "renewAuth",
	"accountAuth", "serviceAuth", "edgeListenerAuth", "signInAuth", "operatorAuth", "sessionMoveAuth", "holdReadAuth",
	"accountOrOperatorAuth",
}

var theSelfAuthenticatingHandlers = map[string]string{
	"tokenLogin":   "POST /v1/launcher-credentials/token",
	"rereadSecret": "POST /v1/secrets/{name}/reread",
}

func adapterOf(h routeHandler) string {
	switch h.auth {
	case authNone:
		return "public"
	case authLauncher:
		if h.hold != nil {
			return "launcherAuth"
		}
		return "launcherEndAuth"
	case authProof:
		if h.hold != nil {
			return "sessionAuth"
		}
		return "sessionEndAuth"
	case authRenewProof:
		return "renewAuth"
	case authAccount:
		return "accountAuth"
	case authService:
		return "serviceAuth"
	case authEdgeListener:
		return "edgeListenerAuth"
	case authSignIn:
		return "signInAuth"
	case authOperator:
		return "operatorAuth"
	case authSessionMove:
		return "sessionMoveAuth"
	case authHoldRead:
		return "holdReadAuth"
	case authAccountOrOperator:
		return "accountOrOperatorAuth"
	}
	return fmt.Sprintf("an adapter of authentication %d", h.auth)
}

type principalRow struct {
	auth   routeAuth
	caller caller
	want   Principal
}

const (
	exampleEnrollment = "33333333-4444-4555-8666-777777777777"
	exampleSession    = "ses_example_session"
	examplePerson     = "ada@example.com"
	exampleService    = "example-service"
	exampleAccount    = "system:serviceaccount:example-ns:example-worker"
	exampleReader     = "reader@example-project.iam.gserviceaccount.com"
)

var exampleCredential = uuid.MustParse("11111111-2222-4333-8444-555555555555")

func principalRows() map[string]principalRow {
	person, service := examplePerson, exampleService
	launcher := caller{launcher: enroll.Credential{ID: exampleCredential, Operator: &person, Service: &service}}
	launcherWant := Principal{Kind: answer.CallerLauncher, Subject: exampleCredential.String(), Person: person, Service: service,
		recorded: exampleCredential.String()}
	session := caller{enrollment: exampleEnrollment, session: requests.SessionPrincipal{Enrollment: exampleEnrollment,
		Session: exampleSession, Person: person, Service: service, Projects: []string{"ACME"}}}
	sessionWant := Principal{Kind: answer.CallerSession, Subject: exampleEnrollment, Enrollment: exampleEnrollment,
		Session: exampleSession, Person: person, Service: service, Projects: []string{"ACME"}, recorded: exampleEnrollment}
	login := machine.ServiceAccount{AccountClaims: identity.AccountClaims{Subject: exampleAccount}, Service: "legion-daemon", Host: "example-ns/example-worker"}
	loginWant := Principal{Kind: answer.CallerService, Subject: exampleAccount, Service: "legion-daemon",
		recorded: "legion-daemon@example-ns/example-worker"}
	return map[string]principalRow{
		"public":          {auth: authNone, want: Principal{Kind: answer.CallerPublic}},
		"launcherAuth":    {auth: authLauncher, caller: launcher, want: launcherWant},
		"launcherEndAuth": {auth: authLauncher, caller: launcher, want: launcherWant},
		"sessionAuth":     {auth: authProof, caller: session, want: sessionWant},
		"sessionEndAuth":  {auth: authProof, caller: session, want: sessionWant},
		"renewAuth":       {auth: authRenewProof, caller: session, want: sessionWant},
		"accountAuth": {auth: authAccount,
			caller: caller{account: Account{Name: "dispatch"}, proved: identity.Account{Kind: "kubernetes", Address: exampleAccount}},
			want:   Principal{Kind: answer.CallerAccount, Subject: exampleAccount, Service: "dispatch", recorded: "dispatch"}},
		"accountOrOperatorAuth": {auth: authAccountOrOperator,
			caller: caller{account: Account{Name: "dispatch"}, proved: identity.Account{Kind: "kubernetes", Address: exampleAccount}},
			want:   Principal{Kind: answer.CallerAccount, Subject: exampleAccount, Service: "dispatch", recorded: "dispatch"}},
		"serviceAuth": {auth: authService, caller: caller{service: login}, want: loginWant},
		"edgeListenerAuth": {auth: authEdgeListener,
			caller: caller{edge: EdgeListener{Account: identity.Account{Kind: "kubernetes", Address: exampleAccount}, Projects: []string{"ACME"}}},
			want:   Principal{Kind: answer.CallerEdgeListener, Subject: exampleAccount, Projects: []string{"ACME"}, recorded: exampleAccount}},
		"signInAuth": {auth: authSignIn, caller: caller{signIn: approval.Session{Login: person}},
			want: Principal{Kind: answer.CallerSignIn, Subject: person, Person: person, recorded: person}},
		"operatorAuth": {auth: authOperator, caller: caller{operator: exampleAccount},
			want: Principal{Kind: answer.CallerService, Subject: exampleAccount, Service: "operator", recorded: "operator@" + exampleAccount}},
		"sessionMoveAuth": {auth: authSessionMove, caller: caller{path: pathCaller{account: exampleAccount}},
			want: Principal{Kind: answer.CallerService, Subject: exampleAccount, Service: "session-move", recorded: "session-move@" + exampleAccount}},
		"holdReadAuth": {auth: authHoldRead, caller: caller{holdReader: exampleReader},
			want: Principal{Kind: answer.CallerService, Subject: exampleReader, Service: "hold-reader", recorded: "hold-reader@" + exampleReader}},
	}
}

func TestEveryAuthenticationAdapterHasAPrincipalRow(t *testing.T) {
	t.Parallel()
	rows := principalRows()
	used := map[string]bool{}
	for _, route := range routes() {
		used[adapterOf(route.Handler)] = true
	}
	if got := slices.Sorted(maps.Keys(used)); !slices.Equal(got, slices.Sorted(slices.Values(theAdapters))) {
		t.Errorf("the route table is built from the adapters %v, want %v", got, theAdapters)
	}
	for _, name := range theAdapters {
		if _, ok := rows[name]; !ok {
			t.Errorf("the adapter %s has no principal row", name)
		}
	}
	for handler, route := range theSelfAuthenticatingHandlers {
		found := false
		for _, r := range routes() {
			if r.Method+" "+r.Pattern == route {
				found = true
				if adapterOf(r.Handler) != "public" {
					t.Errorf("%s (%s) is built by %s, want public: its handler proves its own caller", route, handler, adapterOf(r.Handler))
				}
			}
		}
		if !found {
			t.Errorf("the route table has no %s, whose handler %s proves its own caller", route, handler)
		}
	}
	if extra := len(rows) - len(theAdapters); extra != 0 {
		t.Errorf("principalRows holds %d rows that are not authentication adapters", extra)
	}
}

func TestEachAdapterNormalizesItsPrincipal(t *testing.T) {
	t.Parallel()
	for name, row := range principalRows() {
		t.Run(name, func(t *testing.T) {
			got := row.caller.principal(row.auth)
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("the %s caller normalizes to %#v, want %#v", name, got, row.want)
			}
			class, id := row.caller.answerCaller(routeHandler{auth: row.auth})
			if wantClass, wantID := row.want.record(); class != wantClass || id != wantID {
				t.Errorf("the answer's record names the %s caller %s %q, want %s %q", name, class, id, wantClass, wantID)
			}
		})
	}
	if got := (caller{}).principal(authSignIn); got.Kind != answer.CallerUnauthenticated || got.Person != "" {
		t.Errorf("a page request with no live sign-in normalizes to %#v, want unauthenticated and no person", got)
	}
	operator := caller{path: pathCaller{account: exampleAccount, operator: true}}.principal(authSessionMove)
	if want := principalRows()["operatorAuth"].want; !reflect.DeepEqual(operator, want) {
		t.Errorf("the operator on a session's path normalizes to %#v, want %#v, as on the hold's routes", operator, want)
	}
	operatorRead := Principal{Kind: answer.CallerService, Subject: exampleAccount, Service: "operator", recorded: "operator@" + exampleAccount}
	if got := (caller{operator: exampleAccount}).principal(authHoldRead); !reflect.DeepEqual(got, operatorRead) {
		t.Errorf("the operator's read of the hold normalizes to %#v, want %#v", got, operatorRead)
	}
	if got := (caller{operator: exampleAccount}).principal(authAccountOrOperator); !reflect.DeepEqual(got, operatorRead) {
		t.Errorf("the operator on a route it shares with a listed caller normalizes to %#v, want %#v", got, operatorRead)
	}

	t.Run("sessionAuth through a real proof", func(t *testing.T) {
		const publicURL, path = "https://broker.example", "/v1/enrollments/self"
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		operator, account, service := examplePerson, exampleAccount, exampleService
		read := proof.Enrollment{Thumbprint: thumbprint, Kind: "pod", Session: exampleSession, Operator: &operator,
			Service: &service, Subject: &account, Projects: []string{"ACME"}}
		verifier := &proof.Verifier{Skew: time.Minute,
			Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
				return read, id == exampleEnrollment, nil
			},
			Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil }}
		settings := &requests.Machine{Persons: &enroll.Service{PodOperators: map[string]string{account: operator}},
			ServicesByAccount: map[string]string{account: service}}
		s := &server{deps: Deps{PublicURL: publicURL, Proof: verifier, Machine: settings}}
		signed, err := proof.Sign(key, exampleEnrollment, http.MethodGet, publicURL+path, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, publicURL+path, nil)
		r.Header.Set("Proof", signed)
		w := httptest.NewRecorder()
		who, ok := s.sessionCaller(w, r, "PROOF_INVALID", "proof invalid: not live")
		if !ok {
			t.Fatalf("sessionCaller refused a valid proof of enrollment %s: %d %s", exampleEnrollment, w.Code, w.Body)
		}
		want := Principal{Kind: answer.CallerSession, Subject: exampleEnrollment, Enrollment: exampleEnrollment,
			Session: exampleSession, Person: operator, Service: service, Projects: []string{"ACME"}, recorded: exampleEnrollment}
		if got := who.principal(authProof); !reflect.DeepEqual(got, want) {
			t.Fatalf("the session a real proof proves normalizes to %#v, want %#v, read from the row its verification read", got, want)
		}
	})
}
