package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const (
	consentDir = envoyDir + "/internal/cipher/consent"
	wireDir    = envoyDir + "/internal/cipher/wire"
)

var brokerTree = map[string]string{
	apiDir + "/routes_table.go": `package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/consent"
)

type routeAuth int

const (
	authNone routeAuth = iota
	authLauncher
	authProof
	authRenewProof
	authService
	authSignIn
)

const releaseDeadline = 5 * time.Second

type caller struct{}

type routeHandler struct {
	auth  routeAuth
	hold  func(*server, http.ResponseWriter, *http.Request, caller) bool
	serve func(*server, http.ResponseWriter, *http.Request, caller)
}

type apiRoute struct {
	Method, Pattern string
	Handler         routeHandler
}

func bounded(bound time.Duration, h routeHandler) routeHandler { return h }

// public routes need no credential.
func public(h func(*server, http.ResponseWriter, *http.Request, caller)) routeHandler {
	return routeHandler{auth: authNone, serve: h}
}

// launcherAuth routes need a machine credential whose operator is not held.
func launcherAuth(h func(*server, http.ResponseWriter, *http.Request, caller)) routeHandler {
	return routeHandler{auth: authLauncher, hold: (*server).refuseHeldLauncher, serve: h}
}

// sessionAuth routes need a live session proof whose person is not held.
func sessionAuth(h func(*server, http.ResponseWriter, *http.Request, caller)) routeHandler {
	return routeHandler{auth: authProof, hold: (*server).refuseHeldProof, serve: h}
}

// renewAuth routes need a session proof, live or not.
func renewAuth(h func(*server, http.ResponseWriter, *http.Request, caller)) routeHandler {
	return routeHandler{auth: authRenewProof, serve: h}
}

// serviceAuth routes need a service's ServiceAccount token.
func serviceAuth(h func(*server, http.ResponseWriter, *http.Request, caller)) routeHandler {
	return routeHandler{auth: authService, serve: h}
}

// signInAuth routes need a sign-in to the broker's page.
func signInAuth(h func(*consent.Page, http.ResponseWriter, *http.Request)) routeHandler {
	return routeHandler{auth: authSignIn}
}

func routes() []apiRoute {
	return []apiRoute{
		// Read the broker's settings.
		{http.MethodGet, "/v1/settings", public((*server).readSettings)},
		// Answer which enrollments still carry something.
		{http.MethodPost, "/v1/enrollments/carried", launcherAuth((*server).carriedEnrollments)},
		// Extend the calling session's lease.
		{http.MethodPost, "/v1/enrollments/{id}/renew", renewAuth((*server).renewEnrollment)},
		// Request secrets.
		{http.MethodPost, "/v1/requests", sessionAuth((*server).createRequest)},
		// Release a grant's values.
		{http.MethodPost, "/v1/grants/{id}/values", bounded(releaseDeadline, sessionAuth((*server).grantValues))},
		// Register a pod's session.
		{http.MethodPost, "/v1/pod-sessions", serviceAuth((*server).registerPodSession)},
		// Decide a record, which the API sends to the page.
		{http.MethodPost, "/v1/records/{record}/decide", sessionAuth((*server).Decide)},
		// Decide the records the page printed.
		{http.MethodPost, "/decide", signInAuth((*consent.Page).Decide)},
	}
}
`,
	apiDir + "/server.go": `package api

import (
	"encoding/json"
	"net/http"
)

type server struct{}

func writeJSON(w http.ResponseWriter, status int, v any) { w.WriteHeader(status) }

func writeError(w http.ResponseWriter, status int, code, message string) { w.WriteHeader(status) }

func writePageRefusal(w http.ResponseWriter, status int, code, message, approveURL string) {
	w.WriteHeader(status)
}

func writeLifetimeRefusal(w http.ResponseWriter, status int, code, message string, maxSeconds int) {
	w.WriteHeader(status)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "the body does not decode")
		return false
	}
	return true
}

func (s *server) authenticate(w http.ResponseWriter, r *http.Request, route apiRoute) (caller, bool) {
	auth := route.Handler.auth
	switch auth {
	case authNone:
		return caller{}, true
	case authLauncher:
		return s.launcherCaller(w, r)
	case authProof:
		return s.sessionCaller(w, r, "PROOF_INVALID", "proof invalid: not live")
	case authRenewProof:
		return s.sessionCaller(w, r, "ENROLLMENT_NOT_LIVE", "enrollment is not live")
	case authService:
		if err := s.checkIssuer(r); err != nil {
			refuseIssuerUnavailable(w, "service", err)
			return caller{}, false
		}
		return caller{}, true
	case authSignIn:
		if !s.limiter.Allow() {
			s.deps.Approval.WriteRateLimited(w, 1)
			return caller{}, false
		}
		return caller{}, true
	}
	return caller{}, false
}

func (s *server) launcherCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	if r.Header.Get("Authorization") == "" {
		writeError(w, http.StatusUnauthorized, "LAUNCHER_INVALID", "no machine credential")
		return caller{}, false
	}
	return caller{}, true
}

func (s *server) sessionCaller(w http.ResponseWriter, r *http.Request, notLiveCode, notLiveMessage string) (caller, bool) {
	live, err := s.proofs.Verify(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "PROOF_INVALID", "proof invalid")
		return caller{}, false
	}
	if !live {
		writeError(w, http.StatusUnauthorized, notLiveCode, notLiveMessage)
		return caller{}, false
	}
	return caller{}, true
}

func (s *server) checkIssuer(r *http.Request) error { return nil }

func noteIssuerUnavailable(w http.ResponseWriter, op string, err error) {}

func refuseIssuerUnavailable(w http.ResponseWriter, op string, err error) {
	noteIssuerUnavailable(w, op, err)
	writeError(w, http.StatusServiceUnavailable, "ISSUER_UNAVAILABLE",
		"the issuer's keys could not be read: send it again after Retry-After")
}

func (s *server) refuseHeldLauncher(w http.ResponseWriter, r *http.Request, who caller) bool {
	return s.refuseHeld(w, r)
}

func (s *server) refuseHeldProof(w http.ResponseWriter, r *http.Request, who caller) bool {
	return s.refuseHeld(w, r)
}

func (s *server) refuseHeld(w http.ResponseWriter, r *http.Request) bool {
	held, err := s.holds.Check(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", "the hold cannot be checked")
		return true
	}
	if held {
		writeError(w, http.StatusForbidden, "MEMBERSHIP_HELD", "the member is held")
		return true
	}
	return false
}
`,
	apiDir + "/handlers.go": `package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// settings is the broker's settings.
type settings struct {
	// Store is the store the broker reads.
	Store string ` + "`json:\"store\"`" + `
}

func (s *server) readSettings(w http.ResponseWriter, r *http.Request, who caller) {
	writeJSON(w, http.StatusOK, settings{})
}

var (
	errNotLogin   = errors.New("only a launcher credential whose login names an account may ask")
	errSessionIDs = errors.New("session_ids must name 1 to 4096 session ids")
)

// carriedBody is the session ids the caller asks about.
type carriedBody struct {
	// SessionIDs is the session ids.
	SessionIDs []string ` + "`json:\"session_ids\"`" + `
}

// carriedAnswer is the enrollments that still carry something.
type carriedAnswer struct {
	// Carried is the session ids still carried.
	Carried []string ` + "`json:\"carried\"`" + `
}

func readCarriedBody(w http.ResponseWriter, r *http.Request, body *carriedBody) bool {
	if err := json.NewDecoder(r.Body).Decode(body); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "the body is not a list of session ids")
		return false
	}
	return true
}

func (s *server) carriedEnrollments(w http.ResponseWriter, r *http.Request, who caller) {
	var body carriedBody
	if !readCarriedBody(w, r, &body) {
		return
	}
	err := s.carried(who, body)
	switch {
	case errors.Is(err, errNotLogin):
		writeError(w, http.StatusForbidden, "SERVICE_LOGIN_REQUIRED", err.Error())
	case errors.Is(err, errSessionIDs):
		writeError(w, http.StatusBadRequest, "INVALID_SESSION_IDS", err.Error())
	default:
		writeJSON(w, http.StatusOK, carriedAnswer{})
	}
}

// renewal is the session's new lease.
type renewal struct {
	// Expires is when the lease ends.
	Expires string ` + "`json:\"expires\"`" + `
}

func (s *server) renewEnrollment(w http.ResponseWriter, r *http.Request, who caller) {
	writeJSON(w, http.StatusOK, renewal{})
}

// requestBody is the secrets a session asks for.
type requestBody struct {
	// Lifetime is how long the grant lives, in seconds.
	Lifetime int ` + "`json:\"lifetime\"`" + `
}

// requestAnswer is the request the broker made.
type requestAnswer struct {
	// ID is the request's id.
	ID string ` + "`json:\"id\"`" + `
}

// lifetimeRefusal is a refusal of a grant asked with no lifetime.
type lifetimeRefusal struct {
	// Code is the refusal's code.
	Code string ` + "`json:\"code\"`" + `
	// Error is what the refusal says.
	Error string ` + "`json:\"error\"`" + `
	// MaxLifetimeSeconds is the longest lifetime the broker grants.
	MaxLifetimeSeconds int ` + "`json:\"max_lifetime_seconds\"`" + `
}

func (s *server) createRequest(w http.ResponseWriter, r *http.Request, who caller) {
	var body requestBody
	if !readJSON(w, r, &body) {
		return
	}
	if body.Lifetime == 0 {
		writeLifetimeRefusal(w, http.StatusBadRequest, "GRANT_REQUIRES_LIFETIME", "the grant needs a lifetime", s.maxLifetime)
		return
	}
	writeJSON(w, http.StatusCreated, requestAnswer{})
}

// releaseAnswer is a grant's released values.
type releaseAnswer struct {
	// Airlock is what the airlock holds back.
	Airlock airlock ` + "`json:\"airlock\"`" + `
}

// airlock is the names the airlock holds back.
type airlock struct {
	// Names is each name the airlock holds back.
	Names []wire.HeldName ` + "`json:\"names\"`" + `
}

func (s *server) grantValues(w http.ResponseWriter, r *http.Request, who caller) {
	writeJSON(w, http.StatusOK, releaseAnswer{})
}

func (s *server) registerPodSession(w http.ResponseWriter, r *http.Request, who caller) {
	w.WriteHeader(http.StatusNoContent)
}

// pageRefusal is a refusal that names the page where the record is decided.
type pageRefusal struct {
	// Code is the refusal's code.
	Code string ` + "`json:\"code\"`" + `
	// Error is what the refusal says.
	Error string ` + "`json:\"error\"`" + `
	// ApproveURL is the page where the record is decided.
	ApproveURL string ` + "`json:\"approve_url\"`" + `
}

func (s *server) Decide(w http.ResponseWriter, r *http.Request, who caller) {
	writePageRefusal(w, http.StatusForbidden, "DECIDE_ON_BROKER_PAGE", "decide the record on the broker's page", s.pageURL(r))
}

// grantLogEvent is one audit row.
type grantLogEvent struct {
	// Kind is the row's kind.
	Kind string ` + "`json:\"kind\"`" + `
	// Raw is the row's own detail object, as the row holds it.
	Raw json.RawMessage ` + "`json:\"raw,omitzero\"`" + `
}
`,
	wireDir + "/held.go": `package wire

// HeldName is one name the airlock holds back.
type HeldName struct {
	// Name is the secret's name.
	Name string ` + "`json:\"name\"`" + `
	// Variables is the variables the name's kind declares.
	Variables []string ` + "`json:\"variables,omitzero\"`" + `
}
`,
	consentDir + "/page.go": `package consent

import "net/http"

type Page struct{}

func (p *Page) Decide(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("token") == "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}
`,
	approvalDir + "/approval.go": `package approval

import "net/http"

type Page struct{}

func writeMessage(w http.ResponseWriter, status int, code, text string) {
	w.WriteHeader(status)
}

func (*Page) WriteRateLimited(w http.ResponseWriter, retryAfter int) {
	writeMessage(w, http.StatusTooManyRequests, "rate_limited", "too many requests")
}
`,
}

