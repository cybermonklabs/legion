package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRefusalsPrintsEachRouteOfTheAPIPage(t *testing.T) {
	a, err := readAPI(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeRefusals(&out, a); err != nil {
		t.Fatalf("write refusals: %v", err)
	}
	var printed struct {
		Routes map[string][]string `json:"routes"`
		Bodies map[string][]string `json:"bodies"`
	}
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("decode refusals: %v\n%s", err, out.Bytes())
	}
	if len(printed.Routes) != len(a.routes) {
		t.Errorf("printed %d routes, want %d", len(printed.Routes), len(a.routes))
	}
	for _, r := range a.routes {
		route := r.Method + " " + r.Pattern
		if printed.Routes[route] == nil {
			t.Errorf("no refusal list for %s", route)
		}
	}
	const approve = "POST /v1/credential-requests/{record}/approve"
	if !slices.Contains(printed.Routes[approve], "403 DECIDE_ON_BROKER_PAGE") {
		t.Errorf("%s refusals = %q, want 403 DECIDE_ON_BROKER_PAGE", approve, printed.Routes[approve])
	}
	if fields := printed.Bodies["DECIDE_ON_BROKER_PAGE"]; !slices.Contains(fields, "approve_url") {
		t.Errorf("DECIDE_ON_BROKER_PAGE fields = %q, want approve_url", fields)
	}
}

