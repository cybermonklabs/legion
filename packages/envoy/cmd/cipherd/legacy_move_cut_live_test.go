//go:build unix

package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson/podpersontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/relaywire"
)

const (
	moveLegacyAccount  = "system:serviceaccount:example-legacy:example-session"
	moveLegacyHolder   = "account:" + moveLegacyAccount
	moveRegistrar      = "system:serviceaccount:example-control:example-registrar"
	movePersonHolder   = "person:" + personPodPerson
	legacyMoveSetting  = "BROKER_LEGACY_SESSION_MOVE_ACCOUNT"
	removedMoveSetting = "BROKER_SESSION_MOVE_LEGACY_ACCOUNT"
)

// A legacy move is an attested person's pod taking a session name the legacy account holds. The take ends
// every token the legacy account holds under that name, so each connection of such a token is cut, a copy of
// one is refused, and the person's pod alone acts as the session. A refused take, at a copy that moves and at
// one that moves nothing, leaves the name to the legacy account with its token and its connection. Only a
// session a Sandbox records moves, and the session watch records Oh My Pi's session IDs, so the names are
// of that form.
func TestALegacyMoveCutsTheLegacyAccountsConnectionsUnderTheMovedName(t *testing.T) {
	t.Parallel()
	const (
		movedName      = "01910000-0000-7000-8000-00000000a001"
		besideName     = "01910000-0000-7000-8000-00000000a002"
		refusedName    = "01910000-0000-7000-8000-00000000a003"
		rolledBackName = "01910000-0000-7000-8000-00000000a004"
		elsewhereName  = "01910000-0000-7000-8000-00000000a005"
	)
	s := newLegacyMoveStand(t, legacyMoveCopies{build: deployedTimesBuild()})

	moved, token := s.legacyName(t, movedName)
	own, copied := s.enterAt(t, moved, token, s.hubs[0], false), s.enterAt(t, moved, token, s.hubs[1], true)
	beside := s.legacyEnters(t, besideName)
	unrelated := s.login(t, "unrelated", "unrelated-machine").enters(t, "ses_of_another_login")
	refused := s.legacyEnters(t, refusedName)
	rolledBack := s.legacyEnters(t, rolledBackName)
	for _, name := range []string{moved.name, beside.name, refused.name, rolledBack.name} {
		s.requireHolder(t, name, moveLegacyHolder)
	}

	t.Log("a pod whose Sandbox records another session cannot move the name at a copy that moves")
	status, answer := newLiveBroker(s.brokers[0].Addr, proofKey(t)).exchange(t, personForm(s.personPod(t, elsewhereName), refused.name))
	requireHandoverRefusal(t, status, answer)
	s.requireKept(t, refused, s.brokers[0])

	t.Log("a copy that moves nothing refuses an attested pod the legacy account's name")
	rolledBackPod := s.personPod(t, rolledBack.name)
	for _, other := range s.unmoving {
		if status, answer := newLiveBroker(other.Addr, proofKey(t)).exchange(t, personForm(rolledBackPod, "ses_free_at_"+other.name)); status != http.StatusOK || answer["access_token"] == nil {
			t.Fatalf("the person's pod's trade for a free name at the copy %s = %d %v, want 200 with a token: the copy must take the pod for its refusal below to be about the name", other.name, status, answer["error"])
		}
		status, answer := newLiveBroker(other.Addr, proofKey(t)).exchange(t, personForm(rolledBackPod, rolledBack.name))
		requireHandoverRefusal(t, status, answer)
		s.requireKept(t, rolledBack, other.brokerProcess)
	}

	t.Log("the person's attested pod moves the name, and each connection of the legacy token is cut")
	destination := pathSession{pathStand: s.pathStand, name: moved.name, proof: proofKey(t)}
	movingPod := s.personPod(t, moved.name)
	var moverToken string
	s.requireCut(t, "token", "session_moved", func() {
		moverToken, _, _ = destination.tokenFor(t, s.brokers[1], personForm(movingPod, moved.name))
		s.requireActive(t, s.brokers[0], token, false, "the legacy token of "+moved.name+" once the name moved")
		if ends := s.endsOf(t, moved.name); ends == 0 {
			t.Errorf("the move of %s left no ended right of the legacy token and no cut of it", moved.name)
		}
	}, []rightSession{own, copied}, beside, unrelated, refused, rolledBack)
	s.requireHolder(t, moved.name, movePersonHolder)
	for _, other := range append(slices.Clone(s.brokers), s.apart) {
		s.requireActive(t, other, token, false, "the legacy token of "+moved.name)
	}

	t.Log("the person's pod signs in as the session once a look finds no connection of the legacy list, and mail flows to and from it")
	s.requireActive(t, s.brokers[0], moverToken, true, "the person's pod's token of "+moved.name)
	s.requireMail(t, destination, s.signsInOnceLooked(t, destination, s.hubs[2].URL(), moverToken))

	t.Log("the legacy account's other names keep their tokens")
	for _, kept := range []rightSession{beside, refused, rolledBack} {
		s.requireActive(t, s.brokers[1], kept.token, true, "the legacy token of "+kept.name)
	}
	for _, kept := range []rightSession{refused, rolledBack} {
		if ends := s.endsOf(t, kept.name); ends != 0 {
			t.Errorf("%d ended rights or cuts name a token of %s, whose move was refused; want none", ends, kept.name)
		}
	}

	t.Log("a copy that moves nothing does not undo the move")
	for _, other := range s.unmoving {
		status, answer := newLiveBroker(other.Addr, moved.proof).exchange(t, s.legacyForm(t, moved.name))
		requireHandoverRefusal(t, status, answer)
		s.requireActive(t, other.brokerProcess, token, false, "the legacy token of "+moved.name+" at the copy "+other.name)
	}
	s.requireHolder(t, moved.name, movePersonHolder)

	t.Log("the pod that the copies that move nothing refused moves the name at a copy that moves")
	status, answer = newLiveBroker(s.brokers[0].Addr, proofKey(t)).exchange(t, personForm(rolledBackPod, rolledBack.name))
	requireHandoverToken(t, status, answer)
	s.requireHolder(t, rolledBack.name, movePersonHolder)
	s.requireActive(t, s.brokers[1], rolledBack.token, false, "the legacy token of "+rolledBack.name+" once the name moved")
}