func readBroker(t *testing.T) *api {
	t.Helper()
	a, err := readAPI(writeTree(t, brokerTree))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func routeIndex(t *testing.T, a *api, method, pattern string) int {
	t.Helper()
	i := slices.IndexFunc(a.routes, func(r route) bool { return r.Method == method && r.Pattern == pattern })
	if i < 0 {
		t.Fatalf("no route %s %s among %+v", method, pattern, a.routes)
	}
	return i
}

func authClassOf(t *testing.T, a *api, wrapper string) authClass {
	t.Helper()
	i := slices.IndexFunc(a.classes, func(c authClass) bool { return c.Wrapper == wrapper })
	if i < 0 {
		t.Fatalf("no %s class among %+v", wrapper, a.classes)
	}
	return a.classes[i]
}

type answer struct {
	Status   int
	Code     string
	Messages []string
	RespType string
	BodyType string
	Page     bool
}

func answers(outs []outcome) []answer {
	out := make([]answer, len(outs))
	for i, o := range outs {
		out[i] = answer{Status: o.Status, Code: o.Code, Messages: o.Messages, RespType: o.RespType, BodyType: o.BodyType, Page: o.Page}
	}
	return out
}

func TestRefusalsPrintsEachRouteOfTheAPIPage(t *testing.T) {
	var out bytes.Buffer
	if err := writeRefusals(&out, readBroker(t)); err != nil {
		t.Fatalf("write refusals: %v", err)
	}
	var printed struct {
		Routes map[string][]string `json:"routes"`
		Bodies map[string][]string `json:"bodies"`
	}
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("decode refusals: %v\n%s", err, out.Bytes())
	}
	want := map[string][]string{
		"GET /v1/settings":                 {},
		"POST /v1/enrollments/carried":     {"400 INVALID_REQUEST", "400 INVALID_SESSION_IDS", "401 LAUNCHER_INVALID", "403 MEMBERSHIP_HELD", "403 SERVICE_LOGIN_REQUIRED", "503 HOLD_UNCHECKABLE"},
		"POST /v1/enrollments/{id}/renew":  {"401 ENROLLMENT_NOT_LIVE", "401 PROOF_INVALID"},
		"POST /v1/requests":                {"400 GRANT_REQUIRES_LIFETIME", "400 INVALID_REQUEST", "401 PROOF_INVALID", "403 MEMBERSHIP_HELD", "503 HOLD_UNCHECKABLE"},
		"POST /v1/grants/{id}/values":      {"401 PROOF_INVALID", "403 MEMBERSHIP_HELD", "503 HOLD_UNCHECKABLE"},
		"POST /v1/pod-sessions":            {"503 ISSUER_UNAVAILABLE"},
		"POST /v1/records/{record}/decide": {"401 PROOF_INVALID", "403 DECIDE_ON_BROKER_PAGE", "403 MEMBERSHIP_HELD", "503 HOLD_UNCHECKABLE"},
		"POST /decide":                     {},
	}
	if !maps.EqualFunc(printed.Routes, want, slices.Equal) {
		t.Errorf("routes = %q, want %q", printed.Routes, want)
	}
	wantBodies := map[string][]string{
		"DECIDE_ON_BROKER_PAGE":   {"approve_url", "code", "error"},
		"GRANT_REQUIRES_LIFETIME": {"code", "error", "max_lifetime_seconds"},
	}
	if !maps.EqualFunc(printed.Bodies, wantBodies, slices.Equal) {
		t.Errorf("bodies = %q, want %q", printed.Bodies, wantBodies)
	}
}

