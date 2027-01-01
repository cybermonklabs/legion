package proxy

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The one secret these rows grant: REUSE_TOKEN, a stored value (no expiry of its own), shared and
// agent tier, behind reuseKind on the bound host, whose requesters tag names reuseGroup. A session
// of reuseMember is granted it at once while the group lists them.
const (
	reuseName     = "REUSE_TOKEN"
	reuseValue    = "the-real-reuse-token"
	reuseKind     = "reuse"
	reuseAudience = "broker"
	reuseGroup    = "approvers@example.com"
	reuseOther    = "reviewers@example.com"
	reuseMember   = "member@example.com"
	reuseTeammate = "teammate@example.com"
)

// reuseFile is the broker's profiles file: reuseKind on the bound host, whose stored values travel
// in Authorization, and no profile.
var reuseFile = policytest.KindsFileOf(`[{"name": "` + reuseKind + `", "hosts": ["` + boundHost + `"], "headers": ["authorization"], "ways": ["swap"]}]`)

// reuseOptions is one rig's secret and group members: whether REUSE_TOKEN carries
// default-grant=session (a grant with no end) or not (the 12-hour default grant), and the
// requesters entries it names beside reuseGroup.
type reuseOptions struct {
	session    bool
	requesters []string
}

// reuseSecret is REUSE_TOKEN as the store holds it.
func reuseSecret(o reuseOptions) memory.Secret {
	s := policytest.Proxied(policytest.Secret(reuseName, policy.OwnerShared, policy.TierAgent, reuseValue), reuseKind)
	s.Tags[policy.TagRequesters] = strings.Join(append([]string{record.GroupPrefix + reuseGroup}, o.requesters...), " ")
	if o.session {
		s.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	}
	return s
}

// reuseStart is the set every rig starts with: reuseGroup lists reuseMember and reuseTeammate.
var reuseStart = map[string][]string{reuseGroup: {reuseMember, reuseTeammate}}

