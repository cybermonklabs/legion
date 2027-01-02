package catchup_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/topology"
)

const signInWait = 7 * time.Second

var listNone = native.SessionListResult{Status: native.SessionListStatusNoList}

type listWork struct {
	caller  calls.Caller
	request native.SessionListRequest
	answers chan<- native.SessionListResult
}

func worksByHand() (*fakeCalls, <-chan listWork) {
	works := make(chan listWork, 64)
	return &fakeCalls{list: func(caller calls.Caller, request native.SessionListRequest, _ func() error) (native.SessionListResult, error) {
		answers := make(chan native.SessionListResult, 1)
		works <- listWork{caller, request, answers}
		return <-answers, nil
	}}, works
}

func (b *bench) asksForAList(t *testing.T, request native.SessionListRequest) (id string) {
	t.Helper()
	return b.callList(t, request, stating(t, native.RoleRequestAuthority{Scope: &benchScope}))
}

func (b *bench) hearsOfAList(t *testing.T, id string) native.SessionCallAnswer[native.SessionListResult] {
	t.Helper()
	return hear(t, b, id, native.DecodeSessionListAnswer)
}

func (b *bench) hearsToWait(t *testing.T, id string, least, most time.Duration) {
	t.Helper()
	refusal := b.hearsOfAList(t, id).Refusal
	require.NotNil(t, refusal)
	require.Equal(t, native.SessionCallRefusalUnavailable, refusal.Code)
	requireWait(t, refusal.RetryAfterMs, least, most)
}

func waitsForItsGroup(begun chan<- chan struct{}) func(context.Context) error {
	return func(waiting context.Context) error {
		read := make(chan struct{})
		begun <- read
		select {
		case <-read:
			return nil
		case <-waiting.Done():
			return &lists.TryAgain{Why: "a test", Err: waiting.Err(), Crowded: true, Group: true}
		}
	}
}

func TestSignInsThatWaitHoldUpNoEndAndNoChange(t *testing.T) {
	t.Parallel()
	const atOnce = 2
	with, works := worksByHand()
	groups, waitForGroup := make(chan chan struct{}, atOnce), make(chan struct{}, atOnce)
	for range atOnce {
		waitForGroup <- struct{}{}
	}
	with.queue = func(context.Context, string) (func(context.Context) error, error) {
		select {
		case <-waitForGroup:
			return waitsForItsGroup(groups), nil
		default:
			return nil, nil
		}
	}
	b := startBench(t, benchWith{calls: with, prepare: func(s *catchup.Service) {
		s.LimitSignIns(catchup.ListRoom{AtOnce: atOnce, Calls: 64, Bytes: 1 << 20})
	}})
	for range atOnce {
		b.asksForAList(t, signsIn(benchSession))
	}
	for range atOnce {
		testwait.Receive(t, "a sign-in to wait for its group", groups)
	}
	for range 2 * atOnce {
		b.asksForAList(t, signsIn(benchSession))
	}
	for range atOnce {
		require.True(t, testwait.Receive(t, "a sign-in to take a place beside those that wait for a group", works).request.Start)
	}
	for _, request := range []native.SessionListRequest{endsItsList, changesItsList} {
		id := b.asksForAList(t, request)
		work := testwait.Receive(t, "the work of a change or an end", works)
		require.False(t, work.request.Start)
		work.answers <- listNone
		require.Equal(t, &listNone, b.hearsOfAList(t, id).Result)
	}
	require.Empty(t, works, "more sign-ins are carried out than have a place")
}