func TestTheApprovalPagesRoutesAreReadInTheirOwnPackage(t *testing.T) {
	a := readBroker(t)
	for _, c := range []struct {
		pattern, dir string
		want         []answer
	}{
		{"/decide", consentDir, []answer{{Status: http.StatusSeeOther, Page: true}, {Status: http.StatusForbidden, Page: true}}},
		{"/v1/records/{record}/decide", apiDir, []answer{{Status: http.StatusForbidden, Code: "DECIDE_ON_BROKER_PAGE", Messages: []string{"decide the record on the broker's page"}, RespType: "pageRefusal"}}},
	} {
		i := routeIndex(t, a, http.MethodPost, c.pattern)
		if got := a.routes[i].Dir; got != c.dir {
			t.Errorf("POST %s's Decide is read in %s, want %s", c.pattern, got, c.dir)
		}
		got := answers(a.outcomes[i])
		slices.SortFunc(got, func(x, y answer) int { return x.Status - y.Status })
		if !slices.EqualFunc(got, c.want, answerEqual) {
			t.Errorf("POST %s answers %+v, want %+v", c.pattern, got, c.want)
		}
	}
}

func answerEqual(x, y answer) bool {
	return x.Status == y.Status && x.Code == y.Code && slices.Equal(x.Messages, y.Messages) &&
		x.RespType == y.RespType && x.BodyType == y.BodyType && x.Page == y.Page
}

