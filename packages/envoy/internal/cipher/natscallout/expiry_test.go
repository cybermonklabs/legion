package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

// requiredSetting is the value of BROKER_NATIVE_SESSION_EXPIRY that the contract states.
const requiredSetting = "horizon=6s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s"

// requiredBudget is that value's terms, written here so that no test takes its expectation from
// the parser.
func requiredBudget() SessionExpiryBudget {
	return SessionExpiryBudget{
		Horizon:     6 * time.Second,
		Quantum:     time.Second,
		AuthTimeout: 2 * time.Second,
		Scheduling:  time.Second,
		Jitter:      3 * time.Second,
	}
}

func TestTheRequiredSettingParsesToItsSevenTerms(t *testing.T) {
	t.Parallel()
	got, err := ParseSessionExpiryBudget(requiredSetting)
	require.NoError(t, err)
	require.Equal(t, requiredBudget(), got)
	require.True(t, got.Set())
	require.False(t, SessionExpiryBudget{}.Set())
}

// A horizon past 6 seconds needs another summed term lowered to keep the 10-second bound.
func TestALongerHorizonParsesOnlyWithAnotherSummedTermLowered(t *testing.T) {
	t.Parallel()
	lowered, err := ParseSessionExpiryBudget("horizon=6.5s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=0.5s jitter=3s")
	require.NoError(t, err)
	require.Equal(t, 6500*time.Millisecond, lowered.Horizon)
	require.Equal(t, 500*time.Millisecond, lowered.Scheduling)

	_, err = ParseSessionExpiryBudget("horizon=6.5s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s")
	require.ErrorContains(t, err, "10.5s")
}

// The required setting's six summed terms make exactly the 10-second bound, so one more
// nanosecond in any of them sums to 10.000000001s, past it, and each row wants a refusal that
// names that sum. A sum that leaves a term out fails that term's row: it admits the row, or, for
// the quantum and the authorization timeout, refuses it only under that term's own rule.
func TestEachSummedTermCountsTowardTheBound(t *testing.T) {
	t.Parallel()
	for term, value := range map[string]string{
		"horizon":     "horizon=6.000000001s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s",
		"freshness":   "horizon=6s freshness=1ns skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s",
		"skew":        "horizon=6s freshness=0s skew=1ns quantum=1s authtimeout=2s scheduling=1s jitter=3s",
		"quantum":     "horizon=6s freshness=0s skew=0s quantum=1.000000001s authtimeout=2s scheduling=1s jitter=3s",
		"authtimeout": "horizon=6s freshness=0s skew=0s quantum=1s authtimeout=2.000000001s scheduling=1s jitter=3s",
		"scheduling":  "horizon=6s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1.000000001s jitter=3s",
	} {
		t.Run(term, func(t *testing.T) {
			t.Parallel()
			got, err := ParseSessionExpiryBudget(value)
			require.ErrorContains(t, err, "10.000000001s")
			require.Equal(t, SessionExpiryBudget{}, got)
		})
	}
}

func TestASettingThatDoesNotParseRefusesAndNamesWhy(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ value, says string }{
		"a missing term":  {"horizon=6s freshness=0s skew=0s quantum=1s authtimeout=2s jitter=3s", "scheduling"},
		"a repeated term": {requiredSetting + " horizon=5s", "more than once"},
		"an unknown key":  {requiredSetting + " expiry=5s", "expiry"},
		"a term that is no duration": {"horizon=six freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s",
			"no Go duration"},
		"a term with no separator":     {"horizon " + requiredSetting, "separated"},
		"an empty value":               {"", "horizon"},
		"a negative term":              {"horizon=6s freshness=0s skew=-1s quantum=1s authtimeout=2s scheduling=1s jitter=3s", "negative"},
		"terms summing past the bound": {"horizon=7s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s", "past the 10s"},
		"a horizon so long the sum would wrap": {"horizon=2562047h47m16.854775807s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s",
			"past the 10s"},
		"a jitter past half the horizon": {"horizon=6s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3.5s", "half the horizon"},
		"a quantum the server never arms": {"horizon=6s freshness=0s skew=0s quantum=500ms authtimeout=2s scheduling=1s jitter=3s",
			"the server arms its timer"},
		"an authorization timeout of part of a second": {"horizon=5s freshness=0s skew=0s quantum=1s authtimeout=2.5s scheduling=1s jitter=2.5s",
			"whole number of seconds"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseSessionExpiryBudget(row.value)
			require.ErrorContains(t, err, row.says)
			require.Equal(t, SessionExpiryBudget{}, got)
		})
	}
}

