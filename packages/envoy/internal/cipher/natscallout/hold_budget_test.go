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
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

func TestAKeptHoldAnswerDecidesASignInTwoHoursIntoADispatchOutage(t *testing.T) {
	t.Parallel()
	st := personAnswerStore(t)
	clk := clocktest.New(time.Now())
	asOf := clk.Now().Add(-2 * time.Hour)
	for _, row := range []struct {
		name    string
		person  string
		held    bool
		refusal string
	}{
		{name: "not held", person: "ada@example.com"},
		{name: "held", person: "carol@example.com", held: true, refusal: labelMembershipHeld},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSession(t, "ses_outage", 15*time.Minute).saysMember(t, native.TokenMemberFull)
			s.answer.Person = row.person
			require.NoError(t, st.KeepPersonAnswer(t.Context(), s.answer.Person, projectaccess.MemberFull, &row.held, asOf, nil, 0))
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
			}}

			decision, err := Decide(t.Context(), deps, nil, s.request(t, "nonce"))
			if row.refusal != "" {
				var refused *Refusal
				require.ErrorAs(t, err, &refused, "the session was admitted")
				require.Equal(t, row.refusal, refused.Label)
				require.Equal(t, Decision{}, decision)
				return
			}
			require.NoError(t, err, "the hub refused a session whose person the broker keeps as not held, two hours into the Dispatch outage")
			require.Equal(t, sessionAnswer(t, s), decision.Grant)
		})
	}
}

func keptBy(keeper projectaccess.Keeper, url string) *projectaccess.Client {
	client := projectaccess.New(url, projectaccesstest.StaticAccount("token"), nil)
	client.Keep(keeper, nil, nil)
	return client
}