// reuseRig is one broker process and its proxy: a database, the store holding REUSE_TOKEN, a fake
// clock the proxy and the group members read, and one live session of reuseMember's. A second
// process over the same database is newReuseRig's with a first.
type reuseRig struct {
	*rig
	st           *store.Store
	local        *memory.Store
	m            *requests.Machine
	grants       *reuseCounted
	clock        *clocktest.Fake
	start        time.Time
	registry     *metrics.Registry
	groups       *groups.Directory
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

// newReuseRig is a broker process and its proxy under o. With first, it is a second process over
// first's database, store, clock and session, with group members of its own read from that
// database: told nothing but what the database holds, and sent no notification.
func newReuseRig(t *testing.T, o reuseOptions, first ...*reuseRig) *reuseRig {
	t.Helper()
	r := &reuseRig{registry: metrics.New()}
	if len(first) == 0 {
		r.start = time.Now().UTC().Truncate(time.Second)
		r.clock = clocktest.New(r.start)
		r.st = storetest.Open(t)
		r.local = memory.New(reuseSecret(o))
	} else {
		r.start, r.clock, r.st, r.local = first[0].start, first[0].clock, first[0].st, first[0].local
		r.enrollmentID, r.key = first[0].enrollmentID, first[0].key
	}
	r.groups = &groups.Directory{Pool: r.st.Pool, Now: r.clock.Now}
	if err := r.groups.Load(t.Context()); err != nil {
		t.Fatalf("load the group members: %v", err)
	}
	if len(first) == 0 {
		r.tell(t, r.start, reuseStart)
	}
	loader := policytest.Loader(r.local)
	loader.Profiles = policytest.Profiles(t, reuseFile)
	loader.Groups = r.groups
	current := policytest.Bound(t, loader, r.st, nil)
	if listed, fresh := r.groups.Membership(reuseGroup, reuseMember); !listed || !fresh {
		t.Fatalf("before anything, Membership(%s, %s) = listed %t, fresh %t; want both", reuseGroup, reuseMember, listed, fresh)
	}
	m := &requests.Machine{
		Store: r.st, Policy: current, Secrets: r.local, PendingTTL: 12 * time.Hour,
		Audience: reuseAudience, Skew: time.Minute, Replay: replayOnce(r.st),
		AirlockProxyURL: "http://127.0.0.1:13381",
		ProxyRoots: func() string {
			return "-----BEGIN CERTIFICATE-----\nreuse-airlock-ca\n-----END CERTIFICATE-----\n"
		},
		Groups: r.groups,
	}
	m.Chain = requests.NewChainVerifier(r.st, reuseAudience, time.Minute, current)
	m.Chain.Groups = r.groups
	r.m = m
	r.grants = &reuseCounted{Machine: m}
	r.rig = newRig(t, Options{Grants: r.grants, Clock: r.clock, ValueEntries: NewValueEntries(r.registry)})
	if len(first) == 0 {
		r.enrollmentID, r.key = ciphertest.InsertSession(t, r.st.Pool, reuseMember)
	}
	return r
}

// tell makes told the whole set the broker holds, read at at, as PUT /v1/groups does.
func (r *reuseRig) tell(t *testing.T, at time.Time, told map[string][]string) {
	t.Helper()
	if _, err := r.groups.Replace(t.Context(), at, told, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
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

// grantFor is the grant of REUSE_TOKEN to enrollmentID's session, released behind the proxy as
// the session's own release (Values) holds it: its id, the proxy password and REUSE_TOKEN's
// placeholder.
func (r *reuseRig) grantFor(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey) (grantID, password, held string) {
	t.Helper()
	request := r.ask(t, enrollmentID, key)
	if request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v; want a grant at once", reuseName, request)
	}
	release, err := r.m.Values(t.Context(), *request.GrantID, enrollmentID, requests.ReleaseCall{})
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
	status                    int
	code, removed, said, body string
	// carried is whether the call reached the service once with REUSE_TOKEN's real value.
	carried bool
	// forwarded is how many requests the call sent the service, and leaked whether any of them
	// carried REUSE_TOKEN's real value.
	forwarded int
	leaked    bool
}

func (a reuseAnswer) String() string {
	if a.carried {
		return "carried with the stored value"
	}
	body := a.body
	if len(body) > 300 {
		body = body[:300] + "..."
	}
	return fmt.Sprintf("%d %s, %s %q, %s %q, %d sent to the service, the stored value among them %t (%s)",
		a.status, a.code, valuesRemovedHeader, a.removed, forwardedHeader, a.said, a.forwarded, a.leaked, strings.TrimSpace(body))
}

// refusalFault says what keeps answer from being the proxy's own refusal with status and code,
// made before anything reached the service: "" where it is that refusal. A call the service
// received, whatever it answered, is no refusal: the stored value left the proxy.
func refusalFault(answer reuseAnswer, status int, code string) string {
	var faults []string
	if answer.forwarded != 0 || answer.leaked || answer.said != "false" {
		faults = append(faults, fmt.Sprintf("the service was sent %d request(s), the stored value among them %t, and %s says %q", answer.forwarded, answer.leaked, forwardedHeader, answer.said))
	}
	if answer.status != status || answer.code != code {
		faults = append(faults, fmt.Sprintf("the answer is %d %s", answer.status, answer.code))
	}
	return strings.Join(faults, "; ")
}

// refusedAtOnce fails t unless answer is the proxy's own refusal with status and code, made before
// anything reached the service (refusalFault).
func refusedAtOnce(t *testing.T, what string, answer reuseAnswer, status int, code string) {
	t.Helper()
	if fault := refusalFault(answer, status, code); fault != "" {
		t.Errorf("%s: %s (%s); want %d %s, with nothing sent to the service", what, fault, answer, status, code)
	}
}

// call is one GET of the bound host on client, carrying held in Authorization.
func (r *reuseRig) call(client *http.Client, held string) reuseAnswer {
	r.t.Helper()
	seen := len(r.requests())
	answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+held)
	return reuseAnswerOf(answer, body, r.requests()[seen:])
}

// onOpenConnection is call made on client's open connection (onConnection), and whether the
// connection was reused.
func (r *reuseRig) onOpenConnection(t *testing.T, client *http.Client, held string) (reuseAnswer, bool) {
	t.Helper()
	seen := len(r.requests())
	answer, body, reused := onConnection(t, client, "/v1/things", held)
	return reuseAnswerOf(answer, body, r.requests()[seen:]), reused
}

// reuseAnswerOf is what a call came back with, got being the requests the service received during it.
func reuseAnswerOf(answer *http.Response, body string, got []seenRequest) reuseAnswer {
	a := reuseAnswer{
		status: answer.StatusCode, code: answer.Header.Get(codeHeader), removed: answer.Header.Get(valuesRemovedHeader),
		said: answer.Header.Get(forwardedHeader), body: body, forwarded: len(got),
		carried: answer.StatusCode == http.StatusOK && len(got) == 1 && got[0].Header.Get("Authorization") == "Bearer "+reuseValue,
	}
	for _, seen := range got {
		if strings.Contains(fmt.Sprint(seen.Header), reuseValue) || strings.Contains(seen.Body, reuseValue) || strings.Contains(seen.Query, reuseValue) {
			a.leaked = true
		}
	}
	return a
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
// the first call the proxy does not carry. A group members' set that goes stale on the way stays
// told by the sync at every point but the first, as a sync that keeps running tells it, so the
// walk measures the event alone.
func (r *reuseRig) walk(t *testing.T, client *http.Client, grantID, held string, event time.Time, told map[string][]string) timeline {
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
		r.clock.Set(event.Add(d))
		if told != nil && d > 0 {
			r.tell(t, event.Add(d), told)
		}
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
	grantID, password, held := r.grantFor(t, r.enrollmentID, r.key)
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

// reuseRow is one row of the gap arms.
type reuseRow struct {
	name string
	reuseOptions
}

// reuseRows are the 12-hour grant and a session grant.
func reuseRows() []reuseRow {
	return []reuseRow{{name: "12h-grant"}, {name: "session-grant", reuseOptions: reuseOptions{session: true}}}
}

// leftReuseGroup is reuseStart without reuseMember.
var leftReuseGroup = map[string][]string{reuseGroup: {reuseTeammate}}

// TestAPersonWhoLeavesARequestersGroupIsRefusedTheStoredValueAtTheNextCall is the membership
// arm. A person's session gets REUSE_TOKEN, whose requesters name reuseGroup, and the proxy carries
// it once, reading its value. A minute later a sync tells the broker the group without the
// person; a new request from the person is refused requester-not-listed; the grant's row stays
// live. The next call on the same grant is refused, and the walk records it.
func TestAPersonWhoLeavesARequestersGroupIsRefusedTheStoredValueAtTheNextCall(t *testing.T) {
	t.Parallel()
	for _, c := range reuseRows() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newReuseRig(t, c.reuseOptions)
			grantID, held, client := r.firstCall(t)

			event := r.start.Add(time.Minute)
			r.clock.Set(event)
			r.tell(t, event, leftReuseGroup)
			if listed, fresh := r.groups.Membership(reuseGroup, reuseMember); listed || !fresh {
				t.Fatalf("after the leave, Membership(%s, %s) = listed %t, fresh %t; want not listed, fresh", reuseGroup, reuseMember, listed, fresh)
			}
			if state, detail := r.newAsk(t); state != "denied" || !strings.Contains(detail, policy.ReasonRequesterNotListed) {
				t.Fatalf("a new request after the leave = %s %q; want denied %s", state, detail, policy.ReasonRequesterNotListed)
			}
			r.requireLive(t, grantID, "after the leave")

			tl := r.walk(t, client, grantID, held, event, leftReuseGroup)
			t.Logf("membership arm (%s): event +%s after the read; %s", c.name, event.Sub(r.start), tl)
			refusedAtOnce(t, fmt.Sprintf("membership arm (%s): the call right after %s left %s (new request denied %s, grant row live; timeline %s)",
				c.name, reuseMember, reuseGroup, policy.ReasonRequesterNotListed, tl), tl.calls[0].answer, http.StatusProxyAuthRequired, codeGrantNotLive)
		})
	}
}

