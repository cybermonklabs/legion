package appauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

var heldStart = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)

const (
	heldImplement  = "12345"
	heldReview     = "67890"
	heldController = "controller"
)

type heldClock struct {
	mu      sync.Mutex
	current time.Time
}

func (c *heldClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *heldClock) set(offset time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = heldStart.Add(offset)
}

type heldCall struct {
	kind, app, installation string
	status                  int
}

type heldCounts struct{ list, grant, mint, app, user int }

func (c *heldCounts) add(more heldCounts) {
	c.list += more.list
	c.grant += more.grant
	c.mint += more.mint
	c.app += more.app
	c.user += more.user
}

func (c heldCounts) String() string {
	return fmt.Sprintf("GET /app/installations %d, GET /app/installations/{id} %d, POST /app/installations/{id}/access_tokens %d, GET /app %d, GET /users/{bot} %d, total %d",
		c.list, c.grant, c.mint, c.app, c.user, c.list+c.grant+c.mint+c.app+c.user)
}

func countHeld(calls []heldCall) heldCounts {
	var counts heldCounts
	for _, call := range calls {
		switch call.kind {
		case "list":
			counts.list++
		case "grant":
			counts.grant++
		case "mint":
			counts.mint++
		case "app":
			counts.app++
		case "user":
			counts.user++
		}
	}
	return counts
}

type heldMint struct {
	installation string
	permissions  map[string]string
}

func heldMintKeys(mints []heldMint) []string {
	keys := make([]string, 0, len(mints))
	for _, mint := range mints {
		keys = append(keys, mint.installation+" "+askedFor(mint.permissions))
	}
	slices.Sort(keys)
	return keys
}

type heldInstallation struct{ id, owner string }

type heldGitHub struct {
	t     *testing.T
	clock *heldClock

	mu         sync.Mutex
	installed  map[string][]heldInstallation
	grants     map[string]map[string]string
	suspended  map[string]bool
	listAnswer func(w http.ResponseWriter) int
	mintAnswer func(w http.ResponseWriter) int
	calls      []heldCall
	mints      []heldMint
}

func newHeldGitHub(t *testing.T, clock *heldClock) *heldGitHub {
	g := &heldGitHub{t: t, clock: clock, grants: map[string]map[string]string{}, suspended: map[string]bool{}, installed: map[string][]heldInstallation{
		heldImplement: {{"201", "acme"}, {"202", "globex"}, {"203", "sjawhar"}},
		heldReview:    {{"301", "acme"}, {"302", "globex"}, {"303", "sjawhar"}},
	}}
	for _, installations := range g.installed {
		for _, installation := range installations {
			g.grants[installation.id] = maps.Clone(grantedEverythingAsked)
		}
	}
	return g
}

func (g *heldGitHub) install(app, id, owner string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.installed[app] = append(g.installed[app], heldInstallation{id: id, owner: owner})
	g.grants[id] = maps.Clone(grantedEverythingAsked)
}

func (g *heldGitHub) remove(app, id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.installed[app] = slices.DeleteFunc(g.installed[app], func(installation heldInstallation) bool { return installation.id == id })
}

func (g *heldGitHub) grant(id string, permissions map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.grants[id] = maps.Clone(permissions)
}

func (g *heldGitHub) suspend(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.suspended[id] = true
}

func (g *heldGitHub) answerListings(answer func(w http.ResponseWriter) int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listAnswer = answer
}

func (g *heldGitHub) answerMints(answer func(w http.ResponseWriter) int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mintAnswer = answer
}

func (g *heldGitHub) take() []heldCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls := g.calls
	g.calls = nil
	return calls
}

func (g *heldGitHub) minted() []heldMint {
	g.mu.Lock()
	defer g.mu.Unlock()
	mints := g.mints
	g.mints = nil
	return mints
}

func (g *heldGitHub) record(call heldCall) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, call)
}

func (g *heldGitHub) holds(app, id string) bool {
	return slices.ContainsFunc(g.installed[app], func(installation heldInstallation) bool { return installation.id == id })
}

func (g *heldGitHub) serve() *httptest.Server {
	return githubtest.Serve(g.t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		app, path := heldAppOf(r), r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/app/installations":
			g.list(w, app)
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
			g.mint(w, r, app, strings.TrimSuffix(strings.TrimPrefix(path, "/app/installations/"), "/access_tokens"))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/app/installations/"):
			g.answerGrant(w, app, strings.TrimPrefix(path, "/app/installations/"))
		case r.Method == http.MethodGet && path == "/app":
			g.record(heldCall{kind: "app", app: app, status: http.StatusOK})
			fmt.Fprintf(w, `{"slug":%q}`, heldSlug(app))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/users/"):
			g.record(heldCall{kind: "user", status: http.StatusOK})
			fmt.Fprint(w, `{"id":100000001}`)
		default:
			githubtest.Unexpected(g.t, w, r)
		}
	}})
}

