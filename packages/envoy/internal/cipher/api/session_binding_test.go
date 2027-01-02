package api_test

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
)

const heldMessage = "broker: a pod's session registration was refused: another registrar holds the session name"

func (ts *testServer) admits(t *testing.T, what, registrar, podToken, pod, session string) {
	t.Helper()
	status, body := ts.registerPodSession(t, registrar, podToken, session)
	if got := decode[wirePodSession](t, body); status != http.StatusOK || got.PodUID != pod || got.Session != session {
		t.Fatalf("%s = %d %s, want 200 naming pod %s and session %s", what, status, body, pod, session)
	}
}

func (ts *testServer) writesLiveRowByHand(t *testing.T, pod, session, registrar string) {
	t.Helper()
	if _, err := ts.Store.Pool.Exec(context.Background(), `insert into oauth_pod_sessions (pod_uid, session, expires_at, registrar)
		values ($1, $2, now() + interval '1 day', $3)`, pod, session, registrar); err != nil {
		t.Fatalf("write a live registration of %s for %s naming %s by hand: %v", pod, session, registrar, err)
	}
}

func loggedAs(capture *logtest.Recorder, message string) []map[string]any {
	var logged []map[string]any
	for _, record := range capture.Records() {
		if record.Message != message {
			continue
		}
		fields := map[string]any{"level": record.Level, "msg": record.Message}
		record.Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value.Any(); return true })
		logged = append(logged, fields)
	}
	return logged
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestASessionNameStaysWithItsFirstRegistrar(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServer(t)
	const session, ownSession = "implementer-g1", "reviewer-g1"
	const podA, podA2, podB = "pod-uid-of-a", "pod-uid-of-a-2", "pod-uid-of-b"
	daemonA, daemonB := ts.accountToken(t, daemonAccount, "", time.Hour), ts.accountToken(t, otherDaemonAccount, "", time.Hour)
	rows := func() []string {
		return ts.column(t, `select r::text from oauth_pod_sessions r order by pod_uid, session`)
	}
	bindings := func() []string {
		return ts.column(t, `select session_name || ' to ' || registrar from pod_session_registrars order by session_name`)
	}
	var want []map[string]any
	refused := func(when, pod string) {
		t.Helper()
		before := rows()
		status, body := ts.registerPodSession(t, daemonB, ts.rolesPodToken(t, pod), session)
		if refusal := decode[wireError](t, body); status != http.StatusConflict || refusal.Code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" ||
			!strings.Contains(refusal.Error, session) || !strings.Contains(refusal.Error, daemonAccount) {
			t.Fatalf("%s, listed for %s, registering %s for %s %s = %d %s; want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR naming %s and %s, the registrar %s is bound to",
				otherDaemonAccount, ciphertest.ExchangeRolesAccount, pod, session, when, status, strings.TrimSpace(string(body)), session, daemonAccount, session)
		}
		if after := rows(); !slices.Equal(after, before) {
			t.Fatalf("oauth_pod_sessions holds %v after %s was refused %s %s, want %v unchanged", after, otherDaemonAccount, session, when, before)
		}
		if got, wantBindings := bindings(), []string{session + " to " + daemonAccount}; !slices.Equal(got, wantBindings) {
			t.Fatalf("pod_session_registrars holds %v after %s was refused %s %s, want %v alone", got, otherDaemonAccount, session, when, wantBindings)
		}
		want = append(want, map[string]any{
			"level": slog.LevelWarn, "msg": heldMessage, "service": "legion-daemon", "registrar": otherDaemonAccount, "holder": daemonAccount,
			"account": ciphertest.ExchangeRolesAccount, "pod": pod, "session": session,
			"person": "none", "member_kind": "unknown", "reason": "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
		})
	}

	ts.admits(t, "A's registration of "+podA+" for "+session, daemonA, ts.rolesPodToken(t, podA), podA, session)
	refused("while A's registration of "+podA+" for it is live", podB)
	refused("for A's own pod, while A's registration of it for "+session+" is live", podA)
	ts.admits(t, "A's registration of a second pod, "+podA2+", for "+session, daemonA, ts.rolesPodToken(t, podA2), podA2, session)

	if _, err := ts.Store.Pool.Exec(context.Background(), `update oauth_pod_sessions set expires_at = now() - interval '1 minute'
		where session = $1 and registrar = $2`, session, daemonAccount); err != nil {
		t.Fatalf("lapse %s's registrations of %s: %v", daemonAccount, session, err)
	}
	if live := ts.column(t, `select pod_uid from oauth_pod_sessions where session = $1 and expires_at > now()`, session); len(live) != 0 {
		t.Fatalf("%s's registrations of %s for %v are still live after they were lapsed, want none", daemonAccount, session, live)
	}
	refused("once every registration "+daemonAccount+" wrote of it has lapsed", podB)

	ts.admits(t, "A's registration of "+podA+" for "+session+" again, once its registrations lapsed", daemonA, ts.rolesPodToken(t, podA), podA, session)
	ts.releases(t, daemonAccount+"'s release of "+session, daemonA, []string{session}, 1, 1)
	refused("once "+daemonAccount+" has released it", podB)

	if logged := loggedAs(capture, heldMessage); !reflect.DeepEqual(logged, want) {
		t.Fatalf("the refused registrations of %s logged %v, want exactly %v", session, logged, want)
	}
	ts.admits(t, "B's registration of "+podB+" for a name of its own, "+ownSession, daemonB, ts.rolesPodToken(t, podB), podB, ownSession)
}

