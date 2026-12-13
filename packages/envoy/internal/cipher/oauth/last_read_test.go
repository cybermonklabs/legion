package oauth_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// outage is a stand-in Dispatch (projectaccesstest) that a gate fixture's broker reads through the
// real client, as cmd/cipherd builds it where BROKER_PROJECT_ACCESS_URL is set: the client keeps
// what it reads in the fixture's own database (project_standing, person_member_kind) and reads the
// time from the wall clock moved by shift, so a test takes the client past CacheTTL or
// KeptAnswerTTL; or, once a test pins it, from that one fixed moment, which no wall time moves.
type outage struct {
	dispatch *projectaccesstest.Server
	shift    atomic.Int64
	pinned   atomic.Pointer[time.Time]
}

// newOutageFixture is a gate fixture (newGateFixture) over a stand-in Dispatch holding rows and
// people, which answers until the test calls SetDown.
func newOutageFixture(t *testing.T, rows map[string]projectaccesstest.Row, people map[string]string) (*signInFixture, *outage) {
	t.Helper()
	o := &outage{dispatch: projectaccesstest.NewServer(t, rows, people)}
	client := o.client()
	f := newGateFixture(t, func(c *oauth.Config) { c.Exchange.Projects = client })
	client.Keep(&store.Store{Pool: f.pool}, nil, nil)
	return f, o
}

// client is a new client of the stand-in, which has read nothing yet and reads the moved clock.
func (o *outage) client() *projectaccess.Client {
	client := projectaccess.New(o.dispatch.URL, o.dispatch.Account, nil)
	client.UseClock(func() time.Time {
		if at := o.pinned.Load(); at != nil {
			return *at
		}
		return time.Now().Add(time.Duration(o.shift.Load()))
	})
	return client
}

// at moves the clients' clock to the wall clock plus d.
func (o *outage) at(d time.Duration) { o.shift.Store(int64(d)) }

// pin stops the clients' clock at the moment at, whatever wall time passes.
func (o *outage) pin(at time.Time) { o.pinned.Store(&at) }

// replica is a second broker process on f's database, as a restart of the pod or a second replica
// of the Deployment is: the same identities and settings and the same stand-in Dispatch, read
// through a client of its own that has read nothing yet and keeps what it reads in the same
// database, so what f's process kept there is all it could know of a project.
func (o *outage) replica(t *testing.T, f *signInFixture) *signInFixture {
	t.Helper()
	client := o.client()
	r := &signInFixture{googleIssuer: f.googleIssuer, googleKey: f.googleKey, issuer: f.issuer, revoked: map[string]bool{}, moved: map[string]bool{},
		otherAccount: map[string]bool{}, replaced: map[string]bool{}}
	inner := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		c.Exchange.MachineCredentials = recordCredential
		c.Exchange.PersonSignIns = r.record
		gateSettings(t, c)
		c.Exchange.Projects = client
	})
	client.Keep(&store.Store{Pool: inner.pool}, nil, nil)
	exchanged := *f.exchangeFixture
	exchanged.fixture = inner
	r.exchangeFixture = &exchanged
	return r
}

// outsideCount is the broker's count of ACME's live outside tokens.
func outsideCount(t *testing.T, f *signInFixture) int {
	t.Helper()
	live, err := (&store.Store{Pool: f.pool}).LiveOutsideTokens(context.Background(), project)
	if err != nil {
		t.Fatalf("count %s's live outside tokens: %v", project, err)
	}
	return live.Live
}

// requireUnavailable fails t unless answer is temporarily_unavailable with no token. The case's
// setup says which read could not be answered; the refusal's words are not held.
func requireUnavailable(t *testing.T, answer gateAnswer, why string) {
	t.Helper()
	if answer.code != "temporarily_unavailable" || answer.token != "" {
		t.Fatalf("%s: answered %q %q (token %t), want temporarily_unavailable and no token", why, answer.code, answer.description, answer.token != "")
	}
}

