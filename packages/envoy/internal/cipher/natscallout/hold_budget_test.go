//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

type holdDecisionClock struct{ *clocktest.Fake }

func (c holdDecisionClock) WithDeadline(parent context.Context, at time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := c.Fake.WithDeadline(parent, at)
	return holdDecisionContext{Context: ctx, at: at}, cancel
}

type holdDecisionContext struct {
	context.Context
	at time.Time
}

func (c holdDecisionContext) Deadline() (time.Time, bool) { return c.at, true }

func personAnswerStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := testwait.Context(t)
	st, err := store.Open(ctx, calloutFixtureURL(t))
	require.NoError(t, err)
	t.Cleanup(st.Close)
	_, err = st.Pool.Exec(ctx, `create schema `+calloutFixtureSchema+`
		create table person_standing (
			person text primary key check (person <> '' and person = btrim(person) and person !~ '[A-Z]'),
			held boolean not null,
			answered_at timestamptz not null,
			not_held_until timestamptz
		)
		create table person_member_kind (
			person text primary key check (person <> '' and person = btrim(person) and person !~ '[A-Z]'),
			member_kind text,
			as_of timestamptz not null
		)
		create table access_counts (
			kind text not null,
			name text not null,
			count bigint not null,
			primary key (kind, name)
		)`)
	require.NoError(t, err, "create the Dispatch person answer fixture tables")
	return st
}

func TestATimestampOnlyDispatchRollbackPreservesTheNewBrokersSavedHold(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := personAnswerStore(t)
	const person = "held@example.com"
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	heldAt := readAt.Add(-time.Minute)
	heldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","member_kind_as_of":%[2]q,"as_of":%[2]q,"held":true}`,
			person, heldAt.Format(time.RFC3339Nano))
	}))
	t.Cleanup(heldServer.Close)
	client := keptBy(st, heldServer.URL)
	require.Equal(t, hold.Held, hold.New(hold.Config{Access: client}).Decide(ctx, person).Kind)
	require.NoError(t, client.AwaitKept(ctx))
	prior, found, err := st.PersonStanding(ctx, person)
	require.NoError(t, err)
	require.True(t, found && prior.Held && prior.AsOf.Equal(heldAt), "live hold was not saved: %+v", prior)
	heldServer.Close()

	rolledBack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","member_kind_as_of":%[2]q,"as_of":%[2]q}`,
			person, readAt.Format(time.RFC3339Nano))
	}))
	t.Cleanup(rolledBack.Close)
	client = keptBy(st, rolledBack.URL)
	kind, err := client.MemberKind(ctx, person)
	require.NoError(t, err)
	require.Equal(t, projectaccess.MemberFull, kind)
	require.NoError(t, client.AwaitKept(ctx))
	member, found, err := st.KeptMemberKind(ctx, person)
	require.NoError(t, err)
	require.True(t, found && member.Kind == projectaccess.MemberFull && member.AsOf.Equal(readAt),
		"timestamp-only reply did not update the member kind: %+v", member)
	rolledBack.Close()

	restarted := keptBy(st, rolledBack.URL)
	verdict := hold.New(hold.Config{Access: restarted}).Decide(ctx, person)
	require.Equal(t, hold.Held, verdict.Kind, "after rollback and outage, hold decision = %+v", verdict)
	standing, found, err := st.PersonStanding(ctx, person)
	require.NoError(t, err)
	require.True(t, found && standing.Held && standing.AsOf.Equal(heldAt), "rollback changed the saved standing: %+v", standing)
}

