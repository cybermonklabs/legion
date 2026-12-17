package entitlement_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/entitlementwire"
	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// t0 is the moment every rig's fake clock starts at, before every end the fixtures name.
var t0 = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

// The roster, the people and the settings the tests read: example.com names alone, since the
// repository is public.
const (
	engineering  = "engineering@example.com"
	research     = "research@example.com"
	trial        = "trial@example.com"
	alice        = "alice@example.com"
	bob          = "bob@example.com"
	carol        = "carol@example.com"
	dave         = "dave@example.com"
	receiverURL  = "https://broker.example.com/v1/entitlement/notifications"
	channelToken = "channel-token-example"
	accessToken  = "reader-access-token"
	// tick is the least the fake clock moves, which puts a moment on either side of a boundary.
	tick = time.Nanosecond
)

// fixture reads one file of testdata.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// wireList reads one list of the wire package's fixtures, which the view's list is held to.
func wireList(t *testing.T, name string) entitlementwire.List {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "entitlementwire", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var list entitlementwire.List
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("%s does not decode: %v", name, err)
	}
	return list
}

// request is one request the Google stand-in received.
type request struct {
	method, path string
	query        url.Values
	body         []byte
}

var (
	membershipsPath = regexp.MustCompile(`^/v1/(groups/[^/]+)/memberships$`)
	usersPath       = regexp.MustCompile(`^/admin/directory/v1/users/([^/]+)$`)
	watchPath       = regexp.MustCompile(`^/admin/reports/v1/activity/users/all/applications/(admin|groups_enterprise)/watch$`)
)

const (
	lookupPath = "/v1/groups:lookup"
	stopPath   = "/admin/reports_v1/channels/stop"
)

// google is one stand-in for Cloud Identity, the Directory and the Reports API, which the view
// reaches at one address: it answers each group's lookup and pages of memberships, each user's
// custom attributes, and each watch and stop, in the shapes Google answers them, and records
// each request.
type google struct {
	server *httptest.Server

	mu sync.Mutex
	// lookups is each group's groups.lookup answer, by address, and pages each page of a group's
	// memberships.list, by its resource name, in order.
	lookups map[string][]byte
	pages   map[string][][]byte
	// users is each user's users.get answer, by address; one it does not hold is Google's 404.
	users map[string][]byte
	// readFails and watchFails answer every read, or every watch, with Google's refusal of a
	// token that lacks the scope.
	readFails, watchFails bool
	// expiration, when set, is the expiration every watch answers in place of the one asked.
	expiration time.Time
	watched    int
	requests   []request
	refusal    []byte
	notFound   []byte
	watch      []byte
}

func newGoogle(t *testing.T) *google {
	t.Helper()
	g := &google{
		lookups:  map[string][]byte{},
		pages:    map[string][][]byte{},
		users:    map[string][]byte{},
		refusal:  fixture(t, "errors/scope-insufficient.json"),
		notFound: fixture(t, "directory/user-not-found.json"),
		watch:    fixture(t, "reports/watch-answer.json"),
	}
	g.server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.server.Close)
	return g
}

// fixtureGoogle is the stand-in answering the fixtures of testdata: list.json's people, the
// service accounts beside them, and a nested group.
func fixtureGoogle(t *testing.T) *google {
	t.Helper()
	g := newGoogle(t)
	for _, group := range []struct{ address, name string }{{engineering, "engineering"}, {research, "research"}, {trial, "trial"}} {
		g.lookups[group.address] = fixture(t, "cloudidentity/lookup-"+group.name+".json")
	}
	g.pages[g.resource(t, engineering)] = [][]byte{fixture(t, "cloudidentity/memberships-engineering.json")}
	g.pages[g.resource(t, research)] = [][]byte{fixture(t, "cloudidentity/memberships-research.json")}
	g.pages[g.resource(t, trial)] = [][]byte{fixture(t, "cloudidentity/memberships-trial-page1.json"), fixture(t, "cloudidentity/memberships-trial-page2.json")}
	g.users[carol] = fixture(t, "directory/user-carol.json")
	g.users[dave] = fixture(t, "directory/user-dave.json")
	return g
}

// removeBob makes trial@'s memberships the fixture's after bob's removal.
func (g *google) removeBob(t *testing.T) {
	t.Helper()
	name := g.resource(t, trial)
	page1 := fixture(t, "cloudidentity/memberships-trial-after-removal-page1.json")
	g.set(func(g *google) { g.pages[name][0] = page1 })
}

// resource is the resource name the group's lookup answers.
func (g *google) resource(t *testing.T, address string) string {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	var answer struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(g.lookups[address], &answer); err != nil || answer.Name == "" {
		t.Fatalf("no lookup answer for %s", address)
	}
	return answer.Name
}

// member is one membership a test builds in Google's shape.
type member struct {
	ID    string `json:"-"`
	Type  string `json:"type"`
	Roles []role `json:"roles"`
}

type role struct {
	Name         string        `json:"name"`
	ExpiryDetail *expiryDetail `json:"expiryDetail,omitempty"`
}

