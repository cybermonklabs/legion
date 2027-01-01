package proxy

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOpenCallsOfAnEndedPodClose(t *testing.T) {
	const endingPod, otherPod = "ending-pod", "other-pod"
	m := newSlackMachine(t, slackName, nil, nil)
	r, streams, registry := newLossRig(t, m.Machine, m)
	streamIn := func(pod, person string) openCall {
		holder := m.session(t, person, slackName, []string{}...)
		if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set kind = 'pod', runtime_id = $1 where operator = $2`, pod, person); err != nil {
			t.Fatal(err)
		}
		return openStream(t, r.client(holder), streams, "the stream of "+pod, "https://"+boundHost+streamPrefix+pod, "Authorization", "Bearer "+holder)
	}
	ending, other := []openCall{streamIn(endingPod, slackPerson)}, []openCall{streamIn(otherPod, slackInsider)}
	awaitCalls(t, registry, 2)
	r.watchTick(t)
	next := m.clock.Now().Add(watchInterval)
	awaitWatchesArmed(t, r, next)
	carries(t, "before the end", append(ending, other...))

	service, err := enroll.New(&enroll.Service{Store: m.Store}, requests.PendingEnder{})
	if err != nil {
		t.Fatal(err)
	}
	m.clock.Advance(revokedAfterRead)
	stored := m.clock.Now()
	if err := pgx.BeginTxFunc(t.Context(), m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		ended, err := service.EndService(t.Context(), tx, serviceends.End{Kind: serviceends.KindPod, Record: endingPod, Reason: "its token leaked", By: "operator@example.com"})
		if err == nil && ended.Enrollments != 1 {
			t.Errorf("the end of the pod ended %d enrollments, want 1", ended.Enrollments)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m.clock.Set(next)
	allEnd(t, "at the watch's reading after the end of its pod", ending)
	if took := m.clock.Now().Sub(stored); took > carriedCloseBound-carriedReadBudget {
		t.Errorf("the stream ended %s after the end of its pod on the proxy's clock, want %s at most", took, carriedCloseBound-carriedReadBudget)
	}
	awaitCalls(t, registry, 1)
	awaitWatchesArmed(t, r, next.Add(watchInterval))
	carries(t, "after the end of the other pod", other)
}

func TestNoAirlockPasswordOutlivesTheEndOfItsAccount(t *testing.T) {
	const account = "machine@example-project.iam.gserviceaccount.com"
	m := newSlackMachine(t, slackName, nil, nil)
	r, streams, registry := newLossRig(t, m.Machine, m)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := m.Store.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	grantOf := func(password string) requests.AirlockConnection {
		t.Helper()
		connection, err := m.AirlockConnection(t.Context(), password)
		if err != nil {
			t.Fatalf("read the grant of a password: %v", err)
		}
		return connection
	}
	sessionOfTheAccount := func() (string, requests.AirlockConnection) {
		t.Helper()
		password := m.session(t, slackPerson, slackName, []string{}...)
		held := grantOf(password)
		exec(`update launcher_credentials set operator = null, service = 'example-fleet', subject = $2, expires_at = now() + interval '30 minutes'
			where id = (select launcher_credential_id from enrollments where id = $1)`,
			held.EnrollmentID, google.MachineSubject(google.Identity{Account: account}, held.EnrollmentID))
		exec(`update enrollments set session_id = 'session-of-' || id, carry_principal = 'account:' || $2::text where id = $1`, held.EnrollmentID, account)
		return password, held
	}
	enrolledAnew := func(held requests.AirlockConnection) string {
		t.Helper()
		again, _ := enrolSession(t, m.Store, slackPerson, []string{})
		exec(`with moved as (update grants set enrollment_id = $2 where enrollment_id = $1)
			update requests set enrollment_id = $2 where enrollment_id = $1`, held.EnrollmentID, again)
		release, err := m.Values(t.Context(), held.GrantID, again, requests.ReleaseCall{})
		if err != nil || release.Airlock == nil {
			t.Fatalf("the release of the session that enrolled anew = %+v, %v; want its secret behind the airlock", release, err)
		}
		return release.Airlock.ProxyPassword
	}
	streamWith := func(what, password string) []openCall {
		return []openCall{openStream(t, r.client(password), streams, "the stream of "+what, "https://"+boundHost+streamPrefix+what, "Authorization", "Bearer "+password)}
	}

	password, held := sessionOfTheAccount()
	dormantPassword, dormant := sessionOfTheAccount()
	exec(`update enrollments set revoked_at = now(), dormant_since = now() where id = $1`, dormant.EnrollmentID)
	ending, other := streamWith("the-ended-account", password), streamWith("a-person", m.session(t, slackInsider, slackName, []string{}...))
	awaitCalls(t, registry, 2)
	r.watchTick(t)
	next := m.clock.Now().Add(watchInterval)
	awaitWatchesArmed(t, r, next)
	carries(t, "before the end", append(ending, other...))

	fleets, err := google.New(google.Config{Machines: []google.GoogleEntry{{Account: account, Service: "example-fleet"}}})
	if err != nil {
		t.Fatal(err)
	}
	subjects, err := identity.NewRegistry([]identity.Provider{fleets}, nil)
	if err != nil {
		t.Fatal(err)
	}
	service, err := enroll.New(&enroll.Service{Store: m.Store, Subjects: subjects}, requests.PendingEnder{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginTxFunc(t.Context(), m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		ended, err := service.EndService(t.Context(), tx, serviceends.End{Kind: serviceends.KindAccount, Record: account, Reason: "its token leaked", By: "operator@example.com"})
		if err == nil && ended.Enrollments != 1 {
			t.Errorf("the end of the account ended %d enrollments, want 1", ended.Enrollments)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for _, session := range []struct {
		what, before string
		held         requests.AirlockConnection
	}{{"the ended session", password, held}, {"the session that was dormant at the end", dormantPassword, dormant}} {
		after := enrolledAnew(session.held)
		if _, err := m.AirlockConnection(t.Context(), session.before); !errors.Is(err, requests.ErrGrantNotLive) {
			t.Errorf("%s has enrolled anew, and its password from before the end is answered %v; want %v", session.what, err, requests.ErrGrantNotLive)
		}
		if after == session.before {
			t.Errorf("%s has enrolled anew, and its release gives the password from before the end", session.what)
		}
		if got := grantOf(after); got.GrantID != session.held.GrantID {
			t.Errorf("the new password of %s opens the grant %s, want %s", session.what, got.GrantID, session.held.GrantID)
		}
	}
	m.clock.Set(next)
	allEnd(t, "at the watch's reading after the end of its account, although its session has enrolled anew", ending)
	awaitCalls(t, registry, 1)
	awaitWatchesArmed(t, r, next.Add(watchInterval))
	carries(t, "after the end of the account", other)
}

func TestACallIsHeldToTheGrantAsItsOwnEnrollmentHoldsIt(t *testing.T) {
	const anew = placeholder.Prefix + "anewanewanewanewanewanewanewan02"
	for _, row := range []struct {
		name  string
		joins []string
	}{
		{"a call from before the end that joins after the new session's", []string{anew, workerPlaceholder}},
		{"a call from before the end that joined first", []string{workerPlaceholder, anew}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _, _ := newCarriedRig(t, testRules())
			fake, ended := r.fake(t), map[string]chan *cutCall{}
			moved := testConnection()
			moved.EnrollmentID = "enrollment-anew"
			r.grants.setConnection(anew, moved)
			held := map[string]requests.AirlockConnection{workerPlaceholder: testConnection(), anew: moved}
			for _, password := range row.joins {
				end := make(chan *cutCall, 1)
				ended[password] = end
				standingCall(t, r, password, held[password], fake.Now(), func(why *cutCall) { end <- why })
			}
			r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
			for range 2 {
				r.watchTick(t)
				awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))
			}
			select {
			case why := <-ended[anew]:
				t.Errorf("the call of the session that has enrolled anew was ended with the old one: %s", why.why)
			default:
			}
			testwait.Receive(t, "the call from before the end to end", ended[workerPlaceholder])
		})
	}
}
