//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type gatedKeeper struct {
	*store.Store
	began   map[string]chan struct{}
	release chan struct{}
}

func (k *gatedKeeper) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time, count int64) error {
	close(k.began[person])
	<-k.release
	return k.Store.KeepPersonAnswer(context.WithoutCancel(ctx), person, kind, held, asOf, until, count)
}

func TestASignInWaitsForTheStoreOnlyWhereDispatchTakesSomethingAway(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := personAnswerStore(t)
	served, held := newSession(t, "ses_new_served", 15*time.Minute), newSession(t, "ses_new_held", 15*time.Minute)
	served.answer.Person, held.answer.Person = "ada@example.com", "bob@example.com"
	now := time.Now()
	asOf := now.UTC().Truncate(time.Microsecond)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"member_kind":"full","held":%t,"as_of":%q}`, r.URL.Query().Get("person") == held.answer.Person, asOf.Format(time.RFC3339Nano))
	}))
	t.Cleanup(dispatch.Close)

	keeper := &gatedKeeper{
		Store: st, release: make(chan struct{}),
		began: map[string]chan struct{}{served.answer.Person: make(chan struct{}), held.answer.Person: make(chan struct{})},
	}
	client := keptBy(keeper, dispatch.URL)
	fake := clocktest.New(now)
	gate := hold.New(hold.Config{Access: client, Clock: fake})
	base := introspector(served, held)
	storedAtAnswer := map[string]chan bool{served.answer.Person: make(chan bool, 1), held.answer.Person: make(chan bool, 1)}
	introspect := func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		answer, err := base(ctx, token)
		if err != nil {
			return answer, err
		}
		verdict := gate.Decide(ctx, answer.Person)
		_, found, err := st.PersonStanding(ctx, answer.Person)
		if err != nil {
			return oauthwire.Introspection{}, err
		}
		storedAtAnswer[answer.Person] <- found
		return oauth.HoldAnswer(answer, verdict)
	}
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	startTuned(t, url, keys, Deps{Clock: holdDecisionClock{fake}, Introspect: introspect}, Decide)
	free := sync.OnceFunc(func() { close(keeper.release) })
	t.Cleanup(free)

	heldResult := connectSessionInBackground(t, url, held)
	testwait.Receive(t, "the write of the answer that holds a person to begin", keeper.began[held.answer.Person])
	servedResult := connectSessionInBackground(t, url, served)
	testwait.Receive(t, "the write of the answer that holds nobody to begin", keeper.began[served.answer.Person])
	require.NoError(t, testwait.Receive(t, "the connect result for the person not held, with their answer unstored", servedResult))
	require.False(t, <-storedAtAnswer[served.answer.Person])
	select {
	case err := <-heldResult:
		t.Fatalf("the held person's sign-in ended with %v before the answer that holds them was stored", err)
	default:
	}
	free()
	require.ErrorIs(t, testwait.Receive(t, "the connect result for the held person", heldResult), nats.ErrAuthorization)
	require.True(t, <-storedAtAnswer[held.answer.Person], "the hub was told of the hold before it was stored")
	kept, found, err := st.PersonStanding(ctx, held.answer.Person)
	require.NoError(t, err)
	require.True(t, found && kept.Held && kept.AsOf.Equal(asOf), "the kept answer after the refusal = %+v (found %t), want held as of %v", kept, found, asOf)

	require.NoError(t, client.AwaitKept(ctx))
	kept, found, err = st.PersonStanding(ctx, served.answer.Person)
	require.NoError(t, err)
	require.True(t, found && !kept.Held && kept.AsOf.Equal(asOf), "the kept answer after the late write = %+v (found %t), want not held as of %v", kept, found, asOf)
}
