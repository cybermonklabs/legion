// pod_child_sessions_test.go drives a session pod's child sessions at the token exchange on the real
// broker api_test.go mounts: an Oh My Pi a session pod's agent starts (a subagent's process, an
// `omp -p` review) is a session of its own, under a fresh id that nothing registered, and the pod
// trades for it under its own session's registration (oauthstore.Store.PodSessionChild).
package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// Child session names, each shaped as Oh My Pi mints a session's id (a lowercase UUID).
const (
	childOfP       = "01a299ee-7628-77dd-a6b9-5dfdbed18b7b"
	secondChildOfP = "01a299f3-8750-75a9-8c69-188d239474bb"
	childOfQ       = "01a29a10-0000-7000-8000-000000000001"
	childAfter     = "01a29a10-0000-7000-8000-000000000002"
	childOfS2      = "01a29a10-0000-7000-8000-000000000003"
	childOfRole    = "01a29a10-0000-7000-8000-000000000004"
	childOfTwo     = "01a29a10-0000-7000-8000-000000000005"
	childHeld      = "01a29a10-0000-7000-8000-000000000006"
)

// childBindings is every row of pod_session_registrars as name, registrar, child pod and parent,
// so a trade that bound a name, or left a binding changed, shows.
func (ts *testServer) childBindings(t *testing.T) []string {
	t.Helper()
	return ts.column(t, `select session_name || ' to ' || registrar || ' child of ' || coalesce(child_pod_uid, '-') || ' ' || coalesce(parent_session, '-')
		from pod_session_registrars order by session_name`)
}

// podTrade trades pod's token for session as exchangePodToken does, failing the test unless it is
// answered 200 with an access token, which it answers; what names the trade.
func (ts *testServer) podTrade(t *testing.T, what, pod, session string) string {
	t.Helper()
	token, _ := ts.podTradeLife(t, what, pod, session)
	return token
}

// podTradeLife is podTrade that also answers the token's expires_in, in seconds.
func (ts *testServer) podTradeLife(t *testing.T, what, pod, session string) (string, int) {
	t.Helper()
	answer := tokenEndpointCall(t, ts.URL, newSigningKey(t), podExchangeForm(ts.rolesTradeToken(t, pod), session))
	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(answer.body, &body); err != nil || answer.status != http.StatusOK || body.AccessToken == "" {
		t.Fatalf("%s: %s's trade under %s = %d %s, want 200 with an access token", what, pod, session, answer.status, strings.TrimSpace(string(answer.body)))
	}
	return body.AccessToken, body.ExpiresIn
}

// TestAChildsTokenLivesAtMostFifteenMinutes: on a broker whose tokens live an hour
// (BROKER_ACCESS_TOKEN_SECONDS=3600), pod P's token for its own session S lives the hour, its
// child's token lives 900 seconds at most, and P's next token for S still lives the hour: a child
// is held to the shorter of the configured lifetime and fifteen minutes, so a token minted just
// before its parent's registration ends outlives it by fifteen minutes at most, and the parent's
// token is unchanged.
func TestAChildsTokenLivesAtMostFifteenMinutes(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPodChildAccounts(ciphertest.ExchangeRolesAccount),
		ciphertest.WithTokenLifetime(time.Hour))
	const s, p = "session-p", "pod-uid-p"
	daemonA := ts.accountToken(t, daemonAccount, "", time.Hour)
	ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)
	hour := func(what string, life int) {
		t.Helper()
		if life < 3500 || life > 3600 {
			t.Errorf("%s lives %d s, want the configured hour (3600 s)", what, life)
		}
	}
	_, parentLife := ts.podTradeLife(t, "the parent's trade", p, s)
	hour(p+"'s token for "+s, parentLife)
	childToken, childLife := ts.podTradeLife(t, "a child's trade", p, childOfP)
	if childLife < 800 || childLife > 900 {
		t.Errorf("%s's token for its child %s lives %d s, want at most 900 s, the child's cap, and close to it", p, childOfP, childLife)
	}
	if left := time.Until(time.Unix(ts.readsBack(t, "the child's token", childToken).ExpiresAt, 0)); left > 900*time.Second || left < 800*time.Second {
		t.Errorf("the child's token reads back expiring in %s, want at most 900 s and close to it", left.Round(time.Second))
	}
	_, againLife := ts.podTradeLife(t, "the parent's next trade", p, s)
	hour(p+"'s next token for "+s, againLife)
}