func (g *heldGitHub) list(w http.ResponseWriter, app string) {
	g.mu.Lock()
	answer := g.listAnswer
	entries := make([]string, 0, len(g.installed[app]))
	for _, installation := range g.installed[app] {
		granted, _ := json.Marshal(g.grants[installation.id])
		since := "null"
		if g.suspended[installation.id] {
			since = `"` + suspendedSince + `"`
		}
		entries = append(entries, fmt.Sprintf(`{"id":%s,"app_slug":%q,"account":{"login":%q},"permissions":%s,"suspended_at":%s}`,
			installation.id, heldSlug(app), installation.owner, granted, since))
	}
	g.mu.Unlock()
	status := http.StatusOK
	if answer != nil {
		status = answer(w)
	}
	g.record(heldCall{kind: "list", app: app, status: status})
	if status == http.StatusOK {
		fmt.Fprintf(w, "[%s]", strings.Join(entries, ","))
	}
}

func (g *heldGitHub) answerGrant(w http.ResponseWriter, app, id string) {
	g.mu.Lock()
	held, granted, suspended := g.holds(app, id), g.grants[id], g.suspended[id]
	g.mu.Unlock()
	if !held {
		g.record(heldCall{kind: "grant", app: app, installation: id, status: http.StatusNotFound})
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	g.record(heldCall{kind: "grant", app: app, installation: id, status: http.StatusOK})
	if suspended {
		fmt.Fprint(w, installationSuspended(id, granted))
		return
	}
	fmt.Fprint(w, installationGranting(id, granted))
}

func (g *heldGitHub) mint(w http.ResponseWriter, r *http.Request, app, id string) {
	_, asked := askedInExchange(g.t, r)
	g.mu.Lock()
	answer, held, granted, suspended := g.mintAnswer, g.holds(app, id), g.grants[id], g.suspended[id]
	g.mu.Unlock()
	if answer != nil {
		if status := answer(w); status != http.StatusCreated {
			g.record(heldCall{kind: "mint", app: app, installation: id, status: status})
			return
		}
	}
	status := http.StatusCreated
	switch {
	case !held:
		status = http.StatusNotFound
	case suspended:
		status = http.StatusForbidden
	case !heldWithin(asked.Permissions, granted):
		status = http.StatusUnprocessableEntity
	}
	g.mu.Lock()
	g.calls = append(g.calls, heldCall{kind: "mint", app: app, installation: id, status: status})
	if status == http.StatusCreated {
		g.mints = append(g.mints, heldMint{installation: id, permissions: asked.Permissions})
	}
	minted := len(g.mints)
	g.mu.Unlock()
	w.WriteHeader(status)
	switch status {
	case http.StatusNotFound:
		fmt.Fprint(w, `{"message":"Not Found"}`)
	case http.StatusForbidden:
		fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
	case http.StatusUnprocessableEntity:
		fmt.Fprint(w, refusedNarrowingAnswer)
	default:
		fmt.Fprint(w, mintedFor(fmt.Sprintf("ghs_%s_%d", id, minted), g.clock.now().Add(time.Hour), asked.Permissions))
	}
}

func heldWithin(asked, granted map[string]string) bool {
	for permission, access := range asked {
		if accessOrder[access] == 0 || accessOrder[access] > accessOrder[granted[permission]] {
			return false
		}
	}
	return true
}

func heldSlug(app string) string {
	if app == heldReview {
		return "legion-reviewer"
	}
	return "legion-implementer"
}

func heldAppOf(r *http.Request) string {
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	parts := strings.Split(bearer, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Issuer
}

func heldUnavailable(w http.ResponseWriter) int {
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprint(w, `{"message":"Service Unavailable"}`)
	return http.StatusServiceUnavailable
}

func heldRateLimited(w http.ResponseWriter) int {
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(heldStart.Add(2*time.Hour).Unix(), 10))
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	return http.StatusForbidden
}

type heldSlot struct {
	role claim.Role
	repo string
}

func (s heldSlot) key() string { return string(s.role) + " " + s.repo }

type heldRig struct {
	t          *testing.T
	clock      *heldClock
	github     *heldGitHub
	tokens     *Manager
	installed  *Installed
	left       *LeftOut
	served     []string
	slots      []heldSlot
	controller string
}

func newHeldRig(t *testing.T) *heldRig {
	t.Helper()
	clock := &heldClock{current: heldStart}
	github := newHeldGitHub(t, clock)
	server := github.serve()
	_, key := testAppKey(t)
	tokens := New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: heldImplement, PrivateKey: key},
		Review:    config.GitHubApp{AppID: heldReview, PrivateKey: key},
	}, Options{BaseURL: server.URL, HTTPClient: server.Client(), Now: clock.now, Stderr: io.Discard, Log: slog.New(slog.DiscardHandler)})
	t.Cleanup(tokens.Close)
	return &heldRig{t: t, clock: clock, github: github, tokens: tokens, installed: NewInstalled(), left: NewLeftOut(),
		served: []string{"acme/widgets", "globex/gizmo", "sjawhar/legion"},
		slots: []heldSlot{
			{claim.RoleImplementer, "acme/widgets"}, {claim.RoleImplementer, "globex/gizmo"},
			{claim.RoleReviewer, "acme/widgets"}, {claim.RoleReviewer, "sjawhar/legion"},
		},
		controller: "acme"}
}