func TestLifetimeRefusalDocumentsItsStructuredBound(t *testing.T) {
	a := readBroker(t)
	i := routeIndex(t, a, http.MethodPost, "/v1/requests")
	at := slices.IndexFunc(a.outcomes[i], func(o outcome) bool { return o.Code == "GRANT_REQUIRES_LIFETIME" })
	if at < 0 {
		t.Fatalf("POST /v1/requests answers %+v, want a GRANT_REQUIRES_LIFETIME refusal", a.outcomes[i])
	}
	refusal := a.outcomes[i][at]
	if refusal.Status != http.StatusBadRequest || refusal.RespType != "lifetimeRefusal" {
		t.Fatalf("the lifetime refusal = %+v, want a 400 answering lifetimeRefusal", refusal)
	}
	ref, err := a.g.localStruct(refusal.RespType)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := a.g.fields(ref)
	if err != nil {
		t.Fatal(err)
	}
	bound := slices.IndexFunc(fields, func(f jsonField) bool { return f.Name == "max_lifetime_seconds" })
	if bound < 0 || fields[bound].Type != "number" || fields[bound].Doc != "MaxLifetimeSeconds is the longest lifetime the broker grants." {
		t.Errorf("the lifetime refusal's fields = %+v, want max_lifetime_seconds, a documented number", fields)
	}
}