// tradesUnder fails the test unless pod's trade under session is answered 200 with an access token;
// what names the trade.
func (ts *testServer) tradesUnder(t *testing.T, what, pod, session string) {
	t.Helper()
	ts.podTrade(t, what, pod, session)
}

// readsBack introspects token as the Dispatch caller does, failing the test unless it reads back
// live.
func (ts *testServer) readsBack(t *testing.T, what, token string) oauthwire.Introspection {
	t.Helper()
	status, body := ts.raw(t, http.MethodPost, "/v1/oauth/introspect",
		map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/x-www-form-urlencoded"},
		strings.NewReader(url.Values{"token": {token}}.Encode()))
	var read oauthwire.Introspection
	if err := json.Unmarshal(body, &read); err != nil || status != http.StatusOK || !read.Active {
		t.Fatalf("introspecting %s = %d %s, want 200 and active", what, status, strings.TrimSpace(string(body)))
	}
	return read
}

// refusedUnder reports, and goes on, unless pod's trade under session is refused 400 invalid_grant
// with no token and the description of a pod no registration names (pod_session_not_registered:),
// naming the session; what names the trade.
func (ts *testServer) refusedUnder(t *testing.T, what, pod, session string) {
	t.Helper()
	answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, pod), session)
	if answer.status != http.StatusBadRequest || answer.code != "invalid_grant" || answer.issued ||
		!strings.HasPrefix(answer.description, oauthwire.PodSessionNotRegistered+":") || !strings.Contains(answer.description, session) {
		t.Errorf("%s: %s's trade under %s = %+v; want 400 invalid_grant, its description beginning %s: and naming %s, and no token",
			what, pod, session, answer, oauthwire.PodSessionNotRegistered, session)
	}
}

// TestASessionPodsChildSessionTradesUnderItsSessionsRegistration: daemon A registers pod P for its
// session S with no key, as a session watch registers a session pod's one session, and pod Q for
// S_Q. P trades under C, an id nobody has used, which an Oh My Pi started inside P mints for its
// session, and is answered a token that reads back with exactly the subject, person, service and
// projects of P's own token for S, and C as its session. The trade binds C to A for good, as a
// child of P's registration of S, and P trades under C again, and under a second fresh id C2. Q,
// registered by the same daemon for its own session, is refused C, a child of P: one pod does not
// write under a session another pod's child holds; Q's own fresh id is its own child. Once A
// releases S, P's children end with it: P is refused C and a fresh id, and Q is still refused C,
// which stays bound as P's child of S. A registration of P for another session S2 does not bring C
// back, since C is S's child, though S2 has children of its own. Once A registers P for S again and
// releases S2, P trades under C again.
func TestASessionPodsChildSessionTradesUnderItsSessionsRegistration(t *testing.T) {
	t.Parallel()
	ts := newChildTestServer(t)
	const s, sQ, s2 = "session-p", "session-q", "session-p-2"
	const p, q = "pod-uid-p", "pod-uid-q"
	daemonA := ts.accountToken(t, daemonAccount, "", time.Hour)
	ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)
	ts.admits(t, "A's registration of "+q+" for "+sQ, daemonA, ts.rolesPodToken(t, q), q, sQ)

	parent := ts.readsBack(t, p+"'s token for "+s, ts.podTrade(t, "the parent's own trade", p, s))
	child := ts.readsBack(t, p+"'s token for its child "+childOfP, ts.podTrade(t, "a child session's first trade", p, childOfP))
	if child.Session != childOfP || child.Subject != parent.Subject || child.Person != parent.Person || child.Service != parent.Service ||
		child.ProjectScope != parent.ProjectScope || !slices.Equal(child.Projects, parent.Projects) || child.Scope != parent.Scope {
		t.Fatalf("the child's token reads back as session %q, subject %q, person %q, service %q, projects %q %v, scope %q; want session %q and exactly the parent's subject %q, person %q, service %q, projects %q %v, scope %q",
			child.Session, child.Subject, child.Person, child.Service, child.ProjectScope, child.Projects, child.Scope,
			childOfP, parent.Subject, parent.Person, parent.Service, parent.ProjectScope, parent.Projects, parent.Scope)
	}
	want := []string{
		childOfP + " to " + daemonAccount + " child of " + p + " " + s,
		s + " to " + daemonAccount + " child of - -",
		sQ + " to " + daemonAccount + " child of - -",
	}
	if got := ts.childBindings(t); !slices.Equal(got, want) {
		t.Fatalf("pod_session_registrars holds %v after %s's first trade under %s, want %v", got, p, childOfP, want)
	}
	if holder := ts.column(t, `select principal from oauth_session_bindings where session = $1`, childOfP); !slices.Equal(holder, []string{kubernetes.Principal(ciphertest.ExchangeRolesAccount)}) {
		t.Fatalf("oauth_session_bindings holds %v for %s, want the pod account's principal, which the trade claimed it for", holder, childOfP)
	}
	if rows := ts.column(t, `select pod_uid from oauth_pod_sessions where session = $1`, childOfP); len(rows) != 0 {
		t.Fatalf("oauth_pod_sessions holds registrations of %v for %s, want none: a child is admitted under its parent's registration", rows, childOfP)
	}
	ts.tradesUnder(t, "a child session's next trade", p, childOfP)
	ts.tradesUnder(t, "a second child session's first trade", p, secondChildOfP)

	ts.refusedUnder(t, "another pod's trade under a child of "+p, q, childOfP)
	ts.tradesUnder(t, "the other pod's child session's first trade", q, childOfQ)

	ts.releases(t, daemonAccount+"'s release of "+s, daemonA, []string{s}, 1, 1)
	ts.refusedUnder(t, "a child's trade once its parent's registration is released", p, childOfP)
	ts.refusedUnder(t, "a fresh child's trade once its parent's registration is released", p, childAfter)
	ts.refusedUnder(t, "another pod's trade under a child of "+p+" once its parent is released", q, childOfP)
	if got := ts.column(t, `select registrar || ' ' || child_pod_uid || ' ' || parent_session from pod_session_registrars where session_name = $1`, childOfP); !slices.Equal(got, []string{daemonAccount + " " + p + " " + s}) {
		t.Fatalf("pod_session_registrars holds %v for %s after %s's release, want it still bound to %s as %s's child of %s", got, childOfP, s, daemonAccount, p, s)
	}

	ts.admits(t, "A's registration of "+p+" for another session, "+s2, daemonA, ts.rolesPodToken(t, p), p, s2)
	ts.refusedUnder(t, "a child of "+s+" under "+p+"'s registration of "+s2, p, childOfP)
	ts.tradesUnder(t, "a child of "+s2+"'s first trade", p, childOfS2)

	ts.admits(t, "A's registration of "+p+" for "+s+" again", daemonA, ts.rolesPodToken(t, p), p, s)
	ts.releases(t, daemonAccount+"'s release of "+s2, daemonA, []string{s2}, 1, 1)
	ts.tradesUnder(t, "a child's trade once its parent is registered again", p, childOfP)
}