func TestASignInWaitsSevenSecondsFromItsArrival(t *testing.T) {
	t.Parallel()
	with, works := worksByHand()
	groups := make(chan chan struct{}, 1)
	var turn atomic.Int64
	with.queue = func(context.Context, string) (func(context.Context) error, error) {
		if turn.Add(1) == 2 {
			return waitsForItsGroup(groups), nil
		}
		return nil, nil
	}
	b := startBench(t, benchWith{calls: with, prepare: func(s *catchup.Service) {
		s.LimitSignIns(catchup.ListRoom{AtOnce: 1, Calls: 64, Bytes: 1 << 20})
	}})
	before := b.asksForAList(t, signsIn(benchSession))
	holds := testwait.Receive(t, "the sign-in that has the place", works)
	b.clock.Advance(time.Second)
	arrived := b.clock.Now()
	waits := b.asksForAList(t, signsIn(benchSession))
	b.clock.AwaitArmedAt(t, "the wait of the second sign-in", arrived.Add(signInWait))

	b.clock.Advance(3 * time.Second)
	holds.answers <- listEnded
	require.NotNil(t, b.hearsOfAList(t, before).Result)
	group := testwait.Receive(t, "the second sign-in to wait for its group", groups)
	signIns, _ := b.service.ListPlaces()
	require.Zero(t, signIns, "a sign-in holds a place while it waits for its group")
	after := b.asksForAList(t, signsIn(benchSession))
	holds = testwait.Receive(t, "the sign-in that takes the place meanwhile", works)
	b.clock.Advance(3 * time.Second)
	group <- struct{}{}
	b.clock.Advance(time.Second)
	b.hearsToWait(t, waits, calls.SignInRetryMin, calls.SignInRetryMax)
	b.awaitMetric(t, calledWith(native.SessionCallVerbList, "no_place"), 1)
	holds.answers <- listEnded
	require.NotNil(t, b.hearsOfAList(t, after).Result)
	require.EqualValues(t, 2, b.calls.asked.Load())

	turn.Store(1)
	waits = b.asksForAList(t, signsIn(benchSession))
	testwait.Receive(t, "a sign-in whose group is never read", groups)
	b.clock.Advance(signInWait)
	b.hearsToWait(t, waits, calls.SignInRetryMin, calls.SignInRetryMax)
	b.awaitMetric(t, calledWith(native.SessionCallVerbList, "no_group"), 1)
	require.EqualValues(t, 1, b.listed(t, "no_place"))
}

func signInsThatWaitForAPlace() int {
	return len(goroutinetest.ParkedIn("select", "catchup.(*pool).take("))
}

//nolint:paralleltest // it reads every goroutine of the process (signInsThatWaitForAPlace), and one of another test would count as its own.
func TestTheNewestSignInGoesFirst(t *testing.T) {
	with, works := worksByHand()
	groups := make(chan chan struct{}, 1)
	var turn atomic.Int64
	with.queue = func(context.Context, string) (func(context.Context) error, error) {
		if turn.Add(1) == 1 {
			return waitsForItsGroup(groups), nil
		}
		return nil, nil
	}
	b := startBench(t, benchWith{calls: with, prepare: func(s *catchup.Service) {
		s.LimitSignIns(catchup.ListRoom{AtOnce: 1, Calls: 8, Bytes: 1 << 20})
	}})
	waits := func(n int) {
		testwait.Until(t, fmt.Sprintf("%d sign-ins to wait for the place", n), func() (int, bool) {
			waiting := signInsThatWaitForAPlace()
			return waiting, waiting == n
		})
	}
	behindItsGroup := b.asksForAList(t, signsIn(benchSession))
	group := testwait.Receive(t, "the first sign-in to wait for its group", groups)
	has := b.asksForAList(t, signsIn(benchSession))
	work := testwait.Receive(t, "the sign-in that has the place", works)
	var came []string
	for n := range 2 {
		b.clock.Advance(time.Second)
		came = append(came, b.asksForAList(t, signsIn(benchSession)))
		waits(n + 1)
	}
	group <- struct{}{}
	waits(3)
	for _, next := range []string{behindItsGroup, came[1], came[0]} {
		work.answers <- listNone
		require.NotNil(t, b.hearsOfAList(t, has).Result)
		work, has = testwait.Receive(t, "the next sign-in", works), next
		require.Equal(t, next, work.request.RequestID)
	}
	work.answers <- listNone
	require.NotNil(t, b.hearsOfAList(t, has).Result)
}

