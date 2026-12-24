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
	sleeping     bool
	again        bool
	deadline     time.Time
	hadDeadline  bool
	returned     time.Time
	logsAtEntry  string
	logsAtReturn string
}

func (s *ignoredContextStep) Apply(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
	deadline, hadDeadline := ctx.Deadline()
	s.mu.Lock()
	if s.sleeping {
		s.again = true
		s.mu.Unlock()
		return Result{}, nil
	}
	// The log is read before the clock: a delivery the check lets sleep read it before its
	// deadline, so a line written at that deadline comes after the entry, where the row looks.
	atEntry := s.logs.String()
	if hadDeadline && !time.Now().Before(deadline) {
		s.mu.Unlock()
		return Result{}, ctx.Err()
	}
	s.sleeping = true
	s.deadline, s.hadDeadline = deadline, hadDeadline
	s.logsAtEntry = atEntry
	s.mu.Unlock()
	s.sleepIgnoringTheCancelledContext()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logsAtReturn = s.logs.String()
	s.returned = time.Now()
	return Result{}, nil
}

func (s *ignoredContextStep) sleepIgnoringTheCancelledContext() {
	time.Sleep(s.sleep)
}

func (s *ignoredContextStep) deliveredAgain() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.again
}

func (s *ignoredContextStep) slept() (deadline time.Time, hadDeadline bool, returned time.Time, atEntry, atReturn string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadline, s.hadDeadline, s.returned, s.logsAtEntry, s.logsAtReturn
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

	testwait.Eventually(t, "the fact whose step ignored its context was cut and delivered again", step.deliveredAgain)
	stop()

	deadline, hadDeadline, returned, atEntry, atReturn := step.slept()
	if !hadDeadline {
		t.Fatalf("the handler was handed a context with no deadline, so there was no limit for its step to outrun: consumeMessage runs every handling under context.WithTimeout(ctx, spec.HandlerLimit)")
	}
	late := returned.Sub(deadline)
	if late < ignoredSleep-spec.HandlerLimit {
		t.Fatalf("the step that ignores its context returned %s after the handling's %s deadline, want at least %s: it sleeps %s, so anything less means the step was ended rather than left to run, and the row measures nothing",
			late, spec.HandlerLimit, ignoredSleep-spec.HandlerLimit, ignoredSleep)
	}
	during := atReturn[len(atEntry):]
	if line := logLine(during, cutHandlerLine); line != "" {
		t.Errorf("the daemon said an intake handler outran its limit and was cut while that handler's step was still running, %s past its deadline: %s", late, line)
	}
	if line := logLine(during, nakFailure); line != "" {
		t.Errorf("the daemon naked the message while its handler's step was still running, %s past its deadline: %s", late, line)
	}
	written := logs.String()
	after := written[len(atReturn):]
	cut := logLine(after, cutHandlerLine)
	if cut == "" {
		t.Fatalf("no line after the step returned says an intake handler outran its limit and was cut, and one ran %s past its %s limit, in:\n%s", late, spec.HandlerLimit, after)
	}
	for _, attribute := range []string{"consumer=", "event_id=", "fact=intake.DispatchIssue", "limit=" + spec.HandlerLimit.String()} {
		if !strings.Contains(cut, attribute) {
			t.Errorf("the cut handler's line carries no %s, which is what names the cut: %s", attribute, cut)
		}
	}
	if naked := logLine(after, nakFailure); naked == "" {
		t.Errorf("no line after the step returned says the cut fact was naked, and a handling the limit cut asks for the nak rather than the acknowledgement, in:\n%s", after)
	}
}
