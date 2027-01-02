package api_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	pathMoverAccount = "system:serviceaccount:example-ns:example-session-move"
	pathSession      = "ses_Example-Session"
	pathRoute        = "/v1/nats/sessions/" + pathSession + "/path"
	pathListRoute    = "/v1/nats/sessions?changed_since=2026-01-02T03:04:05Z"
	pathTransfer     = "0123456789abcdef0123456789abcdef"
	pathLink         = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	pathAfter        = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	pathMove         = `{"transfer":"` + pathTransfer + `","from":"legacy","to":"native","after":"` + pathAfter + `"}`
	pathNewLink      = `{"from":"any","to":"native","after":"` + pathAfter + `"}`
	pathStep         = `{"from":"none","to":"legacy"}`
	pathRestore      = `{"from":"any","to":"native","transfer":"` + pathTransfer + `","place":7}`
)

const (
	pathChangeJSON = `{"place":1,"link":"` + pathLink + `","at":"2026-01-02T03:04:05.123456Z","transfer":"` + pathTransfer + `","from":"legacy","to":"native"}`
	pathStateJSON  = `"path":"legacy","change":` + pathChangeJSON + `,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":false`
)

func pathChange() sessionpath.Change {
	at := time.Date(2026, 1, 2, 5, 4, 5, 123456000, time.FixedZone("two hours east", 2*60*60))
	return sessionpath.Change{
		Place: 1, Link: pathLink, Transfer: pathTransfer, From: sessionpath.Legacy, To: sessionpath.Native,
		At: at, FromPathEnds: at.Add(12 * time.Minute),
	}
}

type changedSinceCall struct {
	since time.Time
	after string
}

type fakePaths struct {
	change       func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error)
	read         func(session string) (sessionpath.State, error)
	changedSince func(changedSinceCall) ([]sessionpath.SessionChange, string, error)

	mu      sync.Mutex
	changes []sessionpath.ChangeRequest
	rules   []sessionpath.Rules
	reads   []string
	lists   []changedSinceCall
}

func (f *fakePaths) Change(_ context.Context, rules sessionpath.Rules, r sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes, f.rules = append(f.changes, r), append(f.rules, rules)
	return f.change(r)
}

func (f *fakePaths) Read(_ context.Context, session string) (sessionpath.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, session)
	return f.read(session)
}

func (f *fakePaths) ChangedSince(_ context.Context, since time.Time, after string, limit int) ([]sessionpath.SessionChange, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit < 1 {
		return nil, "", errors.New("a page of no session")
	}
	call := changedSinceCall{since, after}
	f.lists = append(f.lists, call)
	return f.changedSince(call)
}

func (f *fakePaths) requireUntouched(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.changes)+len(f.reads)+len(f.lists) != 0 {
		t.Fatalf("the store was asked: changes %+v, reads %v, lists %v; want no call", f.changes, f.reads, f.lists)
	}
}

type pathRig struct {
	url           string
	store         *fakePaths
	issuer, other *oidctest.Issuer
	signer, alien *oidctest.Key
}

func newPathRig(t *testing.T, store *fakePaths, configure func(*api.Deps)) *pathRig {
	t.Helper()
	r := &pathRig{store: store, issuer: oidctest.New(t), other: oidctest.New(t)}
	r.signer, r.alien = r.issuer.PublishKey(t, "nats-key"), r.other.PublishKey(t, "other-key")
	provider, err := kubernetes.New(kubernetes.Config{
		Issuers:   []oidc.NamedIssuer{{Name: "first", URL: r.issuer.URL()}, {Name: "second", URL: r.other.URL()}},
		Audiences: []string{holdNATSAudience},
		WaitArm:   testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	services, err := config.ParseNATSServices(holdServices+" session-move/-/*="+pathMoverAccount, boot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	first := []string{"first"}
	tokens := natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{holdNATSAudience})}}
	deps := api.Deps{
		Enroll:   &enroll.Service{Store: storetest.Open(t)},
		NATSHold: api.NATSHold{OperatorAccount: inCluster(holdOperatorAccount), OperatorIssuers: first},
		SessionPaths: api.SessionPaths{
			Store: store, Rules: sessionpath.Rules{Offer: sessionpath.Offered}, Token: tokens.Verify,
			Movers: config.NATSCallout{Services: services}.SessionMovers(),
		},
	}
	for i := range deps.SessionPaths.Movers {
		deps.SessionPaths.Movers[i].Issuers = first
	}
	if configure != nil {
		configure(&deps)
	}
	mux := http.NewServeMux()
	api.Register(mux, deps)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	r.url = server.URL
	return r
}

func (r *pathRig) claims(account string, age, left time.Duration) map[string]any {
	claims := r.issuer.Claims(account, holdNATSAudience)
	now := time.Now()
	claims["iat"], claims["exp"] = now.Add(-age).Unix(), now.Add(left).Unix()
	return claims
}

func (r *pathRig) token(t *testing.T, account string) string {
	t.Helper()
	return r.issuer.Mint(t, r.signer, r.claims(account, 5*time.Second, 10*time.Minute))
}

func (r *pathRig) call(t *testing.T, method, path, token, body string) answered {
	t.Helper()
	headers := map[string]string{"Content-Type": "application/json"}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return send(t, http.DefaultClient, request(t, method, r.url+path, strings.NewReader(body), headers))
}

func answeredExactly(t *testing.T, what string, got answered, status int, retryAfter, body string) {
	t.Helper()
	t.Logf("%s\n%d %s", what, got.status, got.body)
	if got.status != status || strings.TrimSuffix(string(got.body), "\n") != body || got.header.Get("Retry-After") != retryAfter {
		t.Errorf("%s = %d (Retry-After %q) %s\nwant %d (Retry-After %q) %s", what, got.status, got.header.Get("Retry-After"), got.body, status, retryAfter, body)
	}
	if contentType := got.header.Get("Content-Type"); contentType != "application/json" {
		t.Errorf("%s answers the Content-Type %q, want application/json", what, contentType)
	}
}