func TestAVerbatimJSONFieldIsNamedAsTheJSONItIs(t *testing.T) {
	a := readBroker(t)
	ref, err := a.g.localStruct("grantLogEvent")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := a.g.fields(ref)
	if err != nil {
		t.Fatal(err)
	}
	want := []jsonField{
		{Name: "kind", Type: "string", Doc: "Kind is the row's kind."},
		{Name: "raw", Type: "any JSON value or absent", Doc: "Raw is the row's own detail object, as the row holds it."},
	}
	if !slices.Equal(fields, want) {
		t.Errorf("grantLogEvent's fields = %+v, want %+v", fields, want)
	}
}

// TestARecursiveActIsListedOnce: an introspection answer's act is an actor whose own act is another
// actor, as RFC 8693 nests a delegation's actors. The fields table lists act's fields once and names
// that table for act.act; listing act.act's own table, and act.act.act's under it, never ends, and
// the generator then grows until its machine runs out of memory.
func TestARecursiveActIsListedOnce(t *testing.T) {
	tree := maps.Clone(brokerTree)
	tree[apiDir+"/actor.go"] = `package api

// introspection is an introspection answer.
type introspection struct {
	// Act is the actor the token was exchanged for.
	Act *actor ` + "`json:\"act,omitempty\"`" + `
}

// actor is one actor of a delegation.
type actor struct {
	// Sub is the actor's subject.
	Sub string ` + "`json:\"sub\"`" + `
	// Act is the actor before it.
	Act *actor ` + "`json:\"act,omitempty\"`" + `
}
`
	a, err := readAPI(writeTree(t, tree))
	if err != nil {
		t.Fatal(err)
	}
	ref, err := a.g.localStruct("introspection")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := a.g.writeFields(&b, ref, ""); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	if want := "`act.act` holds the fields the table of `act` lists."; !strings.Contains(page, want) {
		t.Errorf("the fields table does not say %q: the nested actor is not named by the table that lists an actor's fields:\n%s", want, page)
	}
	if strings.Contains(page, "Fields of `act.act`") {
		t.Errorf("the fields table lists act.act's fields in a table of their own: an actor's table is repeated under itself:\n%s", page)
	}
}

