package proxy

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// These rows ask what the airlock proxy does with a stored value it holds once the full release
// checks would refuse the grant, while the grant's connection read (AirlockConnection) still finds
// it live: the person leaves a Google group the secret's requesters tag names, or the group goes
// unread for longer than groups.StaleAfter. Each row states the behaviour wanted, that the next
// call after that event is refused, and so fails where the proxy keeps carrying the value. The
// failure line holds the whole timeline: every call the walk made, moving the proxy's clock, until
// the first one the proxy refused.
//
// The broker is the real one (requests.Machine over Postgres) and the proxy is the real one
// (Server over the rig), wired as cmd/cipherd wires them but for AirlockPod; the group reader is
// either groupstest.Directory or the real groups.Reader against a stand-in of Google's Directory
// API, both read through the same policy set, Machine.Groups and chain verifier.

// The one secret these rows grant: REUSE_TOKEN, a stored value (no expiry of its own), shared and
// agent tier, behind reuseKind on the bound host, whose requesters tag names reuseGroup alone. A
// session of reuseMember is granted it at once while the group lists them.
const (
	reuseName     = "REUSE_TOKEN"
	reuseValue    = "the-real-reuse-token"
	reuseKind     = "reuse"
	reuseAudience = "broker"
	reuseGroup    = "approvers@example.com"
	reuseMember   = "member@example.com"
)

// reuseFile is the broker's profiles file: reuseKind on the bound host, whose stored values travel
// in Authorization, and no profile.
var reuseFile = policytest.KindsFileOf(`[{"name": "` + reuseKind + `", "hosts": ["` + boundHost + `"], "headers": ["authorization"], "ways": ["swap"]}]`)

// reuseSecret is REUSE_TOKEN as the store holds it; session adds default-grant=session, so a
// request naming no lifetime gets a grant with no end.
func reuseSecret(session bool) memory.Secret {
	s := policytest.Proxied(policytest.Secret(reuseName, policy.OwnerShared, policy.TierAgent, reuseValue), reuseKind)
	s.Tags[policy.TagRequesters] = record.GroupPrefix + reuseGroup
	if session {
		s.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	}
	return s
}

// directoryStand is a stand-in of Google's Directory API members route for the real
// groups.Reader: it lists members, or answers 503 while failing.
type directoryStand struct {
	mu      sync.Mutex
	members []string
	failing bool
	reads   int
	srv     *httptest.Server
}

func newDirectoryStand(t *testing.T, members ...string) *directoryStand {
	t.Helper()
	d := &directoryStand{members: members}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.reads++
		if d.failing {
			http.Error(w, "backend error", http.StatusServiceUnavailable)
			return
		}
		type member struct {
			Email string `json:"email"`
			Type  string `json:"type"`
		}
		page := struct {
			Members []member `json:"members"`
		}{}
		for _, m := range d.members {
			page.Members = append(page.Members, member{Email: m, Type: "USER"})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *directoryStand) set(members ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.members = members
}

func (d *directoryStand) fail() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failing = true
}

// reuseGroups is the group reader of one row, and how the row moves it: leave takes reuseMember
// out of reuseGroup (and, for the real reader, lets it read that), unread makes the group's reads
// fail from now on, and tick runs what the real reader's hourly ticker runs (ReadAll) at each
// hour the clock passes; the stand-in Directory has no reads, so tick does nothing there and
// unread marks the group stale at once.
type reuseGroups struct {
	name      string
	directory record.Directory
	leave     func(t *testing.T)
	unread    func(t *testing.T)
	stale     func(t *testing.T) // what makes the group stale: nothing more for the reader, which goes stale by time
	tick      func(t *testing.T, to time.Time)
}

// groupKinds are the two group readers each row runs under.
var groupKinds = []string{"groupstest", "reader"}

// reuseRig is the rig with a broker behind its proxy whose policy, decisions and chain check read
// one group reader: a database of its own, the store holding REUSE_TOKEN, a fake clock the proxy
// (and the real reader) read, and one live session of reuseMember's.
type reuseRig struct {
	*rig
	st           *store.Store
	m            *requests.Machine
	grants       *reuseCounted
	clock        *clocktest.Fake
	start        time.Time
	registry     *metrics.Registry
	groups       reuseGroups
	enrollmentID string
	key          *ecdsa.PrivateKey
}

