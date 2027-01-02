package api_test

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const (
	pathSession   = "ses_Example-Session"
	pathRoute     = "/v1/nats/sessions/" + pathSession + "/path"
	pathListRoute = "/v1/nats/sessions?changed_since=2026-01-02T03:04:05Z"
	pathTransfer  = "0123456789abcdef0123456789abcdef"
	pathLink      = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	pathAfter     = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	pathMove      = `{"transfer":"` + pathTransfer + `","from":"legacy","to":"native","after":"` + pathAfter + `"}`
	pathNewLink   = `{"from":"any","to":"native","after":"` + pathAfter + `"}`
	pathStep      = `{"from":"none","to":"legacy"}`
	pathRestore   = `{"from":"any","to":"native"}`
)

const pathChangeJSON = `{"place":1,"link":"` + pathLink + `","at":"2026-01-02T03:04:05.123456Z","transfer":"` + pathTransfer + `","from":"legacy","to":"native"}`

const pathEnded = `{"error":"old_path_ended","message":"no release of the listener serves the old path, so no session changes its path: give the agent a new session. ` +
	`Only after a restore of the sessions' paths, while BROKER_NATS_SESSION_PROFILES is restore, is {\"from\": \"any\", \"to\": \"native\"} taken, with no other field"}`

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
	reads   []string
	lists   []changedSinceCall
}

func (f *fakePaths) Change(_ context.Context, _ sessionpath.Rules, r sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, r)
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
	tokens := natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{holdNATSAudience})}}
	deps := api.Deps{
		Enroll:   &enroll.Service{Store: storetest.Open(t)},
		NATSHold: api.NATSHold{OperatorAccount: inCluster(holdOperatorAccount), OperatorIssuers: []string{"first"}},
		SessionPaths: api.SessionPaths{
			Store: store, Rules: sessionpath.Rules{Offer: sessionpath.Offered}, Token: tokens.Verify,
		},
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
		"change": {http.MethodPut, pathRoute, pathRestore},
		"read":   {http.MethodGet, pathRoute, ""},
		"list":   {http.MethodGet, pathListRoute, ""},
	}
}

func servingPaths() *fakePaths {
	return &fakePaths{
		change: func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
			return sessionpath.Changed{Path: "native"}, nil, nil
		},
		read: func(string) (sessionpath.State, error) { return sessionpath.State{Path: "native"}, nil },
		changedSince: func(changedSinceCall) ([]sessionpath.SessionChange, string, error) {
			return nil, "", nil
		},
	}
}

func restoring(d *api.Deps) { d.SessionPaths.Rules.Offer = sessionpath.Restoring }