// newChildTestServer is newTestServer whose BROKER_POD_CHILD_ACCOUNTS lists the rig's free-session
// account, ciphertest.ExchangeRolesAccount, whose pods these tests register.
func newChildTestServer(t *testing.T) *testServer {
	t.Helper()
	return newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPodChildAccounts(ciphertest.ExchangeRolesAccount))
}

// TestOnlyAPodOfAListedAccountHasChildren: BROKER_POD_CHILD_ACCOUNTS decides which pods trade for a
// child session. On three brokers daemon A registers pod P of ciphertest.ExchangeRolesAccount for
// S with no key, and P trades under S on each. With the list unset (empty), P is refused its child
// C, pod_session_not_registered, and nothing is bound; with the list naming another account,
// ciphertest.ExchangeAccount, P is refused C the same; with the list naming P's account, P trades
// under C (the positive control).
func TestOnlyAPodOfAListedAccountHasChildren(t *testing.T) {
	t.Parallel()
	const s, p = "session-p", "pod-uid-p"
	for _, c := range []struct {
		name    string
		options []ciphertest.ProviderOption
		admits  bool
	}{
		{"an empty list", nil, false},
		{"a list naming another account", []ciphertest.ProviderOption{ciphertest.WithPodChildAccounts(ciphertest.ExchangeAccount)}, false},
		{"a list naming the pod's account", []ciphertest.ProviderOption{ciphertest.WithPodChildAccounts(ciphertest.ExchangeRolesAccount)}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ts := newProfiledTestServer(t, "", func(*api.Deps) {}, c.options...)
			daemonA := ts.accountToken(t, daemonAccount, "", time.Hour)
			ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)
			ts.tradesUnder(t, "the parent's own trade", p, s)
			if c.admits {
				ts.tradesUnder(t, "a child of a listed account's pod", p, childOfP)
				return
			}
			ts.refusedUnder(t, "a child of a pod of an account the list does not name", p, childOfP)
			if rows := ts.column(t, `select session_name from pod_session_registrars where session_name = $1`, childOfP); len(rows) != 0 {
				t.Errorf("pod_session_registrars binds %v after the refused child, want nothing", rows)
			}
		})
	}
}