type pathCall struct{ method, path, body string }

func pathCalls() map[string]pathCall {
	return map[string]pathCall{
		"change": {http.MethodPut, pathRoute, pathMove},
		"read":   {http.MethodGet, pathRoute, ""},
		"list":   {http.MethodGet, pathListRoute, ""},
	}
}

func servingPaths() *fakePaths {
	change := pathChange()
	return &fakePaths{
		change: func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
			return sessionpath.Changed{Path: "native", Change: &change}, nil, nil
		},
		read: func(string) (sessionpath.State, error) { return sessionpath.State{Path: "native"}, nil },
		changedSince: func(changedSinceCall) ([]sessionpath.SessionChange, string, error) {
			return nil, "", nil
		},
	}
}

func TestAChangeOfASessionsPathAnswersThePathNowAndTheChange(t *testing.T) {
	t.Parallel()
	change := pathChange()
	restored := change
	restored.Place, restored.FromPathEnds = 7, restored.At
	for _, tc := range []struct {
		name, caller, body string
		offer              sessionpath.Offer
		changed            sessionpath.Changed
		asked              sessionpath.ChangeRequest
		want               string
	}{
		{
			"the first change", pathMoverAccount, pathMove, sessionpath.Offered,
			sessionpath.Changed{Path: "native", Change: &change},
			sessionpath.ChangeRequest{Session: pathSession, Transfer: pathTransfer, From: "legacy", To: "native", After: pathAfter, By: pathMoverAccount},
			`{"path":"native","change":` + pathChangeJSON + `,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":false}`,
		},
		{
			"a repeat after a move back", pathMoverAccount, pathMove, sessionpath.NotOffered,
			sessionpath.Changed{Path: "legacy", Change: &change, FromPathEnded: true},
			sessionpath.ChangeRequest{Session: pathSession, Transfer: pathTransfer, From: "legacy", To: "native", After: pathAfter, By: pathMoverAccount},
			`{"path":"legacy","change":` + pathChangeJSON + `,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":true}`,
		},
		{
			"a repeat after the row lapsed", holdOperatorAccount, pathMove, sessionpath.Offered,
			sessionpath.Changed{Path: "none", Change: &change, FromPathEnded: true},
			sessionpath.ChangeRequest{Session: pathSession, Transfer: pathTransfer, From: "legacy", To: "native", After: pathAfter, By: holdOperatorAccount, Operator: true},
			`{"path":"none","change":` + pathChangeJSON + `,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":true}`,
		},
		{
			"the operator's step", holdOperatorAccount, pathStep, sessionpath.NotOffered,
			sessionpath.Changed{Path: "legacy"},
			sessionpath.ChangeRequest{Session: pathSession, From: "none", To: "legacy", By: holdOperatorAccount, Operator: true},
			`{"path":"legacy"}`,
		},
		{
			"after a restore", holdOperatorAccount, pathRestore, sessionpath.Restoring,
			sessionpath.Changed{Path: "native", Change: &restored, FromPathEnded: true},
			sessionpath.ChangeRequest{Session: pathSession, Transfer: pathTransfer, From: "any", To: "native", Place: 7, By: holdOperatorAccount, Operator: true},
			`{"path":"native","change":` + strings.Replace(pathChangeJSON, `"place":1`, `"place":7`, 1) + `,"from_path_ends":"2026-01-02T03:04:05.123456Z","from_path_ended":true}`,
		},
		{
			"after a restore, without a move", holdOperatorAccount, `{"from":"any","to":"native"}`, sessionpath.Restoring,
			sessionpath.Changed{Path: "native"},
			sessionpath.ChangeRequest{Session: pathSession, From: "any", To: "native", By: holdOperatorAccount, Operator: true},
			`{"path":"native"}`,
		},
		{
			"a new link", holdOperatorAccount, pathNewLink, sessionpath.Offered,
			sessionpath.Changed{Path: "native", Link: pathLink},
			sessionpath.ChangeRequest{Session: pathSession, From: "any", To: "native", After: pathAfter, By: holdOperatorAccount, Operator: true},
			`{"path":"native","link":"` + pathLink + `"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := servingPaths()
			store.change = func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
				return tc.changed, nil, nil
			}
			rules := sessionpath.Rules{Offer: tc.offer, NewSessions: sessionpath.Native}
			rig := newPathRig(t, store, func(d *api.Deps) { d.SessionPaths.Rules = rules })
			answeredExactly(t, "PUT "+pathRoute+"\n"+tc.body, rig.call(t, http.MethodPut, pathRoute, rig.token(t, tc.caller), tc.body), http.StatusOK, "", tc.want)
			if !slices.Equal(store.changes, []sessionpath.ChangeRequest{tc.asked}) {
				t.Errorf("the store was asked %+v, want once %+v", store.changes, tc.asked)
			}
			if !reflect.DeepEqual(store.rules, []sessionpath.Rules{rules}) {
				t.Errorf("the store was given the rules %+v, want %+v", store.rules, rules)
			}
		})
	}
}

func TestEachRefusalOfASessionsPathHasItsStatusAndError(t *testing.T) {
	t.Parallel()
	change := pathChange()
	for _, tc := range []struct {
		name, code string
		state      sessionpath.Changed
		status     int
		want       string
	}{
		{"invalid", "invalid", sessionpath.Changed{}, http.StatusBadRequest, `{"error":"invalid","message":"an example reason"}`},
		{"not_operator", "not_operator", sessionpath.Changed{}, http.StatusForbidden,
			`{"error":"not_operator","message":"\"from\": \"any\" without an \"after\" is the operator's alone"}`},
		{"no_path", "no_path", sessionpath.Changed{Path: "none"}, http.StatusNotFound,
			`{"error":"no_path","message":"no path is stored for the session, and its newest change is not to native","path":"none"}`},
		{"no_path_after_a_change", "no_path", sessionpath.Changed{Path: "none", Change: &change, FromPathEnded: true}, http.StatusNotFound,
			`{"error":"no_path","message":"no path is stored for the session, and its newest change is not to native","path":"none","change":` + pathChangeJSON + `,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":true}`},
		{"other_path", "other_path", sessionpath.Changed{Path: "legacy", Change: &change}, http.StatusConflict,
			`{"error":"other_path","message":"an example reason",` + pathStateJSON + `}`},
		{"change_open", "change_open", sessionpath.Changed{Path: "legacy", Change: &change}, http.StatusConflict,
			`{"error":"change_open","message":"another move changed the session's path, and from_path_ended is still false: send the request again later",` + pathStateJSON + `}`},
		{"transfer_used", "transfer_used", sessionpath.Changed{Path: "legacy", Change: &change}, http.StatusConflict,
			`{"error":"transfer_used","message":"the transfer is the id of another session's move",` + pathStateJSON + `}`},
		{"program_too_old", "program_too_old", sessionpath.Changed{Path: "legacy", Change: &change}, http.StatusConflict,
			`{"error":"program_too_old","message":"the session's last token request did not say that its program can run \"to\", or there was none: start or update the program",` + pathStateJSON + `}`},
		{"not_offered", "not_offered", sessionpath.Changed{Path: "legacy", Change: &change}, http.StatusConflict,
			`{"error":"not_offered","message":"the stack does not offer native to this session",` + pathStateJSON + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := servingPaths()
			store.change = func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
				return sessionpath.Changed{}, &sessionpath.ChangeRefused{Code: tc.code, Why: "an example reason", Changed: tc.state}, nil
			}
			rig := newPathRig(t, store, nil)
			answeredExactly(t, "PUT "+pathRoute+"\n"+pathMove, rig.call(t, http.MethodPut, pathRoute, rig.token(t, pathMoverAccount), pathMove), tc.status, "", tc.want)
		})
	}
}