func pathStore(t *testing.T) sessionpath.Store {
	t.Helper()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	pool, err := testpool.NewPool(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return sessionpath.Store{Pool: pool, Schema: parsed.Query().Get("search_path")}
}

func TestNoSessionChangesItsPathButAfterARestore(t *testing.T) {
	t.Parallel()
	store := pathStore(t)
	onLegacy := sessionpath.ChangeRequest{From: sessionpath.FromNone, To: "legacy"}
	moved := sessionpath.ChangeRequest{From: sessionpath.FromAny, To: "native", Place: 1}
	for i, tc := range []struct {
		name   string
		stored *sessionpath.ChangeRequest
		offer  sessionpath.Offer
		body   string
		status int
		want   string
		path   string
	}{
		{"legacy-to-native", &onLegacy, sessionpath.Offered, `{"transfer":"TRANSFER","from":"legacy","to":"native","after":"LINK"}`, http.StatusConflict, pathEnded, "legacy"},
		{"native-to-legacy", &moved, sessionpath.Offered, `{"transfer":"TRANSFER","from":"native","to":"legacy","after":"LINK"}`, http.StatusConflict, pathEnded, "native"},
		{"none-to-legacy", nil, sessionpath.Offered, pathStep, http.StatusConflict, pathEnded, "none"},
		{"none-to-legacy-during-a-restore", nil, sessionpath.Restoring, pathStep, http.StatusConflict, pathEnded, "none"},
		{"any-to-legacy-during-a-restore", &moved, sessionpath.Restoring, `{"transfer":"TRANSFER","from":"any","to":"legacy","place":2}`, http.StatusConflict, pathEnded, "native"},
		{"a-numbered-change-during-a-restore", &onLegacy, sessionpath.Restoring, `{"transfer":"TRANSFER","from":"any","to":"native","place":1}`, http.StatusConflict, pathEnded, "legacy"},
		{"a-new-link", &moved, sessionpath.Offered, `{"from":"any","to":"native","after":"LINK"}`, http.StatusConflict, pathEnded, "native"},
		{"a-restores-request-without-a-restore", &onLegacy, sessionpath.Offered, pathRestore, http.StatusConflict, pathEnded, "legacy"},
		{"a-restores-request", &onLegacy, sessionpath.Restoring, pathRestore, http.StatusOK, `{"path":"native"}`, "native"},
		{"a-restores-request-of-a-moved-session", &moved, sessionpath.Restoring, pathRestore, http.StatusOK, `{"path":"native"}`, "native"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := "ses_" + tc.name
			if tc.stored != nil {
				seed := *tc.stored
				seed.Session, seed.By, seed.Operator = session, holdOperatorAccount, true
				if seed.Place != 0 {
					seed.Transfer = fmt.Sprintf("%032x", i)
				}
				if _, refused, err := store.Change(t.Context(), sessionpath.Rules{Offer: sessionpath.Restoring}, seed); err != nil || refused != nil {
					t.Fatalf("the path of %s is not stored: %+v, %v", session, refused, err)
				}
				if _, err := store.Tell(t.Context(), sessionpath.Rules{Offer: sessionpath.Offered}, sessionpath.TokenRequest{
					Session: session, Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native},
				}); err != nil {
					t.Fatal(err)
				}
			}
			read := func() sessionpath.State {
				t.Helper()
				state, err := store.Read(t.Context(), session)
				if err != nil {
					t.Fatal(err)
				}
				return state
			}
			before := read()
			body := strings.NewReplacer("LINK", before.Link, "TRANSFER", fmt.Sprintf("%032x", 0x100+i)).Replace(tc.body)
			rig := newPathRig(t, nil, func(d *api.Deps) {
				d.SessionPaths.Store, d.SessionPaths.Rules.Offer = store, tc.offer
			})
			answeredExactly(t, "PUT "+body, rig.call(t, http.MethodPut, "/v1/nats/sessions/"+session+"/path", rig.token(t, holdOperatorAccount), body), tc.status, "", tc.want)
			after := read()
			if after.Path != tc.path || !reflect.DeepEqual(after.Changes, before.Changes) {
				t.Errorf("the session has the path %s with the changes %+v, want %s with %+v", after.Path, after.Changes, tc.path, before.Changes)
			}
			if tc.status != http.StatusOK && !reflect.DeepEqual(after, before) {
				t.Errorf("the refused request left %+v stored, want %+v", after, before)
			}
		})
	}
}

func TestARequestThatIsNotARestoresReachesNoStore(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{
		"a move": pathMove, "a new link": pathNewLink, "the first path": pathStep, "null": `null`, "an empty object": `{}`,
		"no to": `{"from":"any"}`, "no from": `{"to":"native"}`, "a path in capitals": `{"from":"any","to":"Native"}`,
		"an empty transfer": `{"from":"any","to":"native","transfer":""}`, "the place 0": `{"from":"any","to":"native","place":0}`,
		"an empty after": `{"from":"any","to":"native","after":""}`,
	}
	for name, offer := range map[string]sessionpath.Offer{"offered": sessionpath.Offered, "not offered": sessionpath.NotOffered, "during a restore": sessionpath.Restoring} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := servingPaths()
			rig := newPathRig(t, store, func(d *api.Deps) { d.SessionPaths.Rules.Offer = offer })
			for what, body := range bodies {
				answeredExactly(t, what, rig.call(t, http.MethodPut, pathRoute, rig.token(t, holdOperatorAccount), body), http.StatusConflict, "", pathEnded)
			}
			store.requireUntouched(t)
		})
	}
}

