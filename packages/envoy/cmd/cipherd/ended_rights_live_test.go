//go:build unix

package main

import (
	"crypto/ecdsa"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/testwait"
)

const boundSession = "ses_bound"

func TestARevokedRightIsCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	s := newRightsStand(t)

	t.Run("a-token", func(t *testing.T) {
		t.Parallel()
		login := s.login(t, "token", "token-machine")
		session, beside := login.enters(t, "ses_token"), login.enters(t, "ses_beside_token")
		login.trades(t, s.brokers[0], session.name)
		s.requireCut(t, "token", "token_revoked", func() { s.revokeToken(t, session.token) }, []rightSession{session}, beside)
	})

	t.Run("a-credential-by-its-id", func(t *testing.T) {
		t.Parallel()
		login, other := s.login(t, "credential", "first-machine"), s.login(t, "credential", "second-machine")
		session, beside := login.enters(t, "ses_credential"), other.enters(t, "ses_beside_credential")
		s.requireCut(t, "credential", "credential_revoked", func() { s.revokeLogin(t, session, login.person) }, []rightSession{session}, beside)
	})

	t.Run("a-refresh-token-used-twice", func(t *testing.T) {
		t.Parallel()
		login, other := s.login(t, "reuse", "first-machine"), s.login(t, "reuse", "second-machine")
		session, beside := login.enters(t, "ses_reuse"), other.enters(t, "ses_beside_reuse")
		live := newLiveBroker(s.brokers[0].Addr, login.key)
		if status, answer := refreshed(t, live, login.refresh); status != http.StatusOK {
			t.Fatalf("the renewal of the login = %d %v, want 200", status, answer["error"])
		}
		s.exec(t, `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where credential_id = $1 and grace_until is not null`,
			s.recordOf(t, "credential", session.token))
		s.requireCut(t, "credential", "credential_revoked", func() {
			if status, answer := refreshed(t, live, login.refresh); status != http.StatusBadRequest || answer["error"] != "invalid_grant" {
				t.Fatalf("the second use of the refresh token = %d %v, want 400 invalid_grant", status, answer["error"])
			}
		}, []rightSession{session}, beside)
	})

	t.Run("a-sign-in-by-its-id", func(t *testing.T) {
		t.Parallel()
		one, other := s.signIn(t, "signin", "signin-account"), s.signIn(t, "signin", "signin-account")
		session, beside := one.enters(t, "ses_sign_in"), other.enters(t, "ses_beside_sign_in")
		id := valueOf[string](t, s.cutStand, `select id::text from person_signins where thumbprint = $1`, one.thumbprint(t))
		s.requireCut(t, "credential", "credential_revoked", func() {
			s.posts(t, s.brokers[1], "/v1/person-signins/"+id+"/revoke", map[string]any{"person": one.person})
		}, []rightSession{session}, beside)
	})

	t.Run("a-sign-in-without-an-account", func(t *testing.T) {
		t.Parallel()
		one, other := s.signIn(t, "unrecorded", "unrecorded-account"), s.signIn(t, "unrecorded", "unrecorded-account")
		session, beside := one.enters(t, "ses_unrecorded"), other.enters(t, "ses_beside_unrecorded")
		if err := pgx.BeginFunc(t.Context(), s.db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `alter table person_signins disable trigger person_signins_account_unchanged`); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `update person_signins set issuer = null, subject = null where thumbprint = $1`, one.thumbprint(t)); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `alter table person_signins enable trigger person_signins_account_unchanged`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.requireCut(t, "credential", "credential_revoked", func() { one.trades(t, s.apart, session.name) }, []rightSession{session}, beside)
	})

	t.Run("a-replaced-account", func(t *testing.T) {
		t.Parallel()
		replaced, holder, login := s.signIn(t, "replaced", "replaced-account"), s.signIn(t, "replaced", "holder-account"), s.login(t, "replaced", "replaced-machine")
		signedIn, loggedIn, beside := replaced.enters(t, "ses_replaced_sign_in"), login.enters(t, "ses_replaced_login"), holder.enters(t, "ses_of_the_holder")
		s.requireCut(t, "credential", "credential_revoked", func() {
			s.posts(t, s.apart, "/v1/person-subjects/revoke", map[string]any{
				"person": login.person, "issuer": s.google.URL(), "subject": "replaced-account", "holder_subject": "holder-account", "session_generation": 1,
			})
		}, []rightSession{signedIn, loggedIn}, beside)
	})

	t.Run("a-retired-login", func(t *testing.T) {
		t.Parallel()
		login, other := s.login(t, "retired", "first-machine"), s.login(t, "retired", "second-machine")
		session, beside := login.enters(t, "ses_retired"), other.enters(t, "ses_beside_retired")
		id, live := s.recordOf(t, "credential", session.token), newPlainBroker(login.madeAt.Addr)
		path := "/v1/operator/machines/" + id + "/retire"
		s.requireCut(t, "credential", "credential_retired", func() {
			signed, err := proof.SignLauncher(login.key, id, http.MethodPost, live.base+path, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if status, answer := live.send(t, live.plain, brokerCall{method: http.MethodPost, path: path, header: http.Header{"Proof": {signed}}}); status != http.StatusNoContent {
				t.Fatalf("the retirement of the login = %d %s, want 204", status, answer)
			}
		}, []rightSession{session}, beside)
	})

	t.Run("a-binding", func(t *testing.T) {
		t.Parallel()
		actor := pathSession{pathStand: s.pathStand, name: boundSession, proof: proofKey(t)}
		actor.bindActor(t, s.brokers[0], registrarAccount, 1)
		token, _, _ := actor.actorToken(t, s.brokers[0], s.google, s.googleKey)
		session, beside := s.enter(t, actor, token), s.login(t, "beside-binding", "binding-machine").enters(t, "ses_beside_binding")
		s.requireCut(t, "binding", "binding_ended", func() {
			live := newPlainBroker(s.apart.Addr)
			if status, answer := live.send(t, live.plain, jsonCall(t, "/v1/oauth/exchange/actor-bindings/end",
				map[string]any{"session": boundSession, "actor_uid": pilotUID, "binding_generation": 1}, accountToken(t, s.cluster, s.key, registrarAccount))); status != http.StatusNoContent {
				t.Fatalf("the end of the agent's binding = %d %s, want 204", status, answer)
			}
		}, []rightSession{session}, beside)
	})

	t.Run("a-token-that-had-ended", func(t *testing.T) {
		t.Parallel()
		login, other := s.login(t, "ended", "first-machine"), s.login(t, "ended", "second-machine")
		session, beside := login.enters(t, "ses_ended"), other.enters(t, "ses_beside_ended")
		s.exec(t, `update oauth_access_tokens set active = false where request_id = $1`, s.recordOf(t, "token", session.token))
		s.requireStays(t, session.conn, session.since, session.name)
		s.requireCut(t, "credential", "credential_revoked", func() { s.revokeLogin(t, session, login.person) }, []rightSession{session}, beside)
	})

	t.Run("the-newer-token-alone", func(t *testing.T) {
		t.Parallel()
		login := s.login(t, "newer", "newer-machine")
		older := login.enters(t, "ses_newer")
		newer := login.enters(t, older.name)
		s.requireCut(t, "token", "token_revoked", func() { s.revokeToken(t, newer.token) }, []rightSession{newer}, older)
	})

	t.Run("a-renewal", func(t *testing.T) {
		t.Parallel()
		login := s.login(t, "renewal", "renewed-machine")
		session := login.enters(t, "ses_renewal")
		status, answer := refreshed(t, newLiveBroker(s.brokers[1].Addr, login.key), login.refresh)
		access, _ := answer["access_token"].(string)
		if status != http.StatusOK || access == "" {
			t.Fatalf("the renewal of the login = %d with a token %t, want 200 with one", status, access != "")
		}
		login.asks = func(session string) url.Values { return machineTrade(access, session, "") }
		login.trades(t, s.brokers[1], session.name)
		other := login.enters(t, "ses_beside_renewal")
		s.requireCut(t, "token", "token_revoked", func() { s.revokeToken(t, other.token) }, []rightSession{other}, session)
	})
}

