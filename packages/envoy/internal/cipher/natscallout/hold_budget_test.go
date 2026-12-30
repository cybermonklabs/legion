//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func keptBy(keeper projectaccess.Keeper, url string) *projectaccess.Client {
	client := projectaccess.New(url, projectaccesstest.StaticAccount("token"), nil)
	client.Keep(keeper, nil, nil)
	return client
}

func takes(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// timedDispatch answers each question after answersAfter, or never where that is zero.
type timedDispatch struct {
	answersAfter time.Duration
	asked, ended atomic.Int64
	over         <-chan struct{}
}

func (d *timedDispatch) RoundTrip(r *http.Request) (*http.Response, error) {
	d.asked.Add(1)
	defer d.ended.Add(1)
	var answers <-chan time.Time
	if d.answersAfter > 0 {
		answers = time.After(d.answersAfter)
	}
	select {
	case <-d.over:
		return nil, context.Canceled
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-answers:
		body := fmt.Sprintf(`{"person":%q,"member_kind":"full","held":false,"as_of":%q}`, r.URL.Query().Get("person"), time.Now().UTC().Format(time.RFC3339Nano))
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: r,
		}, nil
	}
}

type keptFullKeeper struct {
	notHeldKeeper
	read func(ctx context.Context) error
}

func (keptFullKeeper) KeepPersonAnswer(context.Context, string, string, *bool, time.Time, *time.Time) error {
	return nil
}

func (k keptFullKeeper) KeptMemberKind(ctx context.Context, _ string) (store.MemberKind, bool, error) {
	if err := k.read(ctx); err != nil {
		return store.MemberKind{}, false, err
	}
	return store.MemberKind{Kind: projectaccess.MemberFull, AsOf: k.asOf}, true, nil
}

// movedClock is a service's clock that runs ahead of the machine's, by which a context's deadline goes.
type movedClock struct {
	clock.Clock
	ahead time.Duration
}

func (c movedClock) Now() time.Time { return c.Clock.Now().Add(c.ahead) }

func (c movedClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.Clock.WithDeadline(ctx, at.Add(-c.ahead))
}

func eachServiceClock(t *testing.T, f func(t *testing.T, ahead time.Duration)) {
	for name, ahead := range map[string]time.Duration{"clock-right": 0, "clock-ahead": time.Minute, "clock-behind": -time.Minute} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { f(t, ahead) })
		})
	}
}

// timedSignIn is a sign-in at the hub of a person whom Dispatch last answered to be full and not held.
// The caller says how long each part takes, and decide records when each began, from the sign-in's arrival.
// path and list are questions to the login's database, and a write that takes pathCommit or listCommit follows each.
// The service's clock runs ahead of the machine's by ahead.
type timedSignIn struct {
	ahead                                 time.Duration
	dispatch                              *timedDispatch
	afterTheGate, holdRow, path, list     time.Duration
	pathCommit, listCommit                time.Duration
	keptKind                              func(ctx context.Context) error
	memberAt, keptAt, pathAt, listAt, end time.Duration
}

func asksAndWrites(ctx context.Context, asks, commits time.Duration) error {
	asking, end, err := logindb.Ask(ctx)
	if err != nil {
		return err
	}
	err = takes(asking, asks)
	end()
	if err != nil {
		return err
	}
	waiting, end, err := logindb.Wait(ctx)
	if err != nil {
		return err
	}
	defer end()
	return takes(waiting, commits)
}