// TestAChildSessionTakesOnlyANameNobodyHasUsed: a session pod P that daemon A registered for S with
// no key trades for a child session only under an id shaped as Oh My Pi mints one, that no
// registrar bound and no principal holds, and only under the one live registration of its own that
// names no key. Each refusal below is pod_session_not_registered, names the session, and leaves
// pod_session_registrars as it was. Every id refused but the first is UUID-shaped, so it passes
// the shape check and only the rule it names refuses it: a name shaped as no session id (a role
// name a pod could squat on before its daemon registers it); an id A registered for another pod;
// an id another principal holds, live, and one whose hold lapsed (written by hand, as a box
// session's claim is); an id daemon B bound; and an id the broker's configuration fixes for
// another account (a fifth exchange entry, fixing a UUID, beside the rig's four). A pod whose one
// registration names a key (a role of a Legion issue pod) is
// refused a child, and so is a pod with two registrations that name none, and P once its own
// registration has lapsed. P's fresh UUID child is admitted after each (the positive control).
// Once A registers a child of P for another pod, the child is that registration's: that pod trades
// under it and P no longer does.
func TestAChildSessionTakesOnlyANameNobodyHasUsed(t *testing.T) {
	t.Parallel()
	const fixedID, fixedAccount = "01a29a10-0000-7000-8000-0000000000e1", "system:serviceaccount:example-ns:example-fixed"
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPodChildAccounts(ciphertest.ExchangeRolesAccount),
		ciphertest.WithExchangeListings(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": strings.Join([]string{
			ciphertest.ExchangeAccount + "=" + ciphertest.ExchangeProject + "=" + ciphertest.ExchangePerson + "=" + ciphertest.ExchangeSession,
			ciphertest.ExchangeRolesAccount + "=" + ciphertest.ExchangeProject + "=" + ciphertest.ExchangePerson,
			ciphertest.DaemonExchangeAccount + "=" + ciphertest.ExchangeProject + "=" + ciphertest.ExchangePerson + "=" + ciphertest.DaemonExchangeSession,
			ciphertest.OtherProjectAccount + "=" + ciphertest.OtherProject + "=" + ciphertest.ExchangePerson + "=" + ciphertest.OtherProjectSession,
			fixedAccount + "=" + ciphertest.ExchangeProject + "=" + ciphertest.ExchangePerson + "=" + fixedID,
		}, " ")}))
	const s, roleName = "session-p", "implementer-g7"
	const sQ, bName, lapsedHeld = "01a29a10-0000-7000-8000-0000000000a1", "01a29a10-0000-7000-8000-0000000000b1", "01a29a10-0000-7000-8000-0000000000c1"
	const p, q, podB, keyed, twice = "pod-uid-p", "pod-uid-q", "pod-uid-of-b", "pod-uid-keyed", "pod-uid-twice"
	daemonA, daemonB := ts.accountToken(t, daemonAccount, "", time.Hour), ts.accountToken(t, otherDaemonAccount, "", time.Hour)
	ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)
	ts.admits(t, "A's registration of "+q+" for "+sQ, daemonA, ts.rolesPodToken(t, q), q, sQ)
	ts.admits(t, "B's registration of "+podB+" for "+bName, daemonB, ts.rolesPodToken(t, podB), podB, bName)
	for name, expires := range map[string]string{childHeld: "now() + interval '1 day'", lapsedHeld: "now() - interval '1 minute'"} {
		if _, err := ts.Store.Pool.Exec(context.Background(), `insert into oauth_session_bindings (session, principal, expires_at)
			values ($1, $2, `+expires+`)`, name, kubernetes.Principal(ciphertest.ExchangeAccount)); err != nil {
			t.Fatalf("write %s's claim on %s by hand: %v", ciphertest.ExchangeAccount, name, err)
		}
	}
	before := ts.childBindings(t)

	ts.refusedUnder(t, "a name shaped as no session id", p, roleName)
	ts.refusedUnder(t, "an id A registered for another pod", p, sQ)
	ts.refusedUnder(t, "an id another principal holds", p, childHeld)
	ts.refusedUnder(t, "an id whose hold by another principal lapsed", p, lapsedHeld)
	ts.refusedUnder(t, "an id daemon B bound", p, bName)
	ts.refusedUnder(t, "an id the configuration fixes for another account", p, fixedID)
	if after := ts.childBindings(t); !slices.Equal(after, before) {
		t.Fatalf("pod_session_registrars holds %v after the refused trades, want %v unchanged", after, before)
	}
	ts.tradesUnder(t, "a fresh child of "+p+", after the refusals", p, secondChildOfP)
	ts.admits(t, "B's registration of "+podB+" for "+roleName+", the role name the pod could not take", daemonB, ts.rolesPodToken(t, podB), podB, roleName)

	key := newSigningKey(t)
	status, body := ts.req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions", map[string]string{"Authorization": "Bearer " + daemonA},
		map[string]any{"pod_token": ts.rolesPodToken(t, keyed), "session": "role-session", "thumbprint": thumbprintOf(t, key)})
	if status != http.StatusOK {
		t.Fatalf("A's registration of %s for role-session bound to a key = %d %s, want 200", keyed, status, body)
	}
	if answer := ts.exchangeProvedBy(t, key, ts.rolesTradeToken(t, keyed), childOfRole); answer.status != http.StatusBadRequest || answer.issued ||
		!strings.HasPrefix(answer.description, oauthwire.PodSessionNotRegistered+":") {
		t.Errorf("%s's trade under a fresh id, proved with the key its one registration names = %+v; want 400 %s: and no token: a role's registration admits no child",
			keyed, answer, oauthwire.PodSessionNotRegistered)
	}
	ts.admits(t, "A's first registration of "+twice, daemonA, ts.rolesPodToken(t, twice), twice, "first-of-two")
	ts.admits(t, "A's second registration of "+twice, daemonA, ts.rolesPodToken(t, twice), twice, "second-of-two")
	ts.refusedUnder(t, "a fresh id, from a pod with two registrations that name no key", twice, childOfTwo)
	if rows := ts.column(t, `select session_name from pod_session_registrars where session_name = any($1)`, []string{childOfRole, childOfTwo}); len(rows) != 0 {
		t.Fatalf("pod_session_registrars binds %v after the refused children, want neither", rows)
	}

	ts.tradesUnder(t, "a child session's first trade", p, childOfP)
	ts.admits(t, "A's registration of "+q+" for "+p+"'s child "+childOfP, daemonA, ts.rolesPodToken(t, q), q, childOfP)
	if holder := ts.column(t, `select principal from oauth_session_bindings where session = $1`, childOfP); len(holder) != 0 {
		t.Fatalf("oauth_session_bindings holds %v for %s once A registered %s for it, want no claim: the registration frees the child's claim, so the registered pod claims it whatever account it runs as", holder, childOfP, q)
	}
	ts.tradesUnder(t, "the pod A registered for the child's id", q, childOfP)
	ts.refusedUnder(t, "the child's own pod, once A registered another pod for its id", p, childOfP)
	if got := ts.column(t, `select registrar || ' ' || coalesce(child_pod_uid, '-') from pod_session_registrars where session_name = $1`, childOfP); !slices.Equal(got, []string{daemonAccount + " -"}) {
		t.Fatalf("pod_session_registrars holds %v for %s once A registered %s for it, want it bound to %s as no pod's child", got, childOfP, q, daemonAccount)
	}

	if _, err := ts.Store.Pool.Exec(context.Background(), `update oauth_pod_sessions set expires_at = now() - interval '1 minute'
		where pod_uid = $1 and session = $2`, p, s); err != nil {
		t.Fatalf("lapse %s's registration of %s: %v", p, s, err)
	}
	ts.refusedUnder(t, "a child's trade once its parent's registration lapsed", p, secondChildOfP)
	ts.refusedUnder(t, "a fresh child's trade once its parent's registration lapsed", p, childAfter)
}