// reuseCounted is the broker's machine as the proxy's grant source, counting each release
// (AirlockValues) the proxy asks of it.
type reuseCounted struct {
	*requests.Machine
	releases atomic.Int64
}

func (g *reuseCounted) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	g.releases.Add(1)
	return g.Machine.AirlockValues(ctx, grantID)
}

func newReuseRig(t *testing.T, kind string, session bool) *reuseRig {
	t.Helper()
	start := time.Now().UTC().Truncate(time.Second)
	fake := clocktest.New(start)
	r := &reuseRig{st: storetest.Open(t), clock: fake, start: start, registry: metrics.New()}
	switch kind {
	case "groupstest":
		dir := groupstest.New()
		dir.Set(reuseGroup, reuseMember)
		r.groups = reuseGroups{
			name: kind, directory: dir,
			leave:  func(*testing.T) { dir.Drop(reuseGroup, reuseMember) },
			unread: func(*testing.T) {},
			stale:  func(*testing.T) { dir.MarkStale(reuseGroup) },
			tick:   func(*testing.T, time.Time) {},
		}
	case "reader":
		stand := newDirectoryStand(t, reuseMember)
		reader := &groups.Reader{
			BaseURL: stand.srv.URL, HTTP: stand.srv.Client(),
			Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "directory-token", TokenType: "Bearer"}),
			Now:    fake.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		next := start.Add(groups.ReadEvery)
		r.groups = reuseGroups{
			name: kind, directory: reader,
			leave: func(t *testing.T) {
				stand.set()
				reader.ReadAll(t.Context())
			},
			unread: func(*testing.T) { stand.fail() },
			stale:  func(*testing.T) {},
			tick: func(t *testing.T, to time.Time) {
				for !to.Before(next) {
					fake.Set(next)
					reader.ReadAll(t.Context())
					next = next.Add(groups.ReadEvery)
				}
			},
		}
	default:
		t.Fatalf("no group reader %q", kind)
	}
	local := memory.New(reuseSecret(session))
	loader := policytest.Loader(local)
	loader.Profiles = policytest.Profiles(t, reuseFile)
	loader.Groups = r.groups.directory
	current := policytest.Bound(t, loader, r.st, nil)
	if reader, ok := r.groups.directory.(*groups.Reader); ok {
		reader.WaitReads(t.Context())
	}
	if listed, fresh := r.groups.directory.Membership(reuseGroup, reuseMember); !listed || !fresh {
		t.Fatalf("%s: before anything, Membership(%s, %s) = listed %t, fresh %t; want both", kind, reuseGroup, reuseMember, listed, fresh)
	}
	m := &requests.Machine{
		Store: r.st, Policy: current, Secrets: local, PendingTTL: 12 * time.Hour,
		Audience: reuseAudience, Skew: time.Minute, Replay: replayOnce(r.st),
		AirlockProxyURL: "http://127.0.0.1:13381",
		ProxyRoots: func() string {
			return "-----BEGIN CERTIFICATE-----\nreuse-airlock-ca\n-----END CERTIFICATE-----\n"
		},
		Groups: r.groups.directory,
	}
	m.Chain = requests.NewChainVerifier(r.st, reuseAudience, time.Minute, current)
	m.Chain.Groups = r.groups.directory
	r.m = m
	r.grants = &reuseCounted{Machine: m}
	r.rig = newRig(t, Options{Grants: r.grants, Clock: fake, ValueEntries: NewValueEntries(r.registry)})
	r.enrollmentID, r.key = ciphertest.InsertSession(t, r.st.Pool, reuseMember)
	return r
}

// ask is a request for REUSE_TOKEN from enrollmentID, signed with key, naming no lifetime.
func (r *reuseRig) ask(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey) requests.Request {
	t.Helper()
	signed, err := record.Sign(key, reuseAudience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: reuseName, Actions: []string{"inject"}}},
		"call the service through the proxy", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := r.m.Create(t.Context(), fixturePrincipal(t, r.m, enrollmentID), signed, "")
	if err != nil {
		t.Fatalf("Create(%s): %v", reuseName, err)
	}
	return request
}

