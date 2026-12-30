//go:build unix

package main

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

type peopleStand struct {
	*pathStand
	hubs     []*testnats.HubProcess
	login    *pgxpool.Pool
	source   dispatchSource
	dispatch *httptest.Server
}

func newPeopleStand(t *testing.T) *peopleStand {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../internal/testnats/cmd/hubprocess"})
	hubs := testnats.StartCalloutHubProcesses(t, binary, keys, func(_, address string) string { return address })
	loginURL := storetest.URL(t)
	address, err := url.Parse(loginURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	login, err := testpool.NewPool(t.Context(), loginURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	s := &peopleStand{pathStand: newPathStandAt(t, storetest.URL(t), nativeBuild(""), keys, hubs[0].URL()), hubs: hubs, login: login,
		source: newDispatchSource(t, login, address.Query().Get("search_path"))}
	public, err := x509.MarshalPKIXPublicKey(s.source.public)
	if err != nil {
		t.Fatal(err)
	}
	dispatch, token := projectAccessWithoutReports(t)
	s.dispatch = dispatch
	s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+loginURL,
		config.NATSAccessKeysVariable+"="+base64.StdEncoding.EncodeToString(public),
		"BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-access", []byte(token+"\n")),
		"BROKER_NATS_SERVICES=operator/-/*="+pathOperator+" session-move/-/*="+pathMover+" jsread/-/*="+cutReader)
	s.apply(t, 10)
	s.startBoth(t)
	t.Logf("each client is nats.go %s, and each server of the hub is nats-server %s", nats.Version, testnats.ServerVersion())
	return s
}

func projectAccessWithoutReports(t *testing.T) (server *httptest.Server, token string) {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		project:      {Visibility: "private", Owner: person},
		otherProject: {Visibility: "public", Owner: person, Listed: []string{becomesLimited}},
	}, map[string]string{person: projectaccess.MemberFull, "mallory@example.com": projectaccess.MemberFull, becomesLimited: projectaccess.MemberRestricted})
	behind, err := url.Parse(dispatch.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(behind)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireNoReport(t, r)
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, dispatch.Token
}

func requireNoReport(t *testing.T, r *http.Request) {
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/privacy-state/acks/") {
		t.Errorf("an auth process reported %s to Dispatch, and this release reports none", r.URL.Path)
	}
}

func (s *peopleStand) startBoth(t *testing.T) {
	t.Helper()
	settings := []string{offersNative, startsOnNative}
	s.start(t, settings, settings)
}

func (s *peopleStand) apply(t *testing.T, number int64, held ...string) {
	t.Helper()
	s.source.applyList(t, number, accesswire.List{Projects: []accesswire.Project{
		{Key: project, State: accesswire.Private, Named: []string{person}}, {Key: otherProject, State: accesswire.Public},
	}, OnHold: held})
}

func (s *peopleStand) eachAddress(visit func(hub *testnats.HubProcess, address string)) {
	for _, hub := range s.hubs {
		for _, address := range []string{hub.URL(), hub.WebSocketURL()} {
			visit(hub, address)
		}
	}
}

func (s *pathStand) nativeToken(t *testing.T, p pathSession) string {
	t.Helper()
	token, path, problem := p.token(t, s.brokers[0])
	if path != "native" || problem != "" {
		t.Fatalf("a token of %s names the path %q and the problem %q, want native and none", p.name, path, problem)
	}
	return token
}

func (p pathSession) inAt(t *testing.T, address, token string) *nats.Conn {
	t.Helper()
	return p.letIn(t, func() (*nats.Conn, error) { return p.signInAt(address, token) })
}

func (p pathSession) outAt(t *testing.T, address, token, when string) {
	t.Helper()
	in := testwait.Receive(t, "the hub's answer to "+p.name, p.signInMeanwhileAt(address, token))
	if in.err == nil {
		in.conn.Close()
		t.Fatalf("the hub admitted %s %s", p.name, when)
	}
	if !errors.Is(in.err, nats.ErrAuthorization) {
		t.Fatalf("the sign-in of %s %s = %v, want authorization refusal", p.name, when, in.err)
	}
}