type heldTick struct {
	at       time.Duration
	bundles  map[string]ghconfig.Bundle
	failures map[string]error
	calls    heldCounts
}

func (r *heldRig) tickAt(offset time.Duration) heldTick {
	r.t.Helper()
	r.clock.set(offset)
	served := func(repo ghrepo.Repository) bool { return servesOneOf(r.served...)(repo) }
	bundles := GitHubBundles(r.tokens, served, ghrepo.Renames{}, r.installed, r.left, RoleApps{}, quietBundleLog())()
	tick := heldTick{at: offset, bundles: map[string]ghconfig.Bundle{}, failures: map[string]error{}}
	for _, slot := range r.slots {
		bundle, err := bundles.Bundle(context.Background(), "", slot.role, ghrepo.MustParse(slot.repo))
		if err != nil {
			tick.failures[slot.key()] = err
			continue
		}
		tick.bundles[slot.key()] = bundle
	}
	if r.controller != "" {
		bundle, err := ControllerCredential(r.tokens, served, ghrepo.Renames{}, r.installed, r.left, quietBundleLog())(context.Background(), r.controller)
		if err != nil {
			tick.failures[heldController] = err
		} else {
			tick.bundles[heldController] = bundle
		}
	}
	tick.calls = countHeld(r.github.take())
	return tick
}

func (tick heldTick) built(t *testing.T) {
	t.Helper()
	for _, slot := range slices.Sorted(maps.Keys(tick.failures)) {
		t.Errorf("at %s the %s bundle failed: %v", tick.at, slot, tick.failures[slot])
	}
}

func (tick heldTick) holds(slot, dir string) bool {
	_, held := tick.bundles[slot].Dirs[dir]
	return held
}