// TestAStoredValueIsRefusedOnceItsRequestersGroupGoesUntold is the stale arm. Same start; then no
// sync tells the broker anything. The session keeps using the value every five minutes, carried,
// while the set is younger than groups.SetStaleAfter. One second past that, a new request from the
// person is refused requester-group-unread, and the grant's row stays live (paused, not ended).
// The next use of the stored value is refused 503 ROSTER_UNAVAILABLE, naming the secret and the
// group, and a set told again carries the use after it.
func TestAStoredValueIsRefusedOnceItsRequestersGroupGoesUntold(t *testing.T) {
	t.Parallel()
	for _, c := range reuseRows() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newReuseRig(t, c.reuseOptions)
			grantID, held, client := r.firstCall(t)
			for d := 5 * time.Minute; d <= groups.SetStaleAfter; d += 5 * time.Minute {
				r.clock.Set(r.start.Add(d))
				if got := r.call(client, held); !got.carried {
					t.Fatalf("stale arm (%s): a use at +%s, the set %s old (fresh), answered %s; want it carried", c.name, d, d, got)
				}
			}
			event := r.start.Add(groups.SetStaleAfter + time.Second)
			r.clock.Set(event)
			if listed, fresh := r.groups.Membership(reuseGroup, reuseMember); fresh {
				t.Fatalf("at +%s, Membership(%s, %s) = listed %t, fresh %t; want not fresh", event.Sub(r.start), reuseGroup, reuseMember, listed, fresh)
			}
			if state, detail := r.newAsk(t); state != "denied" || !strings.Contains(detail, policy.ReasonRequesterGroupUnread) {
				t.Fatalf("a new request once the set is stale = %s %q; want denied %s", state, detail, policy.ReasonRequesterGroupUnread)
			}
			r.requireLive(t, grantID, "once the set is stale")

			tl := r.walk(t, client, grantID, held, event, nil)
			t.Logf("stale arm (%s): event +%s after the read; %s", c.name, event.Sub(r.start), tl)
			refusedAtOnce(t, fmt.Sprintf("stale arm (%s): the use right after the set went stale past SetStaleAfter (new request denied %s; timeline %s)",
				c.name, policy.ReasonRequesterGroupUnread, tl), tl.calls[0].answer, http.StatusServiceUnavailable, codeRosterUnavailable)
			if says := (requests.RequesterGroupUnread{Name: reuseName, Groups: reuseGroup}).Error(); !strings.Contains(tl.calls[0].answer.body, says) {
				t.Errorf("stale arm (%s): the refusal %s does not say %q", c.name, tl.calls[0].answer, says)
			}
			r.tell(t, event.Add(time.Second), reuseStart)
			if got := r.call(client, held); !got.carried {
				t.Errorf("stale arm (%s): the use after a sync told the broker the set again answered %s; want it carried: the grant was paused, not ended", c.name, got)
			}
		})
	}
}

