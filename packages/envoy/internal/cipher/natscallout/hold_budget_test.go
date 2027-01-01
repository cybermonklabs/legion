//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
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
			_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","held":%t,"as_of":%q}`, person, isHeld, asOf.Format(time.RFC3339Nano))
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
		return oauth.HoldAnswer(answer, gate.Decide(ctx, answer.Person))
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
				require.NoError(t, st.KeepPersonAnswer(t.Context(), s.answer.Person, row.kind, &row.held, asOf, nil, 0))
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
					return oauth.HoldAnswer(answer, gate.Decide(ctx, answer.Person))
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