type expiryDetail struct {
	ExpireTime string `json:"expireTime"`
}

// person is a USER member with the MEMBER role and no expiry.
func person(address string) member {
	return member{ID: address, Type: "USER", Roles: []role{{Name: "MEMBER"}}}
}

// expiring is m whose MEMBER role expires at at.
func (m member) expiring(at time.Time) member {
	m.Roles = []role{{Name: "MEMBER", ExpiryDetail: &expiryDetail{ExpireTime: at.Format(time.RFC3339)}}}
	return m
}

// codeGoogle is a stand-in that holds each roster group with the members a test names, on one
// page each, and no user.
func codeGoogle(t *testing.T, members map[string][]member) *google {
	t.Helper()
	g := newGoogle(t)
	for i, address := range []string{engineering, research, trial} {
		name := fmt.Sprintf("groups/0%dexamplegroup", i)
		g.lookups[address] = []byte(`{"name":"` + name + `"}`)
		g.pages[name] = [][]byte{page(t, name, members[address])}
	}
	return g
}

// setMembers replaces the members of group with members, on one page.
func (g *google) setMembers(t *testing.T, group string, members ...member) {
	t.Helper()
	name := g.resource(t, group)
	answer := page(t, name, members)
	g.set(func(g *google) { g.pages[name] = [][]byte{answer} })
}

// page is one memberships.list page of members, in Google's shape.
func page(t *testing.T, group string, members []member) []byte {
	t.Helper()
	type listed struct {
		member
		Name               string            `json:"name"`
		PreferredMemberKey map[string]string `json:"preferredMemberKey"`
	}
	answer := struct {
		Memberships []listed `json:"memberships"`
	}{Memberships: []listed{}}
	for i, m := range members {
		answer.Memberships = append(answer.Memberships, listed{member: m, Name: fmt.Sprintf("%s/memberships/%d", group, i+1), PreferredMemberKey: map[string]string{"id": m.ID}})
	}
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// userWithEnd is a users.get answer whose trial.endDate is date.
func userWithEnd(address, date string) []byte {
	return []byte(`{"kind":"admin#directory#user","primaryEmail":"` + address + `","customSchemas":{"trial":{"endDate":"` + date + `"}}}`)
}

// userWithoutEnd is a users.get answer with no custom attribute.
func userWithoutEnd(address string) []byte {
	return []byte(`{"kind":"admin#directory#user","primaryEmail":"` + address + `"}`)
}

func (g *google) set(change func(*google)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g)
}

func (g *google) received() []request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// where is each request after the first skip that match holds for.
func (g *google) where(skip int, match func(request) bool) []request {
	var matched []request
	for _, r := range g.received()[skip:] {
		if match(r) {
			matched = append(matched, r)
		}
	}
	return matched
}

// membershipReads is each memberships.list request for group's resource name, after the first
// skip requests.
func (g *google) membershipReads(t *testing.T, skip int, group string) []request {
	t.Helper()
	path := "/v1/" + g.resource(t, group) + "/memberships"
	return g.where(skip, func(r request) bool { return r.path == path })
}