// TestAGroupLeftOutOfTheSetIsRefusedAtTheNextCall: a set that leaves reuseGroup out tells the
// broker nothing of its members from then on, so the next call is refused, the grant paused and
// not ended; a set naming the group again carries it again.
func TestAGroupLeftOutOfTheSetIsRefusedAtTheNextCall(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	grantID, held, client := r.firstCall(t)
	event := r.start.Add(time.Minute)
	r.clock.Set(event)
	r.tell(t, event, map[string][]string{reuseOther: {reuseMember}})
	refusedAtOnce(t, "the call after a set leaving "+reuseGroup+" out", r.call(client, held), http.StatusServiceUnavailable, codeRosterUnavailable)
	r.requireLive(t, grantID, "after a set left the group out")
	r.tell(t, event.Add(time.Second), reuseStart)
	if got := r.call(client, held); !got.carried {
		t.Fatalf("the call after the group was told again answered %s; want it carried", got)
	}
}

// TestAMembershipChangeRefusesTheNextCallOnAnOpenConnection: a command that keeps its proxy
// connection open across the change is refused its next request on that same connection.
func TestAMembershipChangeRefusesTheNextCallOnAnOpenConnection(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	_, held, client := r.firstCall(t)
	r.tell(t, r.start.Add(time.Minute), leftReuseGroup)
	answer, reused := r.onOpenConnection(t, client, held)
	if !reused {
		t.Fatal("the request after the change opened a new connection; want it on the connection of the first call")
	}
	refusedAtOnce(t, "the request on the open connection after the change", answer, http.StatusProxyAuthRequired, codeGrantNotLive)
}