// rightsStand is the hub with two copies of the broker that cut and one, apart, that serves no hub. They ask
// Dispatch, since only a broker that does ends a sign-in without an account.
type rightsStand struct {
	*cutStand
	dispatch *projectaccesstest.Server
	apart    *brokerProcess
	apiToken string
	logins   atomic.Int64
	entered  atomic.Int64
}

func newRightsStand(t *testing.T) *rightsStand {
	t.Helper()
	return newRightsStandWith(t, func(*rightsStand) {})
}

// newRightsStandWith has settle add to the stand's settings before its copies start.
func newRightsStandWith(t *testing.T, settle func(s *rightsStand)) *rightsStand {
	t.Helper()
	s := &rightsStand{
		cutStand: newStoppedCutStand(t, deployedTimesBuild()),
		dispatch: projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "public"}}, map[string]string{person: projectaccess.MemberFull}),
	}
	s.apiToken = accountToken(t, s.cluster, s.key, apiAccount)
	s.env = append(s.env, pilotSetting(registrarAccount, "example-owner", boundSession), "BROKER_PROJECT_ACCESS_URL="+s.dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-token", []byte(s.dispatch.Token+"\n")))
	settle(s)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	s.apart = s.startWithoutAHub(t, offersNative, startsOnNative, namesPrograms)
	return s
}

func (s *rightsStand) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if changed, err := s.db.Exec(t.Context(), sql, args...); err != nil || changed.RowsAffected() == 0 {
		t.Fatalf("%s changed %d rows (%v), want one at least", sql, changed.RowsAffected(), err)
	}
}

func (s *rightsStand) posts(t *testing.T, broker *brokerProcess, path string, fields map[string]any) {
	t.Helper()
	if status, answer := newPlainBroker(broker.Addr).postJSON(t, path, fields, s.apiToken); status != http.StatusOK {
		t.Fatalf("POST %s = %d %v, want 200", path, status, answer)
	}
}