func (g *google) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, request{method: r.Method, path: r.URL.Path, query: r.URL.Query(), body: body})
	if r.Header.Get("Authorization") != "Bearer "+accessToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	query := r.URL.Query()
	refuse := func() {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(g.refusal)
	}
	switch path := r.URL.Path; {
	case r.Method == http.MethodGet && path == lookupPath:
		if g.readFails {
			refuse()
			return
		}
		answer, ok := g.lookups[query.Get("groupKey.id")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":404,"message":"Error(4003): Cannot find group.","status":"NOT_FOUND"}}`)
			return
		}
		_, _ = w.Write(answer)
	case r.Method == http.MethodGet && membershipsPath.MatchString(path):
		if g.readFails {
			refuse()
			return
		}
		if query.Get("view") != "FULL" || query.Get("pageSize") != "500" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pages := g.pages[membershipsPath.FindStringSubmatch(path)[1]]
		index := 0
		if token := query.Get("pageToken"); token != "" {
			n, err := strconv.Atoi(strings.TrimPrefix(token, "page"))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			index = n - 1
		}
		if index < 0 || index >= len(pages) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write(pages[index])
	case r.Method == http.MethodGet && usersPath.MatchString(path):
		if g.readFails {
			refuse()
			return
		}
		if query.Get("projection") != "custom" || query.Get("customFieldMask") != "trial" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		answer, ok := g.users[usersPath.FindStringSubmatch(path)[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write(g.notFound)
			return
		}
		_, _ = w.Write(answer)
	case r.Method == http.MethodPost && watchPath.MatchString(path):
		if g.watchFails {
			refuse()
			return
		}
		var asked, answer map[string]any
		if json.Unmarshal(body, &asked) != nil || json.Unmarshal(g.watch, &answer) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		g.watched++
		answer["id"], answer["token"] = asked["id"], asked["token"]
		answer["resourceId"] = fmt.Sprintf("resource-%d", g.watched)
		answer["expiration"] = asked["expiration"]
		if !g.expiration.IsZero() {
			answer["expiration"] = strconv.FormatInt(g.expiration.UnixMilli(), 10)
		}
		_ = json.NewEncoder(w).Encode(answer)
	case r.Method == http.MethodPost && path == stopPath:
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// watchBody is the body of one watch request.
type watchBody struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Address    string `json:"address"`
	Token      string `json:"token"`
	Expiration string `json:"expiration"`
}

// rig is a view over a Google stand-in, a fake clock the test moves, and what the view calls out
// to: each person it ended and each group it told the other processes to reread.
type rig struct {
	t        *testing.T
	google   *google
	clock    *clocktest.Fake
	view     *entitlement.View
	log      *logtest.Buffer
	ended    chan string
	notified chan string
}

// start makes a view over g on a fake clock at t0, starts it, and waits for its first full read
// and for each channel's first watch to have ended, so a test moves the clock only once the view
// has armed what its first reads arm.
func start(t *testing.T, g *google) *rig {
	t.Helper()
	return startWith(t, g, nil)
}

// startWith is start with holders as the view's Config.Holders.
func startWith(t *testing.T, g *google, holders func(context.Context) ([]string, error)) *rig {
	t.Helper()
	fake := clocktest.New(t0)
	r := &rig{t: t, google: g, clock: fake, log: &logtest.Buffer{}, ended: make(chan string, 64), notified: make(chan string, 64)}
	view, err := entitlement.New(entitlement.Config{
		Groups:           []entitlement.GroupSpec{{Address: engineering}, {Address: research}, {Address: trial, EndAttribute: "trial.endDate"}},
		Holders:          holders,
		Source:           oauth2.StaticTokenSource(&oauth2.Token{AccessToken: accessToken, TokenType: "Bearer"}),
		HTTP:             g.server.Client(),
		CloudIdentityURL: g.server.URL,
		DirectoryURL:     g.server.URL,
		ReceiverURL:      receiverURL,
		ChannelToken:     channelToken,
		// The view's own call timeouts end at the test's give-up, so a move of the fake past an
		// hour ends no call the stand-in is still answering.
		Clock:   clocktest.TimeoutsAtGiveUp(t, fake),
		Log:     slog.New(slog.NewTextHandler(r.log, nil)),
		OnEnded: func(_ context.Context, person string) { r.ended <- person },
		Notify: func(_ context.Context, group string) error {
			r.notified <- group
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.view = view
	ctx, cancel := context.WithCancel(context.Background())
	view.Start(ctx)
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the view to stop once its context ended", entitlement.Stopped(view))
	})
	view.WaitFirstRead(testwait.Context(t))
	g.mu.Lock()
	watchFails, expiration := g.watchFails, g.expiration
	g.mu.Unlock()
	next := t0.Add(entitlement.RetryAfter)
	if !watchFails {
		if expiration.IsZero() {
			expiration = t0.Add(entitlement.ChannelLife)
		}
		if renew := expiration.Add(-entitlement.RenewBefore); renew.After(next) {
			next = renew
		}
	}
	fake.AwaitArmedCountAt(t, "each channel's next watch", next, 2)
	return r
}

// check fails t unless the view judges each person as want.
func (r *rig) check(want entitlement.Kind, people ...string) {
	r.t.Helper()
	for _, person := range people {
		if got := r.view.Check(person); got.Kind != want {
			r.t.Errorf("at %s Check(%q) = %v (%q), want %v", r.clock.Now().Format(time.RFC3339Nano), person, got.Kind, got.Reason, want)
		}
	}
}

// list is the view's list, which must be available.
func (r *rig) list() entitlementwire.List {
	r.t.Helper()
	list, err := r.view.List()
	if err != nil {
		r.t.Fatalf("at %s List: %v", r.clock.Now().Format(time.RFC3339Nano), err)
	}
	return list
}

// push sends one Reports API notification to the view's receiver, as Google sends it, and
// answers its status.
func (r *rig) push(token, state string, body []byte) int {
	request := httptest.NewRequest(http.MethodPost, receiverURL, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json; charset=UTF-8")
	request.Header.Set("X-Goog-Channel-ID", "entitlement-admin-example")
	request.Header.Set("X-Goog-Channel-Expiration", "Thu, 17 Dec 2026 15:00:00 GMT")
	request.Header.Set("X-Goog-Resource-ID", "resource-1")
	request.Header.Set("X-Goog-Resource-State", state)
	request.Header.Set("X-Goog-Message-Number", "2")
	if token != "" {
		request.Header.Set("X-Goog-Channel-Token", token)
	}
	recorder := httptest.NewRecorder()
	r.view.Receive(recorder, request)
	return recorder.Code
}

// sameList fails t unless got is want but its as_of.
func sameList(t *testing.T, got, want entitlementwire.List) {
	t.Helper()
	want.AsOf = got.AsOf
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("the view's list is\n%s\nwant\n%s", gotJSON, wantJSON)
	}
}

// nothingIn fails t when ch holds a value.
func nothingIn[T any](t *testing.T, what string, ch <-chan T) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s: got %v, want none", what, v)
	default:
	}
}