func TestARefusalThatTheRouteDoesNotKnowIsNoAnswer(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	store.change = func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
		return sessionpath.Changed{Path: "native"}, &sessionpath.ChangeRefused{Code: "example_code"}, nil
	}
	rig := newPathRig(t, store, nil)
	answeredExactly(t, "a refusal of an unknown code", rig.call(t, http.MethodPut, pathRoute, rig.token(t, pathMoverAccount), pathMove),
		http.StatusInternalServerError, "", `{"code":"INTERNAL","error":"change the session's path failed"}`)
}

// TestAnInvalidChangeIsRefusedWithoutTheDatabase asks the shipped store with no database behind it: a
// look at one is a panic, and no answer.
func TestAnInvalidChangeIsRefusedWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	const (
		transfer = `"transfer":"` + pathTransfer + `"`
		object   = "body must be one valid JSON object: "
		from     = `\"from\" is legacy, native, none or any`
		to       = `\"to\" is legacy or native`
		hex      = `\"transfer\" is 32 lower-case hex characters`
		after    = `"after":"` + pathAfter + `"`
		link     = `\"after\" is 64 lower-case hex characters`
		move     = `\"from\": \"legacy\" or \"native\" takes a \"transfer\", the other path in \"to\" and the present link in \"after\", and no \"place\"`
		step     = `\"from\": \"none\" takes \"to\": \"legacy\", and no \"transfer\", no \"place\" and no \"after\"`
		restore  = `\"from\": \"any\" takes a \"transfer\" with a \"place\" from 1 to 9007199254740991, or neither`
		newLink  = `\"from\": \"any\" with an \"after\" takes no \"transfer\" and no \"place\"`
		restored = `\"from\": \"any\" takes no \"after\" while the stack's setting says that a restore is not finished`
		empty    = `\"transfer\", \"place\" and \"after\" are left out where they have no value`
	)
	for _, tc := range []struct{ name, body, message string }{
		{"no body", ``, object + "the body ends before its JSON value does"},
		{"no JSON", `from=legacy`, object + "a JSON syntax error at byte 2"},
		{"an array", `[]`, object + "the body is not a JSON object"},
		{"null", `null`, to},
		{"an empty object", `{}`, to},
		{"two objects", pathMove + pathMove, object + "the body holds more than one JSON value, or does not decode"},
		{"a bracket after the object", pathMove + `]`, object + "a JSON syntax error at byte 153"},
		{"a brace after the object", pathMove + `}`, object + "a JSON syntax error at byte 153"},
		{"spaces over the limit", pathMove + strings.Repeat(" ", 1<<20), "the body exceeds 1048576 bytes"},
		{"an unknown field", `{` + transfer + `,"from":"legacy","to":"native","force":true}`, object + "it holds a field the route does not take"},
		{"a body over the limit", `{"from":"` + strings.Repeat("a", 1<<20) + `"}`, "the body exceeds 1048576 bytes"},
		{"no from", `{` + transfer + `,"to":"native"}`, from},
		{"an unknown from", `{` + transfer + `,"from":"Legacy","to":"native"}`, from},
		{"no to", `{` + transfer + `,"from":"legacy"}`, to},
		{"an unknown to", `{` + transfer + `,"from":"legacy","to":"none"}`, to},
		{"no transfer", `{"from":"legacy","to":"native",` + after + `}`, move},
		{"no after", `{` + transfer + `,"from":"legacy","to":"native"}`, move},
		{"an empty after", `{` + transfer + `,"from":"legacy","to":"native","after":""}`, empty},
		{"a short after", `{` + transfer + `,"from":"legacy","to":"native","after":"` + pathAfter[1:] + `"}`, link},
		{"an after in capitals", `{` + transfer + `,"from":"legacy","to":"native","after":"` + strings.ToUpper(pathAfter) + `"}`, link},
		{"none with an after", `{"from":"none","to":"legacy",` + after + `}`, step},
		{"any with an after and a move", `{` + transfer + `,"from":"any","to":"native","place":7,` + after + `}`, newLink},
		{"any with an after during a restore", pathNewLink, restored},
		{"from and to alike", `{` + transfer + `,"from":"native","to":"native",` + after + `}`, move},
		{"a place beside a path", `{` + transfer + `,"from":"legacy","to":"native","place":1,` + after + `}`, move},
		{"an empty transfer", `{"transfer":"","from":"legacy","to":"native"}`, empty},
		{"a short transfer", `{"transfer":"` + pathTransfer[1:] + `","from":"legacy","to":"native"}`, hex},
		{"a transfer in capitals", `{"transfer":"` + strings.ToUpper(pathTransfer) + `","from":"legacy","to":"native"}`, hex},
		{"a number as transfer", `{"transfer":1,"from":"legacy","to":"native"}`, object + `the field \"transfer\" does not decode to Go string`},
		{"none to native", `{"from":"none","to":"native"}`, step},
		{"none with a transfer", `{` + transfer + `,"from":"none","to":"legacy"}`, step},
		{"none with a place", `{"from":"none","to":"legacy","place":1}`, step},
		{"any with a transfer alone", `{` + transfer + `,"from":"any","to":"native"}`, restore},
		{"any with a place alone", `{"from":"any","to":"native","place":7}`, restore},
		{"any at the place 0", `{` + transfer + `,"from":"any","to":"native","place":0}`, empty},
		{"any below the place 1", `{` + transfer + `,"from":"any","to":"native","place":-1}`, restore},
		{"any above the highest place", `{` + transfer + `,"from":"any","to":"native","place":9007199254740992}`, restore},
		{"any at half a place", `{` + transfer + `,"from":"any","to":"native","place":1.5}`, object + `the field \"place\" does not decode to Go int64`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPathRig(t, nil, func(d *api.Deps) {
				d.SessionPaths.Store, d.SessionPaths.Rules.Offer = sessionpath.Store{}, sessionpath.Restoring
			})
			for _, caller := range []string{holdOperatorAccount, pathMoverAccount} {
				answeredExactly(t, "PUT "+pathRoute+" by "+caller, rig.call(t, http.MethodPut, pathRoute, rig.token(t, caller), tc.body),
					http.StatusBadRequest, "", `{"error":"invalid","message":"`+tc.message+`"}`)
			}
		})
	}
}