func TestTheSignInClassRefusesPastTheRateLimit(t *testing.T) {
	class := authClassOf(t, readBroker(t), "signInAuth")
	want := []answer{{Status: http.StatusTooManyRequests, Page: true}}
	if got := answers(class.Refusals); !slices.EqualFunc(got, want, answerEqual) {
		t.Errorf("the signInAuth class refuses %+v, want the page's own 429", got)
	}
}

func TestTheServiceClassRefusesAnUnreadableIssuer503(t *testing.T) {
	class := authClassOf(t, readBroker(t), "serviceAuth")
	want := []answer{{Status: http.StatusServiceUnavailable, Code: "ISSUER_UNAVAILABLE", Messages: []string{"the issuer's keys could not be read: send it again after Retry-After"}}}
	if got := answers(refusals(class.Refusals)); !slices.EqualFunc(got, want, answerEqual) {
		t.Errorf("the serviceAuth class refuses %+v, want %+v", got, want)
	}
}

func TestTheCarriedRouteNamesItsBodyAndItsRefusals(t *testing.T) {
	a := readBroker(t)
	i := routeIndex(t, a, http.MethodPost, "/v1/enrollments/carried")
	if !slices.ContainsFunc(a.outcomes[i], func(o outcome) bool { return o.BodyType == "carriedBody" }) {
		t.Errorf("POST /v1/enrollments/carried reads no request body refgen can name: %+v", a.outcomes[i])
	}
	want := map[string]answer{
		"SERVICE_LOGIN_REQUIRED": {Status: http.StatusForbidden, Code: "SERVICE_LOGIN_REQUIRED", Messages: []string{"only a launcher credential whose login names an account may ask"}},
		"INVALID_SESSION_IDS":    {Status: http.StatusBadRequest, Code: "INVALID_SESSION_IDS", Messages: []string{"session_ids must name 1 to 4096 session ids"}},
	}
	for _, got := range answers(refusals(a.outcomes[i])) {
		w, ok := want[got.Code]
		if !ok {
			continue
		}
		if !answerEqual(got, w) {
			t.Errorf("the route's %s = %+v, want %+v", got.Code, got, w)
		}
		delete(want, got.Code)
	}
	for code := range want {
		t.Errorf("the route answers no %s refusal", code)
	}
}