// legacyMoveStand is a rights stand whose copies move a name of the legacy account, listed as production
// lists it, to an attested person's pod, and two copies apart that move nothing: one without the setting,
// and one with only the old name of the setting, which the releases before the rename read.
type legacyMoveStand struct {
	*rightsStand
	legacy     *oidctest.Issuer
	legacyKey  *oidctest.Key
	pods       *podpersontest.Cluster
	registrar  string
	unmoving   []unmovingCopy
	personPods atomic.Int64
}

type unmovingCopy struct {
	*brokerProcess
	name string
}

// legacyMoveCopies is how the copies of a legacy move stand run: build makes them, and uncut has them cut no
// connection, as a stack without the cut runs them.
type legacyMoveCopies struct {
	build cmdtest.Command
	uncut bool
}

func newLegacyMoveStand(t *testing.T, copies legacyMoveCopies) *legacyMoveStand {
	t.Helper()
	s := &legacyMoveStand{legacy: oidctest.New(t), pods: podpersontest.New()}
	s.legacyKey = s.legacy.PublishKey(t, "legacy-key")
	google, api, directory := startFakeGoogle(t), s.pods.Serve(t, requesterMintedToken), startPodPersonDirectory(t)
	s.rightsStand = newRightsStandWith(t, copies.build, func(r *rightsStand) {
		if copies.uncut {
			r.withoutTheCut()
		}
		r.dispatch.SetMemberKind(personPodPerson, projectaccess.MemberFull)
		r.env = append(slices.Concat(r.env, google.env()),
			"BROKER_K8S_OIDC_ISSUER=central="+r.cluster.URL()+",legacy="+s.legacy.URL(),
			"BROKER_EXCHANGE_K8S_ISSUER=central,legacy",
			withEntry(r.env, "BROKER_EXCHANGE_ACCOUNTS", moveLegacyAccount+"====legacy"),
			withEntry(r.env, "BROKER_SERVICE_LOGINS", "move-fixture="+moveRegistrar),
			withEntry(r.env, "BROKER_POD_REGISTRARS", moveRegistrar+"="+moveLegacyAccount),
			"BROKER_SERVICES=move-fixture="+moveLegacyAccount,
			"BROKER_PERSON_ROSTER_GROUPS=engineering="+podPersonEngineering,
			"BROKER_PERSON_POD_ISSUER=central",
			"BROKER_PERSON_POD_API="+api,
			"BROKER_PERSON_POD_ACCOUNT="+podPersonClusterReader,
			"BROKER_PERSON_POD_ATTESTED_AFTER=engineering=2025-01-01T00:00:00Z",
			"BROKER_PERSON_DOMAIN=example.com",
			"BROKER_DIRECTORY_ACCOUNT="+podPersonGroupReader,
			"BROKER_DIRECTORY_URL="+directory,
			legacyMoveSetting+"="+moveLegacyAccount)
	})
	s.registrar = accountToken(t, s.cluster, s.key, moveRegistrar)
	unset := slices.DeleteFunc(s.envWithoutAHub(offersNative, startsOnNative, namesPrograms), func(setting string) bool {
		return strings.HasPrefix(setting, legacyMoveSetting+"=")
	})
	oldName := startBroker(t, brokerOptions{Binary: s.binary, Env: append(slices.Clone(unset), removedMoveSetting+"="+moveLegacyAccount)})
	oldName.AwaitRecord(t, "broker: a removed setting is set, and the broker ignores it", map[string]any{"setting": removedMoveSetting})
	s.unmoving = []unmovingCopy{
		{brokerProcess: startBroker(t, brokerOptions{Binary: s.binary, Env: unset}), name: "without-the-setting"},
		{brokerProcess: oldName, name: "with-the-old-name-alone"},
	}
	return s
}