const admittedSession = `outcome="admitted"`

func refusedFor(reason string) string { return `reason="` + reason + `"` }

func (s *pathStand) decided(t *testing.T, decision string) []float64 {
	t.Helper()
	counts := make([]float64, len(s.brokers))
	for i, broker := range s.brokers {
		for labels, count := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
			if strings.Contains(labels, `kind="session"`) && strings.Contains(labels, decision) {
				counts[i] += count
			}
		}
	}
	return counts
}

func (s *pathStand) untilEachCopyDecides(t *testing.T, decision string, signIn func()) {
	t.Helper()
	decided := make([]bool, len(s.brokers))
	testwait.WithinPolling(t, 30*time.Second, time.Millisecond, "each auth process to decide "+decision, func() bool {
		before := s.decided(t, decision)
		signIn()
		testwait.Holds(2*time.Second, 5*time.Millisecond, func() bool {
			counted := false
			for i, count := range s.decided(t, decision) {
				if count > before[i] {
					decided[i], counted = true, true
				}
			}
			return counted
		})
		for _, each := range decided {
			if !each {
				return false
			}
		}
		return true
	})
}

func TestOnlyOneCopyReadsAShorterList(t *testing.T) {
	t.Parallel()
	s := newPeopleStand(t)
	p := s.session(t, "ses_shorter_list")
	token := s.nativeToken(t, p)
	s.eachAddress(func(_ *testnats.HubProcess, address string) {
		s.untilEachCopyDecides(t, admittedSession, func() { p.inAt(t, address, token).Close() })
	})
	s.source.applyProjects(t, 11, []accesswire.Project{
		{Key: project, State: accesswire.Private, Named: []string{keepsP}}, {Key: otherProject, State: accesswire.Public},
	})
	s.eachAddress(func(_ *testnats.HubProcess, address string) {
		s.untilEachCopyDecides(t, refusedFor("access_lost"), func() { p.outAt(t, address, token, "after its project was lost") })
	})
}

func hubEnded(t *testing.T, hub *testnats.HubProcess, id uint64, by time.Time) *natsserver.ConnInfo {
	t.Helper()
	var ended *natsserver.ConnInfo
	testwait.WithinPolling(t, time.Until(by.Add(time.Second)), 50*time.Millisecond, fmt.Sprintf("%s to end the connection %d", hub.Name(), id), func() bool {
		response, err := http.Get(hub.MonitorURL() + "/connz?state=closed&limit=1024")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var list natsserver.Connz
		if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
			t.Fatal(err)
		}
		for _, closed := range list.Conns {
			if closed.Cid == id && closed.Stop != nil {
				ended = closed
				return true
			}
		}
		return false
	})
	return ended
}