func (s *rightsStand) revokeToken(t *testing.T, token string) {
	t.Helper()
	newPlainBroker(s.brokers[1].Addr).revoked(t, token, oauthwire.ExchangeClientID, s.apiToken)
}

func (s *rightsStand) revokeLogin(t *testing.T, of rightSession, person string) {
	t.Helper()
	s.posts(t, s.apart, "/v1/launcher-credentials/"+s.recordOf(t, "credential", of.token)+"/revoke-by-approver", map[string]any{"approver": person})
}

// rightHolder is a person's machine, by its login or by the person's sign-in there. A login alone has a
// refresh token and the copy it was made at, which alone takes a proof of the login: each copy of the stand
// has a public URL of its own.
type rightHolder struct {
	*rightsStand
	person, refresh string
	madeAt          *brokerProcess
	key             *ecdsa.PrivateKey
	asks            func(session string) url.Values
}

func (s *rightsStand) fullMember(name string) string {
	login := name + "@" + signInDomain
	s.dispatch.SetMemberKind(login, projectaccess.MemberFull)
	return login
}

// login takes the copies in turn, since one opens ten logins at a time for the address of the test.
func (s *rightsStand) login(t *testing.T, name, host string) rightHolder {
	t.Helper()
	copies := append(slices.Clone(s.brokers), s.apart)
	h := rightHolder{rightsStand: s, person: s.fullMember(name), key: proofKey(t), madeAt: copies[int(s.logins.Add(1))%len(copies)]}
	var access string
	access, h.refresh = newLiveBroker(h.madeAt.Addr, h.key).machineLoginAs(t, h.key, s.apiToken, h.person, host)
	h.asks = func(session string) url.Values { return machineTrade(access, session, "") }
	return h
}

func (s *rightsStand) signIn(t *testing.T, name, account string) rightHolder {
	t.Helper()
	person := s.fullMember(name)
	return rightHolder{rightsStand: s, person: person, key: proofKey(t), asks: func(session string) url.Values {
		return signInForm(personTokenOf(t, s.google, s.googleKey, account, person),
			mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), session)
	}}
}

func (h rightHolder) thumbprint(t *testing.T) string {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&h.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return thumbprint
}

func (h rightHolder) session(name string) pathSession {
	return pathSession{pathStand: h.pathStand, name: name, proof: h.key}
}

func (h rightHolder) trades(t *testing.T, broker *brokerProcess, session string) string {
	t.Helper()
	token, _, _ := h.session(session).tokenFor(t, broker, with(h.asks(session), oauthwire.FormPaths, "legacy native"))
	return token
}

func (h rightHolder) enters(t *testing.T, session string) rightSession {
	t.Helper()
	return h.enter(t, h.session(session), h.trades(t, h.brokers[0], session))
}

type rightSession struct {
	pathSession
	server, url, token string
	conn               *nats.Conn
	since              time.Time
}

func (s *rightsStand) enter(t *testing.T, p pathSession, token string) rightSession {
	t.Helper()
	number := int(s.entered.Add(1))
	hub := s.hubs[number%len(s.hubs)]
	at := rightSession{pathSession: p, server: hub.Name(), url: hub.URL(), token: token, since: time.Now()}
	if number%2 == 0 {
		at.url = hub.WebSocketURL()
	}
	at.conn = s.in(t, p, at.url, token)
	return at
}

func (s *rightsStand) recordOf(t *testing.T, kind, token string) string {
	t.Helper()
	_, signature, _ := strings.Cut(token, ".")
	return valueOf[string](t, s.cutStand, map[string]string{
		"token":      `select request_id from oauth_access_tokens where signature = $1`,
		"credential": `select credential_id::text from oauth_access_tokens where signature = $1`,
		"binding":    `select binding_id::text from oauth_actor_access_tokens where signature = $1`,
	}[kind], signature)
}

// requireCut looks at the sessions that stay only once the rows of the right are finished: before that, no
// look may have come to them.
func (s *rightsStand) requireCut(t *testing.T, kind, cause string, end func(), gone []rightSession, stays ...rightSession) {
	t.Helper()
	var records []string
	for _, session := range gone {
		records = append(records, s.recordOf(t, kind, session.token))
	}
	ended := time.Now()
	end()
	for _, session := range gone {
		requireCutInTime(t, session.conn, ended, session.name)
	}
	for _, session := range gone {
		s.requireLogged(t, "session/"+session.name, cause, session.server)
		conn, err := session.signInAt(session.url, session.token)
		session.requireRefused(t, signedIn{conn: conn, err: err}, "by the token that ended")
	}
	testwait.WithinPolling(t, soon, 50*time.Millisecond, "the ends of the "+kind+" to be finished", func() bool {
		finished := valueOf[[]string](t, s.cutStand, `select coalesce(array_agg(distinct record), '{}') from nats_cuts
			where kind = $1 and record = any($2) and finished_at is not null`, kind, records)
		return !slices.ContainsFunc(records, func(record string) bool { return !slices.Contains(finished, record) })
	})
	for _, session := range stays {
		s.requireStays(t, session.conn, session.since, session.name)
	}
}