// TestTheApprovalPagesRoutesAreReadInTheirOwnPackage reads the broker's own source, as the docs
// build does. A route whose handler is a method of *approval.Page is read in the approval package,
// where it answers HTML pages and redirects by status and no JSON; and the account approve route's
// DECIDE_ON_BROKER_PAGE refusal names the body it answers, which carries approve_url.
func TestTheApprovalPagesRoutesAreReadInTheirOwnPackage(t *testing.T) {
	a, err := readAPI(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	route := func(method, pattern string) int {
		t.Helper()
		i := slices.IndexFunc(a.routes, func(r route) bool { return r.Method == method && r.Pattern == pattern })
		if i < 0 {
			t.Fatalf("no route %s %s", method, pattern)
		}
		return i
	}

	decide := route(http.MethodPost, "/approve")
	if got, want := a.routes[decide].Dir, envoyDir+"/internal/cipher/approval"; got != want {
		t.Errorf("POST /approve's handler is read in %s, want %s", got, want)
	}
	pages := map[int]bool{}
	for _, o := range a.outcomes[decide] {
		if o.Code != "" || o.RespType != "" {
			t.Errorf("POST /approve answers %d %q with a JSON body %q, want an HTML page", o.Status, o.Code, o.RespType)
		}
		if o.Page {
			pages[o.Status] = true
		}
	}
	if !pages[http.StatusSeeOther] || !pages[http.StatusForbidden] {
		t.Errorf("POST /approve answers %v, want its 303 back to the page and its 403 refusals", pages)
	}

	approve := route(http.MethodPost, "/v1/credential-requests/{record}/approve")
	var refusal *outcome
	for _, o := range refusals(a.outcomes[approve]) {
		if o.Code == "DECIDE_ON_BROKER_PAGE" {
			refusal = &o
		}
	}
	if refusal == nil || refusal.Status != http.StatusForbidden || refusal.RespType == "" {
		t.Fatalf("the approve route's DECIDE_ON_BROKER_PAGE refusal = %+v, want a 403 naming its body", refusal)
	}
	ref, err := a.g.localStruct(refusal.RespType)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := a.g.fields(ref)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(fields, func(f jsonField) bool { return f.Name == "approve_url" }) {
		t.Errorf("the refusal's body %s = %+v, want an approve_url field", refusal.RespType, fields)
	}
}

func TestLifetimeRefusalDocumentsItsStructuredBound(t *testing.T) {
	t.Parallel()
	a, err := readAPI(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(a.routes, func(r route) bool { return r.Method == http.MethodPost && r.Pattern == "/v1/requests" })
	if index < 0 {
		t.Fatal("POST /v1/requests is missing")
	}
	found := false
	for _, out := range refusals(a.outcomes[index]) {
		if out.Code != "GRANT_REQUIRES_LIFETIME" || out.RespType == "" {
			continue
		}
		ref, err := a.g.localStruct(out.RespType)
		if err != nil {
			t.Fatal(err)
		}
		fields, err := a.g.fields(ref)
		if err != nil {
			t.Fatal(err)
		}
		found = slices.ContainsFunc(fields, func(f jsonField) bool { return f.Name == "max_lifetime_seconds" })
	}
	if !found {
		t.Fatal("the lifetime refusal does not document max_lifetime_seconds")
	}
	page, err := apiPage(a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "replaces") {
		t.Fatal("the API page does not document replaces")
	}
}

// TestAVerbatimJSONFieldIsNamedAsTheJSONItIs reads the broker's own source, as the docs build
// does. The grant-log route answers store.GrantLogEvent, whose Raw field is a json.RawMessage:
// an audit row's own detail object, passed through exactly as the row holds it, whose keys
// belong to that row's kind rather than to the Go type carrying it. refgen has to name such a
// field as the JSON it is; naming it by walking its fields is impossible, and refusing it would
// leave the one route that answers the broker's audit trail undocumentable. Its tag's omitzero
// leaves it out of an event whose row holds no detail, so the page reads it as absent too.
func TestAVerbatimJSONFieldIsNamedAsTheJSONItIs(t *testing.T) {
	a, err := readAPI(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(a.routes, func(r route) bool { return r.Method == http.MethodGet && r.Pattern == "/v1/grant-log" })
	if i < 0 {
		t.Fatal("no route GET /v1/grant-log")
	}
	var answer *outcome
	for _, o := range a.outcomes[i] {
		if o.Code == "" && o.RespType != "" {
			answer = &o
		}
	}
	if answer == nil {
		t.Fatalf("GET /v1/grant-log answers %+v, want a success naming the body it encodes", a.outcomes[i])
	}
	ref, err := a.g.localStruct(answer.RespType)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := a.g.fields(ref)
	if err != nil {
		t.Fatal(err)
	}
	events := slices.IndexFunc(fields, func(f jsonField) bool { return f.Name == "events" })
	if events < 0 || fields[events].Object == nil {
		t.Fatalf("the grant log's body %s = %+v, want an events field holding the event object", answer.RespType, fields)
	}
	event, err := a.g.fields(*fields[events].Object)
	if err != nil {
		t.Fatal(err)
	}
	raw := slices.IndexFunc(event, func(f jsonField) bool { return f.Name == "raw" })
	if raw < 0 {
		t.Fatalf("the event object = %+v, want the audit row's own detail as raw", event)
	}
	if got, want := event[raw].Type, "any JSON value or absent"; got != want {
		t.Errorf("the event's raw field is named %q, want %q: a document the broker passes through verbatim is named as the JSON it is", got, want)
	}
	if event[raw].Object != nil {
		t.Errorf("the event's raw field was read as an object of its own, whose fields the page would then list: its keys are the audit row kind's, not a Go type's")
	}
}

// TestTheSignInClassRefusesPastTheRateLimit reads the broker's own source, as the docs build
// does. authenticate's authSignIn case spends the source address's bucket before any route of
// the approval page runs, and refuses past it with the page's own 429, written by a method of
// the approval package whose receiver is a field expression. refgen has to read that refusal
// through to the page it generates, or the class reads as refusing nothing while its own doc
// text says every one of its routes spends that bucket first.
func TestTheSignInClassRefusesPastTheRateLimit(t *testing.T) {
	a, err := readAPI(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(a.classes, func(c authClass) bool { return c.Wrapper == "signInAuth" })
	if i < 0 {
		t.Fatalf("no signInAuth class among %+v", a.classes)
	}
	class := a.classes[i]
	if !slices.ContainsFunc(class.Refusals, func(o outcome) bool {
		return o.Status == http.StatusTooManyRequests && o.Page
	}) {
		t.Errorf("the %s class refuses %+v, want the approval page's 429", class.Label, class.Refusals)
	}

	page, err := apiPage(a)
	if err != nil {
		t.Fatal(err)
	}
	row := ""
	for _, line := range strings.Split(page, "\n") {
		if strings.HasPrefix(line, "| "+class.Label+" |") {
			row = line
		}
	}
	if !strings.Contains(row, "429") {
		t.Errorf("the %s row of the Authentication table is %q, want its 429 in the refusals column", class.Label, row)
	}
}

// TestTheServiceClassRefusesAnUnreadableIssuer503 reads the broker's own source, as the docs build
// does. authenticate's authService case answers a token whose issuer's discovery document or key
// set the broker cannot read through refuseIssuerUnavailable, which writes 503 ISSUER_UNAVAILABLE
// with one sentence, the answer every route that checks a ServiceAccount token gives that fault.
// refgen has to read both through that call, so the routes page lists the 503 among the class's
// refusals.
func TestTheServiceClassRefusesAnUnreadableIssuer503(t *testing.T) {
	a, err := readAPI(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(a.classes, func(c authClass) bool { return c.Wrapper == "serviceAuth" })
	if i < 0 {
		t.Fatalf("no serviceAuth class among %+v", a.classes)
	}
	class := a.classes[i]
	const code, sentence = "ISSUER_UNAVAILABLE", "the broker could not check the token, because its issuer's discovery document or key set could not be read: send it again after Retry-After"
	if !slices.ContainsFunc(class.Refusals, func(o outcome) bool {
		return o.Status == http.StatusServiceUnavailable && o.Code == code && slices.Equal(o.Messages, []string{sentence})
	}) {
		t.Errorf("the %s class refuses %+v, want a 503 %s saying %q", class.Label, class.Refusals, code, sentence)
	}
}

// TestACallOfANameTwoDeclarationsShareIsRefused: refgen runs no type checker and resolves a call
// by its name alone, so a package may declare one name on two types, as the API package declares
// UnmarshalJSON on two request bodies, and refgen reads that package while it resolves no call of
// that name. A handler calling a name declared once is read as before; a call of the shared name,
// and a route row whose handler is that name, are each refused, naming both declarations, where
// reading them would follow whichever declaration came first.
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

// TestTheCarriedRouteNamesItsBodyAndItsRefusals reads the broker's own source, as the docs build
// does. POST /v1/enrollments/carried reads its body through readCarriedBody, which decodes the
// list one id at a time rather than through readJSON, so refgen has to know that reader to name
// the route's request body, carriedBody; and its 403 and 400 are written from sentinels, so their
// messages are the sentinels' own words, not "(varies)" or a format with its verbs elided (review
// of #4355).
//
// The controls (the pull request records each run): refgen's list without readCarriedBody names no
// body; the caller checked by `err != nil` rather than by its sentinel answers the 403 "(varies)".
func TestTheCarriedRouteNamesItsBodyAndItsRefusals(t *testing.T) {
	a, err := readAPI(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(a.routes, func(r route) bool {
		return r.Method == http.MethodPost && r.Pattern == "/v1/enrollments/carried"
	})
	if i < 0 {
		t.Fatal("no route POST /v1/enrollments/carried")
	}
	if !slices.ContainsFunc(a.outcomes[i], func(o outcome) bool { return o.BodyType == "carriedBody" }) {
		t.Errorf("POST /v1/enrollments/carried reads no request body refgen can name: %+v", a.outcomes[i])
	}
	want := map[string]string{
		"SERVICE_LOGIN_REQUIRED": "only a launcher credential whose login names an account may ask",
		"INVALID_SESSION_IDS":    "session_ids must name 1 to 4096 session ids, each 1 to 255 bytes of text",
	}
	for _, o := range refusals(a.outcomes[i]) {
		part, ok := want[o.Code]
		if !ok {
			continue
		}
		if !slices.ContainsFunc(o.Messages, func(m string) bool { return strings.Contains(m, part) }) {
			t.Errorf("the route's %d %s says %q, want a message holding %q", o.Status, o.Code, o.Messages, part)
		}
		delete(want, o.Code)
	}
	for code := range want {
		t.Errorf("the route answers no %s refusal", code)
	}
}

// TestTheReleaseDocumentsEachNamesVariables reads the broker's own source, as the docs build
// does. POST /v1/grants/{id}/values answers each name the airlock holds back with the variables
// its kind declares, where a client puts the name's placeholder, so the page lists variables among
// the fields of each name, which writeFields reaches from the route's answer through its airlock
// and that airlock's names, with documentation saying what the list is. Its tag's omitzero leaves
// it out of a capability's entry, so the page reads it as an array of strings or absent.
func TestTheReleaseDocumentsEachNamesVariables(t *testing.T) {
	a, err := readAPI(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(a.routes, func(r route) bool { return r.Method == http.MethodPost && r.Pattern == "/v1/grants/{id}/values" })
	if i < 0 {
		t.Fatal("no route POST /v1/grants/{id}/values")
	}
	var answers []string
	for _, o := range a.outcomes[i] {
		if o.Code == "" && o.RespType != "" && !slices.Contains(answers, o.RespType) {
			answers = append(answers, o.RespType)
		}
	}
	if len(answers) != 1 {
		t.Fatalf("POST /v1/grants/{id}/values answers the bodies %v; want the one body the page lists the release's fields of", answers)
	}
	answer, err := a.g.localStruct(answers[0])
	if err != nil {
		t.Fatal(err)
	}
	// fieldsOf is ref's fields as the page lists them, and holding is the object ref's field name
	// holds, which the page lists under that field's path.
	fieldsOf := func(ref structRef) []jsonField {
		t.Helper()
		fields, err := a.g.fields(ref)
		if err != nil {
			t.Fatal(err)
		}
		return fields
	}
	holding := func(ref structRef, name string) structRef {
		t.Helper()
		fields := fieldsOf(ref)
		at := slices.IndexFunc(fields, func(f jsonField) bool { return f.Name == name })
		if at < 0 || fields[at].Object == nil {
			t.Fatalf("the fields of %s = %+v, want a %s field holding an object", ref.spec.Name.Name, fields, name)
		}
		return *fields[at].Object
	}
	name := holding(holding(answer, "airlock"), "names")
	fields := fieldsOf(name)
	at := slices.IndexFunc(fields, func(f jsonField) bool { return f.Name == "variables" })
	if at < 0 {
		t.Fatalf("the page lists the fields %+v of each name the airlock holds back, with no variables", fields)
	}
	if strings.TrimSpace(fields[at].Doc) == "" {
		t.Errorf("the variables field of %s has no documentation", name.spec.Name.Name)
	}
	if got, want := fields[at].Type, "array of strings or absent"; got != want {
		t.Errorf("the variables field of %s reads as %q; want %q, since a capability's entry leaves it out", name.spec.Name.Name, got, want)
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

func TestQueryParametersFollowAliasesWithoutFollowingCycles(t *testing.T) {
	t.Parallel()
	g, err := newGraph(writeTree(t, map[string]string{
		apiDir + "/queries.go": `package api
import "net/http"
type server struct{}
func (*server) direct(w http.ResponseWriter,r *http.Request) {
	_ = r.URL.Query().Get("direct")
	_ = r.URL.Query()["repeated_direct"]
}
func (*server) aliased(w http.ResponseWriter,r *http.Request) {
	query := r.URL.Query()
	alias := query
	_ = alias.Get("limit")
	_ = alias["state"]
}
func (*server) cyclic(w http.ResponseWriter,r *http.Request) {
	first := second
	second := first
	_ = first.Get("not_a_parameter")
	_ = second["not_repeated"]
}
func (*server) reassigned(w http.ResponseWriter,r *http.Request) {
	query := r.URL.Query()
	query = r.Header
	_ = query.Get("not_a_parameter")
}
`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		handler string
		want    []string
	}{
		{"direct", []string{"direct", "repeated_direct"}},
		{"aliased", []string{"limit", "state"}},
		{"cyclic", nil},
		{"reassigned", nil},
	} {
		t.Run(c.handler, func(t *testing.T) {
			outs, err := g.handlerOutcomes(route{Handler: c.handler, Dir: apiDir})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, out := range outs {
				if out.Query != "" {
					got = append(got, out.Query)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Fatalf("query parameters = %v, want %v", got, c.want)
			}
		})
	}
}

func TestThePendingReferenceNamesEveryPageParameter(t *testing.T) {
	t.Parallel()
	a, err := readAPI(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range a.routes {
		if r.Method != http.MethodGet || r.Pattern != "/v1/pending" {
			continue
		}
		var got []string
		for _, out := range a.outcomes[i] {
			if out.Query != "" && !slices.Contains(got, out.Query) {
				got = append(got, out.Query)
			}
		}
		slices.Sort(got)
		if want := []string{"after", "approver", "limit", "state"}; !slices.Equal(got, want) {
			t.Fatalf("pending query parameters = %v, want %v", got, want)
		}
		return
	}
	t.Fatal("the pending route is absent")
}