// TestAnOlderReplicasRegistrationOfAChildsIdEndsTheChild: while the broker rolls, a replica of a
// build before migration 0068 writes a registrar's registration of a child's id knowing nothing of
// the binding's child marks. Daemon A registers pod P for S, and P trades under its child C. A's
// registration of pod Q for C then lands through an older replica, written here by hand as that
// build writes it: a row of oauth_pod_sessions naming A, and no write of the binding. The row's
// write clears the child marks all the same (the migration's trigger). Q trades under C, under its
// registration; P is refused C, pod_session_not_registered. Once Q's registration is released, and
// once its row is swept as a lapsed one is, P is still refused C: a name a registrar registered is
// no child again, and the stale marks that would admit P are gone.
func TestAnOlderReplicasRegistrationOfAChildsIdEndsTheChild(t *testing.T) {
	t.Parallel()
	ts := newChildTestServer(t)
	const s, p, q = "session-p", "pod-uid-p", "pod-uid-q"
	daemonA := ts.accountToken(t, daemonAccount, "", time.Hour)
	ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)
	ts.tradesUnder(t, "a child session's first trade", p, childOfP)

	ts.writesLiveRowByHand(t, q, childOfP, daemonAccount)
	if got := ts.column(t, `select registrar || ' ' || coalesce(child_pod_uid, '-') || ' ' || coalesce(parent_session, '-') from pod_session_registrars where session_name = $1`, childOfP); !slices.Equal(got, []string{daemonAccount + " - -"}) {
		t.Fatalf("pod_session_registrars holds %v for %s after the older replica's registration, want it bound to %s with no child marks", got, childOfP, daemonAccount)
	}
	if holder := ts.column(t, `select principal from oauth_session_bindings where session = $1`, childOfP); len(holder) != 0 {
		t.Fatalf("oauth_session_bindings holds %v for %s after the older replica's registration, want no claim", holder, childOfP)
	}
	ts.tradesUnder(t, "the pod the older replica registered for the child's id", q, childOfP)
	ts.refusedUnder(t, "the child's own pod, once a registration names its id", p, childOfP)

	ts.releases(t, daemonAccount+"'s release of "+childOfP, daemonA, []string{childOfP}, 1, 1)
	ts.refusedUnder(t, "the child's own pod, once the registration of its id is released", p, childOfP)
	if _, err := ts.Store.Pool.Exec(context.Background(), `delete from oauth_pod_sessions where session = $1`, childOfP); err != nil {
		t.Fatalf("sweep the registration of %s: %v", childOfP, err)
	}
	ts.refusedUnder(t, "the child's own pod, once the registration of its id is swept", p, childOfP)
}