func TestAKeptRefusalSaysThatANewTryIsANewMove(t *testing.T) {
	t.Parallel()
	const message = `"message":"this move was refused before, for the same reason, and stays refused: a new try is a new move, with another transfer"`
	for code, status := range map[string]int{
		"no_path": http.StatusNotFound, "other_path": http.StatusConflict, "program_too_old": http.StatusConflict, "not_offered": http.StatusConflict,
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			store := servingPaths()
			store.change = func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
				return sessionpath.Changed{}, &sessionpath.ChangeRefused{Code: code, Before: true, Changed: sessionpath.Changed{Path: "legacy"}}, nil
			}
			rig := newPathRig(t, store, nil)
			answeredExactly(t, "a move that was refused before", rig.call(t, http.MethodPut, pathRoute, rig.token(t, pathMoverAccount), pathMove), status, "",
				`{"error":"`+code+`",`+message+`,"path":"legacy"}`)
		})
	}
}

//nolint:paralleltest // logtest.SetDefault captures every line that the route writes to the process-wide logger.
func TestTheLogSaysWhoGaveAPathANewLink(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	store := servingPaths()
	moved := store.change
	store.change = func(asked sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
		if asked.From == "any" {
			return sessionpath.Changed{Path: "native", Link: pathLink}, nil, nil
		}
		return moved(asked)
	}
	rig := newPathRig(t, store, nil)
	for _, caller := range []string{pathMoverAccount, holdOperatorAccount} {
		seen := len(capture.Records())
		for _, body := range []string{pathMove, pathNewLink} {
			if got := rig.call(t, http.MethodPut, pathRoute, rig.token(t, caller), body); got.status != http.StatusOK {
				t.Fatalf("%s by %s = %d %s, want 200", body, caller, got.status, got.body)
			}
		}
		var lines []map[string]any
		for _, record := range capture.Records()[seen:] {
			if record.Message == "login: a session's path got a new link" {
				fields := map[string]any{}
				record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
				lines = append(lines, fields)
			}
		}
		if want := []map[string]any{{"session": pathSession, "by": caller}}; !reflect.DeepEqual(lines, want) {
			t.Errorf("after a move and a new link by %s the log has %v, want %v", caller, lines, want)
		}
	}
}

func TestTheMoveToolMovesNoSessionFromAnyPath(t *testing.T) {
	t.Parallel()
	rig := newPathRig(t, nil, func(d *api.Deps) { d.SessionPaths.Store = sessionpath.Store{} })
	for name, body := range map[string]string{
		"request":                  pathRestore,
		"request at the place 0":   `{"transfer":"` + pathTransfer + `","from":"any","to":"native","place":0}`,
		"request with no transfer": `{"transfer":"","from":"any","to":"native"}`,
		"request with no after":    `{"from":"any","to":"native","after":""}`,
	} {
		answeredExactly(t, "the move tool's "+name, rig.call(t, http.MethodPut, pathRoute, rig.token(t, pathMoverAccount), body),
			http.StatusForbidden, "", `{"error":"not_operator","message":"\"from\": \"any\" without an \"after\" is the operator's alone"}`)
	}
}