// grant is the session's grant of REUSE_TOKEN, released behind the proxy as the session's own
// release (Values) holds it: its id, the proxy password and REUSE_TOKEN's placeholder.
func (r *reuseRig) grant(t *testing.T) (grantID, password, held string) {
	t.Helper()
	request := r.ask(t, r.enrollmentID, r.key)
	if request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v; want a grant at once", reuseName, request)
	}
	release, err := r.m.Values(t.Context(), *request.GrantID, r.enrollmentID, requests.ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values(%s) = %+v, %v; want it held behind the proxy", reuseName, release, err)
	}
	return *request.GrantID, release.Airlock.ProxyPassword, placeholderOf(t, release.Airlock, reuseName, requests.SlotValue)
}

// newAsk is what a NEW request for REUSE_TOKEN gets now, from a second session of the same person,
// so the grant under test is not the reuse candidate: its state and its detail.
func (r *reuseRig) newAsk(t *testing.T) (state, detail string) {
	t.Helper()
	enrollmentID, key := ciphertest.InsertSession(t, r.st.Pool, reuseMember)
	request := r.ask(t, enrollmentID, key)
	if request.Detail != nil {
		detail = *request.Detail
	}
	return request.State, detail
}

// requireLive fails t unless grantID's row is neither revoked nor expired by the database's clock:
// what the proxy's connection read finds live.
func (r *reuseRig) requireLive(t *testing.T, grantID, when string) {
	t.Helper()
	var revoked, expired bool
	if err := r.st.Pool.QueryRow(t.Context(), `select revoked_at is not null, coalesce(expires_at <= now(), false) from grants where id=$1`, grantID).Scan(&revoked, &expired); err != nil {
		t.Fatalf("read grant %s: %v", grantID, err)
	}
	if revoked || expired {
		t.Fatalf("%s: grant %s is revoked=%t expired=%t; want it live, so only the proxy's hold decides the next call", when, grantID, revoked, expired)
	}
}

// reuseAnswer is what one call of the bound host through the proxy came back with.
type reuseAnswer struct {
	status              int
	code, removed, body string
	// carried is whether the call reached the service once with REUSE_TOKEN's real value.
	carried bool
}

func (a reuseAnswer) String() string {
	if a.carried {
		return "carried with the stored value"
	}
	body := a.body
	if len(body) > 160 {
		body = body[:160] + "..."
	}
	return fmt.Sprintf("%d %s, %s %q (%s)", a.status, a.code, valuesRemovedHeader, a.removed, strings.TrimSpace(body))
}

// call is one GET of the bound host on client, carrying held in Authorization.
func (r *reuseRig) call(client *http.Client, held string) reuseAnswer {
	r.t.Helper()
	seen := len(r.requests())
	answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+held)
	got := r.requests()[seen:]
	return reuseAnswer{
		status: answer.StatusCode, code: answer.Header.Get(codeHeader), removed: answer.Header.Get(valuesRemovedHeader), body: body,
		carried: answer.StatusCode == http.StatusOK && len(got) == 1 && got[0].Header.Get("Authorization") == "Bearer "+reuseValue,
	}
}

// at moves the proxy's clock (and the real reader's, which reads the same fake) to when, running
// the reader's hourly reads it passes on the way.
func (r *reuseRig) at(t *testing.T, when time.Time) {
	t.Helper()
	r.groups.tick(t, when)
	r.clock.Set(when)
}

// reuseCall is one call of a walk: how long after the event it was made, and what it got.
type reuseCall struct {
	after  time.Duration
	answer reuseAnswer
}

// timeline is every call a walk made after an event, ending at the first the proxy refused or
// at the walk's last point.
type timeline struct {
	calls    []reuseCall
	releases int64 // AirlockValues reads the proxy made during the walk
	end      time.Duration
}

func (tl timeline) firstRefused() (reuseCall, bool) {
	for _, c := range tl.calls {
		if !c.answer.carried {
			return c, true
		}
	}
	return reuseCall{}, false
}

func (tl timeline) String() string {
	var carried []reuseCall
	for _, c := range tl.calls {
		if c.answer.carried {
			carried = append(carried, c)
		}
	}
	var b strings.Builder
	if len(carried) == 0 {
		b.WriteString("carried at no call")
	} else {
		fmt.Fprintf(&b, "carried at %d calls from +%s through +%s", len(carried), carried[0].after, carried[len(carried)-1].after)
	}
	if first, ok := tl.firstRefused(); ok {
		fmt.Fprintf(&b, "; first refused at +%s: %s", first.after, first.answer)
	} else {
		fmt.Fprintf(&b, "; never refused up to +%s, the walk's end", tl.calls[len(tl.calls)-1].after)
	}
	if tl.end > 0 {
		fmt.Fprintf(&b, "; the grant's own end is at +%s", tl.end)
	} else {
		b.WriteString("; the grant has no end of its own")
	}
	fmt.Fprintf(&b, "; %d AirlockValues reads during the walk", tl.releases)
	return b.String()
}