const notThisRegistrarsMessage = "broker: the token exchange refused a pod's trade under a session name another daemon holds"

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAPodAnotherDaemonRegisteredCannotTradeUnderAHeldName(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServer(t)
	const session, ownSession, podA, podB = "implementer-g1", "reviewer-g1", "pod-uid-of-a", "pod-uid-of-b"
	daemonA, daemonB := ts.accountToken(t, daemonAccount, "", time.Hour), ts.accountToken(t, otherDaemonAccount, "", time.Hour)

	ts.admits(t, "A's registration of "+podA+" for "+session, daemonA, ts.rolesPodToken(t, podA), podA, session)
	if answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, podA), session); answer.status != http.StatusOK || !answer.issued {
		t.Fatalf("%s's trade under %s, which %s registered it for = %+v, want 200 with an access token", podA, session, daemonAccount, answer)
	}
	ts.admits(t, "B's registration of "+podB+" for its own name, "+ownSession, daemonB, ts.rolesPodToken(t, podB), podB, ownSession)
	status, body := ts.registerPodSession(t, daemonB, ts.rolesPodToken(t, podB), session)
	if code := decode[wireError](t, body).Code; status != http.StatusConflict || code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" {
		t.Errorf("%s registering %s for %s, which %s holds = %d %s, want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", otherDaemonAccount, podB, session, daemonAccount, status, strings.TrimSpace(string(body)))
	}

	answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, podB), session)
	if answer.status != http.StatusBadRequest || answer.code != "invalid_grant" || answer.issued || !strings.HasPrefix(answer.description, oauthwire.PodSessionNotRegistered+":") {
		t.Errorf("%s's trade under %s, which %s holds and did not register it for = %+v; want 400 invalid_grant, its description beginning %s:, and no token",
			podB, session, daemonAccount, answer, oauthwire.PodSessionNotRegistered)
	}

	ts.writesLiveRowByHand(t, podB, session, otherDaemonAccount)
	answer = ts.exchangePodToken(t, ts.rolesTradeToken(t, podB), session)
	if answer.status != http.StatusBadRequest || answer.code != "invalid_grant" || answer.issued ||
		!strings.HasPrefix(answer.description, oauthwire.SessionNameNotThisRegistrars+":") || !strings.Contains(answer.description, session) {
		t.Errorf("%s's trade under %s, with a live registration of it for %s naming %s, which %s is not bound to = %+v; want 400 invalid_grant, its description beginning %s: and naming %s, and no token",
			podB, session, session, otherDaemonAccount, session, answer, oauthwire.SessionNameNotThisRegistrars, session)
	}
	if strings.Contains(answer.description, daemonAccount) {
		t.Errorf("%s's refused trade under %s reads %q, which names %s, the daemon %s is bound to: no exchange refusal names another daemon", podB, session, answer.description, daemonAccount, session)
	}
	logged := loggedAs(capture, notThisRegistrarsMessage)
	if len(logged) != 1 {
		t.Fatalf("the refused trade wrote %d records, want one", len(logged))
	}
	personID := requireOpaqueLogPerson(t, logged[0], "ada@example.com")
	wantWarned := []map[string]any{{
		"level": slog.LevelWarn, "msg": notThisRegistrarsMessage, "principal": kubernetes.Principal(ciphertest.ExchangeRolesAccount),
		"pod": podB, "session": session, "registrar": otherDaemonAccount, "holder": daemonAccount,
		"person": personID, "member_kind": "unknown", "reason": "the session name belongs to another daemon",
	}}
	if !reflect.DeepEqual(logged, wantWarned) {
		t.Errorf("%s's refused trade under %s logged %v, want exactly %v", podB, session, logged, wantWarned)
	}
	if answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, podB), ownSession); answer.status != http.StatusOK || !answer.issued {
		t.Errorf("%s's trade under %s, which %s registered it for = %+v, want 200 with an access token: the refusal above is the name, not the pod", podB, ownSession, otherDaemonAccount, answer)
	}
}