func heldImplementWrite() map[string]string {
	return map[string]string{"actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "security_events": "read", "statuses": "read", "workflows": "write"}
}

func heldReviewWrite() map[string]string {
	return map[string]string{"actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "security_events": "write", "statuses": "read", "workflows": "write"}
}

func heldRead() map[string]string {
	return map[string]string{"actions": "read", "attestations": "read", "checks": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}
}

func heldScopes(rounds int) []heldMint {
	var scopes []heldMint
	for range rounds {
		for _, id := range []string{"201", "202", "203"} {
			scopes = append(scopes, heldMint{installation: id, permissions: heldImplementWrite()})
		}
		for _, id := range []string{"301", "302", "303"} {
			scopes = append(scopes, heldMint{installation: id, permissions: heldReviewWrite()},
				heldMint{installation: id, permissions: heldRead()})
		}
	}
	return scopes
}

func heldSameMints(t *testing.T, what string, got, want []heldMint) {
	t.Helper()
	if gotKeys, wantKeys := heldMintKeys(got), heldMintKeys(want); !slices.Equal(gotKeys, wantKeys) {
		t.Errorf("%s minted %q, want %q", what, gotKeys, wantKeys)
	}
}

func TestARefreshHourReadsEachAppsInstallationsOnceInFiveMinutes(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	var hour heldCounts
	for minute := range 60 {
		tick := r.tickAt(time.Duration(minute) * time.Minute)
		tick.built(t)
		for _, slot := range slices.Sorted(maps.Keys(tick.bundles)) {
			if dirs := tick.bundles[slot].DirNames(); !slices.Equal(dirs, []string{"acme", "globex", "sjawhar"}) {
				t.Errorf("minute %d: the %s bundle holds %q, want every installed owner", minute, slot, dirs)
			}
		}
		switch minute {
		case 1:
			t.Logf("path steady tick, every lease fresh (minute 1): %s", tick.calls)
			if tick.calls != (heldCounts{}) {
				t.Errorf("minute 1, every lease fresh and the list one minute old: GitHub got %s, want no request", tick.calls)
			}
		case 40:
			t.Logf("path tick that mints, the list five minutes old (minute 40): %s", tick.calls)
			if want := (heldCounts{list: 2, grant: 9, mint: 9}); tick.calls != want {
				t.Errorf("minute 40: GitHub got %s, want %s: one list per App, and each of the nine leases read and minted as main does", tick.calls, want)
			}
		}
		hour.add(tick.calls)
	}
	t.Logf("path refresh hour, minutes 0-59: %s", hour)
	if want := (heldCounts{list: 24, grant: 18, mint: 18, app: 2, user: 2}); hour != want {
		t.Errorf("over the hour GitHub got %s, want %s: each App's list once in five minutes, and each mint as main sends it", hour, want)
	}
	heldSameMints(t, "the hour", r.github.minted(), heldScopes(2))
}

func TestANewInstallationIsFoundAtItsFirstNeed(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.tickAt(2 * time.Minute).built(t)
	r.github.minted()

	r.github.install(heldImplement, "204", "initech")
	r.served = append(r.served, "initech/tool")
	r.slots = append(r.slots, heldSlot{claim.RoleImplementer, "initech/tool"})
	tick := r.tickAt(3 * time.Minute)
	tick.built(t)
	t.Logf("path new installation, the first pod on its owner (minute 3): %s", tick.calls)
	if bundle := tick.bundles["implementer initech/tool"]; bundle.Default != "initech" || !tick.holds("implementer initech/tool", "initech") {
		t.Errorf("the first pod on initech got %q with default %q, want initech's directory as its default", bundle.DirNames(), bundle.Default)
	}
	if want := (heldCounts{list: 1, grant: 1, mint: 1}); tick.calls != want {
		t.Errorf("the first need of initech's installation sent %s, want %s: the list read again once, and the lease read and minted", tick.calls, want)
	}
	heldSameMints(t, "the first need", r.github.minted(), []heldMint{{installation: "204", permissions: heldImplementWrite()}})

	next := r.tickAt(4 * time.Minute)
	next.built(t)
	t.Logf("path new installation, the tick after its first need (minute 4): %s", next.calls)
	if !next.holds("implementer acme/widgets", "initech") || next.calls != (heldCounts{}) {
		t.Errorf("the next tick sent %s and gave the acme implementer %q, want initech's directory from the list already read and no request",
			next.calls, next.bundles["implementer acme/widgets"].DirNames())
	}
}

func TestAnInstallationNoPodNeedsIsFoundWithinFiveMinutes(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.github.minted()

	r.github.install(heldReview, "304", "umbrella")
	var window heldCounts
	found := 0
	for minute := 1; minute <= 5; minute++ {
		tick := r.tickAt(time.Duration(minute) * time.Minute)
		tick.built(t)
		window.add(tick.calls)
		if found == 0 && tick.holds("reviewer acme/widgets", "umbrella") && tick.holds(heldController, "umbrella") {
			found = minute
		}
	}
	t.Logf("path new installation no pod names, minutes 1-5: %s; first held at minute %d", window, found)
	if found == 0 {
		t.Errorf("umbrella's installation reached no bundle in five minutes")
	}
	if want := (heldCounts{list: 2, grant: 2, mint: 2}); window != want {
		t.Errorf("minutes 1-5 sent %s, want %s: each App's list once, at minute 5, and umbrella's two leases read and minted", window, want)
	}
	heldSameMints(t, "minutes 1-5", r.github.minted(), []heldMint{
		{installation: "304", permissions: heldReviewWrite()}, {installation: "304", permissions: heldRead()},
	})
}

func TestTheControllerFindsANewInstallationOfItsOwnerAtOnce(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.github.minted()

	r.github.install(heldReview, "304", "umbrella")
	r.controller = "umbrella"
	tick := r.tickAt(2 * time.Minute)
	tick.built(t)
	next := r.tickAt(3 * time.Minute)
	next.built(t)
	window := tick.calls
	window.add(next.calls)
	t.Logf("path new installation, the controller's owner (minutes 2-3): minute 2 %s; both minutes %s", tick.calls, window)
	if bundle := tick.bundles[heldController]; bundle.Default != "umbrella" {
		t.Errorf("the controller asking for umbrella at minute 2 got %q with default %q, want umbrella", bundle.DirNames(), bundle.Default)
	}
	if want := (heldCounts{list: 1, grant: 1, mint: 1}); tick.calls != want {
		t.Errorf("minute 2 sent %s, want %s: the list read again once for the controller's owner, and its lease read and minted", tick.calls, want)
	}
	if want := (heldCounts{list: 1, grant: 2, mint: 2}); window != want {
		t.Errorf("minutes 2-3 sent %s, want %s", window, want)
	}
	if !next.holds("reviewer acme/widgets", "umbrella") {
		t.Errorf("at minute 3 the reviewer holds %q, want umbrella from the list the controller read", next.bundles["reviewer acme/widgets"].DirNames())
	}
	heldSameMints(t, "minutes 2-3", r.github.minted(), []heldMint{
		{installation: "304", permissions: heldRead()}, {installation: "304", permissions: heldReviewWrite()},
	})
}

func TestARemovedInstallationLeavesTheBundlesWithinFiveMinutes(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)

	r.github.remove(heldReview, "302")
	var window heldCounts
	gone := 0
	for minute := 1; minute <= 5; minute++ {
		tick := r.tickAt(time.Duration(minute) * time.Minute)
		tick.built(t)
		window.add(tick.calls)
		if gone == 0 && !tick.holds("reviewer acme/widgets", "globex") && !tick.holds(heldController, "globex") {
			gone = minute
		}
	}
	t.Logf("path removed installation, minutes 1-5: %s; gone at minute %d", window, gone)
	if gone == 0 {
		t.Errorf("globex's removed installation stayed in the bundles for five minutes")
	}
	if want := (heldCounts{list: 2}); window != want {
		t.Errorf("minutes 1-5 sent %s, want %s: each App's list once, at minute 5", window, want)
	}
}

func TestARemovedInstallationLeavesAtItsNextFailedMint(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.github.minted()

	r.clock.set(40 * time.Minute)
	if _, err := r.tokens.InstalledOwners(context.Background(), Implement); err != nil {
		t.Fatalf("the implement App's installations at minute 40: %v", err)
	}
	r.github.remove(heldImplement, "203")
	r.github.take()
	tick := r.tickAt(40*time.Minute + 30*time.Second)
	tick.built(t)
	t.Logf("path removed installation, its next failed mint (minute 40:30): %s", tick.calls)
	for _, slot := range []string{"implementer acme/widgets", "implementer globex/gizmo"} {
		if dirs := tick.bundles[slot].DirNames(); !slices.Equal(dirs, []string{"acme", "globex"}) {
			t.Errorf("the %s bundle holds %q after sjawhar's installation answered 404, want acme and globex", slot, dirs)
		}
	}
	if want := (heldCounts{list: 2, grant: 9, mint: 8}); tick.calls != want {
		t.Errorf("minute 40:30 sent %s, want %s: the 404 for sjawhar's read, the implement list read again once, and the review App's aged list", tick.calls, want)
	}
	want := heldScopes(1)
	want = slices.DeleteFunc(want, func(mint heldMint) bool { return mint.installation == "203" })
	heldSameMints(t, "minute 40:30", r.github.minted(), want)

	next := r.tickAt(41 * time.Minute)
	next.built(t)
	if next.calls != (heldCounts{}) || next.holds("implementer acme/widgets", "sjawhar") {
		t.Errorf("minute 41 sent %s and gave %q, want no request and no sjawhar", next.calls, next.bundles["implementer acme/widgets"].DirNames())
	}
}

func TestATokenGitHubRefusedListsTheInstallationsAgain(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)

	r.github.remove(heldImplement, "203")
	r.clock.set(2 * time.Minute)
	r.tokens.Forget(Implement, "sjawhar")
	tick := r.tickAt(2 * time.Minute)
	tick.built(t)
	t.Logf("path removed installation, a token GitHub refused (minute 2): %s", tick.calls)
	if want := (heldCounts{list: 1}); tick.calls != want {
		t.Errorf("the tick after a forgotten token sent %s, want %s: the implement App's list read again", tick.calls, want)
	}
	if dirs := tick.bundles["implementer acme/widgets"].DirNames(); !slices.Equal(dirs, []string{"acme", "globex"}) {
		t.Errorf("the implementer bundle holds %q, want acme and globex", dirs)
	}
}