// walkPoints is when a walk calls, after the event: each minute up to 20 minutes, then each ten
// minutes, then a second before the grant's end and at its end, up to limit (the grant's end, or
// a cap for a grant with none). Every gap is under valueUnusedFor, so no point finds the entry
// gone for want of use.
func walkPoints(end, limit time.Duration) []time.Duration {
	var points []time.Duration
	for d := time.Duration(0); d <= 20*time.Minute && d <= limit; d += time.Minute {
		points = append(points, d)
	}
	for d := 30 * time.Minute; d < limit; d += 10 * time.Minute {
		if end > 0 && d >= end-time.Second {
			break
		}
		points = append(points, d)
	}
	if end > 20*time.Minute {
		points = append(points, end-time.Second, end)
	} else if end == 0 {
		points = append(points, limit)
	}
	return points
}

// walk calls the grant at each walk point after event, moving the clock there first, and stops at
// the first call the proxy does not carry.
func (r *reuseRig) walk(t *testing.T, client *http.Client, grantID, held string, event time.Time) timeline {
	t.Helper()
	entry := heldEntry(r.proxy, grantID)
	if entry == nil {
		t.Fatal("the proxy holds no entry for the grant before the walk")
	}
	var end time.Duration
	limit := 24 * time.Hour
	if !entry.ends.IsZero() {
		end = entry.ends.Sub(event)
		limit = end
	}
	tl := timeline{end: end}
	before := r.grants.releases.Load()
	for _, d := range walkPoints(end, limit) {
		r.at(t, event.Add(d))
		answer := r.call(client, held)
		tl.calls = append(tl.calls, reuseCall{after: d, answer: answer})
		if !answer.carried {
			break
		}
	}
	tl.releases = r.grants.releases.Load() - before
	return tl
}

// firstCall is the session's first call of its grant, which reads its values (one AirlockValues)
// and must be carried.
func (r *reuseRig) firstCall(t *testing.T) (grantID, held string, client *http.Client) {
	t.Helper()
	grantID, password, held := r.grant(t)
	client = r.client(password)
	if first := r.call(client, held); !first.carried {
		t.Fatalf("the grant's first call answered %s; want it carried with the stored value", first)
	}
	if got := r.grants.releases.Load(); got != 1 {
		t.Fatalf("the first call ran AirlockValues %d times; want once", got)
	}
	if n := valueEntriesOf(t, r.registry); n != 1 {
		t.Fatalf("broker_airlock_value_entries = %d after the first call; want 1", n)
	}
	return grantID, held, client
}

// reuseRow is one row of the two gap arms: the group reader, and whether REUSE_TOKEN carries
// default-grant=session (a grant with no end) or not (the 12-hour default grant).
type reuseRow struct {
	name    string
	kind    string
	session bool
}

// reuseRows are both group readers with the 12-hour grant, and the stand-in Directory with a
// session grant.
func reuseRows() []reuseRow {
	var rows []reuseRow
	for _, kind := range groupKinds {
		rows = append(rows, reuseRow{name: kind + "/12h-grant", kind: kind})
	}
	return append(rows, reuseRow{name: "groupstest/session-grant", kind: "groupstest", session: true})
}