const boundToNoDaemonMessage = "broker: the token exchange refused a pod's trade under a session name bound to no daemon"

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestATradeUnderANameBoundToNoDaemonIsRefused(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServer(t)
	const session, pod = "implementer-g1", "pod-uid-of-a"
	daemonA := ts.accountToken(t, daemonAccount, "", time.Hour)

	ts.writesLiveRowByHand(t, pod, session, daemonAccount)
	if bound := ts.column(t, `select registrar from pod_session_registrars where session_name = $1`, session); len(bound) != 0 {
		t.Fatalf("pod_session_registrars binds %s to %v once the test wrote %s's row by hand, want no binding: the test is about a name bound to no daemon", session, bound, pod)
	}
	answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, pod), session)
	if answer.status != http.StatusBadRequest || answer.code != "invalid_grant" || answer.issued ||
		!strings.HasPrefix(answer.description, oauthwire.SessionNameNotThisRegistrars+":") ||
		!strings.Contains(answer.description, session) || !strings.Contains(answer.description, "is bound to no daemon") {
		t.Errorf("%s's trade under %s, with a live registration of it for %s naming %s, while %s is bound to no daemon = %+v; want 400 invalid_grant, its description beginning %s:, naming %s and saying it is bound to no daemon, and no token",
			pod, session, session, daemonAccount, session, answer, oauthwire.SessionNameNotThisRegistrars, session)
	}
	if strings.Contains(answer.description, daemonAccount) {
		t.Errorf("%s's refused trade under %s reads %q, which names %s, the registrar of its registration; want a description that names no daemon", pod, session, answer.description, daemonAccount)
	}
	logged := loggedAs(capture, boundToNoDaemonMessage)
	if len(logged) != 1 {
		t.Fatalf("the refused trade wrote %d records, want one", len(logged))
	}
	personID := requireOpaqueLogPerson(t, logged[0], "ada@example.com")
	wantWarned := []map[string]any{{
		"level": slog.LevelWarn, "msg": boundToNoDaemonMessage, "principal": kubernetes.Principal(ciphertest.ExchangeRolesAccount),
		"pod": pod, "session": session, "registrar": daemonAccount,
		"person": personID, "member_kind": "unknown", "reason": "the session name is bound to no daemon",
	}}
	if !reflect.DeepEqual(logged, wantWarned) {
		t.Errorf("%s's refused trade under %s, a name bound to no daemon, logged %v, want exactly %v", pod, session, logged, wantWarned)
	}
	if logged := loggedAs(capture, notThisRegistrarsMessage); len(logged) != 0 {
		t.Errorf("%s's refused trade under %s, a name bound to no daemon, logged %v, want no line of a name another daemon holds", pod, session, logged)
	}

	ts.admits(t, "A's registration of "+pod+" for "+session+", which binds "+session+" to A", daemonA, ts.rolesPodToken(t, pod), pod, session)
	if answer := ts.exchangePodToken(t, ts.rolesTradeToken(t, pod), session); answer.status != http.StatusOK || !answer.issued {
		t.Errorf("%s's trade under %s, once %s registered it for %s at the route = %+v, want 200 with an access token: a registration that binds the name to the pod's registrar admits the pod",
			pod, session, daemonAccount, session, answer)
	}
}
