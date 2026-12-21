// pod_child_sessions_test.go drives a session pod's child sessions at the token exchange on the real
// broker api_test.go mounts: an Oh My Pi a session pod's agent starts (a subagent's process, an
// `omp -p` review) is a session of its own, under a name nothing registered, and the pod trades for
// it under its own session's registration (oauthstore.Store.PodSessionChild).
package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// childBindings is every row of pod_session_registrars as name, registrar, child pod and parent,
// so a trade that bound a name, or left a binding changed, shows.
func (ts *testServer) childBindings(t *testing.T) []string {
	t.Helper()
	return ts.column(t, `select session_name || ' to ' || registrar || ' child of ' || coalesce(child_pod_uid, '-') || ' ' || coalesce(parent_session, '-')
		from pod_session_registrars order by session_name`)
}

// tradesUnder fails the test unless pod's trade under session is answered 200 with an access token;
// what names the trade.
func (ts *testServer) tradesUnder(t *testing.T, what, pod, session string) {
	t.Helper()
	if answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, pod), session); answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("%s: %s's trade under %s = %+v, want 200 with an access token", what, pod, session, answer)
	}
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
// S_Q. P trades under C, a name nobody has used, which an Oh My Pi started inside P takes as its
// session id, and is answered: the trade binds C to A for good, as a child of P's registration of
// S, and P trades under C again, and under a second fresh name C2. Q, registered by the same daemon
// for its own session, is refused C, a child of P: one pod does not write under a session another
// pod's child holds; it takes a fresh name of its own. Once A releases S, P's children end with
// it: P is refused C, though C stays bound. Once A registers P for S again, P trades under C again.
func TestASessionPodsChildSessionTradesUnderItsSessionsRegistration(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const s, sQ, c, c2, cQ = "session-p", "session-q", "child-of-p", "second-child-of-p", "child-of-q"
	const p, q = "pod-uid-p", "pod-uid-q"
	daemonA := ts.accountToken(t, daemonAccount, "", time.Hour)
	ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)
	ts.admits(t, "A's registration of "+q+" for "+sQ, daemonA, ts.rolesPodToken(t, q), q, sQ)

	ts.tradesUnder(t, "a child session's first trade", p, c)
	want := []string{
		c + " to " + daemonAccount + " child of " + p + " " + s,
		s + " to " + daemonAccount + " child of - -",
		sQ + " to " + daemonAccount + " child of - -",
	}
	if got := ts.childBindings(t); !slices.Equal(got, want) {
		t.Fatalf("pod_session_registrars holds %v after %s's first trade under %s, want %v", got, p, c, want)
	}
	if holder := ts.column(t, `select principal from oauth_session_bindings where session = $1`, c); !slices.Equal(holder, []string{kubernetes.Principal(ciphertest.ExchangeRolesAccount)}) {
		t.Fatalf("oauth_session_bindings holds %v for %s, want the pod account's principal, which the trade claimed it for", holder, c)
	}
	if rows := ts.column(t, `select pod_uid from oauth_pod_sessions where session = $1`, c); len(rows) != 0 {
		t.Fatalf("oauth_pod_sessions holds registrations of %v for %s, want none: a child is admitted under its parent's registration", rows, c)
	}
	ts.tradesUnder(t, "a child session's next trade", p, c)
	ts.tradesUnder(t, "a second child session's first trade", p, c2)

	ts.refusedUnder(t, "another pod's trade under a child of "+p, q, c)
	ts.tradesUnder(t, "the other pod's child session's first trade", q, cQ)

	ts.releases(t, daemonAccount+"'s release of "+s, daemonA, []string{s}, 1, 1)
	ts.refusedUnder(t, "a child's trade once its parent's registration is released", p, c)
	ts.refusedUnder(t, "a fresh child's trade once its parent's registration is released", p, "child-after-release")
	if got := ts.column(t, `select registrar || ' ' || child_pod_uid from pod_session_registrars where session_name = $1`, c); !slices.Equal(got, []string{daemonAccount + " " + p}) {
		t.Fatalf("pod_session_registrars holds %v for %s after %s's release, want it still bound to %s as %s's child", got, c, s, daemonAccount, p)
	}

	ts.admits(t, "A's registration of "+p+" for "+s+" again", daemonA, ts.rolesPodToken(t, p), p, s)
	ts.tradesUnder(t, "a child's trade once its parent is registered again", p, c)
}

