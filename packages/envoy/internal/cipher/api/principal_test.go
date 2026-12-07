// This file is package api rather than api_test: it reads the route table's adapters
// (routeHandler's authentication and hold step) and the caller each one proves, which are not
// exported.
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

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// theElevenAdapters are the authentication wrappers of routes_table.go, by name. Nine routeAuth
// values are not eleven adapters: launcherEndAuth and sessionEndAuth share their authentication
// with launcherAuth and sessionAuth and differ by their hold step.
var theElevenAdapters = []string{
	"public", "launcherAuth", "launcherEndAuth", "sessionAuth", "sessionEndAuth", "renewAuth",
	"accountAuth", "serviceAuth", "edgeListenerAuth", "signInAuth", "operatorAuth",
}

// theSelfAuthenticatingHandlers are the two public routes whose handlers prove their own caller,
// and the Principal they note once their proof holds.
var theSelfAuthenticatingHandlers = map[string]string{
	"tokenLogin":   "POST /v1/launcher-credentials/token",
	"rereadSecret": "POST /v1/secrets/{name}/reread",
}

// adapterOf is the wrapper that built h: its authentication, and for the launcher and session
// authentications whether it has the hold step.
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
	}
	return fmt.Sprintf("an adapter of authentication %d", h.auth)
}

// principalRow is one adapter's normalization: the caller its authentication proves and the
// Principal that caller is.
type principalRow struct {
	auth   routeAuth
	caller caller
	want   Principal
}

// The identities the rows below prove, each a neutral example.
const (
	exampleEnrollment = "33333333-4444-4555-8666-777777777777"
	exampleSession    = "ses_example_session"
	examplePerson     = "ada@example.com"
	exampleService    = "example-service"
	exampleAccount    = "system:serviceaccount:example-ns:example-worker"
)

var exampleCredential = uuid.MustParse("11111111-2222-4333-8444-555555555555")

// principalRows are every adapter's and both self-authenticating handlers' rows. A session's
// caller carries the session its proof's verification read (requests.Machine.ProvedSession),
// whose session is not its enrollment's id.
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
			caller: caller{account: Account{Name: "dispatch"}, verified: identity.Account{Kind: "kubernetes", Address: exampleAccount}},
			want:   Principal{Kind: answer.CallerAccount, Subject: exampleAccount, Service: "dispatch", recorded: "dispatch"}},
		"serviceAuth": {auth: authService, caller: caller{service: login}, want: loginWant},
		"edgeListenerAuth": {auth: authEdgeListener,
			caller: caller{edge: EdgeListener{Account: identity.Account{Kind: "kubernetes", Address: exampleAccount}, Projects: []string{"ACME"}}},
			want:   Principal{Kind: answer.CallerEdgeListener, Subject: exampleAccount, Projects: []string{"ACME"}, recorded: exampleAccount}},
		"signInAuth": {auth: authSignIn, caller: caller{signIn: approval.Session{Login: person}},
			want: Principal{Kind: answer.CallerSignIn, Subject: person, Person: person, recorded: person}},
		"operatorAuth": {auth: authOperator, caller: caller{operator: exampleAccount},
			want: Principal{Kind: answer.CallerService, Subject: exampleAccount, Service: "operator", recorded: "operator@" + exampleAccount}},
		"tokenLogin":   {auth: authService, caller: caller{service: login}, want: loginWant},
		"rereadSecret": {auth: authProof, caller: session, want: sessionWant},
	}
}

// TestEveryAuthenticationAdapterHasAPrincipalRow: the adapters the broker's route table is built
// from are the eleven, read off each row's own authentication and hold step rather than counted,
// and each of them and both handlers that authenticate their own caller (tokenLogin, behind a
// public row, and rereadSecret's session proof) has a normalization row. A new adapter, or a row
// built by one this inventory does not know, fails here until it has a row.
func TestEveryAuthenticationAdapterHasAPrincipalRow(t *testing.T) {
	t.Parallel()
	rows := principalRows()
	used := map[string]bool{}
	for _, route := range routes() {
		used[adapterOf(route.Handler)] = true
	}
	if got := slices.Sorted(maps.Keys(used)); !slices.Equal(got, slices.Sorted(slices.Values(theElevenAdapters))) {
		t.Errorf("the route table is built from the adapters %v, want the eleven %v", got, theElevenAdapters)
	}
	for _, name := range theElevenAdapters {
		if _, ok := rows[name]; !ok {
			t.Errorf("the adapter %s has no principal row", name)
		}
	}
	for handler, route := range theSelfAuthenticatingHandlers {
		if _, ok := rows[handler]; !ok {
			t.Errorf("the self-authenticating handler %s has no principal row", handler)
		}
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
	if extra := len(rows) - len(theElevenAdapters) - len(theSelfAuthenticatingHandlers); extra != 0 {
		t.Errorf("principalRows holds %d rows that are neither an adapter nor a self-authenticating handler", extra)
	}
}

// TestEachAdapterNormalizesItsPrincipal: each adapter's caller is one Principal, whole: a launcher
// credential's id, operator and service; a session's enrollment and, apart from it, the actual
// session its proof's verification read with that read's person, service and projects; a listed
// caller's verified account and its name; a service login's account and service; the operator's
// account; an edge listener's account and projects; and a signed-in person, or none. A public
// route's is public, explicitly. The answer's record names each from that Principal, as it has
// always named each class. One more row takes a session's caller from a real proof, as
// sessionCaller proves it, rather than from a caller built by hand.
//
// Control: normalize a session's Session as its enrollment's id, and the session rows fail, a
// session reading as its enrollment. Or drop the enrollment's row from the verified subject
// (proof.Verifier.Verify's Subject.Enrollment), and the row through a real proof fails, its
// session, person, service and projects empty.
func TestEachAdapterNormalizesItsPrincipal(t *testing.T) {
	t.Parallel()
	for name, row := range principalRows() {
		t.Run(name, func(t *testing.T) {
			got := row.caller.principal(row.auth)
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("the %s caller normalizes to %#v, want %#v", name, got, row.want)
			}
			if row.auth == authProof || row.auth == authRenewProof {
				if got.Session == got.Enrollment {
					t.Errorf("the %s principal names its enrollment %s as its session", name, got.Enrollment)
				}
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

	// sessionAuth's caller as the server proves it: proof.Verifier checks a real proof's
	// signature, method and URL against the enrollment row its Lookup reads (in the broker,
	// enroll.Service.Lookup, the one read), and sessionCaller normalizes that row under the
	// settings the broker booted with (requests.Machine.ProvedSession) and reads nothing more. The
	// pod acts for its operator while BROKER_POD_OPERATORS maps its account to them, and asks as
	// the service BROKER_SERVICES binds that account to.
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
		settings := &requests.Machine{PodOperators: map[string]string{account: operator}, ServicesByAccount: map[string]string{account: service}}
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