func (s *timedSignIn) decide(t *testing.T) *Refusal {
	t.Helper()
	start := time.Now()
	s.dispatch.over = t.Context().Done()
	access := projectaccess.New("http://dispatch.example", projectaccesstest.StaticAccount("token"), &http.Client{Transport: s.dispatch})
	access.Keep(keptFullKeeper{notHeldKeeper{asOf: start.Add(-time.Minute)}, func(ctx context.Context) error {
		s.keptAt = time.Since(start)
		return s.keptKind(ctx)
	}}, nil, nil)
	gate := hold.New(hold.Config{Access: access})
	signer := newHoldSigner(t)
	released := signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1")
	session := newSession(t, "ses_a", 15*time.Minute)
	introspect := introspector(session)
	service := movedClock{clock.Real(), s.ahead}
	deps := Deps{
		Clock: service, Now: service.Now, NativeGrant: fixtureNativeGrant, EachMember: true,
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			answer, err := introspect(ctx, token)
			if err != nil {
				return answer, err
			}
			verdict := gate.Decide(ctx, answer.Person)
			if err := takes(ctx, s.afterTheGate); err != nil {
				return oauthwire.Introspection{}, err
			}
			return oauth.HoldAnswer(answer, verdict)
		},
		Hold: NewHoldView(func(ctx context.Context) (natshold.Reading, bool, error) {
			ctx, cancel := context.WithTimeout(ctx, natshold.ReadDeadline)
			defer cancel()
			return released, true, takes(ctx, s.holdRow)
		}, signer.HoldKeys, nil, nil),
		Member: func(ctx context.Context, person string) (rights.Member, error) {
			s.memberAt = time.Since(start)
			kind, err := access.MemberKindOrKept(ctx, person)
			if err != nil {
				return rights.MemberUnknown, err
			}
			return projectaccess.ClassifyMember(kind, person, nil)
		},
		Paths: func(ctx context.Context, _ sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			s.pathAt = time.Since(start)
			return sessionpath.Admission{Path: sessionpath.Native}, nil, asksAndWrites(ctx, s.path, s.pathCommit)
		},
		Lists: func(ctx context.Context, _ string, _ sessionlist.List, _ time.Duration) (string, []string, error) {
			s.listAt = time.Since(start)
			return "a-list", nil, asksAndWrites(ctx, s.list, s.listCommit)
		},
	}
	turn := &turn{deciding: make(chan struct{}, 1), committing: make(chan struct{}, 1), ends: service.Now().Add(decideBudget)}
	ctx, cancel := service.WithDeadline(t.Context(), turn.ends)
	defer cancel()
	_, refused := (&answerer{deps: deps, decide: Decide, clock: service}).decideWithin(ctx, turn)(session.request(t, "nonce"))
	s.end = time.Since(start)
	return refused
}

const (
	lastMoment      = time.Nanosecond
	pathAskedByThen = decideBudget - pathLimit - listLimit
)

func TestASignInWhosePartsTakeAllTheirTimeIsAnsweredWithinItsBudget(t *testing.T) {
	t.Parallel()
	for name, holdRow := range map[string]time.Duration{
		"hold-row-at-once": 0, "slow-hold-row": 300 * time.Millisecond, "slowest-hold-row": natshold.ReadDeadline - lastMoment,
	} {
		t.Run(name+"/kept-kind-at-the-last-moment", func(t *testing.T) {
			for part, long := range map[string]timedSignIn{
				"questions": {path: pathLimit - lastMoment, list: listLimit - lastMoment},
				"commits":   {pathCommit: pathLimit - lastMoment, listCommit: listLimit - lastMoment},
			} {
				t.Run("long-"+part, func(t *testing.T) {
					eachServiceClock(t, func(t *testing.T, ahead time.Duration) {
						s := long
						s.ahead, s.dispatch, s.holdRow = ahead, &timedDispatch{}, holdRow
						s.keptKind = func(ctx context.Context) error {
							ends, ok := ctx.Deadline()
							require.True(t, ok, "the kept kind is read without an end")
							return takes(ctx, time.Until(ends)-lastMoment)
						}
						refused := s.decide(t)
						require.Less(t, s.end, decideBudget, "the hub waited past the budget for the answer %v", refused)
						require.LessOrEqual(t, s.pathAt, pathAskedByThen, "the path and the list did not get their whole time")
						require.Nil(t, refused)
						require.Equal(t, s.pathAt+s.path+s.pathCommit, s.listAt)
						require.Equal(t, s.listAt+s.list+s.listCommit, s.end)
					})
				})
			}
		})
		t.Run(name+"/kept-kind-never", func(t *testing.T) {
			eachServiceClock(t, func(t *testing.T, ahead time.Duration) {
				s := timedSignIn{ahead: ahead, dispatch: &timedDispatch{}, holdRow: holdRow, keptKind: func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				}}
				refused := s.decide(t)
				require.LessOrEqual(t, s.end, pathAskedByThen, "the kind took the time of the path and the list, and the answer is %v", refused)
				require.NotNil(t, refused, "a sign-in was judged without the person's kind")
				require.Equal(t, labelPathTryAgain, refused.Label)
				require.Zero(t, s.pathAt, "the path was asked about a person of no known kind")
			})
		})
	}
}