// publicACME is ACME as a public project of the stand-in.
var publicACME = map[string]projectaccesstest.Row{project: {Visibility: "public", Owner: person}}

// TestTheBrokerTradesByTheStateItReadLast holds R1's last read: while Dispatch cannot be asked, the
// broker trades by the answer this process read last for a project, however old, and refuses
// temporarily_unavailable before its first read of the project since it started.
//
//   - lastReadPublicDuringOutage: ACME read public, then Dispatch cut off; two hours later a trade of
//     an account entry of the public placement and one of a named workflow entry, whose person this
//     process read, each ask Dispatch, mint from the last read, and are counted as outside tokens.
//   - lastReadClosingDuringOutage: ACME read closing, then Dispatch cut off; two hours later the
//     outside trade is refused invalid_target naming ACME and the daemon's mints.
//   - noReadSinceStart: ACME read public by a first process, which keeps the answer in
//     project_standing; Dispatch cut off and a second process started on the same database; that
//     process refuses temporarily_unavailable an outside identity's trade, the daemon's, a
//     private-placement account's and the mint of a results token whose grant the first made.
func TestTheBrokerTradesByTheStateItReadLast(t *testing.T) {
	t.Parallel()
	t.Run("lastReadPublicDuringOutage", func(t *testing.T) {
		f, o := newOutageFixture(t, publicACME, map[string]string{person: projectaccess.MemberFull})
		names := []string{"podEntry", "workflowEntry"}
		trades := make([]func(*testing.T) gateAnswer, len(names))
		for i, name := range names {
			trades[i] = kindNamed(t, name).start(t, f)
			requireMinted(t, f, trades[i](t), []string{project}, "", name+" while Dispatch answers ACME public")
		}
		o.dispatch.SetDown(true)
		o.at(2 * time.Hour)
		before, calls := outsideCount(t, f), o.dispatch.Calls()
		for i, trade := range trades {
			requireMinted(t, f, trade(t), []string{project}, "", names[i]+" two hours into the outage")
		}
		if o.dispatch.Calls() == calls {
			t.Fatal("the trades during the outage asked Dispatch nothing, want each to ask and be answered from the last read")
		}
		if got := outsideCount(t, f); got != before+len(trades) {
			t.Fatalf("the count of %s's outside tokens is %d after the outage's trades, want %d: each token minted from the last read is counted", project, got, before+len(trades))
		}
	})

	t.Run("lastReadClosingDuringOutage", func(t *testing.T) {
		f, o := newOutageFixture(t, map[string]projectaccesstest.Row{project: {Visibility: "public", Owner: person, ClosedToDeveloperBoxes: true}},
			map[string]string{person: projectaccess.MemberFull})
		outside, daemon := kindNamed(t, "podEntry").start(t, f), kindNamed(t, "daemon").start(t, f)
		requireClosedRefusal(t, outside(t), "the outside trade while Dispatch answers ACME closing")
		requireMinted(t, f, daemon(t), []string{project}, project, "the daemon's trade while Dispatch answers ACME closing")
		o.dispatch.SetDown(true)
		o.at(2 * time.Hour)
		calls := o.dispatch.Calls()
		requireClosedRefusal(t, outside(t), "the outside trade two hours into the outage, ACME last read closing")
		requireMinted(t, f, daemon(t), []string{project}, project, "the daemon's trade two hours into the outage, ACME last read closing")
		if o.dispatch.Calls() == calls {
			t.Fatal("the trades during the outage asked Dispatch nothing, want each to ask and be answered from the last read")
		}
	})

	t.Run("noReadSinceStart", func(t *testing.T) {
		f, o := newOutageFixture(t, publicACME, map[string]string{person: projectaccess.MemberFull})
		requireMinted(t, f, kindNamed(t, "workflowEntry").start(t, f)(t), []string{project}, "", "the first process's trade while Dispatch answers ACME public")
		grant := f.grantOf(t, f.exchanged(t, askingForThePlaceholder(f.resultRunForm(t, "7")), newKey(t)))
		var kept int
		if err := f.pool.QueryRow(context.Background(), `select count(*) from project_standing where project = $1 and visibility = 'public'`, project).Scan(&kept); err != nil {
			t.Fatalf("read project_standing: %v", err)
		}
		if kept == 0 {
			t.Fatalf("project_standing keeps no public answer of %s after the first process read it, want the kept answer this case rests on", project)
		}
		// Exercise the shared rig's Replica too: its provider and hold gate must read a new
		// client, not the process memory captured in the first rig's provider options.
		const replicaDaemon = "system:serviceaccount:example-ns:replica-daemon"
		rig := ciphertest.NewRig(t,
			ciphertest.WithAdditionalExchangeAccounts(replicaDaemon+"="+project+"="+ciphertest.ExchangePerson+"="+oauthwire.LegionDaemonSessionPrefix+project),
			ciphertest.WithDispatchAccess(o.dispatch.URL, o.dispatch.Account, nil))
		o.dispatch.SetMemberKind(rig.Operator, projectaccess.MemberFull)
		daemonToken := rig.MintSubjectToken(t, replicaDaemon, "replica-daemon")
		first := &fixture{url: rig.URL}
		key := newKey(t)
		status, _, body := first.post(t, "/v1/oauth/token", exchangeForm(daemonToken, oauthwire.SubjectTokenTypeKubernetes, ""), key)
		if status != http.StatusOK {
			t.Fatalf("the rig's daemon trade before the outage = %d %v, want a token", status, body)
		}
		o.dispatch.SetDown(true)
		replica := &fixture{url: rig.Replica(t)}
		status, _, body = replica.post(t, "/v1/oauth/token", exchangeForm(daemonToken, oauthwire.SubjectTokenTypeKubernetes, ""), key)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("the rig replica's daemon trade during the outage = %d %v, want 503", status, body)
		}
		requireUnavailable(t, answerOf(status, body), "the rig replica's first project read")
		r := o.replica(t, f)
		for _, name := range []string{"podEntry", "daemon", "privatePlacement"} {
			requireUnavailable(t, kindNamed(t, name).start(t, r)(t), name+"'s trade on a process that has read no answer of ACME since it started")
		}
		requireUnavailable(t, mintedAnswer(r.provider.MintGrantToken(context.Background(), grant, thumbprint(t, newKey(t)))),
			"the results token's mint on a process that has read no answer of ACME since it started")
	})
}