// TestAPersonWhoLeavesARequestersGroupIsRefusedTheStoredValueAtTheNextCall is the membership
// arm. A person's session gets REUSE_TOKEN, whose requesters name reuseGroup, and the proxy carries
// it once, reading its value. A minute later the person leaves the group in the Directory (the
// real reader then reads it); a new request from the person is refused requester-not-listed; the
// grant's row stays live. Wanted: the next call on the same grant is refused. The walk then records
// until when the proxy carries the stored value instead.
func TestAPersonWhoLeavesARequestersGroupIsRefusedTheStoredValueAtTheNextCall(t *testing.T) {
	for _, c := range reuseRows() {
		t.Run(c.name, func(t *testing.T) {
			r := newReuseRig(t, c.kind, c.session)
			grantID, held, client := r.firstCall(t)

			event := r.start.Add(time.Minute)
			r.at(t, event)
			r.groups.leave(t)
			if listed, fresh := r.groups.directory.Membership(reuseGroup, reuseMember); listed || !fresh {
				t.Fatalf("after the leave, Membership(%s, %s) = listed %t, fresh %t; want not listed, fresh", reuseGroup, reuseMember, listed, fresh)
			}
			if state, detail := r.newAsk(t); state != "denied" || !strings.Contains(detail, policy.ReasonRequesterNotListed) {
				t.Fatalf("a new request after the leave = %s %q; want denied %s", state, detail, policy.ReasonRequesterNotListed)
			}
			r.requireLive(t, grantID, "after the leave")

			tl := r.walk(t, client, grantID, held, event)
			t.Logf("membership arm (%s): event +%s after the read; %s", c.name, event.Sub(r.start), tl)
			if tl.calls[0].answer.carried {
				t.Errorf("membership arm (%s): the call right after %s left %s (new request denied %s, grant row live) was carried with the stored value; want it refused. Timeline after the leave: %s",
					c.name, reuseMember, reuseGroup, policy.ReasonRequesterNotListed, tl)
			}
		})
	}
}

// TestAStoredValueIsRefusedOnceItsRequestersGroupGoesUnread is the stale arm. Same start; then the
// group's Directory reads fail. The session keeps using the value every ten minutes, carried, while
// the group's last good read is younger than groups.StaleAfter. One second past that, a new request
// from the person is refused requester-group-unread, and the grant's row stays live (paused, not
// ended). Wanted: the next use of the stored value is refused. The walk records until when the
// proxy carries it instead.
func TestAStoredValueIsRefusedOnceItsRequestersGroupGoesUnread(t *testing.T) {
	for _, c := range reuseRows() {
		kind := c.name
		t.Run(c.name, func(t *testing.T) {
			r := newReuseRig(t, c.kind, c.session)
			grantID, held, client := r.firstCall(t)
			r.groups.unread(t)
			for d := 10 * time.Minute; d <= groups.StaleAfter; d += 10 * time.Minute {
				r.at(t, r.start.Add(d))
				if got := r.call(client, held); !got.carried {
					t.Fatalf("stale arm (%s): a use at +%s, the group's last good read %s old (fresh), answered %s; want it carried", kind, d, d, got)
				}
			}
			event := r.start.Add(groups.StaleAfter + time.Second)
			r.at(t, event)
			r.groups.stale(t)
			if listed, fresh := r.groups.directory.Membership(reuseGroup, reuseMember); fresh {
				t.Fatalf("at +%s, Membership(%s, %s) = listed %t, fresh %t; want not fresh", event.Sub(r.start), reuseGroup, reuseMember, listed, fresh)
			}
			if state, detail := r.newAsk(t); state != "denied" || !strings.Contains(detail, policy.ReasonRequesterGroupUnread) {
				t.Fatalf("a new request once the group is unread = %s %q; want denied %s", state, detail, policy.ReasonRequesterGroupUnread)
			}
			r.requireLive(t, grantID, "once the group is unread")

			tl := r.walk(t, client, grantID, held, event)
			t.Logf("stale arm (%s): event +%s after the read; %s", kind, event.Sub(r.start), tl)
			if tl.calls[0].answer.carried {
				t.Errorf("stale arm (%s): the use right after %s went unread past StaleAfter (new request denied %s) was carried with the stored value; want it refused. Timeline after the group went unread: %s",
					kind, reuseGroup, policy.ReasonRequesterGroupUnread, tl)
			}
		})
	}
}