func TestASignInHasTimeForTwoSlowCommits(t *testing.T) {
	t.Parallel()
	for _, stands := range []time.Duration{200 * time.Millisecond, 500 * time.Millisecond} {
		t.Run(stands.String(), func(t *testing.T) {
			eachServiceClock(t, func(t *testing.T, ahead time.Duration) {
				const usual = 20 * time.Millisecond
				s := timedSignIn{
					ahead: ahead, dispatch: &timedDispatch{answersAfter: usual}, holdRow: usual, path: usual, pathCommit: stands, listCommit: stands,
					keptKind: func(ctx context.Context) error { return takes(ctx, usual) },
				}
				refused := s.decide(t)
				require.Nil(t, refused, "refused after %s", s.end)
			})
		})
	}
}

func TestADatabaseThatDoesNotAnswerIsGivenUpInTimeForTheRefusal(t *testing.T) {
	t.Parallel()
	const never = time.Hour
	for name, row := range map[string]struct {
		s     timedSignIn
		gives func(s timedSignIn) time.Duration
	}{
		"the-stored-path":       {timedSignIn{path: never}, func(s timedSignIn) time.Duration { return s.pathAt + pathLimit }},
		"the-list-that-differs": {timedSignIn{list: never}, func(s timedSignIn) time.Duration { return s.listAt + listLimit }},
		"the-commit-of-a-path":  {timedSignIn{pathCommit: never}, func(timedSignIn) time.Duration { return 1200 * time.Millisecond }},
		"the-commit-of-a-list":  {timedSignIn{listCommit: never}, func(timedSignIn) time.Duration { return 1400 * time.Millisecond }},
	} {
		t.Run(name, func(t *testing.T) {
			eachServiceClock(t, func(t *testing.T, ahead time.Duration) {
				const usual = 5 * time.Millisecond
				s := row.s
				s.ahead, s.dispatch, s.holdRow = ahead, &timedDispatch{answersAfter: usual}, usual
				s.keptKind = func(ctx context.Context) error { return takes(ctx, usual) }
				refused := s.decide(t)
				require.NotNil(t, refused, "a sign-in was let in with no answer of the database")
				require.Equal(t, labelPathTryAgain, refused.Label)
				require.Equal(t, row.gives(s), s.end, "when the sign-in was refused")
			})
		})
	}
}

func TestAKeptFullMemberSignsInWhileTheQuestionToDispatchStillWaits(t *testing.T) {
	t.Parallel()
	eachServiceClock(t, func(t *testing.T, ahead time.Duration) {
		const usual = 5 * time.Millisecond
		s := timedSignIn{
			ahead: ahead, dispatch: &timedDispatch{}, holdRow: usual, path: usual, list: usual,
			keptKind: func(ctx context.Context) error { return takes(ctx, 4*usual) },
		}
		require.Nil(t, s.decide(t))
		require.EqualValues(t, 1, s.dispatch.asked.Load(), "the sign-in asked Dispatch again after the hold gate's question")
		require.Zero(t, s.dispatch.ended.Load(), "Dispatch's answer or its failure ended the question")
		require.Greater(t, s.keptAt, s.memberAt, "the kept kind was read before the question had any time")
		require.LessOrEqual(t, s.pathAt-s.memberAt, memberLimit, "the question and the kept kind took more than the limit for both")
	})
}

func TestAYoungAnswerLetsAPersonInWhenNoTimeIsLeftToAsk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const usual = 5 * time.Millisecond
		s := timedSignIn{
			dispatch: &timedDispatch{answersAfter: 600*time.Millisecond - lastMoment}, afterTheGate: 50 * time.Millisecond,
			holdRow: natshold.ReadDeadline - lastMoment, path: usual, list: usual,
			keptKind: func(context.Context) error {
				t.Error("the kept kind was read beside a young answer")
				return nil
			},
		}
		require.Nil(t, s.decide(t))
		require.Greater(t, s.memberAt, pathAskedByThen, "time was left to ask")
		require.EqualValues(t, 1, s.dispatch.asked.Load())
		require.EqualValues(t, 1, s.dispatch.ended.Load())
	})
}