//nolint:paralleltest // it reads every goroutine of the process (signInsThatWaitForAPlace), and one of another test would count as its own.
func TestSignInsAboveTheirPaceGetInAllTheTime(t *testing.T) {
	const atOnce, eachSecond, seconds, stretches = 2, 3, 4, 5
	var begun atomic.Int64
	with := &fakeCalls{}
	b := startBench(t, benchWith{calls: with, prepare: func(s *catchup.Service) {
		s.LimitSignIns(catchup.ListRoom{AtOnce: atOnce, Calls: 64, Bytes: 1 << 20})
	}})
	with.list = func(calls.Caller, native.SessionListRequest, func() error) (native.SessionListResult, error) {
		stored := b.clock.After(seconds * time.Second)
		begun.Add(1)
		<-stored
		return listNone, nil
	}
	sent := 0
	atRest := func() {
		testwait.Until(t, "each sign-in to be answered, at work or in the line", func() (string, bool) {
			through, cut, refused := int(b.listed(t, "no_list")), int(b.listed(t, "unavailable")), int(b.listed(t, "no_place"))
			held, _ := b.service.ListsHeld()
			places, _ := b.service.ListPlaces()
			waiting := signInsThatWaitForAPlace()
			return fmt.Sprintf("%d sent, %d held, %d waiting, %d places, %d begun, %d through, %d cut, %d refused", sent, held, waiting, places, begun.Load(), through, cut, refused),
				sent == held+through+cut+refused && held == waiting+places && int(begun.Load()) == through+cut+places
		})
	}
	for stretch := range stretches {
		before := b.listed(t, "no_list")
		for range seconds {
			for range eachSecond {
				b.asksForAList(t, signsIn(benchSession))
				sent++
			}
			atRest()
			b.clock.Advance(time.Second)
			atRest()
		}
		t.Logf("after %d seconds: %g through, %g refused, %g cut off at work", (stretch+1)*seconds, b.listed(t, "no_list"), b.listed(t, "no_place"), b.listed(t, "unavailable"))
		require.Greater(t, b.listed(t, "no_list"), before, "nobody got in during stretch %d of %d seconds", stretch+1, seconds)
	}
	require.Zero(t, b.listed(t, "unavailable"), "sign-ins that were cut off at work")
	for held := 1; held != 0; held, _ = b.service.ListsHeld() {
		b.clock.Advance(time.Second)
		atRest()
	}
}

func TestASignInWhoseFirstStepEndsInNothingGivesItsPlaceBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		hangs       bool
		least, most time.Duration
		counted     string
	}{
		{"it fails", false, calls.RetryMin, calls.RetryMax, "unavailable"},
		{"it hangs", true, calls.SignInRetryMin, calls.SignInRetryMax, "no_place"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			with, works := worksByHand()
			begun, goesOn := make(chan struct{}, 1), make(chan struct{})
			var turn atomic.Int64
			with.queue = func(context.Context, string) (func(context.Context) error, error) {
				if turn.Add(1) > 1 {
					return nil, nil
				}
				begun <- struct{}{}
				if row.hangs {
					<-goesOn
					return nil, nil
				}
				return nil, &lists.TryAgain{Why: "a test"}
			}
			b := startBench(t, benchWith{calls: with, prepare: func(s *catchup.Service) {
				s.LimitSignIns(catchup.ListRoom{AtOnce: 1, Calls: 64, Bytes: 1 << 20})
			}})
			first := b.asksForAList(t, signsIn(benchSession))
			testwait.Receive(t, "the first step of the sign-in", begun)
			if row.hangs {
				b.clock.Advance(signInWait)
			}
			b.hearsToWait(t, first, row.least, row.most)
			b.awaitMetric(t, calledWith(native.SessionCallVerbList, row.counted), 1)
			close(goesOn)
			for range 2 {
				next := b.asksForAList(t, signsIn(benchSession))
				testwait.Receive(t, "a later sign-in to take the only place", works).answers <- listNone
				require.NotNil(t, b.hearsOfAList(t, next).Result)
			}
		})
	}
}