// TestAnotherGroupOrADirectEntryKeepsThePersonsAccess: a person who leaves reuseGroup but whom the
// requesters tag still admits, through another group it names or by name, keeps the grant: the
// next call reads the values again under the release checks, which still admit them, and is
// carried.
func TestAnotherGroupOrADirectEntryKeepsThePersonsAccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		requesters []string
		told       map[string][]string
	}{
		{"another group", []string{record.GroupPrefix + reuseOther}, map[string][]string{reuseGroup: {reuseTeammate}, reuseOther: {reuseMember}}},
		{"a direct entry", []string{reuseMember}, leftReuseGroup},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newReuseRig(t, reuseOptions{requesters: row.requesters})
			_, held, client := r.firstCall(t)
			r.tell(t, r.start.Add(time.Minute), row.told)
			before := r.grants.releases.Load()
			if got := r.call(client, held); !got.carried {
				t.Fatalf("%s: the call after %s left %s answered %s; want it carried", row.name, reuseMember, reuseGroup, got)
			}
			if r.grants.releases.Load() != before+1 {
				t.Fatalf("%s: the call after the change ran AirlockValues %d times; want once, the release checks run again", row.name, r.grants.releases.Load()-before)
			}
		})
	}
}

// TestATeammatesCallsAreCarriedAfterAnotherMemberLeaves: reuseTeammate, whom the group still
// lists, keeps its grant's calls carried while reuseMember, who left, is refused.
func TestATeammatesCallsAreCarriedAfterAnotherMemberLeaves(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	_, held, client := r.firstCall(t)
	mateEnrollment, mateKey := ciphertest.InsertSession(t, r.st.Pool, reuseTeammate)
	_, matePassword, mateHeld := r.grantFor(t, mateEnrollment, mateKey)
	mate := r.client(matePassword)
	if got := r.call(mate, mateHeld); !got.carried {
		t.Fatalf("the teammate's first call answered %s; want it carried", got)
	}
	r.tell(t, r.start.Add(time.Minute), leftReuseGroup)
	refusedAtOnce(t, "the call of the member who left", r.call(client, held), http.StatusProxyAuthRequired, codeGrantNotLive)
	for i := range 3 {
		if got := r.call(mate, mateHeld); !got.carried {
			t.Fatalf("the teammate's call %d after the other member left answered %s; want it carried", i+1, got)
		}
	}
}