// TestARevokedGrantsStoredValueIsRefusedAndRemovedAtTheNextCall is the control arm, on the same
// rig: the grant is revoked (Machine.RevokeGrant, as the session's own revoke route calls it), and
// the next call is refused 407 GRANT_NOT_LIVE before anything is forwarded, its read taking the
// grant's entry out of the cache (Cipher-Proxy-Values-Removed 1, broker_airlock_value_entries 0).
// It must pass: it shows the rig sees a refusal where the proxy makes one.
func TestARevokedGrantsStoredValueIsRefusedAndRemovedAtTheNextCall(t *testing.T) {
	for _, kind := range groupKinds {
		t.Run(kind, func(t *testing.T) {
			r := newReuseRig(t, kind, false)
			grantID, held, client := r.firstCall(t)
			r.at(t, r.start.Add(time.Minute))
			if err := r.m.RevokeGrant(t.Context(), grantID, r.enrollmentID, nil); err != nil {
				t.Fatalf("RevokeGrant(%s): %v", grantID, err)
			}
			got := r.call(client, held)
			if got.carried || got.status != http.StatusProxyAuthRequired || got.code != codeGrantNotLive || got.removed != "1" {
				t.Fatalf("control (%s): the call after the revoke answered %s; want 407 %s with %s \"1\"", kind, got, codeGrantNotLive, valuesRemovedHeader)
			}
			if heldEntry(r.proxy, grantID) != nil {
				t.Fatalf("control (%s): the proxy still holds the grant's entry after the 407", kind)
			}
			if n := valueEntriesOf(t, r.registry); n != 0 {
				t.Fatalf("control (%s): broker_airlock_value_entries = %d after the 407; want 0", kind, n)
			}
			again := r.call(client, held)
			if again.carried || again.status != http.StatusProxyAuthRequired || again.code != codeGrantNotLive || again.removed != "" {
				t.Fatalf("control (%s): the call after that answered %s; want 407 %s and no %s", kind, again, codeGrantNotLive, valuesRemovedHeader)
			}
			t.Logf("control (%s): after the revoke: %s; after that: %s", kind, got, again)
		})
	}
}

// TestPredictionADropOnRevokeLeavesNoRemovalForTheNextRead runs the prediction in
// /work/.tmp/session/bdlc-10006.md lines 86-113, item (c): with the broker's machine wired to the
// proxy as cmd/cipherd wires it (AirlockPod) and the grant's entry dropped in process at the
// revoke, the next request's read takes out nothing, so main's assertion in
// TestAnEndedRequestReportsOnlyCompletedValueRemoval/"a real broker's grant revoked",
// refusedEnded(..., "1"), fails. No drop hook exists at main; the row stands in for one by taking
// the entry out of the cache right after RevokeGrant returns, through the cache's own removal
// (valueCache.end), which is what the read that finds the grant ended calls. The "wired, no drop"
// row is the same body without the stand-in and must pass. The body is main's subtest's, verbatim
// but for the wiring and the stand-in.
func TestPredictionADropOnRevokeLeavesNoRemovalForTheNextRead(t *testing.T) {
	for _, c := range []struct {
		name string
		drop bool
	}{
		{"wired, no drop", false},
		{"wired, dropped at revoke", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			registry := metrics.New()
			pr := newProfileRig(t, readProfile("", readOnly, `[{"method": "GET", "pathPrefix": "/repos/"}]`), readWorld(), Options{ValueEntries: NewValueEntries(registry)})
			pr.grants.machine.Load().AirlockPod = pr.proxy
			grantID, released := pr.grant(t, profileName, profileTarget)
			holder := placeholderOf(t, released, profileName, requests.SlotGitHubPrefix+"ada")
			client := pr.client(released.ProxyPassword)
			if answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+holder); answer.StatusCode != http.StatusOK {
				t.Fatalf("GET %s through the proxy = %d %s; want 200", profileRepository, answer.StatusCode, body)
			}
			if n := valueEntriesOf(t, registry); n != 1 {
				t.Fatalf("broker_airlock_value_entries = %d after the grant's first call; want 1", n)
			}
			if err := pr.grants.machine.Load().RevokeGrant(t.Context(), grantID, pr.enrollmentID, nil); err != nil {
				t.Fatalf("RevokeGrant(%s): %v", grantID, err)
			}
			if c.drop {
				if took := pr.proxy.values.end(grantID, pr.proxy.values.generation()); took != 1 {
					t.Fatalf("the stand-in drop took out %d entries; want the grant's one", took)
				}
			}
			answer, body, reused := onConnection(t, client, profileRepository, holder)
			if !reused {
				t.Fatal("the request after the grant ended opened a new connection; want it on the connection of the first call")
			}
			refusedEnded(t, "the request after a real broker's grant revoked", answer, body, "1")
			if n := valueEntriesOf(t, registry); n != 0 {
				t.Fatalf("broker_airlock_value_entries = %d as the 407 saying one entry was taken out arrived; want 0", n)
			}
			answer, body, _ = onConnection(t, client, profileRepository, holder)
			refusedEnded(t, "the request after that", answer, body, "")
		})
	}
}