func TestDuringARestoreTheMoveToolTriesAgain(t *testing.T) {
	t.Parallel()
	const tryAgain = `{"error":"try_again","message":"a restore of the sessions' paths is not finished: send the same request again after Retry-After"}`
	store := servingPaths()
	store.change = func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
		return sessionpath.Changed{}, &sessionpath.ChangeRefused{Code: "try_again"}, nil
	}
	rig := newPathRig(t, store, func(d *api.Deps) { d.SessionPaths.Rules.Offer = sessionpath.Restoring })
	for name, call := range pathCalls() {
		answeredExactly(t, "the move tool's "+name, rig.call(t, call.method, call.path, rig.token(t, pathMoverAccount), call.body), http.StatusServiceUnavailable, "5", tryAgain)
	}
	if len(store.reads)+len(store.lists) != 0 {
		t.Fatalf("the store was asked for %v and %v; want no read for the move tool", store.reads, store.lists)
	}
	answeredExactly(t, "the move tool's senseless request", rig.call(t, http.MethodGet, pathListRoute+"&example=1", rig.token(t, pathMoverAccount), ""), http.StatusBadRequest, "",
		`{"error":"invalid","message":"the query takes changed_since and after, each at most once"}`)
	for _, read := range []string{"read", "list"} {
		call := pathCalls()[read]
		if got := rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), ""); got.status != http.StatusOK {
			t.Errorf("the operator's %s = %d %s, want 200", read, got.status, got.body)
		}
	}
}

func TestTheStoredPathSaysWhetherNativeIsOffered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		rules sessionpath.Rules
		want  bool
	}{
		{"to-nobody", sessionpath.Rules{}, false},
		{"to-everybody", sessionpath.Rules{Offer: sessionpath.Offered}, true},
		{"to-this-session", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: []string{pathSession}}, true},
		{"to-another-session", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: []string{"example-other"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPathRig(t, servingPaths(), func(d *api.Deps) { d.SessionPaths.Rules = tc.rules })
			answeredExactly(t, "GET "+pathRoute, rig.call(t, http.MethodGet, pathRoute, rig.token(t, pathMoverAccount), ""), http.StatusOK, "",
				`{"path":"native","program_paths":null,"offered":`+strconv.FormatBool(tc.want)+`,"changes":[]}`)
		})
	}
}

// The operator who had no answer sends the request of a restore again, also after the setting has
// gone back, and gets the change that it made. Only the store can tell that repeat from a new request.
func TestTheOperatorsRepeatAfterARestoreReachesTheStore(t *testing.T) {
	t.Parallel()
	change := pathChange()
	change.Place = 7
	store := servingPaths()
	store.change = func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
		return sessionpath.Changed{Path: "native", Change: &change, FromPathEnded: true}, nil, nil
	}
	rig := newPathRig(t, store, nil)
	answeredExactly(t, "a repeat after the setting went back", rig.call(t, http.MethodPut, pathRoute, rig.token(t, holdOperatorAccount), pathRestore), http.StatusOK, "",
		`{"path":"native","change":`+strings.Replace(pathChangeJSON, `"place":1`, `"place":7`, 1)+`,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":true}`)
}

func TestTheSessionInThePathIsKeptAsItIsWritten(t *testing.T) {
	t.Parallel()
	const personPod = "pod/5F9E1C1E-0000-4000-8000-000000000001"
	for name, session := range map[string]string{
		"capitals": pathSession, "a person's pod": personPod, "a percent sign": "ses_100%", "letters outside ASCII": "ses_Größe",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !exchange.ValidStoredSession(session) {
				t.Fatalf("%q is no session that the broker stores", session)
			}
			store := servingPaths()
			rig := newPathRig(t, store, nil)
			path := "/v1/nats/sessions/" + url.PathEscape(session) + "/path"
			for _, call := range []pathCall{{http.MethodGet, path, ""}, {http.MethodPut, path, pathMove}} {
				if got := rig.call(t, call.method, call.path, rig.token(t, pathMoverAccount), call.body); got.status != http.StatusOK {
					t.Fatalf("%s %s = %d %s, want 200", call.method, call.path, got.status, got.body)
				}
			}
			if !slices.Equal(store.reads, []string{session}) || len(store.changes) != 1 || store.changes[0].Session != session {
				t.Fatalf("the store was asked to read %q and to change %+v, want the session %q in both", store.reads, store.changes, session)
			}
		})
	}
}

func TestANameThatNoSessionHasReachesNoStore(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	rig := newPathRig(t, store, nil)
	for name, session := range map[string]string{
		"a wildcard": "ses_*", "a space": "ses a", "a control character": "ses\x01", "too long": strings.Repeat("s", exchange.MaxSessionBytes+1),
		"not UTF-8": "ses\xff", "a person's pod without its uid": "pod/",
	} {
		t.Run(name, func(t *testing.T) {
			path := "/v1/nats/sessions/" + url.PathEscape(session) + "/path"
			for _, call := range []pathCall{{http.MethodGet, path, ""}, {http.MethodPut, path, pathMove}} {
				answeredExactly(t, call.method+" of "+name, rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), call.body),
					http.StatusBadRequest, "", `{"error":"invalid","message":"the address names no session id that the broker stores"}`)
			}
		})
	}
	store.requireUntouched(t)
}