func TestAHangingDispatchAdmitsAKeptNotHeldSessionWithinTheDecisionsBudget(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := personAnswerStore(t)
	served, held := newSession(t, "ses_kept_served", 15*time.Minute), newSession(t, "ses_kept_held", 15*time.Minute)
	served.answer.Person, held.answer.Person = "ada@example.com", "bob@example.com"

	now := time.Now()
	fake := clocktest.New(now)
	asOf := now.UTC().Add(-time.Minute).Truncate(time.Microsecond)
	for person, isHeld := range map[string]bool{served.answer.Person: false, held.answer.Person: true} {
		answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","member_kind_as_of":%[3]q,"held":%[2]t,"as_of":%[3]q}`, person, isHeld, asOf.Format(time.RFC3339Nano))
		}))
		client := keptBy(st, answering.URL)
		v := hold.New(hold.Config{Access: client}).Decide(ctx, person)
		answering.Close()
		want := hold.Served
		if isHeld {
			want = hold.Held
		}
		require.Equal(t, want, v.Kind, "Decide(%s) with Dispatch answering held %t: %v", person, isHeld, v.Err)
		require.NoError(t, client.AwaitKept(ctx))
		kept, found, err := st.PersonStanding(ctx, person)
		require.NoError(t, err, "read person_standing for %s", person)
		require.True(t, found && kept.Held == isHeld && kept.AsOf.Equal(asOf),
			"person_standing for %s = %+v (found %t), want held %t as of %v kept", person, kept, found, isHeld, asOf)
	}

	release := make(chan struct{})
	asks := make(chan struct{}, 2)
	hanging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asks <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(hanging.Close)
	t.Cleanup(func() { close(release) })
	gate := hold.New(hold.Config{Access: keptBy(st, hanging.URL), Clock: fake})
	base := introspector(served, held)
	introspect := func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		answer, err := base(ctx, token)
		if err != nil {
			return answer, err
		}
		return oauth.NATSHoldAnswer(answer, gate.DecideWaitingForAsk(ctx, answer.Person))
	}

	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	registry := metrics.New()
	service := startTuned(t, url, keys, Deps{Clock: holdDecisionClock{fake}, Introspect: introspect, Metrics: NewMetrics(registry)},
		Decide, replicaBudget(time.Second))
	t.Cleanup(func() { fake.Advance(time.Second) })

	servedResult := connectSessionInBackground(t, url, served)
	heldResult := connectSessionInBackground(t, url, held)
	for range 2 {
		testwait.Receive(t, "Dispatch to receive the decision's hold query", asks)
	}
	const askBudget = 100 * time.Millisecond
	require.Equal(t, 2, armedAt(fake, now.Add(askBudget)), "both Dispatch asks must stop with decision time left")
	fake.Advance(askBudget)
	servedErr := testwait.Receive(t, "the connect result for the session kept as not held", servedResult)
	heldErr := testwait.Receive(t, "the connect result for the session kept as held", heldResult)
	require.NoError(t, servedErr, "the hub refused a session whose person the broker keeps as not held, while Dispatch hangs")
	require.ErrorIs(t, heldErr, nats.ErrAuthorization, "the hub admitted a session whose person the broker keeps as held, while Dispatch hangs")
	service.Close()
	require.Equal(t, 1, refusedFor(t, registry, labelMembershipHeld))
	require.Zero(t, refusedFor(t, registry, labelBudget))
}

func TestTheHubAdmitsAKeptFullTwoHoursIntoADispatchOutage(t *testing.T) {
	t.Parallel()
	st := personAnswerStore(t)
	clk := clocktest.New(time.Now())
	asOf := clk.Now().Add(-2 * time.Hour)
	for _, row := range []struct {
		name    string
		person  string
		kind    string
		held    bool
		refusal string
	}{
		{name: "full", person: "ada@example.com", kind: projectaccess.MemberFull},
		{name: "limited", person: "bob@example.com", kind: projectaccess.MemberRestricted, refusal: labelPathTryAgain},
		{name: "held", person: "carol@example.com", kind: projectaccess.MemberFull, held: true, refusal: labelMembershipHeld},
		{name: "no saved answer", person: "dave@example.com", refusal: labelPathTryAgain},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSession(t, "ses_outage", 15*time.Minute).saysMember(t, native.TokenMemberFull)
			s.answer.Person = row.person
			if row.kind != "" {
				_, err := st.KeepPersonAnswer(t.Context(), s.answer.Person, row.kind, asOf, &row.held, asOf, nil, 0)
				require.NoError(t, err)
			}
			dispatch := projectaccesstest.NewServer(t, nil, nil)
			dispatch.SetDown(true)
			access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			access.UseClock(clk.Now)
			access.Keep(st, nil, nil)
			gate := hold.New(hold.Config{Access: access, Clock: clk})
			base := introspector(s)
			deps := Deps{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
				answer, err := base(ctx, token)
				if err != nil {
					return answer, err
				}
				return oauth.HoldAnswer(answer, gate.Decide(ctx, answer.Person))
			}, Member: projectaccess.Members(access, nil)}

			decision, err := Decide(t.Context(), deps, nil, s.request(t, "nonce"))
			if row.refusal != "" {
				var refused *Refusal
				require.ErrorAs(t, err, &refused, "the session was admitted")
				require.Equal(t, row.refusal, refused.Label)
				require.Equal(t, Decision{}, decision)
				return
			}
			require.NoError(t, err, "the hub refused a token that says full two hours into the Dispatch outage")
			require.Equal(t, sessionAnswer(t, s), decision.Grant)
		})
	}
}