// TestAChildTakesNoDeclaredNameAndNoNameAnotherPrincipalHolds: the broker pairs the session pods'
// account with ciphertest.ExchangeAccount and declares a handover of the id D from that account to
// the pods' account through daemon A, as a move declares the moving session's id. Daemon A
// registers pod P for S. P is refused D as a child, though no principal holds it yet: a declared
// name is known in advance, and a child carrying A as its registrar would meet the declaration.
// P's child C is admitted. Once the paired account holds C, as it would by claiming C between the
// child's unlocked reads and its claim, P's next trade under C is refused with no token: a child's
// claim takes no name another principal holds, by a pair or a handover, and the holder keeps it.
func TestAChildTakesNoDeclaredNameAndNoNameAnotherPrincipalHolds(t *testing.T) {
	t.Parallel()
	const declared = "01a29a10-0000-7000-8000-0000000000d0"
	pods, other := kubernetes.Principal(ciphertest.ExchangeRolesAccount), kubernetes.Principal(ciphertest.ExchangeAccount)
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPodChildAccounts(ciphertest.ExchangeRolesAccount),
		ciphertest.WithSessionClaims([][2]string{{pods, other}},
			[]oauthstore.SessionHandover{{Session: declared, From: other, To: pods, Registrar: daemonAccount}}))
	const s, p = "session-p", "pod-uid-p"
	daemonA := ts.accountToken(t, daemonAccount, "", time.Hour)
	ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)

	ts.refusedUnder(t, "an id a declared handover names", p, declared)
	if rows := ts.column(t, `select session_name from pod_session_registrars where session_name = $1`, declared); len(rows) != 0 {
		t.Errorf("pod_session_registrars binds %v after the refused declared id, want nothing", rows)
	}

	ts.tradesUnder(t, "a child session's first trade", p, childOfP)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update oauth_session_bindings set principal = $2 where session = $1`, childOfP, other); err != nil {
		t.Fatalf("give %s's claim on %s to %s by hand: %v", pods, childOfP, other, err)
	}
	answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, p), childOfP)
	if answer.status != http.StatusBadRequest || answer.code != "invalid_grant" || answer.issued {
		t.Errorf("%s's trade under its child %s, once the paired account %s holds it = %+v; want 400 invalid_grant and no token", p, childOfP, other, answer)
	}
	if holder := ts.column(t, `select principal from oauth_session_bindings where session = $1`, childOfP); !slices.Equal(holder, []string{other}) {
		t.Errorf("oauth_session_bindings holds %v for %s after the refused trade, want %s, who held it", holder, childOfP, other)
	}
}