// TestTheApproversMemberKindIsCheckedAsOnMainThroughAnOutage holds spec v13's R1, which keeps main's
// rule of the approver's member kind (approverKind) through an outage, ACME last read public:
//
//   - keptFullMemberWithinTheHour: a machine login's and a Dispatch sign-in's trade, whose approver
//     Dispatch last answered a full member, mint half an hour into the outage;
//   - keptFullMemberAfterTheHour: the same trades are refused temporarily_unavailable once the kept
//     answer is older than projectaccess.KeptAnswerTTL, though the project's last read stays public;
//   - restrictedApprover: the same trades of an approver Dispatch last answered restricted are
//     refused temporarily_unavailable ten minutes into the outage, and so is the trade of a machine
//     login whose approver Dispatch was never asked about, naming no project.
func TestTheApproversMemberKindIsCheckedAsOnMainThroughAnOutage(t *testing.T) {
	t.Parallel()
	approverTrades := func(t *testing.T, f *signInFixture) map[string]func(*testing.T) gateAnswer {
		trades := map[string]func(*testing.T) gateAnswer{}
		for _, name := range []string{"machineLogin", "dispatchSignIn"} {
			trade := kindNamed(t, name).start(t, f)
			requireMinted(t, f, trade(t), []string{project}, "", name+" while Dispatch answers")
			trades[name] = trade
		}
		return trades
	}

	t.Run("keptFullMemberWithinTheHour", func(t *testing.T) {
		f, o := newOutageFixture(t, publicACME, map[string]string{person: projectaccess.MemberFull})
		trades := approverTrades(t, f)
		o.dispatch.SetDown(true)
		o.at(30 * time.Minute)
		for name, trade := range trades {
			requireMinted(t, f, trade(t), []string{project}, "", name+" half an hour into the outage, its approver kept a full member")
		}
	})

	t.Run("keptFullMemberAfterTheHour", func(t *testing.T) {
		f, o := newOutageFixture(t, publicACME, map[string]string{person: projectaccess.MemberFull})
		trades := approverTrades(t, f)
		o.dispatch.SetDown(true)
		o.at(projectaccess.KeptAnswerTTL + time.Minute)
		for name, trade := range trades {
			requireUnavailable(t, trade(t), name+" once its approver's kept answer is older than KeptAnswerTTL, ACME's last read still public")
		}
	})

	t.Run("restrictedApprover", func(t *testing.T) {
		f, o := newOutageFixture(t, map[string]projectaccesstest.Row{project: {Visibility: "public", Owner: otherPerson, Listed: []string{person}}},
			map[string]string{person: projectaccess.MemberRestricted})
		trades := approverTrades(t, f)
		o.dispatch.SetDown(true)
		o.at(10 * time.Minute)
		for name, trade := range trades {
			requireUnavailable(t, trade(t), name+" of an approver kept restricted, ACME's last read still public")
		}
		key := newKey(t)
		unasked := f.devBoxToken(t, key, otherPerson)
		requireUnavailable(t, answerOf(f.exchange(t, exchangeForm(unasked, oauthwire.SubjectTokenTypeAccessToken, "erin-devbox-gate"), key)),
			"a machine login naming no project, whose approver Dispatch was never asked about")
	})
}