func TestTheStoredPathOfASessionAnswersEachChangeWithItsOwnTimes(t *testing.T) {
	t.Parallel()
	first := pathChange()
	back := first
	back.Place, back.Link, back.From, back.To = 2, strings.Repeat("ab", 32), sessionpath.Native, sessionpath.Legacy
	back.At, back.FromPathEnds = first.At.Add(24*time.Hour), first.FromPathEnds.Add(24*time.Hour)
	toUnknown := first
	toUnknown.To = sessionpath.StoredUnknown
	for _, tc := range []struct {
		name  string
		state sessionpath.State
		want  string
	}{
		{"there and back", sessionpath.State{Path: "legacy", Link: pathAfter, Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native},
			Changes: []sessionpath.RecordedChange{{Change: first, FromPathEnded: true}, {Change: back}}},
			`{"path":"legacy","link":"` + pathAfter + `","program_paths":["legacy","native"],"offered":true,"changes":[` +
				`{"place":1,"link":"` + pathLink + `","at":"2026-01-02T03:04:05.123456Z","transfer":"` + pathTransfer + `","from":"legacy","to":"native","from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":true},` +
				`{"place":2,"link":"` + strings.Repeat("ab", 32) + `","at":"2026-01-03T03:04:05.123456Z","transfer":"` + pathTransfer + `","from":"native","to":"legacy","from_path_ends":"2026-01-03T03:16:05.123456Z","from_path_ended":false}]}`},
		{"never moved", sessionpath.State{Path: "native", Link: pathAfter, Programs: []sessionpath.Path{sessionpath.Native}},
			`{"path":"native","link":"` + pathAfter + `","program_paths":["native"],"offered":true,"changes":[]}`},
		{"no stored path", sessionpath.State{Path: "none"},
			`{"path":"none","program_paths":null,"offered":true,"changes":[]}`},
		{"a path and a change of words not known", sessionpath.State{Path: "unknown", Changes: []sessionpath.RecordedChange{{Change: toUnknown}}},
			`{"path":"unknown","program_paths":null,"offered":true,"changes":[` + strings.TrimSuffix(strings.Replace(pathChangeJSON, `"to":"native"`, `"to":"unknown"`, 1), "}") +
				`,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":false}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := servingPaths()
			store.read = func(string) (sessionpath.State, error) { return tc.state, nil }
			rig := newPathRig(t, store, nil)
			for _, caller := range []string{holdOperatorAccount, pathMoverAccount} {
				answeredExactly(t, "GET "+pathRoute, rig.call(t, http.MethodGet, pathRoute, rig.token(t, caller), ""), http.StatusOK, "", tc.want)
			}
		})
	}
}

func TestTheChangedSessionsComeInPages(t *testing.T) {
	t.Parallel()
	const last = "pod/A&B+C"
	first, second := pathChange(), pathChange()
	second.Place, second.From, second.To = 2, sessionpath.StoredUnknown, sessionpath.Legacy
	store := servingPaths()
	store.changedSince = func(call changedSinceCall) ([]sessionpath.SessionChange, string, error) {
		switch call.after {
		case "":
			return []sessionpath.SessionChange{{Session: last, Changed: sessionpath.Changed{Path: "native", Change: &first}}}, last, nil
		case last:
			return []sessionpath.SessionChange{{Session: pathSession, Changed: sessionpath.Changed{Path: "unknown", Change: &second, FromPathEnded: true}}}, "", nil
		}
		return nil, "", nil
	}
	rig := newPathRig(t, store, nil)
	for _, caller := range []string{holdOperatorAccount, pathMoverAccount} {
		store.lists = nil
		page := rig.call(t, http.MethodGet, pathListRoute, rig.token(t, caller), "")
		answeredExactly(t, "GET "+pathListRoute, page, http.StatusOK, "",
			`{"changes":[{"session":"pod/A\u0026B+C","path":"native","change":`+pathChangeJSON+`,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":false}],"next":"pod/A\u0026B+C"}`)
		next := pathListRoute + "&after=" + url.QueryEscape(decode[struct{ Next string }](t, page.body).Next)
		answeredExactly(t, "GET "+next, rig.call(t, http.MethodGet, next, rig.token(t, caller), ""), http.StatusOK, "",
			`{"changes":[{"session":"`+pathSession+`","path":"unknown","change":`+
				strings.Replace(strings.Replace(pathChangeJSON, `"place":1`, `"place":2`, 1), `"from":"legacy","to":"native"`, `"from":"unknown","to":"legacy"`, 1)+
				`,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":true}]}`)
		since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		if want := []changedSinceCall{{since, ""}, {since, last}}; !slices.EqualFunc(store.lists, want, func(a, b changedSinceCall) bool { return a.since.Equal(b.since) && a.after == b.after }) {
			t.Fatalf("the store was asked %v, want %v", store.lists, want)
		}
	}
	beyond := pathListRoute + "&after=zzz"
	answeredExactly(t, "GET "+beyond, rig.call(t, http.MethodGet, beyond, rig.token(t, pathMoverAccount), ""), http.StatusOK, "", `{"changes":[]}`)

	store.lists = nil
	const escaped = "/v1/nats/sessions?changed_since=2026-01-02T05:04:05.5%2B02:00"
	answeredExactly(t, "GET "+escaped, rig.call(t, http.MethodGet, escaped, rig.token(t, pathMoverAccount), ""), http.StatusOK, "",
		`{"changes":[{"session":"pod/A\u0026B+C","path":"native","change":`+pathChangeJSON+`,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":false}],"next":"pod/A\u0026B+C"}`)
	if want := time.Date(2026, 1, 2, 3, 4, 5, 500000000, time.UTC); len(store.lists) != 1 || !store.lists[0].since.Equal(want) {
		t.Fatalf("the store was asked %v, want once since %v", store.lists, want)
	}
}

func TestAnInvalidQuestionForTheChangedSessionsReachesNoStore(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	rig := newPathRig(t, store, nil)
	const (
		query = `the query takes changed_since and after, each at most once`
		since = `changed_since is an RFC 3339 time, such as 2026-01-02T03:04:05Z, with a + in it written %2B`
		after = `after is the next of the page before`
	)
	for _, tc := range []struct{ name, query, message string }{
		{"no query", "", since},
		{"an empty time", "?changed_since=", since},
		{"a day", "?changed_since=2026-01-02", since},
		{"a bare plus", "?changed_since=2026-01-02T03:04:05+02:00", since},
		{"two times", "?changed_since=2026-01-02T03:04:05Z&changed_since=2026-01-03T03:04:05Z", query},
		{"an unknown name", "?changed_since=2026-01-02T03:04:05Z&aftr=ses_a", query},
		{"a broken escape", "?changed_since=2026-01-02T03:04:05Z&after=%zz", query},
		{"an empty after", "?changed_since=2026-01-02T03:04:05Z&after=", after},
		{"an after that is no session", "?changed_since=2026-01-02T03:04:05Z&after=%00", after},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answeredExactly(t, "GET /v1/nats/sessions"+tc.query, rig.call(t, http.MethodGet, "/v1/nats/sessions"+tc.query, rig.token(t, holdOperatorAccount), ""),
				http.StatusBadRequest, "", `{"error":"invalid","message":"`+tc.message+`"}`)
		})
	}
	store.requireUntouched(t)
}

func TestAStoreThatCannotBeReadIsNeverAnAnswer(t *testing.T) {
	t.Parallel()
	const secret = "the store's own words"
	unreadable := errors.New(secret)
	store := &fakePaths{
		change: func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
			return sessionpath.Changed{}, nil, unreadable
		},
		read:         func(string) (sessionpath.State, error) { return sessionpath.State{}, unreadable },
		changedSince: func(changedSinceCall) ([]sessionpath.SessionChange, string, error) { return nil, "", unreadable },
	}
	rig := newPathRig(t, store, nil)
	for name, call := range pathCalls() {
		t.Run(name, func(t *testing.T) {
			answeredExactly(t, call.method+" "+call.path, rig.call(t, call.method, call.path, rig.token(t, pathMoverAccount), call.body), http.StatusServiceUnavailable, "5",
				`{"error":"try_again","message":"the broker could not read or store the paths of the sessions: send the same request again after Retry-After"}`)
		})
	}
}