func TestARefusalThatTheRouteDoesNotKnowIsNoAnswer(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	store.change = func(sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error) {
		return sessionpath.Changed{Path: "native"}, &sessionpath.ChangeRefused{Code: "example_code"}, nil
	}
	rig := newPathRig(t, store, restoring)
	answeredExactly(t, "a refusal of an unknown code", rig.call(t, http.MethodPut, pathRoute, rig.token(t, holdOperatorAccount), pathRestore),
		http.StatusInternalServerError, "", `{"code":"INTERNAL","error":"change the session's path failed"}`)
}

// TestAnInvalidChangeIsRefusedWithoutTheDatabase asks the shipped store with no database behind it: a
// look at one is a panic, and no answer.
func TestAnInvalidChangeIsRefusedWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	const (
		transfer = `"transfer":"` + pathTransfer + `"`
		object   = "body must be one valid JSON object: "
	)
	for _, tc := range []struct{ name, body, message string }{
		{"no body", ``, object + "the body ends before its JSON value does"},
		{"no JSON", `from=legacy`, object + "a JSON syntax error at byte 2"},
		{"an array", `[]`, object + "the body is not a JSON object"},
		{"two objects", pathMove + pathMove, object + "the body holds more than one JSON value, or does not decode"},
		{"a bracket after the object", pathMove + `]`, object + "a JSON syntax error at byte 153"},
		{"a brace after the object", pathMove + `}`, object + "a JSON syntax error at byte 153"},
		{"spaces over the limit", pathMove + strings.Repeat(" ", 1<<20), "the body exceeds 1048576 bytes"},
		{"an unknown field", `{` + transfer + `,"from":"legacy","to":"native","force":true}`, object + "it holds a field the route does not take"},
		{"a body over the limit", `{"from":"` + strings.Repeat("a", 1<<20) + `"}`, "the body exceeds 1048576 bytes"},
		{"a number as transfer", `{"transfer":1,"from":"legacy","to":"native"}`, object + `the field \"transfer\" does not decode to Go string`},
		{"any at half a place", `{` + transfer + `,"from":"any","to":"native","place":1.5}`, object + `the field \"place\" does not decode to Go int64`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPathRig(t, nil, func(d *api.Deps) {
				d.SessionPaths.Store, d.SessionPaths.Rules.Offer = sessionpath.Store{}, sessionpath.Restoring
			})
			answeredExactly(t, "PUT "+pathRoute, rig.call(t, http.MethodPut, pathRoute, rig.token(t, holdOperatorAccount), tc.body),
				http.StatusBadRequest, "", `{"error":"invalid","message":"`+tc.message+`"}`)
		})
	}
	t.Run("a session that native cannot name", func(t *testing.T) {
		t.Parallel()
		rig := newPathRig(t, nil, func(d *api.Deps) {
			d.SessionPaths.Store, d.SessionPaths.Rules.Offer = sessionpath.Store{}, sessionpath.Restoring
		})
		answeredExactly(t, "PUT of its path", rig.call(t, http.MethodPut, "/v1/nats/sessions/ses_100%25/path", rig.token(t, holdOperatorAccount), pathRestore),
			http.StatusBadRequest, "", `{"error":"invalid","message":"\"to\": \"native\" takes a session whose id is letters, digits, \"-\", \"_\", \"=\" and \"/\""}`)
	})
}