func TestTheReleaseDocumentsEachNamesVariables(t *testing.T) {
	a := readBroker(t)
	i := routeIndex(t, a, http.MethodPost, "/v1/grants/{id}/values")
	var bodies []string
	for _, o := range a.outcomes[i] {
		if o.Code == "" && o.RespType != "" {
			bodies = append(bodies, o.RespType)
		}
	}
	if !slices.Equal(bodies, []string{"releaseAnswer"}) {
		t.Fatalf("POST /v1/grants/{id}/values answers the bodies %v, want releaseAnswer alone", bodies)
	}
	ref, err := a.g.localStruct(bodies[0])
	if err != nil {
		t.Fatal(err)
	}
	field := func(ref structRef, name string) jsonField {
		t.Helper()
		fields, err := a.g.fields(ref)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(fields, func(f jsonField) bool { return f.Name == name })
		if at < 0 {
			t.Fatalf("the fields of %s = %+v, want %s", ref.spec.Name.Name, fields, name)
		}
		return fields[at]
	}
	held := field(ref, "airlock")
	if held.Object == nil || held.Type != "object" {
		t.Fatalf("airlock = %+v, want an object", held)
	}
	names := field(*held.Object, "names")
	if names.Object == nil || !names.Many || names.Type != "array of objects" || names.Object.spec.Name.Name != "HeldName" {
		t.Fatalf("airlock.names = %+v, want an array of wire.HeldName objects", names)
	}
	variables := field(*names.Object, "variables")
	if variables.Type != "array of strings or absent" || variables.Doc != "Variables is the variables the name's kind declares." || variables.Object != nil {
		t.Errorf("airlock.names[].variables = %+v, want a documented array of strings or absent", variables)
	}
}

func TestACallOfANameTwoDeclarationsShareIsRefused(t *testing.T) {
	tree := map[string]string{
		apiDir + "/bodies.go": `package api

type first struct{}

func (b *first) UnmarshalJSON(data []byte) error { return nil }

type second struct{}

func (b *second) UnmarshalJSON(data []byte) error { return nil }
`,
		apiDir + "/handlers.go": `package api

import "net/http"

type server struct{}

func writeError(w http.ResponseWriter, status int, code, message string) {}

func (s *server) refuse(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusBadRequest, "REFUSED", "refused")
}

func (s *server) decode(w http.ResponseWriter, r *http.Request) {
	var body first
	if err := body.UnmarshalJSON(nil); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "the body does not decode")
	}
}
`,
	}
	g, err := newGraph(writeTree(t, tree))
	if err != nil {
		t.Fatalf("a package declaring UnmarshalJSON on two types is refused before any call of it: %v", err)
	}
	if outs, err := g.handlerOutcomes(route{Handler: "refuse", Dir: apiDir, At: "the route row of refuse"}); err != nil || len(outs) != 1 || outs[0].Code != "REFUSED" {
		t.Errorf("refuse, which calls writeError, a name declared once, is read as %+v, %v; want its one REFUSED", outs, err)
	}
	at := func(file, text string) string {
		return strings.TrimSuffix(lineOf(t, tree, apiDir+"/"+file, text), ": ")
	}
	both := at("bodies.go", "(b *first)") + " and " + at("bodies.go", "(b *second)") + " each declare UnmarshalJSON"
	for _, c := range []struct{ what, handler, at string }{
		{"a handler's call of UnmarshalJSON", "decode", at("handlers.go", "body.UnmarshalJSON(")},
		{"a route row whose handler is UnmarshalJSON", "UnmarshalJSON", "the route row of UnmarshalJSON"},
	} {
		outs, err := g.handlerOutcomes(route{Handler: c.handler, Dir: apiDir, At: "the route row of " + c.handler})
		if want := c.at + ": " + both; err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s is read as %+v, %v; want it refused with an error starting %q", c.what, outs, err, want)
		}
	}
}