// clockAt is a request stamped at issued whose expiry allows wait, with the callout's two moments
// counted from the request's arrival.
func clockAt(issued time.Time, wait, toIntrospection, toReply time.Duration) ServerClock {
	return ServerClock{
		IssuedAt:               issued,
		RequestExpires:         issued.Add(wait),
		ArrivalToIntrospection: toIntrospection,
		ArrivalToReply:         toReply,
	}
}

func TestAdmitRefusesARequestThatNamesNoTimesOrAllowsALongWait(t *testing.T) {
	t.Parallel()
	budget := requiredBudget()
	issued := time.Unix(1_800_000_000, 0)
	t.Run("a request within the authorization timeout", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, budget.Admit(clockAt(issued, budget.AuthTimeout, 0, 0)))
	})
	t.Run("no issue time", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, budget.Admit(ServerClock{RequestExpires: issued.Add(time.Second)}), ErrNoIssueTime)
	})
	t.Run("no expiry", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, budget.Admit(ServerClock{IssuedAt: issued}), ErrNoRequestExpiry)
	})
	t.Run("a wait past the authorization timeout", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, budget.Admit(clockAt(issued, budget.AuthTimeout+time.Nanosecond, 0, 0)), ErrLongAuthWait)
	})
	t.Run("no budget refuses nothing", func(t *testing.T) {
		t.Parallel()
		var unset SessionExpiryBudget
		require.ErrorIs(t, unset.Admit(clockAt(issued, time.Hour, 0, 0)), ErrExpiryUnset)
	})
}

// liveAnswer is a live introspection whose token expires at expires, whose person is not held
// until notHeld, and whose validity is validFor. A zero time names none.
func liveAnswer(expires, notHeld time.Time, validFor time.Duration) oauthwire.Introspection {
	live := oauthwire.Introspection{Active: true, ValidFor: new(int64(validFor / time.Second))}
	if !expires.IsZero() {
		live.ExpiresAt = expires.Unix()
	}
	if !notHeld.IsZero() {
		live.NotHeldUntil = notHeld.Unix()
	}
	return live
}

func TestForTakesTheEarliestOfItsFiveTimes(t *testing.T) {
	t.Parallel()
	budget := requiredBudget()
	issued := time.Unix(1_800_000_000, 0)
	far := issued.Add(time.Hour)
	clock := clockAt(issued, budget.AuthTimeout, 200*time.Millisecond, 500*time.Millisecond)
	slowReply := clockAt(issued, budget.AuthTimeout, 200*time.Millisecond, 1300*time.Millisecond)
	lateSend := clockAt(issued, budget.AuthTimeout, 1200*time.Millisecond, 1500*time.Millisecond)
	for name, row := range map[string]struct {
		answer oauthwire.Introspection
		clock  *ServerClock
		jitter time.Duration
		want   time.Time
	}{
		"the answer's send plus the horizon": {liveAnswer(far, far, 8*time.Second), nil, 0, issued.Add(6 * time.Second)},
		"the answer's send plus its validity, never its reply": {liveAnswer(far, far, 3*time.Second), &slowReply, 0,
			issued.Add(3 * time.Second)},
		"the token's expiry":                          {liveAnswer(issued.Add(2*time.Second), far, 8*time.Second), nil, 0, issued.Add(2 * time.Second)},
		"the person's not-held deadline":              {liveAnswer(far, issued.Add(time.Second), 8*time.Second), nil, 0, issued.Add(time.Second)},
		"the reply plus the horizon less the jitter":  {liveAnswer(far, far, 8*time.Second), nil, 3 * time.Second, issued.Add(3 * time.Second)},
		"the send counted from the request's arrival": {liveAnswer(far, far, 8*time.Second), &lateSend, 0, issued.Add(7 * time.Second)},
		"an answer with no not-held deadline":         {liveAnswer(far, time.Time{}, 8*time.Second), nil, 0, issued.Add(6 * time.Second)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rowClock := clock
			if row.clock != nil {
				rowClock = *row.clock
			}
			got, err := budget.For(row.answer, rowClock, row.jitter)
			require.NoError(t, err)
			require.True(t, row.want.Equal(got), "the expiry is %s, want %s", got, row.want)
			require.Zero(t, got.Nanosecond(), "an expiry is a whole second")
		})
	}
}