func TestAnIssuerThatCannotBeReadRefusesNoMove(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	rig := newPathRig(t, store, nil)
	rig.issuer.FailKeys(http.StatusServiceUnavailable)
	for name, call := range pathCalls() {
		t.Run(name, func(t *testing.T) {
			answeredExactly(t, call.method+" "+call.path, rig.call(t, call.method, call.path, rig.token(t, pathMoverAccount), call.body), http.StatusServiceUnavailable, "5",
				`{"error":"issuer_unavailable","message":"the broker could not check the caller's token, because its issuer's discovery document or key set could not be read: send it again after Retry-After"}`)
		})
	}
	store.requireUntouched(t)
}

const pathUnverified = `{"error":"not_operator","message":"the caller's token does not verify as a platform token of the NATS audiences"}`

func pathCallsOfAStranger() map[string]pathCall {
	calls := pathCalls()
	calls["an invalid body"] = pathCall{http.MethodPut, pathRoute, `{"force":true}`}
	calls["the operator's own request"] = pathCall{http.MethodPut, pathRoute, pathRestore}
	calls["a request for a new link"] = pathCall{http.MethodPut, pathRoute, pathNewLink}
	calls["an invalid session"] = pathCall{http.MethodGet, "/v1/nats/sessions/ses%2A/path", ""}
	calls["an invalid query"] = pathCall{http.MethodGet, "/v1/nats/sessions", ""}
	return calls
}

func TestASessionsOwnTokenReachesNoSessionsPath(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	traded, sessionToken := ts.tradeAs(t, newSigningKey(t), ts.audienceToken(t, ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience, time.Hour), ciphertest.ExchangeSession)
	if !traded.issued {
		t.Fatalf("the exchange issued no token for a session: %+v", traded)
	}
	store := servingPaths()
	rig := newPathRig(t, store, func(d *api.Deps) { d.SessionPaths.Rules.Offer = sessionpath.Restoring })
	calls := pathCallsOfAStranger()
	calls["its own path"] = pathCall{http.MethodPut, "/v1/nats/sessions/" + ciphertest.ExchangeSession + "/path", pathMove}
	for name, call := range calls {
		answeredExactly(t, name, rig.call(t, call.method, call.path, sessionToken, call.body), http.StatusForbidden, "", pathUnverified)
	}
	store.requireUntouched(t)
}

