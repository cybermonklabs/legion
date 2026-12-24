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

// The one row of this file is the other half of ackprogress_test.go's
// TestTheProgressSignalsHandlerIsCutAtItsLimit, and the two are worth reading together. That row
// holds its handler on the context consumeMessage hands it (heldOnce.hold, which waits on
// ctx.Done()) and proves that such a handling is cut at the limit: for a step that honours its
// context, the deadline is the end of the handling. This row holds its handler on a sleep that
// never reads that context, the shape slowFacts has (backlog_test.go:17-22), and proves that such
// a handling is cut only when the sleep returns of its own accord, measurably later than the
// deadline.
//
// That is Acceptance A2 of dispatch://INFRA-1574, the claim behind the two sentences the issue
// puts in consume.go: what the intake cut guarantees, and what it relies on. consumeMessage runs
// the handling under context.WithTimeout(ctx, spec.HandlerLimit) and then waits for it —
// `outcome := handleMessage(work, …)`. The deadline cancels a context; it ends no goroutine. So
// what the limit guarantees is that a handling which watches its context is cut at the limit, and
// what the limit relies on is exactly that watch: every step of handleMessage taking the context
// it is given and giving up on it. A step that ignores it keeps the message in the daemon's hands
// for as long as it runs, and the `an intake handler outran its limit and was cut` warning and
// the nak both wait for it. What brings the message back afterwards is ConsumerSpec.HandlerLimit's
// own account, which this file does not retell.
//
// The row is worth having because nothing else in the tree says so, and the tree reads the other
// way round without it. A reader of consumeMessage can take "a handler that hangs is cut at that
// limit" for a promise the daemon keeps whatever the handler does, and the neighbouring row,
// whose handler honours its context, agrees with that reading. This row is the one that does not,
// so a change which made the sentences promise more than the code gives — a wedged step ended,
// rather than a cancelled one cut — fails here.

// cutHandlerLimit is the limit this row gives one fact's handling, and ignoredSleep is how long
// its step then sleeps without ever reading the context that limit cancels. The limit is a few
// hundred milliseconds, as the neighbouring row's is (ackprogress_test.go:601), so the whole row
// costs a couple of seconds; the sleep is five times it, so the gap this row measures between
// the deadline and the handler's return is seconds rather than the milliseconds a loaded
// machine's scheduling can add. What makes the message redeliverable while that sleep runs is
// the sleep outlasting cutHandlerLimit by more than consumerSpec's AckWait.
const (
	cutHandlerLimit = 400 * time.Millisecond
	ignoredSleep    = 5 * cutHandlerLimit
)

// cutHandlerLine is the warning consumeMessage writes for a handling its limit cut. The nak of
// that cut fact is named by the package's own nakFailure (ackprogress_test.go:460), the line
// nakResolve writes just before it. The row asks for both twice: that neither had been written
// while the step was still running, and that both were once it returned.
const cutHandlerLine = "an intake handler outran its limit and was cut"

// ignoredContextStep is this row's handler: a fact whose work is a sleep on the clock, the shape
// slowFacts has (backlog_test.go:17-22), which never reads the context it is handed. It is this
// file's own rather than slowFacts because the row's whole question is one of when, so the step
// has to report the deadline it was given, when its sleep returned, and what the daemon had
// written about the message by its entry and by that moment.
//
// Only one delivery sleeps, the first to reach the step before its deadline: the next is how the
// row sees the message come back, and a second sleep would only hold it in the daemon for another
// limit. Which of the nak and the expired window brings it is ConsumerSpec.HandlerLimit's account
// and the race the comment at the end of the row records. The delivery that sleeps need not be the
// message's first: on a loaded machine a delivery can spend its whole limit before the step, in
// the read of its event back from Dispatch or the wait for the fact gate, and be cut there, so
// the log as it stood at the entry is what tells that delivery's lines from the sleeping one's.
// One that reaches the step only after its deadline would put a cut written at that deadline
// before the entry, where the row does not look, so it does not sleep: it gives up on its
// cancelled context, and the message comes back.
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

// Apply is the step the limit cannot end. It reads the context's deadline and then ignores the
// context entirely: the sleep runs to its own length whether the deadline passed during it or
// not, which is what makes this handler the one the limit's guarantee does not hold for.
func (s *ignoredContextStep) Apply(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
	// The deadline is read to report it, never waited on. Reading it is what lets the row make
	// its measurements against the handling's own deadline, the instant consumeMessage put on the
	// context, instead of against a time the test body worked out from its own clock.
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
		// ctx.Err() can still be nil here: the context's timer fires after its deadline.
		return Result{}, context.DeadlineExceeded
	}
	s.sleeping = true
	s.deadline, s.hadDeadline = deadline, hadDeadline
	s.logsAtEntry = atEntry
	s.mu.Unlock()
	s.sleepIgnoringTheCancelledContext()
	// What the daemon had written is read here, from inside the handler, rather than in the test
	// body: the row's claim is about this moment, the one where the deadline is long past and the
	// step is only now returning, and no read the test body makes afterwards can stand for it.
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logsAtReturn = s.logs.String()
	s.returned = time.Now()
	return Result{}, nil
}

// sleepIgnoringTheCancelledContext is the step itself, in a function of its own so that what the
// row rests on is one line a reader cannot mistake: time.Sleep takes no context, so the cut that
// cancels the handling's context reaches nothing here.
func (s *ignoredContextStep) sleepIgnoringTheCancelledContext() {
	time.Sleep(s.sleep)
}

// deliveredAgain says a delivery reached the step after the one that slept, which is how the row
// sees the redelivery that follows the cut.
func (s *ignoredContextStep) deliveredAgain() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.again
}

