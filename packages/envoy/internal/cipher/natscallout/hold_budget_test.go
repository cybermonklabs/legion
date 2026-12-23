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

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// When Dispatch hangs, the hold gate must leave enough of the replica's one-second decision
// budget to read the broker's stored answer. The session kept as not held must be admitted and
// the one kept as held refused. Both decisions must ask Dispatch before reading the stored
// answer, or they could pass without exercising the read reserve.
func TestAHangingDispatchAdmitsAKeptNotHeldSessionWithinTheDecisionsBudget(t *testing.T) {
	t.Parallel()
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
		)`)
	require.NoError(t, err, "create the Dispatch person answer fixture tables")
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
		keeper := hold.New(hold.Config{Access: keptBy(st, answering.URL)})
		v := keeper.Decide(ctx, person)
		answering.Close()
		want := hold.Served
		if isHeld {
			want = hold.Held
		}
		require.Equal(t, want, v.Kind, "Decide(%s) with Dispatch answering held %t: %v", person, isHeld, v.Err)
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
	const askBudget = 500 * time.Millisecond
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

// keptBy is a client of the Dispatch at url that keeps its answers in st, as cmd/cipherd's does,
// for the hold gate to answer from while that Dispatch cannot be asked.
func keptBy(st *store.Store, url string) *projectaccess.Client {
	client := projectaccess.New(url, projectaccesstest.StaticAccount("token"), nil)
	client.Keep(st, nil, nil)
	return client
}