func TestAnEndOrChangeWithoutAPlaceWithinASecondHearsUnavailable(t *testing.T) {
	t.Parallel()
	with, works := worksByHand()
	b := startBench(t, benchWith{calls: with})
	defer b.service.FillChanges()()
	for counted, request := range map[string]native.SessionListRequest{"end_unavailable": endsItsList, "unavailable": changesItsList} {
		until := b.clock.Now().Add(time.Second)
		id := b.asksForAList(t, request)
		b.clock.AwaitArmedAt(t, "the wait for a place", until)
		signIn := b.asksForAList(t, signsIn(benchSession))
		testwait.Receive(t, "a sign-in beside changes that have each place", works).answers <- listEnded
		require.NotNil(t, b.hearsOfAList(t, signIn).Result)
		b.clock.Advance(time.Second)
		b.hearsToWait(t, id, calls.RetryMin, calls.RetryMax)
		b.awaitMetric(t, calledWith(native.SessionCallVerbList, counted), 1)
	}
	require.EqualValues(t, 2, b.calls.asked.Load())
}

func TestAChangeHasItsSecondForAPlaceOnceALostStoreIsBack(t *testing.T) {
	t.Parallel()
	with, works := worksByHand()
	var log *testnats.Proxy
	b := startBench(t, benchWith{calls: with, twoSets: true, dials: func(set topology.ServerSet, url string) string {
		if set != topology.LogServers {
			return url
		}
		log = testnats.StartProxy(t, url)
		return log.URL()
	}})
	leave := b.service.FillChanges()
	log.Cut()
	testwait.Eventually(t, "the service to lose the log's servers", func() bool { return !b.service.StorageLogin().IsConnected() })
	came := b.clock.Now()
	id := b.asksForAList(t, changesItsList)
	b.clock.AwaitArmedAt(t, "the limit of the change", came.Add(callLimit))
	b.clock.Advance(time.Second)
	log.Restore()
	b.clock.AwaitArmedAt(t, "the wait for a place", came.Add(2*time.Second))
	leave()
	testwait.Receive(t, "the change to be carried out", works).answers <- listEnded
	require.NotNil(t, b.hearsOfAList(t, id).Result)
}

func TestACallAboveTheRoomOfItsKindIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name        string
		request     native.SessionListRequest
		least, most time.Duration
		counted     string
	}{
		{"sign-ins", signsIn(benchSession), calls.SignInRetryMin, calls.SignInRetryMax, "no_place"},
		{"changes", changesItsList, calls.RetryMin, calls.RetryMax, "unavailable"},
	} {
		start := func(t *testing.T, room catchup.ListRoom) (*bench, <-chan listWork) {
			t.Helper()
			with, works := worksByHand()
			return startBench(t, benchWith{calls: with, prepare: func(s *catchup.Service) {
				s.LimitSignIns(room)
				s.LimitChanges(room)
			}}), works
		}
		t.Run(kind.name+"/in number", func(t *testing.T) {
			t.Parallel()
			b, works := start(t, catchup.ListRoom{AtOnce: 1, Calls: 2, Bytes: 1 << 20})
			held := []string{b.asksForAList(t, kind.request), b.asksForAList(t, kind.request)}
			b.hearsToWait(t, b.asksForAList(t, kind.request), kind.least, kind.most)
			b.awaitMetric(t, calledWith(native.SessionCallVerbList, kind.counted), 1)
			for range held {
				testwait.Receive(t, "a call within the room", works).answers <- listNone
				require.Contains(t, held, strings.TrimPrefix(testwait.Receive(t, "its answer", b.answers).Subject, b.replies+"."))
			}
			b.awaitNoneHeld(t)
			again := b.asksForAList(t, kind.request)
			testwait.Receive(t, "a call that finds room again", works).answers <- listNone
			require.NotNil(t, b.hearsOfAList(t, again).Result)
		})
		t.Run(kind.name+"/in bytes", func(t *testing.T) {
			t.Parallel()
			b, works := start(t, catchup.ListRoom{AtOnce: 8, Calls: 8, Bytes: 4 << 10})
			large := kind.request
			for i := range 100 {
				large.Add = append(large.Add, fmt.Sprintf("notifications.agent.%020d", i))
			}
			large.Add = large.Add[len(kind.request.Add):]
			b.hearsToWait(t, b.asksForAList(t, large), kind.least, kind.most)
			small := b.asksForAList(t, kind.request)
			work := testwait.Receive(t, "a call within the room", works)
			_, bytes := b.service.ListsHeld()
			require.Greater(t, bytes, len(bodyOfList(t, work.request)), "the bytes of a call that is carried out count too")
			work.answers <- listNone
			require.NotNil(t, b.hearsOfAList(t, small).Result)
			b.awaitNoneHeld(t)
		})
	}
}