type inFlightRow struct {
	name    string
	held    bool
	outage  bool
	noSaved bool
	short   bool
	joins   bool
	phase   time.Duration
}

func TestAnInFlightHoldAnswerBoundsTheNATSSession(t *testing.T) {
	runInFlightRows(t, false, []inFlightRow{
		{name: "held answer refuses the reconnect", held: true},
		{name: "not held answer allows the reconnect"},
		{name: "known outage keeps the normal lifetime", outage: true},
		{name: "no saved answer expires before the held reconnect", held: true, noSaved: true},
		{name: "no time to ask with a saved answer", held: true, short: true},
		{name: "no time to ask without a saved answer", held: true, short: true, noSaved: true},
		{name: "joining an older question keeps its original cutoff", held: true, joins: true},
	})
}

func TestAJoiningSessionKeepsTheQuestionsCutoffEarlyOrLateInItsSecond(t *testing.T) {
	t.Parallel()
	runInFlightRows(t, true, []inFlightRow{
		{name: "asked early in its second", held: true, joins: true, phase: 250 * time.Millisecond},
		{name: "asked late in its second", held: true, joins: true, phase: 850 * time.Millisecond},
	})
}

func runInFlightRows(t *testing.T, parallel bool, rows []inFlightRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if parallel {
				t.Parallel()
			}
			const person = "ada@example.com"
			st := storetest.Open(t)
			session := newSession(t, "ses_provisional", 15*time.Minute)
			session.answer.Person = person
			var phase atomic.Bool
			started, replied := make(chan time.Time, 1), make(chan struct{}, 1)
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				now := time.Now().UTC()
				held := false
				fresh := phase.Load()
				if fresh {
					started <- now
					if row.outage {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					delay := hold.AskTimeout - time.Second
					if row.joins {
						delay = hold.AskTimeout - 200*time.Millisecond
					}
					timer := time.NewTimer(delay)
					defer timer.Stop()
					select {
					case <-timer.C:
					case <-r.Context().Done():
						return
					}
					held = row.held
				} else {
					now = now.Add(-41*time.Second - time.Millisecond)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","member_kind_as_of":%[3]q,"held":%[2]t,"as_of":%[3]q}`, person, held, now.Format(time.RFC3339Nano))
				if fresh {
					replied <- struct{}{}
				}
			}))
			t.Cleanup(dispatch.Close)
			client := keptBy(st, dispatch.URL)
			client.UseClock(func() time.Time {
				now := time.Now()
				if !phase.Load() {
					now = now.Add(-41*time.Second - time.Millisecond)
				}
				return now
			})
			gate := hold.New(hold.Config{Access: client})
			base := introspector(session)
			var firstRead atomic.Bool
			introspect := func(ctx context.Context, token string) (oauthwire.Introspection, error) {
				answer, err := base(ctx, token)
				if err != nil {
					return answer, err
				}
				if row.short && firstRead.CompareAndSwap(false, true) {
					late, cancel := context.WithTimeout(ctx, hold.ReadReserve/2)
					defer cancel()
					ctx = late
				}
				return oauth.NATSHoldAnswer(answer, gate.DecideForNATS(ctx, answer.Person))
			}
			type recorded struct {
				at  time.Time
				d   Decision
				err error
			}
			decisions := make(chan recorded, 16)
			keys := testnats.NewCalloutKeys(t)
			server, url := testnats.StartWithCalloutServer(t, keys)
			startService(t, url, keys, Deps{Introspect: introspect}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
				d, err := Decide(ctx, deps, services, req)
				select {
				case decisions <- recorded{time.Now(), d, err}:
				default:
				}
				return d, err
			})
			warm := time.Now()
			if row.noSaved {
				_, found, err := st.PersonStanding(t.Context(), person)
				require.NoError(t, err)
				require.False(t, found)
			} else {
				require.Equal(t, hold.Served, gate.Decide(t.Context(), person).Kind)
			}
			refresh := warm.Add(-56 * time.Second)
			phase.Store(true)
			var askBefore, askedAt time.Time
			if row.joins {
				if row.phase > 0 {
					time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second + row.phase)))
				}
				askBefore = time.Now()
				go gate.Decide(t.Context(), person)
				askedAt = testwait.Receive(t, "Dispatch to receive the original question", started)
				t.Logf("Dispatch received the original question %s into its second", askedAt.Sub(askedAt.Truncate(time.Second)))
				timer := time.NewTimer(time.Until(askedAt.Add(hold.AskTimeout / 2)))
				defer timer.Stop()
				<-timer.C
			}
			disconnected, reconnected := make(chan time.Time, 2), make(chan struct{}, 2)
			conn, err := nats.Connect(url,
				nats.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
					signed, err := cipherclient.ConnectionProof(session.key, session.token, string(nonce))
					return []byte(signed), err
				}),
				nats.Token(session.token), nats.IgnoreAuthErrorAbort(), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond),
				nats.DisconnectErrHandler(func(*nats.Conn, error) {
					select {
					case disconnected <- time.Now():
					default:
					}
				}),
				nats.ReconnectHandler(func(*nats.Conn) {
					select {
					case reconnected <- struct{}{}:
					default:
					}
				}))
			require.NoError(t, err, "the first CONNECT must succeed even while Dispatch answers")
			t.Cleanup(conn.Close)
			first := testwait.Receive(t, "the first NATS admission", decisions)
			if row.short {
				require.LessOrEqual(t, first.d.Expires.Sub(first.at), 5*time.Second,
					"a session with no time to ask must not get the normal lifetime")
			}
			if row.joins {
				ceilSecond := func(t time.Time) time.Time {
					return t.Add(time.Second - time.Nanosecond).Truncate(time.Second)
				}
				require.False(t, first.d.Expires.Before(ceilSecond(askBefore.Add(hold.AskTimeout))))
				require.False(t, first.d.Expires.After(ceilSecond(askedAt.Add(hold.AskTimeout))),
					"the joining session renewed the original ask deadline")
				t.Logf("the joining session's JWT expired at the original question's cutoff: %s", first.d.Expires.Sub(askedAt))
			} else {
				askedAt = testwait.Receive(t, "Dispatch to receive the post-expiry question", started)
			}
			require.NoError(t, first.err)
			require.Greater(t, first.at.Sub(refresh), 55*time.Second, "the admission must be past R+55s")
			if row.outage {
				require.Greater(t, first.d.Expires.Sub(first.at), 9*time.Minute, "a known outage shortened the JWT")
				require.NoError(t, conn.FlushTimeout(time.Second))
				return
			}
			cid, err := conn.GetClientID()
			require.NoError(t, err)
			testwait.Receive(t, "Dispatch to send its two-second reply", replied)
			wait := time.Until(first.at.Add(5 * time.Second))
			select {
			case at := <-disconnected:
				require.LessOrEqual(t, at.Sub(first.at), 5*time.Second)
				closed := readExpiredSession(t, server, cid)
				require.Equal(t, "Authentication Expired", closed.Reason)
				require.LessOrEqual(t, closed.Stop.Sub(first.at), 5*time.Second)
				t.Logf("NATS expired the connection %s after the admission decision", closed.Stop.Sub(first.at))
				if row.phase > 0 {
					cutoff := first.d.Expires.Add(time.Second - time.Nanosecond).Truncate(time.Second)
					require.False(t, closed.Stop.Before(cutoff),
						"NATS ended the joining session at %s, before the original question's cutoff %s", closed.Stop, cutoff)
				}
			case <-time.After(wait):
				require.NoError(t, conn.FlushTimeout(time.Second), "the connection should still be usable for the long-lifetime control")
				t.Fatalf("connection admitted at R+%s still open 5s after admission; JWT expires %s after the Dispatch ask began",
					first.at.Sub(refresh), first.d.Expires.Sub(askedAt))
			}
			next := testwait.Receive(t, "the reconnect to be decided", decisions)
			if row.held {
				var refused *Refusal
				require.ErrorAs(t, next.err, &refused)
				require.Equal(t, labelMembershipHeld, refused.Label)
				t.Log("the reconnect was refused as membership_held")
			} else {
				require.NoError(t, next.err)
				require.Greater(t, next.d.Expires.Sub(next.at), 9*time.Minute, "the reconnect did not regain its normal JWT lifetime")
				testwait.Receive(t, "the Go client to reconnect without another dial", reconnected)
				require.NoError(t, conn.FlushTimeout(time.Second))
				t.Logf("the Go client reconnected without another dial and got a JWT valid for %s", next.d.Expires.Sub(next.at))
			}
		})
	}
}