func TestATokenForgottenWhileTheFirstListIsReadListsAgain(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	arrived, release := make(chan struct{}), make(chan struct{})
	r.github.answerListings(func(http.ResponseWriter) int {
		arrived <- struct{}{}
		<-release
		return http.StatusOK
	})
	first := make(chan error, 1)
	go func() {
		_, err := r.tokens.InstalledOwners(context.Background(), Implement)
		first <- err
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the first read of the implement App's installations reached no listing")
	}
	r.github.answerListings(nil)
	r.github.remove(heldImplement, "203")
	r.clock.set(time.Second)
	r.tokens.Forget(Implement, "sjawhar")
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("the first read of the implement App's installations: %v", err)
	}
	r.github.take()

	owners, err := r.tokens.InstalledOwners(context.Background(), Implement)
	if err != nil {
		t.Fatalf("the read after the forgotten token: %v", err)
	}
	if want := []string{"acme", "globex"}; !slices.Equal(owners, want) {
		t.Errorf("the implement App's owners after a token forgotten during the first list = %q, want %q from a list read again", owners, want)
	}
	if calls, want := countHeld(r.github.take()), (heldCounts{list: 1}); calls != want {
		t.Errorf("the read after the forgotten token sent %s, want %s: the list read during the forget is not kept", calls, want)
	}
}