// withEntry is the setting name of env, the last one env holds, with entry added to its entries.
func withEntry(env []string, name, entry string) string {
	for _, setting := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(setting, name+"="); ok {
			return name + "=" + strings.TrimSpace(value+" "+entry)
		}
	}
	return name + "=" + entry
}

func legacyPodUID(session string) string { return "legacy-pod-of-" + session }

func (s *legacyMoveStand) legacyForm(t *testing.T, session string) url.Values {
	t.Helper()
	return with(exchangeForm(mintPodToken(t, s.legacy, s.legacyKey, moveLegacyAccount, exchangeAudience, legacyPodUID(session)), session), oauthwire.FormPaths, "legacy native")
}

// legacyName is a name that a pod of the legacy account registers and trades under, and its token.
func (s *legacyMoveStand) legacyName(t *testing.T, session string) (pathSession, string) {
	t.Helper()
	p := pathSession{pathStand: s.pathStand, name: session, account: moveLegacyAccount, proof: proofKey(t)}
	newLiveBroker(s.brokers[0].Addr, p.proof).registered(t, mintPodToken(t, s.legacy, s.legacyKey, moveLegacyAccount, enrolmentAudience, legacyPodUID(session)), session, s.registrar)
	token, _, _ := p.tokenFor(t, s.brokers[0], s.legacyForm(t, session))
	return p, token
}

func (s *legacyMoveStand) legacyEnters(t *testing.T, session string) rightSession {
	t.Helper()
	p, token := s.legacyName(t, session)
	return s.enter(t, p, token)
}

func (s *legacyMoveStand) enterAt(t *testing.T, p pathSession, token string, hub *testnats.HubProcess, websocket bool) rightSession {
	t.Helper()
	at := rightSession{pathSession: p, server: hub.Name(), url: hub.URL(), token: token, since: time.Now()}
	if websocket {
		at.url = hub.WebSocketURL()
	}
	at.conn = s.in(t, p, at.url, token)
	return at
}

// personPod is the pod token of an attested pod of the person, whose Sandbox records the session recorded.
func (s *legacyMoveStand) personPod(t *testing.T, recorded string) string {
	t.Helper()
	number := s.personPods.Add(1)
	pod, uid := fmt.Sprintf("person-pod-%d", number), fmt.Sprintf("person-pod-uid-%d", number)
	box := fmt.Sprintf("person-box-%d", number)
	token := mintNamedPodToken(t, s.cluster, s.key, podPersonAccount, exchangeAudience, uid, pod)
	s.pods.AddPod(token, podPersonAccount, "engineering", pod, uid, podpersontest.Owned("ada"), exchangeAudience)
	s.pods.ControlledBy("engineering", pod, box, box+"-uid", time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC))
	s.pods.RecordSession("engineering", box, recorded)
	return token
}

func personForm(podToken, session string) url.Values {
	return with(exchangeForm(podToken, session), oauthwire.FormPaths, "legacy native")
}