func TestDuringARestoreTheOperatorReadsThePaths(t *testing.T) {
	t.Parallel()
	rig := newPathRig(t, servingPaths(), restoring)
	for _, read := range []string{"read", "list"} {
		call := pathCalls()[read]
		if got := rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), ""); got.status != http.StatusOK {
			t.Errorf("the %s = %d %s, want 200", read, got.status, got.body)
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
			answeredExactly(t, "GET "+pathRoute, rig.call(t, http.MethodGet, pathRoute, rig.token(t, holdOperatorAccount), ""), http.StatusOK, "",
				`{"path":"native","program_paths":null,"offered":`+strconv.FormatBool(tc.want)+`,"changes":[]}`)
		})
	}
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
			rig := newPathRig(t, store, restoring)
			path := "/v1/nats/sessions/" + url.PathEscape(session) + "/path"
			for _, call := range []pathCall{{http.MethodGet, path, ""}, {http.MethodPut, path, pathRestore}} {
				if got := rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), call.body); got.status != http.StatusOK {
					t.Fatalf("%s %s = %d %s, want 200", call.method, call.path, got.status, got.body)
				}
			}
			asked := sessionpath.ChangeRequest{Session: session, From: "any", To: "native", By: holdOperatorAccount, Operator: true}
			if !slices.Equal(store.reads, []string{session}) || !slices.Equal(store.changes, []sessionpath.ChangeRequest{asked}) {
				t.Fatalf("the store was asked to read %q and to change %+v, want the read of %q and the change %+v", store.reads, store.changes, session, asked)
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
			answeredExactly(t, "GET "+pathRoute, rig.call(t, http.MethodGet, pathRoute, rig.token(t, holdOperatorAccount), ""), http.StatusOK, "", tc.want)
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
	page := rig.call(t, http.MethodGet, pathListRoute, rig.token(t, holdOperatorAccount), "")
	answeredExactly(t, "GET "+pathListRoute, page, http.StatusOK, "",
		`{"changes":[{"session":"pod/A\u0026B+C","path":"native","change":`+pathChangeJSON+`,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":false}],"next":"pod/A\u0026B+C"}`)
	next := pathListRoute + "&after=" + url.QueryEscape(decode[struct{ Next string }](t, page.body).Next)
	answeredExactly(t, "GET "+next, rig.call(t, http.MethodGet, next, rig.token(t, holdOperatorAccount), ""), http.StatusOK, "",
		`{"changes":[{"session":"`+pathSession+`","path":"unknown","change":`+
			strings.Replace(strings.Replace(pathChangeJSON, `"place":1`, `"place":2`, 1), `"from":"legacy","to":"native"`, `"from":"unknown","to":"legacy"`, 1)+
			`,"from_path_ends":"2026-01-02T03:16:05.123456Z","from_path_ended":true}]}`)
	since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if want := []changedSinceCall{{since, ""}, {since, last}}; !slices.EqualFunc(store.lists, want, func(a, b changedSinceCall) bool { return a.since.Equal(b.since) && a.after == b.after }) {
		t.Fatalf("the store was asked %v, want %v", store.lists, want)
	}
	beyond := pathListRoute + "&after=zzz"
	answeredExactly(t, "GET "+beyond, rig.call(t, http.MethodGet, beyond, rig.token(t, holdOperatorAccount), ""), http.StatusOK, "", `{"changes":[]}`)

	store.lists = nil
	const escaped = "/v1/nats/sessions?changed_since=2026-01-02T05:04:05.5%2B02:00"
	answeredExactly(t, "GET "+escaped, rig.call(t, http.MethodGet, escaped, rig.token(t, holdOperatorAccount), ""), http.StatusOK, "",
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
	rig := newPathRig(t, store, restoring)
	for name, call := range pathCalls() {
		t.Run(name, func(t *testing.T) {
			answeredExactly(t, call.method+" "+call.path, rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), call.body), http.StatusServiceUnavailable, "5",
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
			answeredExactly(t, call.method+" "+call.path, rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), call.body), http.StatusServiceUnavailable, "5",
				`{"error":"issuer_unavailable","message":"the broker could not check the caller's token, because its issuer's discovery document or key set could not be read: send it again after Retry-After"}`)
		})
	}
	store.requireUntouched(t)
}