// TestAChangeToldOnOneProcessIsRefusedOnAnotherAtTheNextCall: two broker processes, each with its
// proxy, over one database. The change is told on the first; the second, which got no
// notification (none listens here), refuses the grant's next call, since its connection read
// catches its group members up to the store first.
func TestAChangeToldOnOneProcessIsRefusedOnAnotherAtTheNextCall(t *testing.T) {
	t.Parallel()
	for _, session := range []bool{false, true} {
		t.Run(fmt.Sprintf("session-grant=%t", session), func(t *testing.T) {
			t.Parallel()
			a := newReuseRig(t, reuseOptions{session: session})
			b := newReuseRig(t, reuseOptions{session: session}, a)
			_, password, held := a.grantFor(t, a.enrollmentID, a.key)
			client := b.client(password)
			if got := b.call(client, held); !got.carried {
				t.Fatalf("the first call on process B answered %s; want it carried", got)
			}
			a.tell(t, a.start.Add(time.Minute), leftReuseGroup)
			if listed, _ := b.groups.Membership(reuseGroup, reuseMember); !listed {
				t.Fatal("process B's group members followed the write before any call: the control of this row cannot fail")
			}
			refusedAtOnce(t, "the call on process B after the change told on process A", b.call(client, held), http.StatusProxyAuthRequired, codeGrantNotLive)
		})
	}
}

// TestARevokedGrantsStoredValueIsRefusedAndRemovedAtTheNextCall is the control arm, on the same
// rig: the grant is revoked (Machine.RevokeGrant, as the session's own revoke route calls it), and
// the next call is refused 407 GRANT_NOT_LIVE before anything is forwarded, its read taking the
// grant's entry out of the cache (Cipher-Proxy-Values-Removed 1, broker_airlock_value_entries 0).
// It shows the rig sees a refusal where the proxy makes one.
func TestARevokedGrantsStoredValueIsRefusedAndRemovedAtTheNextCall(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	grantID, held, client := r.firstCall(t)
	r.clock.Set(r.start.Add(time.Minute))
	if err := r.m.RevokeGrant(t.Context(), grantID, r.enrollmentID, nil); err != nil {
		t.Fatalf("RevokeGrant(%s): %v", grantID, err)
	}
	got := r.call(client, held)
	if got.carried || got.status != http.StatusProxyAuthRequired || got.code != codeGrantNotLive || got.removed != "1" {
		t.Fatalf("the call after the revoke answered %s; want 407 %s with %s \"1\"", got, codeGrantNotLive, valuesRemovedHeader)
	}
	if heldEntry(r.proxy, grantID) != nil {
		t.Fatal("the proxy still holds the grant's entry after the 407")
	}
	if n := valueEntriesOf(t, r.registry); n != 0 {
		t.Fatalf("broker_airlock_value_entries = %d after the 407; want 0", n)
	}
	again := r.call(client, held)
	if again.carried || again.status != http.StatusProxyAuthRequired || again.code != codeGrantNotLive || again.removed != "" {
		t.Fatalf("the call after that answered %s; want 407 %s and no %s", again, codeGrantNotLive, valuesRemovedHeader)
	}
}

// TestASetTheBrokerRefusesChangesNoOnesAccess: after a set that removes reuseMember is accepted,
// a set read before it that lists reuseMember again is refused as outdated, and a set the store
// refuses (a group with no address) writes nothing; reuseMember's next call is refused after each,
// and reuseTeammate's is carried. Each call is made at the instant of the set before it: there is
// no wait after a set is accepted or refused.
func TestASetTheBrokerRefusesChangesNoOnesAccess(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	_, held, client := r.firstCall(t)
	mateEnrollment, mateKey := ciphertest.InsertSession(t, r.st.Pool, reuseTeammate)
	_, matePassword, mateHeld := r.grantFor(t, mateEnrollment, mateKey)
	mate := r.client(matePassword)
	event := r.start.Add(time.Minute)
	r.clock.Set(event)
	r.tell(t, event, leftReuseGroup)
	for _, row := range []struct {
		name string
		at   time.Time
		told map[string][]string
	}{
		{"an outdated set that lists the member again", event.Add(-time.Second), reuseStart},
		{"a set the store refuses", event.Add(time.Second), map[string][]string{reuseGroup: {reuseMember, reuseTeammate}, "": {reuseMember}}},
	} {
		if _, err := r.groups.Replace(t.Context(), row.at, row.told, "group-sync"); err == nil {
			t.Fatalf("%s: Replace accepted it; want it refused", row.name)
		}
		refusedAtOnce(t, row.name+": the removed member's next call", r.call(client, held), http.StatusProxyAuthRequired, codeGrantNotLive)
		if got := r.call(mate, mateHeld); !got.carried {
			t.Errorf("%s: the teammate's next call answered %s; want it carried", row.name, got)
		}
	}
}