func heldNarrowed() map[string]string {
	return map[string]string{"contents": "read", "issues": "write", "metadata": "read", "pull_requests": "write"}
}

func TestAMintAsksForTheGrantAfterItChanged(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.github.minted()

	r.github.grant("201", heldNarrowed())
	tick := r.tickAt(40 * time.Minute)
	tick.built(t)
	t.Logf("path permissions change, the next mint (minute 40): %s", tick.calls)
	if want := (heldCounts{list: 2, grant: 9, mint: 9}); tick.calls != want {
		t.Errorf("minute 40 sent %s, want %s: each lease read and minted as main does", tick.calls, want)
	}
	want := heldScopes(1)
	want[0] = heldMint{installation: "201", permissions: heldNarrowed()}
	heldSameMints(t, "minute 40", r.github.minted(), want)
}

func heldOneBundle(t *testing.T, removed ...string) *heldRig {
	t.Helper()
	r := newHeldRig(t)
	for _, id := range removed {
		r.github.remove(heldImplement, id)
	}
	r.slots = []heldSlot{{claim.RoleImplementer, "acme/widgets"}}
	r.controller = ""
	return r
}

func (g *heldGitHub) afterTheNextListing(change func()) {
	var once sync.Once
	g.answerListings(func(http.ResponseWriter) int {
		once.Do(change)
		return http.StatusOK
	})
}

func TestAGrantNarrowedBetweenATicksListAndItsMintCostsWhatMainSends(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rig    func(t *testing.T) *heldRig
		want   heldCounts
		minted []heldMint
		main   int
	}{
		{"one bundle", func(t *testing.T) *heldRig { return heldOneBundle(t, "202", "203") },
			heldCounts{list: 1, grant: 1, mint: 1}, []heldMint{{installation: "201", permissions: heldNarrowed()}}, 3},
		{"four sandboxes and the controller", newHeldRig,
			heldCounts{list: 2, grant: 9, mint: 9}, append([]heldMint{{installation: "201", permissions: heldNarrowed()}}, heldScopes(1)[1:]...), 23},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			r.tickAt(0).built(t)
			r.github.minted()

			r.github.afterTheNextListing(func() { r.github.grant("201", heldNarrowed()) })
			tick := r.tickAt(40 * time.Minute)
			tick.built(t)
			t.Logf("path grant narrowed between the tick's list and its mint, %s (minute 40): %s", tc.name, tick.calls)
			if tick.calls != tc.want {
				t.Errorf("minute 40 sent %s, want %s: each lease read and minted, where main's code sends %d", tick.calls, tc.want, tc.main)
			}
			heldSameMints(t, "minute 40", r.github.minted(), tc.minted)
		})
	}
}

func TestAListingGitHubFailsCostsNothingWhileTheListIsYoung(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)

	r.github.answerListings(heldUnavailable)
	tick := r.tickAt(time.Minute)
	tick.built(t)
	t.Logf("path failed listing, the list one minute old (minute 1): %s", tick.calls)
	if tick.calls != (heldCounts{}) {
		t.Errorf("minute 1 sent %s, want no request: the list read at minute 0 answers", tick.calls)
	}
}