const pathUnverified = `{"error":"not_operator","message":"the caller's token does not verify as a platform token of the NATS audiences"}`

func pathCallsOfAStranger() map[string]pathCall {
	calls := pathCalls()
	calls["an invalid body"] = pathCall{http.MethodPut, pathRoute, `{"force":true}`}
	calls["a move"] = pathCall{http.MethodPut, pathRoute, pathMove}
	calls["the operator's request for a new link"] = pathCall{http.MethodPut, pathRoute, pathNewLink}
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
	rig := newPathRig(t, store, restoring)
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
	rig := newPathRig(t, store, restoring)
	otherIssuer := func(account string) string {
		claims := rig.other.Claims(account, holdNATSAudience)
		claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
		return rig.other.Mint(t, rig.alien, claims)
	}
	wrongAudience := rig.claims(holdOperatorAccount, 5*time.Second, 10*time.Minute)
	wrongAudience["aud"] = "example-audience"
	undated := rig.claims(holdOperatorAccount, 5*time.Second, 10*time.Minute)
	delete(undated, "iat")
	const (
		unlisted  = `{"error":"not_operator","message":"the caller's token names no operator entry of BROKER_NATS_SERVICES"}`
		longLived = `{"error":"not_operator","message":"the caller's token names no issue time or lives longer than an hour from it"}`
	)
	for _, tc := range []struct{ name, token, want string }{
		{"no token", "", pathUnverified},
		{"another entry", rig.token(t, holdListenerAccount), unlisted},
		{"no entry", rig.token(t, "system:serviceaccount:example-ns:example-stranger"), unlisted},
		{"the operator of another issuer", otherIssuer(holdOperatorAccount), unlisted},
		{"an expired token", rig.issuer.Mint(t, rig.signer, rig.claims(holdOperatorAccount, 20*time.Minute, -10*time.Minute)), pathUnverified},
		{"a token of two hours", rig.issuer.Mint(t, rig.signer, rig.claims(holdOperatorAccount, 5*time.Second, 2*time.Hour)), longLived},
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

func TestTheRateLimitOfASessionsPathAnswersInTheGeneralForm(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	rig := newPathRig(t, store, func(d *api.Deps) { d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1} })
	if got := rig.call(t, http.MethodGet, pathRoute, rig.token(t, holdOperatorAccount), ""); got.status != http.StatusOK {
		t.Fatalf("the first request = %d %s, want 200", got.status, got.body)
	}
	for name, call := range pathCalls() {
		answeredExactly(t, name, rig.call(t, call.method, call.path, rig.token(t, holdOperatorAccount), call.body), http.StatusTooManyRequests, "3600",
			`{"code":"RATE_LIMITED","error":"too many requests with a ServiceAccount token; try again later"}`)
	}
	if len(store.reads) != 1 || len(store.changes)+len(store.lists) != 0 {
		t.Fatalf("the store was asked reads %v, changes %v, lists %v; want the first request's read alone", store.reads, store.changes, store.lists)
	}
}

func TestASessionsPathWithoutItsPartsAdmitsNobody(t *testing.T) {
	t.Parallel()
	store := servingPaths()
	const none = `{"error":"not_operator","message":"this broker admits no caller here: BROKER_NATS_SERVICES lists no operator entry, or no NATS audience verifies its token"}`
	for name, configure := range map[string]func(*api.Deps){
		"no part":     func(d *api.Deps) { d.SessionPaths, d.NATSHold = api.SessionPaths{}, api.NATSHold{} },
		"no entry":    func(d *api.Deps) { d.NATSHold = api.NATSHold{} },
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
