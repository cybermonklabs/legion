package projectaccess_test

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const projectAnswerLasts = 10 * time.Minute

// TestAKeptProjectAnswerLastsTenMinutesOfAnOutage: whatever Dispatch last said of a project, it is served for
// ten minutes and no longer, and the next answer of Dispatch starts the time again.
func TestAKeptProjectAnswerLastsTenMinutesOfAnOutage(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, storetest.Open(t))
	for _, outage := range []string{"in the first outage", "in the outage after it"} {
		dispatch.SetDown(false)
		r.clock.advance(projectaccess.CacheTTL)
		r.readAll(t, map[string][]string{keptAda: {"PUB", "PRIV", "SHA"}})
		dispatch.SetDown(true)

		r.clock.advance(projectAnswerLasts - time.Nanosecond)
		before := "a nanosecond before ten minutes " + outage
		r.shown(t, "PUB", keptAda, projectaccess.VisibilityPublic, before)
		r.shown(t, "PRIV", keptAda, projectaccess.VisibilityPrivate, before)
		r.noProject(t, "SHA", keptAda, before)

		r.clock.advance(time.Nanosecond)
		for _, project := range []string{"PUB", "PRIV", "SHA"} {
			r.hidden(t, project, keptAda, "at ten minutes "+outage)
		}
	}
}

// slowFirstAnswer is a way to Dispatch whose first answer arrives took after its question.
type slowFirstAnswer struct {
	once  sync.Once
	clock *fakeClock
	took  time.Duration
}

func (s *slowFirstAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(r)
	s.once.Do(func() { s.clock.advance(s.took) })
	return response, err
}

// TestAKeptProjectAnswerIsAsOldAsItsQuestion: Dispatch can have read the project's state at any time after it
// was asked, so the ten minutes run from the question and not from the answer.
func TestAKeptProjectAnswerIsAsOldAsItsQuestion(t *testing.T) {
	const took = 20 * time.Second
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.client = projectaccess.New(dispatch.URL, dispatch.Account, &http.Client{Transport: &slowFirstAnswer{clock: r.clock, took: took}})
	r.client.UseClock(r.clock.read)
	r.client.Keep(st, nil, metrics.New())

	asked := r.clock.read()
	r.readAll(t, map[string][]string{keptAda: {"PUB"}})
	if waited := r.clock.read().Sub(asked); waited != took {
		t.Fatalf("the read took %s of the client's clock; want %s", waited, took)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectAnswerLasts - took - time.Nanosecond)
	r.shown(t, "PUB", keptAda, projectaccess.VisibilityPublic, "a nanosecond before ten minutes after the question")
	r.clock.advance(time.Nanosecond)
	r.hidden(t, "PUB", keptAda, "ten minutes after the question")
}

// TestAnAnswersAgeCountsTheMachinesSleep: a time with a monotonic reading is compared by it, and that clock
// stops while the machine sleeps.
func TestAnAnswersAgeCountsTheMachinesSleep(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	answer, err := projectaccess.New(dispatch.URL, dispatch.Account, nil).Access(t.Context(), "PUB", keptAda)
	if err != nil || answer.AskedAt.IsZero() || answer.AskedAt != answer.AskedAt.Round(0) {
		t.Fatalf("Access(PUB) = %+v, %v; want it asked at a time with no monotonic reading", answer, err)
	}
}

// TestAClockThatIsSetBackKeepsNoAnswerYoung: the age of an answer from after now is not known, so it is asked
// for again, and the new one takes its place.
func TestAClockThatIsSetBackKeepsNoAnswerYoung(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	now := time.Now().Round(0)
	client.UseClock(func() time.Time { return now })
	project := func(when string) {
		t.Helper()
		if answer, err := client.Access(t.Context(), "PUB", keptAda); err != nil || !answer.AskedAt.Equal(now) {
			t.Fatalf("Access(PUB) %s = %+v, %v; want it asked at %v", when, answer, err, now)
		}
	}
	project("before the clock is set back")
	if kind, err := client.MemberKind(t.Context(), keptAda); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("MemberKind(%s) = %q, %v; want full", keptAda, kind, err)
	}

	now = now.Add(-5 * time.Minute)
	project("after the clock is set back")
	calls := dispatch.ProjectCalls()
	project("again")
	if asked := dispatch.ProjectCalls() - calls; asked != 0 {
		t.Fatalf("the same project was asked for %d more times; want the new answer kept", asked)
	}
	dispatch.SetDown(true)
	if kind, err := client.MemberKind(t.Context(), keptAda); err == nil {
		t.Fatalf("MemberKind(%s) after the clock is set back, while Dispatch is down = %q; want a failure", keptAda, kind)
	}
}