// TestAChildSessionTakesOnlyANameNobodyHasUsed: a session pod P that daemon A registered for S with
// no key trades for a child session only under a name no registrar bound and no principal holds,
// and only under the one registration of its own that names no key. Each refusal below is
// pod_session_not_registered, names the session, and leaves pod_session_registrars as it was: a
// name A registered for another pod; a name another principal holds (written by hand, as a box
// session's claim is); a name daemon B bound; and a name the broker's configuration fixes for
// another account. A pod whose one registration names a key (a role of a Legion issue pod) is
// refused a child, and so is a pod with two registrations that name none. Once A registers a child
// name of P for another pod, the child is that registration's: that pod trades under it and P no
// longer does.
func TestAChildSessionTakesOnlyANameNobodyHasUsed(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const s, sQ, heldName, bName = "session-p", "session-q", "held-by-a-box", "bound-to-b"
	const p, q, podB, keyed, twice = "pod-uid-p", "pod-uid-q", "pod-uid-of-b", "pod-uid-keyed", "pod-uid-twice"
	daemonA, daemonB := ts.accountToken(t, daemonAccount, "", time.Hour), ts.accountToken(t, otherDaemonAccount, "", time.Hour)
	ts.admits(t, "A's registration of "+p+" for "+s, daemonA, ts.rolesPodToken(t, p), p, s)
	ts.admits(t, "A's registration of "+q+" for "+sQ, daemonA, ts.rolesPodToken(t, q), q, sQ)
	ts.admits(t, "B's registration of "+podB+" for "+bName, daemonB, ts.rolesPodToken(t, podB), podB, bName)
	if _, err := ts.Store.Pool.Exec(context.Background(), `insert into oauth_session_bindings (session, principal, expires_at)
		values ($1, $2, now() + interval '1 day')`, heldName, kubernetes.Principal(ciphertest.ExchangeAccount)); err != nil {
		t.Fatalf("write %s's claim on %s by hand: %v", ciphertest.ExchangeAccount, heldName, err)
	}
	before := ts.childBindings(t)

	ts.refusedUnder(t, "a name A registered for another pod", p, sQ)
	ts.refusedUnder(t, "a name another principal holds", p, heldName)
	ts.refusedUnder(t, "a name daemon B bound", p, bName)
	ts.refusedUnder(t, "a name the configuration fixes for another account", p, ciphertest.ExchangeSession)
	if after := ts.childBindings(t); !slices.Equal(after, before) {
		t.Fatalf("pod_session_registrars holds %v after the refused trades, want %v unchanged", after, before)
	}

	key := newSigningKey(t)
	status, body := ts.req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions", map[string]string{"Authorization": "Bearer " + daemonA},
		map[string]any{"pod_token": ts.rolesPodToken(t, keyed), "session": "role-session", "thumbprint": thumbprintOf(t, key)})
	if status != http.StatusOK {
		t.Fatalf("A's registration of %s for role-session bound to a key = %d %s, want 200", keyed, status, body)
	}
	if answer := ts.exchangeProvedBy(t, key, ts.rolesTradeToken(t, keyed), "child-of-a-role"); answer.status != http.StatusBadRequest || answer.issued ||
		!strings.HasPrefix(answer.description, oauthwire.PodSessionNotRegistered+":") {
		t.Errorf("%s's trade under a fresh name, proved with the key its one registration names = %+v; want 400 %s: and no token: a role's registration admits no child",
			keyed, answer, oauthwire.PodSessionNotRegistered)
	}
	ts.admits(t, "A's first registration of "+twice, daemonA, ts.rolesPodToken(t, twice), twice, "first-of-two")
	ts.admits(t, "A's second registration of "+twice, daemonA, ts.rolesPodToken(t, twice), twice, "second-of-two")
	ts.refusedUnder(t, "a fresh name, from a pod with two registrations that name no key", twice, "child-of-two")
	if rows := ts.column(t, `select session_name from pod_session_registrars where session_name in ('child-of-a-role', 'child-of-two')`); len(rows) != 0 {
		t.Fatalf("pod_session_registrars binds %v after the refused children, want neither", rows)
	}

	const c = "child-of-p"
	ts.tradesUnder(t, "a child session's first trade", p, c)
	ts.admits(t, "A's registration of "+q+" for "+p+"'s child "+c, daemonA, ts.rolesPodToken(t, q), q, c)
	ts.tradesUnder(t, "the pod A registered for the child's name", q, c)
	ts.refusedUnder(t, "the child's own pod, once A registered another pod for its name", p, c)
	if got := ts.column(t, `select registrar || ' ' || coalesce(child_pod_uid, '-') from pod_session_registrars where session_name = $1`, c); !slices.Equal(got, []string{daemonAccount + " -"}) {
		t.Fatalf("pod_session_registrars holds %v for %s once A registered %s for it, want it bound to %s as no pod's child", got, c, q, daemonAccount)
	}
}