// TestTheFenceRefusesAMintOnAnEarlierAnswer holds the broker's fence (store.Store.FenceClosing):
// a trade of an outside identity that rests on a public answer read before the fence was written
// is refused invalid_target naming ACME and stores nothing; the daemon's trade after the fence
// mints; and an outside trade on a public answer asked after the fence mints. The client's clock is
// pinned to times read off the database, so no wall time that passes changes the order: first a
// second before the database's own time read ahead of the trades, which every answer before the
// refusal is asked at and which the fence written later is after; then the fence's own FencedAt
// plus CacheTTL, at which the cached answer has aged and the fresh public answer is asked after
// the fence.
func TestTheFenceRefusesAMintOnAnEarlierAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, o := newOutageFixture(t, publicACME, map[string]string{person: projectaccess.MemberFull})
	var databaseNow time.Time
	if err := f.pool.QueryRow(ctx, `select statement_timestamp()`).Scan(&databaseNow); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	beforeFence := databaseNow.Add(-time.Second)
	o.pin(beforeFence)
	outside, daemon := kindNamed(t, "podEntry").start(t, f), kindNamed(t, "daemon").start(t, f)
	requireMinted(t, f, outside(t), []string{project}, "", "the outside trade before the fence")
	requireMinted(t, f, daemon(t), []string{project}, project, "the daemon's trade before the fence")
	fence, err := (&store.Store{Pool: f.pool}).FenceClosing(ctx, project, databaseNow.UTC().Truncate(time.Microsecond))
	if err != nil {
		t.Fatalf("fence %s: %v", project, err)
	}
	if !beforeFence.Before(fence.FencedAt) {
		t.Fatalf("the fence was written at %s, not after the answers asked at %s: the database's clock went back", fence.FencedAt, beforeFence)
	}

	// ACME stays public in Dispatch and in the answer the trade rests on, so the fence alone refuses.
	before := f.tokenRows(t)
	requireClosedRefusal(t, outside(t), "the outside trade on the public answer read before the fence")
	if after := f.tokenRows(t); after != before {
		t.Fatalf("token rows after the fenced trade = %d, want %d", after, before)
	}
	requireMinted(t, f, daemon(t), []string{project}, project, "the daemon's trade after the fence")

	o.pin(fence.FencedAt.Add(projectaccess.CacheTTL))
	requireMinted(t, f, outside(t), []string{project}, "", "the outside trade on a public answer asked after the fence")
}