// TestADirectReleaseAfterALeaveIsRefused: a release the session asks for itself (Values), not
// through the proxy, of a grant whose requesters name reuseGroup, is refused at once after a set
// that leaves the person out is accepted, while the teammate the set keeps is released.
func TestADirectReleaseAfterALeaveIsRefused(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	grantID, _, _ := r.firstCall(t)
	mateEnrollment, mateKey := ciphertest.InsertSession(t, r.st.Pool, reuseTeammate)
	mateGrant, _, _ := r.grantFor(t, mateEnrollment, mateKey)
	event := r.start.Add(time.Minute)
	r.clock.Set(event)
	r.tell(t, event, leftReuseGroup)
	if release, err := r.m.Values(t.Context(), grantID, r.enrollmentID, requests.ReleaseCall{}); err == nil {
		t.Fatalf("Values after the leave = %+v; want it refused", release)
	}
	if _, err := r.m.Values(t.Context(), mateGrant, mateEnrollment, requests.ReleaseCall{}); err != nil {
		t.Fatalf("the teammate's Values after the leave: %v; want it released", err)
	}
}

// TestASetToldDuringAStaleReadIsNotSpentInTheNextStalePeriod: the set goes stale, and the grant's
// first proxied call reads its values; inside that read, after it took the stale version its
// values are held under and before its release checks, a sync tells the same set again, so the
// checks admit the person and the call is carried. Nobody calls while the set is fresh. Once the
// set is stale again, the next call is refused: values held under the first stale period are not
// spent in the second without the release checks, which refuse a stale set.
func TestASetToldDuringAStaleReadIsNotSpentInTheNextStalePeriod(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	_, password, held := r.grantFor(t, r.enrollmentID, r.key)
	client := r.client(password)
	stale := r.start.Add(groups.SetStaleAfter + time.Second)
	var armed atomic.Bool
	var told atomic.Int64
	r.groups.Now = func() time.Time {
		now := r.clock.Now()
		if r.grants.releases.Load() == 1 && armed.CompareAndSwap(true, false) {
			told.Add(1)
			if _, err := r.groups.Replace(context.Background(), stale, reuseStart, "group-sync"); err != nil {
				t.Errorf("the set told inside the read: %v", err)
			}
		}
		return now
	}
	armed.Store(true)
	r.clock.Set(stale)
	if first := r.call(client, held); !first.carried {
		t.Fatalf("the call whose read saw the set told again answered %s; want it carried", first)
	}
	if told.Load() != 1 {
		t.Fatalf("the set was told %d times inside the read; want once: this test's control cannot fail", told.Load())
	}
	r.clock.Set(stale.Add(groups.SetStaleAfter + time.Second))
	refusedAtOnce(t, fmt.Sprintf("a call once the set went stale again, which must not spend the value read in the earlier stale period (%d AirlockValues reads in all)", r.grants.releases.Load()),
		r.call(client, held), http.StatusServiceUnavailable, codeRosterUnavailable)
}