func TestAListingGitHubRefusesFailsEachBundleAsBefore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(w http.ResponseWriter) int
	}{
		{"a 503", heldUnavailable},
		{"a rate limit", heldRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			r.tickAt(0).built(t)

			r.github.answerListings(tc.answer)
			tick := r.tickAt(5 * time.Minute)
			t.Logf("path refused listing (%s), the list five minutes old (minute 5): %s", tc.name, tick.calls)
			if len(tick.failures) != len(r.slots)+1 {
				t.Errorf("minute 5 built %q, want every bundle refused as the list is", slices.Sorted(maps.Keys(tick.bundles)))
			}
			for slot, err := range tick.failures {
				if !strings.Contains(err.Error(), "installation discovery") {
					t.Errorf("the %s bundle failed with %v, want the listing's refusal", slot, err)
				}
			}
			if want := (heldCounts{list: 5}); tick.calls != want {
				t.Errorf("minute 5 sent %s, want %s: one listing for each bundle, as before", tick.calls, want)
			}

			r.github.answerListings(nil)
			next := r.tickAt(6 * time.Minute)
			next.built(t)
			t.Logf("path refused listing (%s), the next tick (minute 6): %s", tc.name, next.calls)
			if want := (heldCounts{list: 2}); next.calls != want {
				t.Errorf("minute 6 sent %s, want %s: each App's list once", next.calls, want)
			}
		})
	}
}

func TestARateRefusedMintListsNothingAgain(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.github.minted()

	r.github.answerMints(heldRateLimited)
	refused := r.tickAt(40 * time.Minute)
	t.Logf("path rate-refused mint (minute 40): %s", refused.calls)
	if len(refused.failures) == 0 {
		t.Errorf("minute 40 built every bundle while GitHub refused each mint for its rate")
	}
	if want := (heldCounts{list: 2, grant: 5, mint: 5}); refused.calls != want {
		t.Errorf("minute 40 sent %s, want %s: one list per App, and each bundle's first lease read and refused once", refused.calls, want)
	}
	r.github.answerMints(nil)
	next := r.tickAt(41 * time.Minute)
	next.built(t)
	t.Logf("path rate-refused mint, the next tick (minute 41): %s", next.calls)
	if want := (heldCounts{grant: 9, mint: 9}); next.calls != want {
		t.Errorf("minute 41 sent %s, want %s: no list read again for a rate refusal, and each lease minted on a grant read", next.calls, want)
	}
	heldSameMints(t, "minute 41", r.github.minted(), heldScopes(1))
}

func heldForbidden(w http.ResponseWriter) int {
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	return http.StatusForbidden
}

func TestAMintGitHubRefusesForAnotherReasonIsSentOnce(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.github.minted()

	r.github.answerMints(heldForbidden)
	tick := r.tickAt(40 * time.Minute)
	t.Logf("path mint refused with a 403 that no grant explains (minute 40): %s", tick.calls)
	if len(tick.failures) != len(r.slots)+1 {
		t.Errorf("minute 40 built %q, want every bundle refused as its first mint is", slices.Sorted(maps.Keys(tick.bundles)))
	}
	if want := (heldCounts{list: 2, grant: 5, mint: 5}); tick.calls != want {
		t.Errorf("minute 40 sent %s, want %s: each bundle's first lease read its grant once and sent one exchange, as main does", tick.calls, want)
	}
}

func TestAnInstallationSuspendedAfterTheListIsLeftOutAsBefore(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tickAt(0).built(t)
	r.github.minted()

	r.clock.set(40 * time.Minute)
	if _, err := r.tokens.InstalledOwners(context.Background(), Implement); err != nil {
		t.Fatalf("the implement App's installations at minute 40: %v", err)
	}
	r.github.suspend("202")
	r.github.take()
	tick := r.tickAt(40*time.Minute + 30*time.Second)
	t.Logf("path installation suspended after the list was read (minute 40:30): %s", tick.calls)
	if dirs := tick.bundles["implementer acme/widgets"].DirNames(); !slices.Equal(dirs, []string{"acme", "sjawhar"}) {
		t.Errorf("the acme implementer holds %q, want globex's suspended installation left out", dirs)
	}
	if err := tick.failures["implementer globex/gizmo"]; !errors.Is(err, ErrNotInstalled) {
		t.Errorf("the globex implementer, whose own owner is suspended, failed with %v, want github_app_not_installed as main answers", err)
	}
	for _, slot := range []string{"reviewer acme/widgets", "reviewer sjawhar/legion", heldController} {
		if err := tick.failures[slot]; err != nil {
			t.Errorf("the %s bundle failed: %v", slot, err)
		}
	}
	if want := (heldCounts{list: 2, grant: 9, mint: 8}); tick.calls != want {
		t.Errorf("minute 40:30 sent %s, want %s: globex's read that finds the suspension, the globex implementer's read of the list, and the review App's list", tick.calls, want)
	}

	next := r.tickAt(41*time.Minute + 30*time.Second)
	t.Logf("path installation suspended after the list was read, the next tick (minute 41:30): %s", next.calls)
	if dirs := next.bundles["implementer acme/widgets"].DirNames(); !slices.Equal(dirs, []string{"acme", "sjawhar"}) {
		t.Errorf("at minute 41:30 the acme implementer holds %q, want globex's suspended installation left out", dirs)
	}
	if err := next.failures["implementer globex/gizmo"]; !errors.Is(err, ErrNotInstalled) {
		t.Errorf("at minute 41:30 the globex implementer failed with %v, want github_app_not_installed as main answers", err)
	}
	if want := (heldCounts{list: 1}); next.calls != want {
		t.Errorf("minute 41:30 sent %s, want %s: the globex implementer's read of the list alone, and nothing asked of the suspended installation", next.calls, want)
	}
}