func bodyOfList(t *testing.T, request native.SessionListRequest) []byte {
	t.Helper()
	body, err := native.EncodeSessionListRequest(request)
	require.NoError(t, err)
	return body
}

func (b *bench) awaitNoneHeld(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the replica to hold no call of list", func() (held int, none bool) {
		held, bytes := b.service.ListsHeld()
		return held, held == 0 && bytes == 0
	})
}

type endTries struct {
	*bench
	answers map[string]chan *natsgo.Msg
}

func (b *bench) triesToEnd() *endTries { return &endTries{b, map[string]chan *natsgo.Msg{}} }

type endTry struct {
	id      string
	subject string
	answers <-chan *natsgo.Msg
}

func (e *endTries) try(t *testing.T, scope native.CanonicalScope, session, list string) endTry {
	t.Helper()
	contextID, err := scope.ContextID(session)
	require.NoError(t, err)
	replies, err := native.SessionServiceReplyPrefix(session, contextID)
	require.NoError(t, err)
	if e.answers[replies] == nil {
		e.answers[replies] = make(chan *natsgo.Msg, 64)
		_, err = e.conn.ChanSubscribe(replies+".>", e.answers[replies])
		require.NoError(t, err)
	}
	id := benchID()
	postCall(t, e.conn, scope, native.SessionCallVerbList, session, bodyOfList(t, native.SessionListRequest{RequestID: id, End: list}))
	return endTry{id, replies + "." + id, e.answers[replies]}
}

func (e *endTries) answered(t *testing.T, tries ...endTry) (answers []native.SessionCallAnswer[native.SessionListResult]) {
	t.Helper()
	want := map[string]string{}
	for _, try := range tries {
		want[try.subject] = try.id
	}
	for _, try := range tries {
		msg := testwait.Receive(t, "an answer to a try of an end", try.answers)
		require.Contains(t, want, msg.Subject)
		answer, err := native.DecodeSessionListAnswer(msg.Data)
		require.NoError(t, err)
		require.Equal(t, want[msg.Subject], answer.RequestID)
		delete(want, msg.Subject)
		answers = append(answers, answer)
	}
	return answers
}

func (b *bench) awaitTriesTogether(t *testing.T, tries int, asked int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d tries of an end to wait for the first", tries), func() (waiting int, all bool) {
		waiting = len(goroutinetest.ParkedIn("sync.WaitGroup.Wait", "singleflight.(*Group).Do(", "catchup.(*Service).endOnce("))
		return waiting, waiting == tries || b.calls.asked.Load() > asked
	})
	require.Equal(t, asked, b.calls.asked.Load(), "more than one try of an end is carried out")
}