func TestNoOtherCallerReachesASessionsPath(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	rig := newPathRig(t, store, func(d *api.Deps) { d.SessionPaths.Rules.Offer = sessionpath.Restoring })
	otherIssuer := func(account string) string {
		claims := rig.other.Claims(account, holdNATSAudience)
		claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
		return rig.other.Mint(t, rig.alien, claims)
	}
	wrongAudience := rig.claims(pathMoverAccount, 5*time.Second, 10*time.Minute)
	wrongAudience["aud"] = "example-audience"
	undated := rig.claims(pathMoverAccount, 5*time.Second, 10*time.Minute)
	delete(undated, "iat")
	const (
		unlisted  = `{"error":"not_operator","message":"the caller's token names no operator entry and no session-move entry of BROKER_NATS_SERVICES"}`
		longLived = `{"error":"not_operator","message":"the caller's token names no issue time or lives longer than an hour from it"}`
	)
	for _, tc := range []struct{ name, token, want string }{
		{"no token", "", pathUnverified},
		{"another entry", rig.token(t, holdListenerAccount), unlisted},
		{"no entry", rig.token(t, "system:serviceaccount:example-ns:example-stranger"), unlisted},
		{"the operator of another issuer", otherIssuer(holdOperatorAccount), unlisted},
		{"the move tool of another issuer", otherIssuer(pathMoverAccount), unlisted},
		{"an expired token", rig.issuer.Mint(t, rig.signer, rig.claims(pathMoverAccount, 20*time.Minute, -10*time.Minute)), pathUnverified},
		{"a token of two hours", rig.issuer.Mint(t, rig.signer, rig.claims(pathMoverAccount, 5*time.Second, 2*time.Hour)), longLived},
		{"the operator with a token of two hours", rig.issuer.Mint(t, rig.signer, rig.claims(holdOperatorAccount, 5*time.Second, 2*time.Hour)), longLived},
		{"a token without an issue time", rig.issuer.Mint(t, rig.signer, undated), longLived},
		{"a token for another audience", rig.issuer.Mint(t, rig.signer, wrongAudience), pathUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, call := range pathCallsOfAStranger() {
				answeredExactly(t, name, rig.call(t, call.method, call.path, tc.token, call.body), http.StatusForbidden, "", tc.want)
			}
		})
	}
	store.requireUntouched(t)
}

func TestTheRequestsForASessionsPathHaveALimitOfTheirOwn(t *testing.T) {
	t.Parallel()
	rig := newPathRig(t, servingPaths(), func(d *api.Deps) { d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 2} })
	operator := rig.token(t, holdOperatorAccount)
	for round := range 100 {
		for name, call := range pathCalls() {
			if got := rig.call(t, call.method, call.path, operator, call.body); got.status != http.StatusOK {
				t.Fatalf("%s in round %d = %d %s, want 200", name, round+1, got.status, got.body)
			}
		}
	}
	for request, limited := range []bool{false, false, true} {
		if got := rig.call(t, http.MethodGet, "/v1/nats-hold", operator, ""); (got.status == http.StatusTooManyRequests) != limited {
			t.Fatalf("request %d for the hold after them = %d %s; want 429 for the third alone", request+1, got.status, got.body)
		}
	}
}

func TestTheRateLimitOfASessionsPathAnswersInTheGeneralForm(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	rig := newPathRig(t, store, func(d *api.Deps) { d.SessionPathLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1} })
	if got := rig.call(t, http.MethodGet, pathRoute, rig.token(t, pathMoverAccount), ""); got.status != http.StatusOK {
		t.Fatalf("the first request = %d %s, want 200", got.status, got.body)
	}
	for name, call := range pathCalls() {
		answeredExactly(t, name, rig.call(t, call.method, call.path, rig.token(t, pathMoverAccount), call.body), http.StatusTooManyRequests, "3600",
			`{"code":"RATE_LIMITED","error":"too many requests with a ServiceAccount token; try again later"}`)
		answeredExactly(t, name+" with a token that is not admitted", rig.call(t, call.method, call.path, rig.token(t, holdListenerAccount), call.body),
			http.StatusTooManyRequests, "3600", `{"code":"RATE_LIMITED","error":"too many requests with a ServiceAccount token; try again later"}`)
	}
	if len(store.reads) != 1 || len(store.changes)+len(store.lists) != 0 {
		t.Fatalf("the store was asked reads %v, changes %v, lists %v; want the first request's read alone", store.reads, store.changes, store.lists)
	}
}

func TestASessionsPathWithoutItsPartsAdmitsNobody(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	const none = `{"error":"not_operator","message":"this broker admits no caller here: BROKER_NATS_SERVICES lists no operator entry and no session-move entry, or no NATS audience verifies its token"}`
	for name, configure := range map[string]func(*api.Deps){
		"no part": func(d *api.Deps) { d.SessionPaths, d.NATSHold = api.SessionPaths{}, api.NATSHold{} },
		"no entry": func(d *api.Deps) {
			d.SessionPaths.Movers, d.NATSHold = nil, api.NATSHold{}
		},
		"no verifier": func(d *api.Deps) { d.SessionPaths.Token = nil },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPathRig(t, store, configure)
			for route, call := range pathCalls() {
				answeredExactly(t, route, rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), call.body), http.StatusForbidden, "", none)
			}
		})
	}
	store.requireUntouched(t)

	t.Run("the operator alone", func(t *testing.T) {
		rig := newPathRig(t, servingPaths(), func(d *api.Deps) { d.SessionPaths.Movers = nil })
		if got := rig.call(t, http.MethodGet, pathRoute, rig.token(t, holdOperatorAccount), ""); got.status != http.StatusOK {
			t.Fatalf("the operator without a session-move entry = %d %s, want 200", got.status, got.body)
		}
	})
	t.Run("the move tool alone", func(t *testing.T) {
		rig := newPathRig(t, servingPaths(), func(d *api.Deps) { d.NATSHold = api.NATSHold{} })
		if got := rig.call(t, http.MethodGet, pathRoute, rig.token(t, pathMoverAccount), ""); got.status != http.StatusOK {
			t.Fatalf("the move tool without an operator entry = %d %s, want 200", got.status, got.body)
		}
	})
	t.Run("a verifier without a store", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("api.Register took SessionPaths.Token without a Store")
			}
		}()
		api.Register(http.NewServeMux(), api.Deps{SessionPaths: api.SessionPaths{
			Token: func(context.Context, string) (identity.Caller, error) { return identity.Caller{}, nil },
		}})
	})
}
