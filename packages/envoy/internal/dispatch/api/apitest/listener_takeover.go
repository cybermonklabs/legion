//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TakeOverStep is a step of a delivery that a listener being replaced can fail.
type TakeOverStep string

const (
	TakeOverRead TakeOverStep = "read"
	TakeOverSend TakeOverStep = "send"
	TakeOverAny  TakeOverStep = "any"
)

// TakeOverAnswer is how Envoy meets the next Step. The step fails with the error of Answer.
type TakeOverAnswer struct {
	Step   TakeOverStep
	Answer func(ctx context.Context, l *TakeOverListener) error
}

// TakeOverListener is an Envoy with the session s1, which answers each step of a delivery as its script says.
type TakeOverListener struct {
	*envoytest.Envoy

	Calls ListenerCalls

	mu       sync.Mutex
	script   []TakeOverAnswer
	refusing bool
	late     bool
	steps    map[TakeOverStep]int
	from     int
	observe  func()
}

func StartTakeOverListener(t *testing.T) *TakeOverListener {
	t.Helper()
	l := &TakeOverListener{Envoy: envoytest.New(t, takeOverSession), steps: map[TakeOverStep]int{}}
	l.Around(l.Calls.Took)
	l.Before(l.step)
	l.Landed(func(ctx context.Context, _ envoytest.Send) error {
		l.mu.Lock()
		late := l.late
		l.late = false
		l.mu.Unlock()
		if !late {
			return nil
		}
		defer l.Calls.Holding()()
		<-ctx.Done()
		return ctx.Err()
	})
	return l
}

var takeOverSession = envoytest.Live("s1", "planner", "btw", "aside", "steer")

func (l *TakeOverListener) step(ctx context.Context, call envoytest.Call) error {
	var step TakeOverStep
	switch call.Ask {
	case envoytest.AskPresent:
		step = TakeOverRead
	case envoytest.AskResolve:
		step = TakeOverSend
	default:
		return nil
	}
	l.mu.Lock()
	observe := l.observe
	l.steps[step]++
	var scripted func(context.Context, *TakeOverListener) error
	switch {
	case l.refusing:
		scripted = Unreachable
	case len(l.script) > 0 && (l.script[0].Step == TakeOverAny || l.script[0].Step == step):
		scripted = l.script[0].Answer
		l.script = l.script[1:]
	}
	l.mu.Unlock()
	if observe != nil {
		observe()
	}
	if step == TakeOverRead {
		l.Set(takeOverSession)
	}
	if scripted != nil {
		return scripted(ctx, l)
	}
	return nil
}

// Unreachable fails the step as an Envoy does that gives no answer.
func Unreachable(context.Context, *TakeOverListener) error {
	return envoytest.Unavailable("no listener answers")
}

// Forgotten has the read find no session s1.
func Forgotten(_ context.Context, l *TakeOverListener) error {
	l.Forget(takeOverSession.ID)
	return nil
}

// Failing fails the step with err.
func Failing(err error) func(context.Context, *TakeOverListener) error {
	return func(context.Context, *TakeOverListener) error { return err }
}

// LateReceipt has the stream take the message and its receipt never come.
func LateReceipt(_ context.Context, l *TakeOverListener) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.late = true
	return nil
}

// Play sets the script, and counts the steps and the sends from here on.
func (l *TakeOverListener) Play(script ...TakeOverAnswer) {
	sent := len(l.Sends())
	l.mu.Lock()
	defer l.mu.Unlock()
	l.script, l.steps, l.from = script, map[TakeOverStep]int{}, sent
}

func (l *TakeOverListener) Refuse(refusing bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusing = refusing
}

// Observe has observe run at each step.
func (l *TakeOverListener) Observe(observe func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.observe = observe
}

func (l *TakeOverListener) StepsTaken(step TakeOverStep) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.steps[step]
}

// Published is the messages that the stream took since Play.
func (l *TakeOverListener) Published() []envoytest.Send {
	sends := l.Sends()
	l.mu.Lock()
	defer l.mu.Unlock()
	return sends[l.from:]
}

type ListenerCalls struct {
	mu    sync.Mutex
	clock *clocktest.Fake
	open  int
	held  []*heldCall
}

type heldCall struct {
	pending []time.Time
}

func (c *ListenerCalls) On(fake *clocktest.Fake) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clock = fake
}

func (c *ListenerCalls) Took() func() {
	c.mu.Lock()
	c.open++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.open--
		c.mu.Unlock()
	}
}

func (c *ListenerCalls) Holding() func() {
	c.mu.Lock()
	fake := c.clock
	c.mu.Unlock()
	call := &heldCall{}
	if fake != nil {
		call.pending = fake.Armed()
	}
	c.mu.Lock()
	c.held = append(c.held, call)
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.held = slices.DeleteFunc(c.held, func(held *heldCall) bool { return held == call })
	}
}

func (c *ListenerCalls) Counts() (open, held int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open, len(c.held)
}

func (c *ListenerCalls) heldUnderLocked(at time.Time) bool {
	return slices.ContainsFunc(c.held, func(held *heldCall) bool {
		return slices.ContainsFunc(held.pending, at.Equal)
	})
}

func StepListenerWaits(fake *clocktest.Fake, calls *ListenerCalls) {
	fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		calls.mu.Lock()
		defer calls.mu.Unlock()
		if calls.open == len(calls.held) &&
			(calls.heldUnderLocked(armed[0]) || !armed[0].After(now.Add(TakeOverWaitBound))) {
			return armed[0], true
		}
		return time.Time{}, false
	})
}

func AnswerWhileCallsAreHeld(
	t *testing.T, fake *clocktest.Fake, calls *ListenerCalls, answered <-chan *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	testwait.Until(t, "the request to answer once the calls its stand-in holds had run out of window",
		func() (string, bool) {
			select {
			case response = <-answered:
				return "answered", true
			default:
			}
			open, held := calls.Counts()
			reading := fmt.Sprintf("no answer; %d listener calls open, %d of them held; the fake at %s holds %v armed",
				open, held, fake.Now().Format(time.RFC3339Nano), fake.Armed())
			StepListenerWaits(fake, calls)
			return reading, false
		})
	return response
}