func TestASuspensionBetweenATicksListAndItsMintCostsWhatMainSends(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rig    func(t *testing.T) *heldRig
		want   heldCounts
		minted []heldMint
		main   int
	}{
		{"one bundle", func(t *testing.T) *heldRig { return heldOneBundle(t, "202", "203") }, heldCounts{list: 1, grant: 1}, nil, 2},
		{"four sandboxes and the controller", newHeldRig, heldCounts{list: 2, grant: 9, mint: 8}, heldScopes(1)[1:], 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			r.tickAt(0).built(t)
			r.github.minted()

			r.github.afterTheNextListing(func() { r.github.suspend("201") })
			tick := r.tickAt(40 * time.Minute)
			t.Logf("path installation suspended between the tick's list and its mint, %s (minute 40): %s", tc.name, tick.calls)
			for slot, err := range tick.failures {
				if slot != "implementer acme/widgets" || !errors.Is(err, errInstallationSuspended) {
					t.Errorf("the %s bundle failed with %v, want only the acme implementer failed, with the suspension main answers", slot, err)
				}
			}
			if _, failed := tick.failures["implementer acme/widgets"]; !failed {
				t.Errorf("the acme implementer, whose own owner is suspended, built %q", tick.bundles["implementer acme/widgets"].DirNames())
			}
			if tick.calls != tc.want {
				t.Errorf("minute 40 sent %s, want %s: no exchange for the suspended installation, where main's code sends %d", tick.calls, tc.want, tc.main)
			}
			heldSameMints(t, "minute 40", r.github.minted(), tc.minted)
		})
	}
}

func TestAnOwnerRemovedWhileItsListIsKeptCostsMainsReinstallCheck(t *testing.T) {
	t.Parallel()
	without := func(mints []heldMint, id string) []heldMint {
		return slices.DeleteFunc(mints, func(mint heldMint) bool { return mint.installation == id })
	}
	for _, tc := range []struct {
		name           string
		rig            func(t *testing.T) *heldRig
		removed, owner string
		want           heldCounts
		minted         []heldMint
		main           int
	}{
		{"one bundle", func(t *testing.T) *heldRig { return heldOneBundle(t, "203") }, "202", "globex",
			heldCounts{list: 1, grant: 2, mint: 1}, []heldMint{{installation: "201", permissions: heldImplementWrite()}}, 3},
		{"four sandboxes and the controller", newHeldRig, "203", "sjawhar",
			heldCounts{list: 1, grant: 9, mint: 8}, without(heldScopes(1), "203"), 21},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			r.tickAt(0).built(t)
			r.tickAt(37 * time.Minute).built(t)
			r.github.minted()

			r.github.remove(heldImplement, tc.removed)
			tick := r.tickAt(40 * time.Minute)
			tick.built(t)
			t.Logf("path owner removed while its list is kept, its lease due, %s (minute 40): %s", tc.name, tick.calls)
			if tick.holds("implementer acme/widgets", tc.owner) {
				t.Errorf("the acme implementer holds %q, want %s's removed installation left out", tick.bundles["implementer acme/widgets"].DirNames(), tc.owner)
			}
			if tick.calls != tc.want {
				t.Errorf("minute 40 sent %s, want %s: the 404 for %s's read and main's reinstall check, the list read again, where main's code sends %d",
					tick.calls, tc.want, tc.owner, tc.main)
			}
			heldSameMints(t, "minute 40", r.github.minted(), tc.minted)
		})
	}
}