func TestAnAliasedResponseWithNoDocNamesItsOwnSource(t *testing.T) {
	t.Parallel()
	g, err := newGraph(writeTree(t, map[string]string{
		apiDir + "/api.go": `package api

import "github.com/sjawhar/envoy/internal/cipher/wire"

type response = wire.Response

// alternative is another successful answer.
type alternative struct{}

type server struct{}
func (*server) answer() {}
`,
		envoyDir + "/internal/cipher/wire/response.go": `package wire

type Response struct{}
`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = apiPage(&api{
		g:      g,
		routes: []route{{Method: http.MethodPost, Pattern: "/answer", Handler: "answer", Dir: apiDir}},
		outcomes: [][]outcome{{
			{Status: http.StatusOK, RespType: "response"},
			{Status: http.StatusAccepted, RespType: "alternative"},
		}},
	})
	const want = "packages/envoy/internal/cipher/wire/response.go:3: "
	if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "needs a doc comment") {
		t.Fatalf("missing aliased response documentation returned %v; want a missing-doc error starting %q", err, want)
	}
}

// decisionHandler is a route that answers a decision's own refusal body through the two-argument
// method ghrequest.Refusal.WriteHTTP, as the App-operations route and the proxy do. The method is
// declared in another package, so the api package's own function table does not hold it: that is
// the shape refgen read as nothing before decisionRefusals, which made the generated reference
// drop the refusal and read as a route that cannot refuse. args is written into the call, so the
// control can write one argument more.
func decisionHandler(args string) string {
	return `package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
)

func (s *server) decided(w http.ResponseWriter, r *http.Request, c caller) {
	refusal := &ghrequest.Refusal{}
	refusal.WriteHTTP(` + args + `)
}
`
}

// decisionTree is brokerTree with one route added that refuses that way. It is a tree of its own
// because TestRefusalsPrintsEachRouteOfTheAPIPage holds brokerTree's route set to an exact list.
func decisionTree(args string) map[string]string {
	tree := maps.Clone(brokerTree)
	tree[apiDir+"/routes_table.go"] = strings.Replace(brokerTree[apiDir+"/routes_table.go"],
		"\t\t// Decide the records the page printed.",
		"\t\t// Answer a decision's own refusal body.\n\t\t{http.MethodGet, \"/v1/decided\", public((*server).decided)},\n\t\t// Decide the records the page printed.", 1)
	tree[apiDir+"/decision.go"] = decisionHandler(args)
	return tree
}

func decidedRefusals(t *testing.T, args string) []string {
	t.Helper()
	a, err := readAPI(writeTree(t, decisionTree(args)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeRefusals(&out, a); err != nil {
		t.Fatalf("write refusals: %v", err)
	}
	var printed struct {
		Routes map[string][]string `json:"routes"`
	}
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("decode refusals: %v\n%s", err, out.Bytes())
	}
	if _, served := printed.Routes["GET /v1/decided"]; !served {
		t.Fatalf("the route is missing from %v; the fixture itself is wrong", printed.Routes)
	}
	return printed.Routes["GET /v1/decided"]
}

// TestRefusalsReadADecisionsOwnRefusalBody holds the generated reference to the refusals a route
// answers through a decision's own body. Its control is the same route whose call takes one
// argument more, which is no decision refusal and must print no code: without it a reader cannot
// tell a route refgen read from one it passed over in silence.
func TestRefusalsReadADecisionsOwnRefusalBody(t *testing.T) {
	want := []string{"403 GITHUB_REQUEST_NOT_ALLOWED"}
	if got := decidedRefusals(t, `w, "GITHUB_REQUEST_NOT_ALLOWED"`); !slices.Equal(got, want) {
		t.Fatalf("a route that answers a decision's refusal body printed %v, want %v", got, want)
	}
	if got := decidedRefusals(t, `w, "GITHUB_REQUEST_NOT_ALLOWED", "extra"`); len(got) != 0 {
		t.Fatalf("the control, a call of another shape, printed %v; it must print nothing, or this test cannot fail on a generator that reads no decision refusal", got)
	}
}