func TestForCountsTheJitterFromTheReplyAndNeverPastTheSend(t *testing.T) {
	t.Parallel()
	budget := requiredBudget()
	issued := time.Unix(1_800_000_000, 0)
	far := issued.Add(time.Hour)
	live := liveAnswer(far, far, 8*time.Second)
	slow := clockAt(issued, budget.AuthTimeout, 0, 1500*time.Millisecond)

	t.Run("no jitter is held by the send plus the horizon", func(t *testing.T) {
		t.Parallel()
		got, err := budget.For(live, slow, 0)
		require.NoError(t, err)
		want := issued.Add(6 * time.Second)
		require.True(t, want.Equal(got), "the expiry is %s, want %s", got, want)
	})

	t.Run("a slow decision on a late request keeps a life past the reply", func(t *testing.T) {
		t.Parallel()
		got, err := budget.For(live, slow, budget.Jitter)
		require.NoError(t, err)
		want := issued.Add(4 * time.Second)
		require.True(t, want.Equal(got), "the expiry is %s, want %s", got, want)
		const travel = 1500 * time.Millisecond
		serverAtReply := issued.Add(travel + slow.ArrivalToReply)
		require.Equal(t, time.Second, got.Sub(serverAtReply), "the user lives past the reply")
	})

	t.Run("a jitter outside the budget is refused", func(t *testing.T) {
		t.Parallel()
		for _, jitter := range []time.Duration{-time.Nanosecond, budget.Jitter + time.Nanosecond} {
			_, err := budget.For(live, slow, jitter)
			require.ErrorContains(t, err, "outside the budget")
		}
	})
}

func TestForRefusesWhatAdmitRefusesAndAnAnswerWithNoValidity(t *testing.T) {
	t.Parallel()
	budget := requiredBudget()
	issued := time.Unix(1_800_000_000, 0)
	far := issued.Add(time.Hour)
	clock := clockAt(issued, budget.AuthTimeout, 0, 0)

	_, err := budget.For(liveAnswer(far, far, 8*time.Second), ServerClock{RequestExpires: issued}, 0)
	require.ErrorIs(t, err, ErrNoIssueTime)

	long := clockAt(issued, budget.AuthTimeout+time.Second, 0, 0)
	_, err = budget.For(liveAnswer(far, far, 8*time.Second), long, 0)
	require.ErrorIs(t, err, ErrLongAuthWait)

	var unset SessionExpiryBudget
	_, err = unset.For(liveAnswer(far, far, 8*time.Second), clock, 0)
	require.ErrorIs(t, err, ErrExpiryUnset)

	noValidity := liveAnswer(far, far, 0)
	noValidity.ValidFor = nil
	_, err = budget.For(noValidity, clock, 0)
	require.ErrorIs(t, err, ciphertoken.ErrBrokerUnreachable)
}