func TestDispatchContactBoundsDependentLogins(t *testing.T) {
	t.Parallel()
	const contactLeft = 15 * time.Second
	s := newPeopleStand(t)
	private, public := s.session(t, "ses_private"), s.sessionOf(t, listedAccount, "ses_public")
	privateToken, publicToken, platformToken := s.nativeToken(t, private), s.nativeToken(t, public), s.platformToken(t, cutReader)
	var asked atomic.Int64
	limited, colleague := s.personMachine(t, becomesLimited, &asked), s.personMachine(t, "without-a-row@example.com", &asked)
	limitedToken, colleagueToken := limited.nativeTokenFor(t, "ses_limited", otherProject), colleague.nativeTokenFor(t, "ses_colleague", otherProject)
	s.source.applyProjects(t, 11, []accesswire.Project{
		{Key: project, State: accesswire.Private, Named: []string{person}}, {Key: otherProject, State: accesswire.Public, Named: []string{becomesLimited}},
	})
	signIn := ciphertest.SignIn(s.cluster, s.cluster.PublishKey(t, "signin-key"))
	s.env = append(s.env, "BROKER_SIGNIN_ISSUER="+signIn.Issuer, "BROKER_SIGNIN_CLIENT_ID="+signIn.ClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE="+signInClientSecretFile(t), "BROKER_SIGNIN_DOMAIN="+signIn.Domain)
	s.dispatch.Close()
	s.startBoth(t)
	type login struct {
		hub  *testnats.HubProcess
		conn *nats.Conn
		id   uint64
	}
	var dependent, independent []login
	ends := ageContact(t, s.login, contactLeft)
	s.eachAddress(func(hub *testnats.HubProcess, address string) {
		for _, conn := range []*nats.Conn{private.inAt(t, address, privateToken), limited.session("ses_limited").inAt(t, address, limitedToken)} {
			dependent = append(dependent, login{hub: hub, conn: conn, id: clientID(t, conn)})
		}
		independent = append(independent, login{hub: hub, conn: public.inAt(t, address, publicToken)},
			login{hub: hub, conn: colleague.session("ses_colleague").inAt(t, address, colleagueToken)},
			login{hub: hub, conn: requireServiceIn(t, address, platformToken, "a platform service")})
	})
	for _, each := range dependent {
		ended := hubEnded(t, each.hub, each.id, ends)
		if early := ends.Sub(*ended.Stop); ended.Reason != "Authentication Expired" || early < 0 || early > 5*time.Second {
			t.Errorf("%s ended a login that depends on the contact %s before its end for %q, want its expiry in the last 5 seconds", each.hub.Name(), early, ended.Reason)
		}
	}
	awaitTime(t, ends)
	s.eachAddress(func(_ *testnats.HubProcess, address string) {
		s.untilEachCopyDecides(t, refusedFor("access_contact_lost"), func() { private.outAt(t, address, privateToken, "after the contact's end") })
		s.untilEachCopyDecides(t, refusedFor("access_contact_lost"), func() { limited.session("ses_limited").outAt(t, address, limitedToken, "after the contact's end") })
		public.inAt(t, address, publicToken).Close()
		colleague.session("ses_colleague").inAt(t, address, colleagueToken).Close()
		requireServiceIn(t, address, platformToken, "a platform service after the contact's end").Close()
	})
	for _, each := range independent {
		if err := each.conn.FlushTimeout(5 * time.Second); err != nil {
			t.Errorf("%s ended a login that does not depend on the contact: %v", each.hub.Name(), err)
		}
	}
}

type signedInBox struct {
	pathSession
	access, token, credential string
}

func (b signedInBox) trade() url.Values {
	return with(machineTrade(b.access, b.name, project), oauthwire.FormPaths, "legacy native")
}

func (s *peopleStand) box(t *testing.T, name string) signedInBox {
	t.Helper()
	b := signedInBox{pathSession: pathSession{pathStand: s.pathStand, name: name, proof: proofKey(t)}}
	live := newLiveBroker(s.brokers[0].Addr, b.proof)
	b.access, _ = live.machineLoginAs(t, b.proof, accountToken(t, s.cluster, s.key, apiAccount), person, strings.ReplaceAll(name, "_", "-"))
	b.token = live.exchanged(t, b.trade())
	thumbprint, err := proof.Thumbprint(&b.proof.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := connectTo(t, s.databaseURL).QueryRow(t.Context(), `select id::text from launcher_credentials where key_thumbprint = $1`, thumbprint).Scan(&b.credential); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHoldLiftSurvivesCipherHistoryChange(t *testing.T) {
	t.Parallel()
	s := newPeopleStand(t)
	kept, revoked := s.box(t, "ses_kept_box"), s.box(t, "ses_revoked_box")
	for _, b := range []signedInBox{kept, revoked} {
		b.inAt(t, s.hubs[0].URL(), b.token).Close()
	}
	s.apply(t, 11, person)
	for _, b := range []signedInBox{kept, revoked} {
		s.untilEachCopyDecides(t, refusedFor("membership_held"), func() { b.outAt(t, s.hubs[1].WebSocketURL(), b.token, "while its person is held") })
	}

	aged, err := s.login.Exec(t.Context(), `update nats_cuts set found_at = clock_timestamp() - interval '25 hours', finished_at = clock_timestamp() - interval '25 hours'
		where kind = 'dispatch-hold' and record = $1`, person)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("the hold left %d rows to age (%v), want one", aged.RowsAffected(), err)
	}
	status, body := newPlainBroker(s.brokers[0].Addr).postJSON(t, "/v1/launcher-credentials/"+revoked.credential+"/revoke-by-approver",
		map[string]any{"approver": person}, accountToken(t, s.cluster, s.key, apiAccount))
	if status != http.StatusOK || body["state"] != "revoked" {
		t.Fatalf("the revocation of a box's credential = %d %v, want 200 revoked", status, body)
	}
	s.startBoth(t)
	kept.outAt(t, s.hubs[0].URL(), kept.token, "a day into the hold, after both auth processes started again")

	s.apply(t, 12)
	s.eachAddress(func(_ *testnats.HubProcess, address string) {
		s.untilEachCopyDecides(t, admittedSession, func() { kept.inAt(t, address, kept.token).Close() })
		s.untilEachCopyDecides(t, refusedFor("token_not_live"), func() { revoked.outAt(t, address, revoked.token, "after its credential was revoked") })
	})
	renewed := newLiveBroker(s.brokers[0].Addr, kept.proof).exchanged(t, kept.trade())
	kept.inAt(t, s.hubs[0].URL(), renewed).Close()
	if status, body := newLiveBroker(s.brokers[1].Addr, revoked.proof).exchange(t, revoked.trade()); status == http.StatusOK || body["access_token"] != nil {
		t.Errorf("a trade by the revoked credential after the hold = %d with an access token %t, want a refusal", status, body["access_token"] != nil)
	}
}

func TestEachRevisionOfAPreparationFinishesByItself(t *testing.T) {
	t.Parallel()
	const waited, justFound = 8 * time.Second, time.Second
	s := newLossStand(t)
	prepare := func(number, revision int64) int64 {
		t.Helper()
		rows := s.source.applyProjects(t, number, []accesswire.Project{
			{Key: "PP", State: accesswire.Preparing, Revision: revision, Named: []string{keepsP}}, {Key: "QQ", State: accesswire.Public},
		})
		if len(rows) != 1 {
			t.Fatalf("revision %d of the preparation wrote the rows %v, want one", revision, rows)
		}
		return rows[0]
	}
	earlier, later := prepare(11, 17), prepare(12, 18)
	lookAfter := func(ofEarlier, ofLater time.Duration) {
		t.Helper()
		for row, found := range map[int64]time.Duration{earlier: ofEarlier, later: ofLater} {
			if _, err := s.db.Exec(t.Context(), `update nats_cuts set found_at = clock_timestamp() - $2::interval where number = $1`, row, found); err != nil {
				t.Fatal(err)
			}
		}
		s.look(t)
	}

	silent, _ := s.serverWithoutSignIns(t)
	goOn := silent.Freeze(t)
	lookAfter(waited, waited)
	if open := s.openOf(t, []int64{earlier, later}); open != 2 {
		t.Fatalf("%d revisions are open while %s says nothing, want both", open, silent.Name())
	}
	goOn()
	testwait.WithinPolling(t, soon, 100*time.Millisecond, "revision 17 to finish once each server has answered", func() bool {
		lookAfter(waited, justFound)
		return s.openOf(t, []int64{earlier}) == 0
	})
	if s.openOf(t, []int64{later}) != 1 {
		t.Fatal("revision 18 finished with revision 17, before its own wait was over")
	}
	lookAfter(waited, waited)
	if s.openOf(t, []int64{later}) != 0 {
		t.Error("revision 18 is open after its own wait and an answer of each server")
	}
}