type closedSession struct {
	CID    uint64    `json:"cid"`
	Stop   time.Time `json:"stop"`
	Reason string    `json:"reason"`
}

func readExpiredSession(t *testing.T, server *testnats.Server, cid uint64) closedSession {
	t.Helper()
	return testwait.Until(t, "NATS to report why it closed the original connection", func() (closedSession, bool) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("%s/connz?state=closed&cid=%d", server.MonitorURL(), cid), nil)
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, http.StatusOK, res.StatusCode)
		var report struct {
			Connections []closedSession `json:"connections"`
		}
		require.NoError(t, json.NewDecoder(res.Body).Decode(&report))
		for _, closed := range report.Connections {
			if closed.CID == cid && !closed.Stop.IsZero() {
				return closed, true
			}
		}
		return closedSession{}, false
	})
}

func keptBy(keeper projectaccess.Keeper, url string) *projectaccess.Client {
	client := projectaccess.New(url, projectaccesstest.StaticAccount("token"), nil)
	client.Keep(keeper, nil, nil)
	return client
}

type slowKindKeeper struct {
	notHeldKeeper
	reading chan<- context.Context
	answer  <-chan struct{}
}

func (k slowKindKeeper) KeptMemberKind(ctx context.Context, _ string) (store.MemberKind, bool, error) {
	k.reading <- ctx
	select {
	case <-ctx.Done():
		return store.MemberKind{}, false, ctx.Err()
	case <-k.answer:
		return store.MemberKind{Kind: projectaccess.MemberFull, AsOf: k.asOf}, true, nil
	}
}