// TestTheRefusalCheckCatchesACallThatReachedTheService is the control of refusalFault: a call the
// proxy sends the service with REUSE_TOKEN's value, which the service then answers with an error,
// is not carried, so a check that asks only whether a call was carried takes it for a refusal.
// refusalFault names the request the service received, also where the service's error is the
// proxy's own refusal, status and code.
func TestTheRefusalCheckCatchesACallThatReachedTheService(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		code   string
	}{
		{"a 502", http.StatusBadGateway, ""},
		{"the refusal's own 407 and code", http.StatusProxyAuthRequired, codeGrantNotLive},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newReuseRig(t, reuseOptions{})
			_, held, client := r.firstCall(t)
			r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
				if row.code != "" {
					w.Header().Set(codeHeader, row.code)
				}
				w.WriteHeader(row.status)
				return true
			})
			got := r.call(client, held)
			if got.carried {
				t.Fatalf("a call the service answered %d counts as carried (%s); want the check that asks only that to take it for a refusal", row.status, got)
			}
			if got.forwarded != 1 || !got.leaked {
				t.Fatalf("the call sent the service %d request(s), the stored value among them %t; want one, with the value: this control did not reach the service", got.forwarded, got.leaked)
			}
			if fault := refusalFault(got, http.StatusProxyAuthRequired, codeGrantNotLive); !strings.Contains(fault, "the service was sent 1 request(s)") {
				t.Fatalf("refusalFault on %s, a call that reached the service with the stored value, says %q; want it to name the request the service received", got, fault)
			}
		})
	}
}

// TestTheWatchsCheckOfAGroupGrantPassesUnderTheVersionItsValuesWereReadUnder: with group members,
// the version a release's checks read is the policy's and the set's (requests.Machine
// PolicyVersion), and AirlockCheck answers the same version AirlockValues answers. The proxy
// holds REUSE_TOKEN from one values read; past storedRecheck, with the set still fresh, the watch
// of carried calls checks the grant (AirlockCheck) and serves the values held, with no second
// values read. A check that answered the policy's version alone would never match the version the
// values were read under, so each watch read would read the grant's values again.
func TestTheWatchsCheckOfAGroupGrantPassesUnderTheVersionItsValuesWereReadUnder(t *testing.T) {
	t.Parallel()
	r := newReuseRig(t, reuseOptions{})
	grantID, password, _ := r.grantFor(t, r.enrollmentID, r.key)

	_, valuesVersion, err := r.m.AirlockValues(t.Context(), grantID)
	if err != nil {
		t.Fatalf("AirlockValues(%s): %v", grantID, err)
	}
	checkVersion, err := r.m.AirlockCheck(t.Context(), grantID)
	if err != nil {
		t.Fatalf("AirlockCheck(%s): %v", grantID, err)
	}
	live := r.m.PolicyVersion()
	if !strings.Contains(live, "+") {
		t.Fatalf("PolicyVersion() = %q; want the policy's version and the group members' version", live)
	}
	if valuesVersion != live || checkVersion != live {
		t.Errorf("AirlockValues answered version %q and AirlockCheck %q; want both the live %q", valuesVersion, checkVersion, live)
	}

	connection, err := r.m.AirlockConnection(t.Context(), password)
	if err != nil {
		t.Fatalf("the grant's connection: %v", err)
	}
	if _, err := r.proxy.valuesFor(t.Context(), connection); err != nil {
		t.Fatalf("the grant's values: %v", err)
	}
	if got := r.grants.releases.Load(); got != 1 {
		t.Fatalf("the proxy's read ran AirlockValues %d times; want once", got)
	}

	r.clock.Set(r.start.Add(storedRecheck + time.Second))
	if listed, fresh := r.groups.Membership(reuseGroup, reuseMember); !listed || !fresh {
		t.Fatalf("at the watch's read, Membership(%s, %s) = listed %t, fresh %t; want both", reuseGroup, reuseMember, listed, fresh)
	}
	values, err := r.proxy.carriedValues(t.Context(), connection)
	if err != nil {
		t.Fatalf("the watch's read of the grant: %v", err)
	}
	if got := values[reuseName].Slots[requests.SlotValue]; got != reuseValue {
		t.Fatalf("the watch's read answered %s = %q; want the stored value", reuseName, got)
	}
	if got := r.grants.releases.Load(); got != 1 {
		t.Errorf("the watch's read ran AirlockValues %d times in all; want once, the first read: its check ran under the version the values were read under, so it serves them", got)
	}
}
