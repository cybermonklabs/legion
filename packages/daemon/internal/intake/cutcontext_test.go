package intake

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	cutHandlerLimit = 400 * time.Millisecond
	ignoredSleep    = 5 * cutHandlerLimit
)

const cutHandlerLine = "an intake handler outran its limit and was cut"

type ignoredContextStep struct {
	sleep time.Duration
	logs  *lockedBuffer

	mu           sync.Mutex
	entered      []time.Time
	deadline     time.Time
	hadDeadline  bool
	returned     time.Time
	logsAtReturn string
}

func (s *ignoredContextStep) Apply(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
	s.mu.Lock()
	s.entered = append(s.entered, time.Now())
	first := len(s.entered) == 1
	s.mu.Unlock()
	if !first {
		return Result{}, nil
	}
	deadline, hadDeadline := ctx.Deadline()
	loggedBefore := len(s.logs.String())
	s.sleepIgnoringTheCancelledContext()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deadline, s.hadDeadline = deadline, hadDeadline
	s.logsAtReturn = s.logs.String()[loggedBefore:]
	s.returned = time.Now()
	return Result{}, nil
}

func (s *ignoredContextStep) sleepIgnoringTheCancelledContext() {
	time.Sleep(s.sleep)
}

func (s *ignoredContextStep) deliveries() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.entered...)
}

func (s *ignoredContextStep) firstReturn() (deadline time.Time, hadDeadline bool, returned time.Time, logs string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadline, s.hadDeadline, s.returned, s.logsAtReturn
}

func TestTheCutEndsAHandlerOnceItsStepHonoursTheCancelledContext(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.HandlerLimit = cutHandlerLimit
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read

	step := &ignoredContextStep{sleep: ignoredSleep, logs: logs}
	stop := startConsume(t, js, spec, pool, step)
	defer stop()
	publish(t, js, "notifications.dispatch.issue.CAPTURE-350.issue.updated", feed.published(t,
		`{"id":350,"issue_key":"CAPTURE-350","seq":1,"notify":true,"type":"issue.updated","actor":{"kind":"user","id":"someone"},`+
			`"payload":{"key":"CAPTURE-350","status":"backlog","title":"a fact whose step ignores its context","parent":null,"rank":"A","labels":[],"resolved_repo":"sjawhar/legion"}}`))

	testwait.Eventually(t, "the fact whose step ignored its context was cut and delivered again", func() bool {
		return len(step.deliveries()) >= 2
	})
	stop()

	deadline, hadDeadline, returned, atReturn := step.firstReturn()
	if !hadDeadline {
		t.Fatalf("the handler was handed a context with no deadline, so there was no limit for its step to outrun: consumeMessage runs every handling under context.WithTimeout(ctx, spec.HandlerLimit)")
	}
	late := returned.Sub(deadline)
	if late < ignoredSleep-spec.HandlerLimit {
		t.Fatalf("the step that ignores its context returned %s after the handling's %s deadline, want at least %s: it sleeps %s, so anything less means the step was ended rather than left to run, and the row measures nothing",
			late, spec.HandlerLimit, ignoredSleep-spec.HandlerLimit, ignoredSleep)
	}
	if line := logLine(atReturn, cutHandlerLine); line != "" {
		t.Errorf("the daemon said an intake handler outran its limit and was cut while that handler's step was still running, %s past its deadline: %s", late, line)
	}
	if line := logLine(atReturn, nakFailure); line != "" {
		t.Errorf("the daemon naked the message while its handler's step was still running, %s past its deadline: %s", late, line)
	}
	written := logs.String()
	cut := logLine(written, cutHandlerLine)
	if cut == "" {
		t.Fatalf("no line says an intake handler outran its limit and was cut, and one ran %s past its %s limit, in:\n%s", late, spec.HandlerLimit, written)
	}
	for _, attribute := range []string{"consumer=", "event_id=", "fact=intake.DispatchIssue", "limit=" + spec.HandlerLimit.String()} {
		if !strings.Contains(cut, attribute) {
			t.Errorf("the cut handler's line carries no %s, which is what names the cut: %s", attribute, cut)
		}
	}
	if naked := logLine(written, nakFailure); naked == "" {
		t.Errorf("no line says the cut fact was naked, and a handling the limit cut asks for the nak rather than the acknowledgement, in:\n%s", written)
	}
}