func TestTheKindLeavesTimeForThePathAndTheList(t *testing.T) {
	t.Parallel()
	const (
		holdAsked    = 600 * time.Millisecond
		kindEnds     = 1100 * time.Millisecond
		justInTime   = 200*time.Millisecond - time.Nanosecond
		rowAtTheLast = natshold.ReadDeadline - time.Nanosecond
	)
	for _, row := range []struct {
		name              string
		rowTook, askedFor time.Duration
		kept              bool
	}{
		{"after a hold row that is read at once", 0, 200 * time.Millisecond, true},
		{"after a hold row that takes long", 300 * time.Millisecond, 100 * time.Millisecond, true},
		{"after a hold row that leaves time for the kept kind alone", 400 * time.Millisecond, 0, true},
		{"after a hold row that is read at the end of its limit", rowAtTheLast, 0, false},
		{"and a kept kind that is not read in time", 0, 200 * time.Millisecond, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			dispatchAsked := make(chan struct{}, 2)
			reading, answerKind := make(chan context.Context, 1), make(chan struct{})
			access := projectaccess.New(hangingDispatch(t, dispatchAsked), projectaccesstest.StaticAccount("token"), nil)
			access.UseClock(fake.Now)
			access.Keep(slowKindKeeper{notHeldKeeper{asOf: start.Add(-time.Minute)}, reading, answerKind}, nil, nil)
			gate := hold.New(hold.Config{Access: access, Clock: fake})
			signer := newHoldSigner(t)
			released := signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1")
			s := newSession(t, "ses_a", 15*time.Minute).saysMember(t, native.TokenMemberFull)
			base := introspector(s)
			steps := make(chan string, 8)
			answerPath, answerList := make(chan struct{}), make(chan struct{})
			deps := Deps{
				Clock: fake, NativeGrant: natsgrant.NativeSession,
				Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
					answer, err := base(ctx, token)
					if err != nil {
						return answer, err
					}
					return oauth.NATSHoldAnswer(answer, gate.DecideForNATS(ctx, answer.Person))
				},
				Hold: NewHoldView(func(ctx context.Context) (natshold.Reading, bool, error) {
					if row.rowTook > 0 {
						ctx, cancel := fake.WithTimeout(ctx, row.rowTook)
						defer cancel()
						steps <- "the hold row"
						<-ctx.Done()
					}
					return released, true, nil
				}, signer.HoldKeys, nil, nil),
				Member: func(ctx context.Context, person string) (rights.Member, error) {
					steps <- "the kind"
					kind, err := access.MemberKind(ctx, person)
					if err != nil {
						return rights.MemberUnknown, err
					}
					return projectaccess.ClassifyMember(kind, person, nil)
				},
				Paths: func(ctx context.Context, _ sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					steps <- "the path"
					select {
					case <-ctx.Done():
						return sessionpath.Admission{}, nil, ctx.Err()
					case <-answerPath:
						return sessionpath.Admission{Path: sessionpath.Native}, nil, nil
					}
				},
				Lists: func(ctx context.Context, _ string, _ sessionlist.List, _ time.Duration) (string, []string, error) {
					steps <- "the list"
					select {
					case <-ctx.Done():
						return "", nil, ctx.Err()
					case <-answerList:
						return "a-list", nil, nil
					}
				},
			}
			ctx, cancel := holdDecisionClock{fake}.WithDeadline(t.Context(), start.Add(decideBudget))
			t.Cleanup(cancel)
			req := s.request(t, "nonce")
			var refused error
			go func() {
				_, refused = Decide(ctx, deps, nil, req)
				steps <- "the end"
			}()
			next := func(want string) {
				t.Helper()
				require.Equal(t, want, testwait.Receive(t, "the sign-in to come to "+want, steps))
			}

			testwait.Receive(t, "Dispatch to be asked whether it holds the person", dispatchAsked)
			fake.AwaitArmedAt(t, "the end of the question whether Dispatch holds the person", start.Add(holdAsked))
			fake.Advance(holdAsked)
			if row.rowTook > 0 {
				next("the hold row")
				fake.Advance(row.rowTook)
			}
			next("the kind")
			require.Equal(t, 1, armedAt(fake, start.Add(kindEnds)), "the read of the kept kind alone may go on until %s after the start, with the time of the path and the list left", kindEnds)
			if row.askedFor > 0 {
				require.Equal(t, 1, armedAt(fake, fake.Now().Add(row.askedFor)), "the question for the kind does not end %s after its start", row.askedFor)
			}
			fake.Advance(row.askedFor)
			readingKept := testwait.Receive(t, "the kept kind to be read once the question for the kind is over", reading)
			if !row.kept {
				fake.Set(start.Add(kindEnds))
				require.Error(t, readingKept.Err(), "the kept kind is still read %s after the start, in the time of the path and the list", kindEnds)
				next("the end")
				require.ErrorIs(t, requirePathRefusal(t, refused, "ses_a", labelPathTryAgain).Cause, context.DeadlineExceeded)
				return
			}
			fake.Set(start.Add(kindEnds - time.Nanosecond))
			require.NoError(t, readingKept.Err(), "the read of the kept kind ended before its time")
			close(answerKind)
			next("the path")
			fake.Advance(justInTime)
			close(answerPath)
			next("the list")
			fake.Advance(justInTime)
			close(answerList)
			next("the end")
			require.NoError(t, refused, "the sign-in of a person whose kept kind is full")
			require.NoError(t, ctx.Err(), "the answer came after the decision's time")
			require.Empty(t, dispatchAsked, "Dispatch was asked about the person a second time while it hung")
		})
	}
}