func (s *legacyMoveStand) requireHolder(t *testing.T, session, want string) {
	t.Helper()
	var holders []string
	var live bool
	if err := s.db.QueryRow(t.Context(), `select coalesce(array_agg(principal), '{}'), coalesce(bool_and(expires_at > now()), false)
		from oauth_session_bindings where session = $1`, session).Scan(&holders, &live); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(holders, []string{want}) || !live {
		t.Fatalf("the name %s is bound to %v (live %t), want to %s alone, live", session, holders, live, want)
	}
}

func (s *legacyMoveStand) requireActive(t *testing.T, broker *brokerProcess, token string, want bool, whose string) {
	t.Helper()
	status, answer := newPlainBroker(broker.Addr).introspect(t, token, s.apiToken)
	if status != http.StatusOK || answer["active"] != want {
		t.Errorf("the introspection of %s at %s = %d active %v, want 200 active %t", whose, broker.Addr, status, answer["active"], want)
	}
}

// requireKept is the legacy account's hold of a name whose move was refused: it alone holds the name, its
// token is live, its connection signs in still, and it trades under the name again at broker.
func (s *legacyMoveStand) requireKept(t *testing.T, kept rightSession, broker *brokerProcess) {
	t.Helper()
	s.requireHolder(t, kept.name, moveLegacyHolder)
	s.requireActive(t, broker, kept.token, true, "the legacy token of "+kept.name)
	s.requireStays(t, kept.conn, kept.since, kept.name)
	kept.tokenFor(t, broker, s.legacyForm(t, kept.name))
	s.requireHolder(t, kept.name, moveLegacyHolder)
}

// endsOf counts the ended rights and the cuts of the tokens under session. A copy that cuts moves each ended
// right to a cut, so a right that ended shows in one of the two.
func (s *legacyMoveStand) endsOf(t *testing.T, session string) int64 {
	t.Helper()
	return valueOf[int64](t, s.cutStand, `with records as (
			select request_id from oauth_access_tokens where request #>> '{session,extra,session}' = $1
			union select request_id from oauth_narrowed_access_tokens where request #>> '{session,extra,session}' = $1)
		select (select count(*) from ended_rights where kind = 'token' and record in (select request_id from records))
			+ (select count(*) from nats_cuts where kind = 'token' and record in (select request_id from records))`, session)
}

// signsInOnceLooked signs p in with token as a program does: it tries again after each refusal. The legacy
// connections held the session's list on the native path, whose access and identity are not the person's,
// and the hub lets another list in only once a look finds no connection of the session at any server
// (TestRestartedProgramChangesListAfterAbsentLook).
func (s *legacyMoveStand) signsInOnceLooked(t *testing.T, p pathSession, url, token string) *nats.Conn {
	t.Helper()
	began := time.Now()
	var in *nats.Conn
	var tried time.Time
	testwait.WithinPolling(t, otherListIsInWithin, 20*time.Millisecond, p.name+" to be let in with its token", func() bool {
		if time.Since(tried) < aRefusedProgramsPause {
			return false
		}
		tried = time.Now()
		conn, err := p.signInAt(url, token)
		if err != nil && !s.wasRefused(err) {
			t.Fatalf("the sign-in of %s ended with %v, want in or refused", p.name, err)
		}
		in = conn
		return err == nil
	})
	t.Cleanup(in.Close)
	t.Logf("%s is in with its token %s after its first try", p.name, time.Since(began).Round(time.Millisecond))
	return in
}

// subjectsOf is where mail to a connection of p goes and where mail from it comes from, on the path that the
// hub gives conn.
func (s *legacyMoveStand) subjectsOf(t *testing.T, p pathSession, conn *nats.Conn) (to, from string) {
	t.Helper()
	path, err := p.pathOf(conn)
	t.Logf("%s is on the %s path at the hub", p.name, path)
	switch {
	case err != nil:
		t.Fatalf("the path of %s at the hub: %v", p.name, err)
	case path == "native":
		return p.nativeSubjects(t, conn)
	case path == "legacy":
		return relaywire.DeliverSubject(p.name), contracts.AgentStreamFramesSubject(p.name)
	}
	t.Fatalf("%s has the rights of no path at the hub", p.name)
	return "", ""
}

func (s *legacyMoveStand) requireMail(t *testing.T, p pathSession, conn *nats.Conn) {
	t.Helper()
	to, from := s.subjectsOf(t, p, conn)
	sessionMail{
		to:   startMail(t, "the first mail to "+p.name, to, s.outsider, conn),
		from: startMail(t, "the first mail from "+p.name, from, conn, s.outsider),
	}.requireFlows(t, p.name)
}