// slept is what the delivery that slept recorded: the deadline it was handed and whether it was
// handed one at all, when its sleep returned, and the log as it stood at its entry and at that
// return. Every value is zero until that sleep has returned.
func (s *ignoredContextStep) slept() (deadline time.Time, hadDeadline bool, returned time.Time, atEntry, atReturn string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadline, s.hadDeadline, s.returned, s.logsAtEntry, s.logsAtReturn
}

// This row proves what the intake cut relies on, by driving one fact of the daemon's own Dispatch
// consumer through a handler whose step ignores the context the cut cancels. The limit passes
// while that step is still sleeping, and at the moment the step returns the daemon has written
// neither the cut warning nor the nak: both follow the handler rather than the deadline, because
// consumeMessage waits for handleMessage to return. Once it has returned both are there, and the
// message comes back to the step, by whichever path ConsumerSpec.HandlerLimit's account gives.
//
// The times the row compares are the ones the handling itself recorded — the deadline the handler
// was handed and the instant its sleep returned — rather than a sleep in the test body. A row
// that slept would show only that the warning turns up eventually after a wait longer than the
// limit, which is just as true of a cut that lands at the deadline, and so would prove nothing
// about which of the two ended the handling.
func TestTheCutEndsAHandlerOnceItsStepHonoursTheCancelledContext(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.HandlerLimit = cutHandlerLimit
	// The fake Dispatch the row's fact is read back from.
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read

	step := &ignoredContextStep{sleep: ignoredSleep, logs: logs}
	stop := startConsume(t, js, spec, pool, step)
	defer stop()
	// One fact, published once the consumers are open, since a durable created where the pool
	// keeps no position for it starts at the next message (openConsumer): every line the row
	// reads is this fact's, and each redelivery it sees follows a cut.
	publish(t, js, "notifications.dispatch.issue.CAPTURE-350.issue.updated", feed.published(t,
		`{"id":350,"issue_key":"CAPTURE-350","seq":1,"notify":true,"type":"issue.updated","actor":{"kind":"user","id":"someone"},`+
			`"payload":{"key":"CAPTURE-350","status":"backlog","title":"a fact whose step ignores its context","parent":null,"rank":"A","labels":[],"resolved_repo":"sjawhar/legion"}}`))

	testwait.Eventually(t, "the fact whose step ignored its context was cut and delivered again", step.deliveredAgain)
	// The consumers stop on the delivery after the one that slept, so the row reads a log nothing is
	// still writing and leaves the fact alone rather than working it again.
	stop()

	deadline, hadDeadline, returned, atEntry, atReturn := step.slept()
	if !hadDeadline {
		t.Fatalf("the handler was handed a context with no deadline, so there was no limit for its step to outrun: consumeMessage runs every handling under context.WithTimeout(ctx, spec.HandlerLimit)")
	}
	// First, that the deadline passed while the step was still running, which is what makes the
	// rest of the row a measurement of the cut and not of the handler's own end. The step sleeps
	// only for a delivery that entered it before its deadline, so a step that ran its sleep
	// through the deadline returns at least ignoredSleep - HandlerLimit after it; one the limit
	// had ended would return at the deadline.
	late := returned.Sub(deadline)
	if late < ignoredSleep-spec.HandlerLimit {
		t.Fatalf("the step that ignores its context returned %s after the handling's %s deadline, want at least %s: it sleeps %s, so anything less means the step was ended rather than left to run, and the row measures nothing",
			late, spec.HandlerLimit, ignoredSleep-spec.HandlerLimit, ignoredSleep)
	}
	// Second, that at that moment — the deadline long past, the step only now returning — the
	// daemon had done nothing about the message. This is the assertion the claim rests on: the
	// warning and the nak are not the deadline's, they are the handler's return's. The log is
	// read from the step's entry on, since a line before it is an earlier delivery's, one cut
	// before it reached the step.
	during := atReturn[len(atEntry):]
	if line := logLine(during, cutHandlerLine); line != "" {
		t.Errorf("the daemon said an intake handler outran its limit and was cut while that handler's step was still running, %s past its deadline: %s", late, line)
	}
	if line := logLine(during, nakFailure); line != "" {
		t.Errorf("the daemon naked the message while its handler's step was still running, %s past its deadline: %s", late, line)
	}
	// Third, that both happened once the step returned: the cut is real, it was only waiting.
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
	// The row asserts nothing about the delivery after the one that slept, and this is why. That it
	// lands after the sleeping one returned cannot fail: this consumer works one message at a time
	// (jetstream.PullMaxMessages(1) in consumeConsumer), so no other delivery can reach the
	// step before the sleeping one returns. Which of the two things that bring it back actually did —
	// the acknowledgement window, which the sleep outlasts, or the nak that follows the cut —
	// is a race nothing here settles: the window's redelivery is marked while the step sleeps,
	// but with no pull request outstanding it is handed over only at the client's next pull,
	// which races the nak the same return sends.
	// Measured in this pod with NakDelay at 3 s: the second delivery reached the step 21-28 ms
	// after the return over fifteen runs on an idle machine, the window's, and exactly 3.03 s
	// under a loaded one, the nak's. So an assertion either way is an assertion about which
	// goroutine the scheduler ran first.
	//
	// Its NumDelivered would say outright that this is a later delivery of the same message, and
	// it is out of reach here: Handler.Apply is handed a context, a transaction and the fact,
	// and the only metadata that context carries is the stream position withStreamPosition put
	// in it — consumer, stream sequence and stream time, no count.
}