//nolint:paralleltest // it reads every goroutine of the process (awaitTriesTogether), and one of another test would count as its own.
func TestTheTriesOfOneEndAreOnePieceOfWork(t *testing.T) {
	with, works := worksByHand()
	b := startBench(t, benchWith{calls: with})
	ends := b.triesToEnd()
	one, two := strings.Repeat("1", 32), strings.Repeat("2", 32)
	wider := benchScope
	wider.Projects = []string{"ALPHA", "BETA"}

	tries := []endTry{ends.try(t, benchScope, benchSession, one)}
	first := testwait.Receive(t, "the first try", works)
	for range 6 {
		tries = append(tries, ends.try(t, benchScope, benchSession, one))
	}
	tries = append(tries, ends.try(t, wider, benchSession, one))
	b.awaitTriesTogether(t, len(tries)-1, 1)
	_, changes := b.service.ListPlaces()
	require.Equal(t, 1, changes, "a later try takes a second place")

	for _, own := range []struct{ session, list string }{{benchSession, two}, {"ses_other", one}} {
		try := ends.try(t, benchScope, own.session, own.list)
		work := testwait.Receive(t, "the end of another list or session", works)
		require.Equal(t, own.session, work.caller.Session)
		require.Equal(t, own.list, work.request.End)
		work.answers <- listNone
		require.Equal(t, &listNone, ends.answered(t, try)[0].Result, "the end of %s in %s", own.list, own.session)
	}

	id := benchID()
	require.NoError(t, b.conn.PublishMsg(&natsgo.Msg{
		Subject: b.subject(t, native.SessionCallVerbList), Data: bodyOfList(t, native.SessionListRequest{RequestID: id, End: one}),
		Header: natsgo.Header{rolecaller.AuthorityHeader: {`{"scope":"person:alex@example.com"`}},
	}))
	unread := ends.answered(t, endTry{id, b.replies + "." + id, ends.answers[b.replies]})[0]
	require.NotNil(t, unread.Refusal, "a try whose rights cannot be read hears of the end")
	require.EqualValues(t, 60_000, unread.Refusal.RetryAfterMs)
	require.EqualValues(t, 3, b.calls.asked.Load())

	first.answers <- listEnded
	for _, answer := range ends.answered(t, tries...) {
		require.Equal(t, &listEnded, answer.Result)
	}
	later := ends.try(t, benchScope, benchSession, one)
	testwait.Receive(t, "a try after the answer to do its own work", works).answers <- listEnded
	require.Equal(t, &listEnded, ends.answered(t, later)[0].Result)
	b.awaitMetric(t, calledWith(native.SessionCallVerbList, "ended"), 9)
}

//nolint:paralleltest // it reads every goroutine of the process (awaitTriesTogether), and one of another test would count as its own.
func TestTheLimitOfTheFirstTryOfAnEndHoldsForThoseThatWaitForIt(t *testing.T) {
	with, works := worksByHand()
	b := startBench(t, benchWith{calls: with})
	ends := b.triesToEnd()
	tries := []endTry{ends.try(t, benchScope, benchSession, endsItsList.End)}
	hangs := testwait.Receive(t, "the first try", works)
	defer close(hangs.answers)
	b.clock.Advance(5 * time.Second)
	tries = append(tries, ends.try(t, benchScope, benchSession, endsItsList.End))
	b.awaitTriesTogether(t, 1, 1)
	b.clock.Advance(4 * time.Second)
	for _, answer := range ends.answered(t, tries...) {
		require.NotNil(t, answer.Refusal)
		require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
		requireWait(t, answer.Refusal.RetryAfterMs, calls.RetryMin, calls.RetryMax)
	}
	b.awaitMetric(t, calledWith(native.SessionCallVerbList, "end_unavailable"), 2)

	next := ends.try(t, benchScope, benchSession, endsItsList.End)
	testwait.Receive(t, "the next try to do its own work beside the one that hangs", works).answers <- listEnded
	require.Equal(t, &listEnded, ends.answered(t, next)[0].Result)
}

//nolint:paralleltest // it reads every goroutine of the process (awaitTriesTogether), and one of another test would count as its own.
func TestAStopAnswersEachTryOfAnEnd(t *testing.T) {
	with, works := worksByHand()
	b := startBench(t, benchWith{calls: with})
	ends := b.triesToEnd()
	tries := []endTry{ends.try(t, benchScope, benchSession, endsItsList.End)}
	first := testwait.Receive(t, "the first try", works)
	for range 3 {
		tries = append(tries, ends.try(t, benchScope, benchSession, endsItsList.End))
	}
	b.awaitTriesTogether(t, 3, 1)
	stopped := make(chan error, 1)
	go func() { stopped <- b.stop() }()
	testwait.Eventually(t, "the replica to stop", b.service.Stopping)
	first.answers <- listEnded
	for _, answer := range ends.answered(t, tries...) {
		require.Equal(t, &listEnded, answer.Result)
	}
	require.NoError(t, testwait.Receive(t, "the stop to end", stopped))
	held, _ := b.service.ListsHeld()
	require.Zero(t, held)
}
