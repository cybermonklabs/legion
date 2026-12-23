package testwait

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// childTest is the test a child run of this package's test binary runs, and childCaseVar names,
// in that run's environment, the case of children it runs. A parent starts the child with a
// -test.timeout of the case's own, so each case reads the deadline and the span it is about.
const (
	childTest    = "TestAChildRunOfOneCase"
	childCaseVar = "TESTWAIT_CHILD_CASE"
)

// childBound is the most a parent waits for its child run. Each case ends within seconds; a wait
// that ignored its span would run on to its child's deadline less the margin, minutes later, so
// the parent stops the child here and fails within this bound rather than holding its own run.
const childBound = time.Minute

// childEnd is what a passing case logs as its last step, so its parent can tell a case that ran
// every step from a run that ran none of them.
const childEnd = "the child case ran to its end"

// pastSpanGrace is longer than the second after a span's end within which the watch's cleanup
// still prints the goroutine stacks under a span (packages/envoy/testwait's spanGrace). The bound
// of Context and of Remaining is watched as no span, so the cleanup prints them however long after
// the bound's end it runs.
const pastSpanGrace = 1500 * time.Millisecond

// The texts a child's give-up prints: what its waits wait for, and the lines that begin and end
// the goroutine stacks, as the give-up prints them after its failure (shared.Fail) and as the
// watch's cleanup prints them (shared.Watch).
const (
	neverComes   = "a fact that never comes"
	neverHolds   = "a reading that never holds"
	nothingSends = "a value nothing sends"
	neverReturns = "a call that never returns"
	failStacks   = "testwait: " + childTest + ": the goroutine stacks as the wait gave up: "
	watchStacks  = "testwait: " + childTest + ": the goroutine stacks read at "
	stacksEnd    = "testwait: " + childTest + ": end of the goroutine stacks: "
)

// child is one case a child run runs: the child's -test.timeout, the defaultSpan it sets before
// its body runs (zero keeps DefaultSpan), and its body.
type child struct {
	timeout string
	span    time.Duration
	run     func(t *testing.T)
}

// children are the cases a child run runs, by the name its parent gives in childCaseVar.
var children = map[string]child{
	"span/eventually": {timeout: "10m", span: 2 * time.Second, run: func(t *testing.T) {
		Eventually(t, neverComes, func() bool { return false })
	}},
	"span/until": {timeout: "10m", span: 2 * time.Second, run: func(t *testing.T) {
		Until(t, neverHolds, func() (int, bool) { return 7, false })
	}},
	"span/receive": {timeout: "10m", span: 2 * time.Second, run: func(t *testing.T) {
		Receive(t, nothingSends, make(chan int))
	}},
	"span/returns": {timeout: "10m", span: 2 * time.Second, run: func(t *testing.T) {
		Returns(t, neverReturns, func() { <-make(chan struct{}) })
	}},
	"span/context": {timeout: "10m", span: 2 * time.Second, run: func(t *testing.T) {
		began := time.Now()
		ctx := Context(t)
		<-ctx.Done()
		ended := time.Since(began).Round(time.Millisecond)
		waitPast(t, pastSpanGrace)
		t.Fatalf("the call under Context ended with %v, %s after it began", ctx.Err(), ended)
	}},
	"span/remaining": {timeout: "10m", span: 2 * time.Second, run: func(t *testing.T) {
		left := Remaining(t)
		if left != defaultSpan {
			t.Fatalf("Remaining = %s, want the span %s", left, defaultSpan)
		}
		waitPast(t, left+pastSpanGrace)
		t.Fatalf("a wait of its own under Remaining's %s ended", left)
	}},
	"span/teardown": {timeout: "10m", span: 2 * time.Second, run: func(t *testing.T) {
		requireTeardownsEndAtTheSpan(t)
		t.Log(childEnd)
	}},
	"slow": {timeout: "10m", span: 4 * time.Second, run: func(t *testing.T) {
		slowFacts(t, defaultSpan/4)
		t.Log(childEnd)
	}},
	"raised/passes": {timeout: "10m", span: time.Second, run: func(t *testing.T) {
		raised := Span(8 * defaultSpan)
		slowFacts(t, 2*defaultSpan, raised)
		if left := Remaining(t, raised); left != time.Duration(raised) {
			t.Fatalf("Remaining = %s, want the Span %s", left, time.Duration(raised))
		}
		t.Log(childEnd)
	}},
	"raised/eventually": {timeout: "10m", span: time.Second, run: func(t *testing.T) {
		Eventually(t, neverComes, func() bool { return false }, Span(4*defaultSpan))
	}},
	"raised/receive": {timeout: "10m", span: time.Second, run: func(t *testing.T) {
		Receive(t, nothingSends, make(chan int), Span(4*defaultSpan))
	}},
	"raised/returns": {timeout: "10m", span: time.Second, run: func(t *testing.T) {
		Returns(t, neverReturns, func() { <-make(chan struct{}) }, Span(4*defaultSpan))
	}},
	"deadline/eventually": {timeout: "40s", run: func(t *testing.T) {
		Eventually(t, neverComes, func() bool { return false })
	}},
	"deadline/receive": {timeout: "12s", run: func(t *testing.T) {
		Receive(t, nothingSends, make(chan int))
	}},
	"deadline/bounds": {timeout: "40s", run: func(t *testing.T) {
		deadline, _ := t.Deadline()
		limit := deadline.Add(-Margin)
		if got, _ := Context(t).Deadline(); !got.Equal(limit) {
			t.Fatalf("Context's deadline is %s, want the test binary's deadline less Margin, %s", got, limit)
		}
		before := time.Now()
		left := Remaining(t)
		if after := time.Now(); left > limit.Sub(before) || left < limit.Sub(after) {
			t.Fatalf("Remaining = %s, want what is left of the deadline less Margin, from %s to %s", left, limit.Sub(after), limit.Sub(before))
		}
		ctx, cancel := TeardownContext(t)
		defer cancel()
		if got, _ := ctx.Deadline(); got.Before(deadline.Add(-TeardownGrace)) || !got.Before(deadline) {
			t.Fatalf("TeardownContext's deadline is %s, want the test binary's deadline %s less its reserve of at most %s", got, deadline, TeardownGrace)
		}
		if flagged, _ := flagDeadline(); !TeardownDeadline().Equal(flagged.Add(TeardownGrace)) {
			t.Fatalf("TeardownDeadline is %s, want the -timeout flag's deadline plus TeardownGrace, %s", TeardownDeadline(), flagged.Add(TeardownGrace))
		}
		t.Log(childEnd)
	}},
	"unbounded/eventually": {timeout: "0", span: 2 * time.Second, run: func(t *testing.T) {
		Eventually(t, neverComes, func() bool { return false })
	}},
	"unbounded/receive": {timeout: "0", span: 2 * time.Second, run: func(t *testing.T) {
		Receive(t, nothingSends, make(chan int))
	}},
	"unbounded/bounds": {timeout: "0", span: 2 * time.Second, run: func(t *testing.T) {
		if deadline, limited := t.Deadline(); limited {
			t.Fatalf("the child run under -timeout 0 has the deadline %s", deadline)
		}
		if left := Remaining(t); left != defaultSpan {
			t.Fatalf("Remaining = %s, want the span %s", left, defaultSpan)
		}
		before := time.Now()
		deadline, ok := Context(t).Deadline()
		if after := time.Now(); !ok || deadline.Before(before.Add(defaultSpan)) || deadline.After(after.Add(defaultSpan)) {
			t.Fatalf("Context's deadline is %s (%t), want the end of its span %s from the call, from %s to %s",
				deadline, ok, defaultSpan, before.Add(defaultSpan), after.Add(defaultSpan))
		}
		requireTeardownsEndAtTheSpan(t)
		t.Log(childEnd)
	}},
	"spans/two": {timeout: "10m", run: func(t *testing.T) {
		Eventually(t, "a fact that holds", func() bool { return true }, Span(10*time.Minute), Span(20*time.Minute))
		t.Log(childEnd)
	}},
	"spans/short": {timeout: "10m", run: func(t *testing.T) {
		closed := make(chan int)
		close(closed)
		Receive(t, "a closed channel", closed, Span(DefaultSpan))
		t.Log(childEnd)
	}},
	"spans/short-returns": {timeout: "10m", run: func(t *testing.T) {
		Returns(t, "a call that returns", func() {}, Span(DefaultSpan))
		t.Log(childEnd)
	}},
}

// TestAChildRunOfOneCase runs, in a child run of this test binary, the case of children that its
// parent names in childCaseVar, and returns at once in any other run. It sets defaultSpan, so it
// runs beside no other test: its parent names it alone (-test.run).
func TestAChildRunOfOneCase(t *testing.T) {
	name := os.Getenv(childCaseVar)
	if name == "" {
		return
	}
	c, ok := children[name]
	if !ok {
		t.Fatalf("no child case is named %q", name)
	}
	if c.span != 0 {
		defaultSpan = c.span
	}
	c.run(t)
}

// after is a fact that comes once span has passed since after was called, read off the clock.
func after(span time.Duration) func() bool {
	began := time.Now()
	return func() bool { return time.Since(began) >= span }
}

// sendAfter is a channel that receives value once span has passed, read off the clock.
func sendAfter(span time.Duration, value int) <-chan int {
	ch := make(chan int, 1)
	came := after(span)
	go func() {
		shared.Holds(span+childBound, shared.Poll, came)
		ch <- value
	}()
	return ch
}

// waitPast waits until span has passed from the call, read off the clock, under a bound of its own
// rather than one of the waits these tests are about.
func waitPast(t *testing.T, span time.Duration) {
	t.Helper()
	shared.WithinPolling(t, span+childBound, shared.Poll, span.String()+" to pass", after(span))
}

// slowFacts runs Eventually, Until, Receive, Returns and a call under Context, each on a fact that
// comes once passes has passed since it began, giving each call spans, and fails t where a wait
// does not return what its fact gave or the context ends first.
func slowFacts(t *testing.T, passes time.Duration, spans ...Span) {
	t.Helper()
	Eventually(t, "a slow fact", after(passes), spans...)
	began := time.Now()
	if got := Until(t, "a slow reading", func() (time.Duration, bool) {
		passed := time.Since(began)
		return passed, passed >= passes
	}, spans...); got < passes {
		t.Fatalf("Until returned %s, a reading that does not hold", got)
	}
	if got := Receive(t, "a slow value", sendAfter(passes, 7), spans...); got != 7 {
		t.Fatalf("Receive = %d, want the 7 sent", got)
	}
	returned := false
	Returns(t, "a slow call", func() { returned = <-sendAfter(passes, 7) == 7 }, spans...)
	if !returned {
		t.Fatalf("Returns returned before its call did")
	}
	ctx := Context(t, spans...)
	Eventually(t, "a slow fact under Context", after(passes), spans...)
	if err := ctx.Err(); err != nil {
		t.Fatalf("the context Context gave ended before the fact came, %s after it began: %v", passes, err)
	}
}

// requireTeardownsEndAtTheSpan fails t unless TeardownContext's deadline and TeardownDeadline are
// each the end of the span from its call.
func requireTeardownsEndAtTheSpan(t *testing.T) {
	t.Helper()
	for _, teardown := range []struct {
		name string
		end  func() time.Time
	}{
		{"TeardownContext's deadline", func() time.Time {
			ctx, cancel := TeardownContext(t)
			defer cancel()
			deadline, _ := ctx.Deadline()
			return deadline
		}},
		{"TeardownDeadline", TeardownDeadline},
	} {
		before := time.Now()
		got := teardown.end()
		if after := time.Now(); got.Before(before.Add(defaultSpan)) || got.After(after.Add(defaultSpan)) {
			t.Fatalf("%s is %s, want the end of its span %s from the call, from %s to %s",
				teardown.name, got, defaultSpan, before.Add(defaultSpan), after.Add(defaultSpan))
		}
	}
}

// childRun is what one child run wrote, how it exited, and how long it ran on its parent's clock.
type childRun struct {
	name           string
	code           int
	stdout, stderr string
	wall           time.Duration
}

func (r childRun) String() string {
	return fmt.Sprintf("the child run of %s (exit %d, %s) wrote:\n%s\nand to stderr:\n%s",
		r.name, r.code, r.wall.Round(time.Millisecond), r.stdout, r.stderr)
}

// runChild runs the case of children named name in a child run of this test binary, under the
// case's -test.timeout, and stops it at childBound. It fails t where the child did not end within
// that bound, ran into its own binary's alarm, or ran no test.
func runChild(t *testing.T, name string) childRun {
	t.Helper()
	c, ok := children[name]
	if !ok {
		t.Fatalf("no child case is named %q", name)
	}
	bound := shared.Bounded(t, childBound, Margin)
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+childTest+"$", "-test.v", "-test.timeout="+c.timeout)
	cmd.Env = append(childEnviron(), childCaseVar+"="+name)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	began := time.Now()
	err := cmd.Run()
	run := childRun{name: name, code: -1, stdout: stdout.String(), stderr: stderr.String(), wall: time.Since(began)}
	if cmd.ProcessState != nil {
		run.code = cmd.ProcessState.ExitCode()
	}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		t.Fatalf("the child run of %s did not end within %s, its parent's bound: %s", name, bound, run)
	case err != nil && !errors.As(err, &exit):
		t.Fatalf("the child run of %s did not run: %v", name, err)
	case !strings.Contains(run.stdout, "=== RUN   "+childTest+"\n"):
		t.Fatalf("the child run ran no %s: %s", childTest, run)
	case strings.Contains(run.stdout+run.stderr, "panic: test timed out"):
		t.Fatalf("the child run ran into its test binary's alarm: %s", run)
	}
	return run
}

// childEnviron is this process's environment without the test filter Bazel gives a test binary
// (TESTBRIDGE_TEST_ONLY), whose skip patterns would apply to the child run too, and without a case
// of its own.
func childEnviron() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TESTBRIDGE_TEST_ONLY=") && !strings.HasPrefix(kv, childCaseVar+"=") {
			env = append(env, kv)
		}
	}
	return env
}

// requirePassed fails t unless run passed and ran its case to its end.
func requirePassed(t *testing.T, run childRun) {
	t.Helper()
	if run.code != 0 || !strings.Contains(run.stdout, "--- PASS: "+childTest+" (") || !strings.Contains(run.stdout, childEnd+"\n") {
		t.Fatalf("want a pass that ran the case to its end; %s", run)
	}
}

// requireFailedOnce fails t unless run failed with line, once in its stdout as the test's failure,
// and returns what its stdout holds after that line.
func requireFailedOnce(t *testing.T, run childRun, line string) string {
	t.Helper()
	if run.code != 1 || strings.Contains(run.stdout, childEnd) || strings.Count(run.stdout, line+"\n") != 1 {
		t.Fatalf("want exit 1 and the failure %q once in stdout; %s", line, run)
	}
	_, below, _ := strings.Cut(run.stdout, line+"\n")
	return below
}

// goroutineTrace begins the trace of one goroutine in a dump of the goroutine stacks.
var goroutineTrace = regexp.MustCompile(`(?m)^[\t ]*goroutine [0-9]+ \[`)

// requireStacks fails t unless below holds the goroutine stacks: a line that begins with header
// and holds inHeader, at least one goroutine's trace, and the line that ends them.
func requireStacks(t *testing.T, run childRun, below, header, inHeader string) {
	t.Helper()
	_, stacks, found := strings.Cut(below, header)
	headerLine, body, _ := strings.Cut(stacks, "\n")
	body, _, ended := strings.Cut(body, stacksEnd)
	if !found || !ended || !strings.Contains(headerLine, inHeader) || !goroutineTrace.MatchString(body) {
		t.Fatalf("want the goroutine stacks after the failure, headed %q and %q, with a goroutine's trace before their end line; %s", header, inHeader, run)
	}
}

// requireGaveUp fails t unless run gave up with line: once in its stderr, as the wait gave up,
// and once in its stdout, as the test's failure, with the goroutine stacks after it.
func requireGaveUp(t *testing.T, run childRun, line string) {
	t.Helper()
	if strings.Count(run.stderr, line+"\n") != 1 {
		t.Fatalf("want the give-up %q once in stderr; %s", line, run)
	}
	requireStacks(t, run, requireFailedOnce(t, run, line), failStacks, "")
}

// requireWatched fails t unless run failed with line and the watch's cleanup then printed the
// goroutine stacks under bound, the length and member of the bound as its header names them.
func requireWatched(t *testing.T, run childRun, line, bound string) {
	t.Helper()
	requireStacks(t, run, requireFailedOnce(t, run, line), watchStacks, "after the end of the bound of "+bound+" gave at ")
}

// requireLasted fails t unless run ran for at least least.
func requireLasted(t *testing.T, run childRun, least time.Duration) {
	t.Helper()
	if run.wall < least {
		t.Fatalf("want a run of at least %s; %s", least, run)
	}
}

// spanGaveUp is the give-up of an Eventually or Until in the child whose span ended it.
func spanGaveUp(what string, span time.Duration) string {
	return fmt.Sprintf("testwait: %s: gave up waiting for %s after its span of %s", childTest, what, span)
}

// receiveGaveUp is the give-up of a Receive or a Returns waiting for what in run's stderr whose end
// reads ended, and how long it says the wait waited. It fails t where run's stderr has no such line.
func receiveGaveUp(t *testing.T, run childRun, what, ended string) (string, time.Duration) {
	t.Helper()
	pattern := regexp.MustCompile(`(?m)^testwait: ` + childTest + `: gave up waiting for ` + what +
		` after (\S+) at \S+, ` + ended + `$`)
	match := pattern.FindStringSubmatch(run.stderr)
	if match == nil {
		t.Fatalf("want a give-up of Receive matching %q in stderr; %s", pattern, run)
	}
	waited, err := time.ParseDuration(match[1])
	if err != nil {
		t.Fatalf("the give-up %q says it waited %q: %v", match[0], match[1], err)
	}
	return match[0], waited
}

// A wait whose fact never comes gives up at the end of its span, minutes before its test binary's
// deadline less the margin: each child here runs under a -timeout of 10 minutes with a span of 2 s,
// and its parent stops it after childBound, so a wait that ignored its span fails here within that
// bound. Eventually, Until, Receive and Returns write their give-up to stderr at once and fail the
// test with it, the goroutine stacks after it; a call under Context ends at the span's end with
// context.DeadlineExceeded, and Remaining gives the span. The failure a test makes after the bound
// of Context or Remaining ended, here more than a second after, gets the stacks from the watch.
// TeardownContext's deadline and TeardownDeadline are the end of the span from their call.
func TestAWaitWhoseFactNeverComesGivesUpAtTheEndOfItsSpan(t *testing.T) {
	t.Parallel()
	t.Run("Eventually", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "span/eventually")
		requireGaveUp(t, run, spanGaveUp(neverComes, 2*time.Second))
		requireLasted(t, run, 2*time.Second)
	})
	t.Run("Until", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "span/until")
		requireGaveUp(t, run, spanGaveUp(neverHolds, 2*time.Second)+"; last read: 7")
		requireLasted(t, run, 2*time.Second)
	})
	t.Run("Receive", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "span/receive")
		line, waited := receiveGaveUp(t, run, nothingSends, `the end of its span of 2s`)
		requireGaveUp(t, run, line)
		if waited < 2*time.Second {
			t.Fatalf("the give-up %q says it waited less than its span", line)
		}
	})
	t.Run("Returns", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "span/returns")
		line, waited := receiveGaveUp(t, run, neverReturns, `the end of its span of 2s`)
		requireGaveUp(t, run, line)
		if waited < 2*time.Second {
			t.Fatalf("the give-up %q says it waited less than its span", line)
		}
	})
	t.Run("Context", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "span/context")
		match := regexp.MustCompile(`the call under Context ended with ([^,]*), (\S+) after it began`).FindStringSubmatch(run.stdout)
		if match == nil {
			t.Fatalf("want the call under Context to end; %s", run)
		}
		if ended, err := time.ParseDuration(match[2]); err != nil || match[1] != context.DeadlineExceeded.Error() || ended < 2*time.Second {
			t.Fatalf("want the call to end with %v at the end of the span of 2s; %s", context.DeadlineExceeded, run)
		}
		requireWatched(t, run, match[0], "2s testwait.Context")
	})
	t.Run("Remaining", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "span/remaining")
		requireWatched(t, run, "a wait of its own under Remaining's 2s ended", "2s testwait.Remaining")
	})
	t.Run("TeardownContext and TeardownDeadline", func(t *testing.T) {
		t.Parallel()
		requirePassed(t, runChild(t, "span/teardown"))
	})
}

// The control of the cases above: Eventually, Until, Receive, Returns and a call under Context,
// each on a fact that comes once a quarter of its span of 4 s has passed, pass.
func TestASlowFactThatComesWithinTheSpanPasses(t *testing.T) {
	t.Parallel()
	run := runChild(t, "slow")
	requirePassed(t, run)
	requireLasted(t, run, 4*time.Second)
}

// A call's Span replaces the default span: under a default span of 1 s, each wait given a Span of
// 8 s passes on a fact that comes after 2 s, Remaining gives the Span, and a wait given a Span of
// 4 s whose fact never comes gives up at the end of that Span, naming it.
func TestASpanACallGivesOutlastsTheDefaultSpan(t *testing.T) {
	t.Parallel()
	t.Run("a fact that comes after the default span", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "raised/passes")
		requirePassed(t, run)
		requireLasted(t, run, 8*time.Second)
	})
	t.Run("Eventually", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "raised/eventually")
		requireGaveUp(t, run, spanGaveUp(neverComes, 4*time.Second))
		requireLasted(t, run, 4*time.Second)
	})
	t.Run("Receive", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "raised/receive")
		line, waited := receiveGaveUp(t, run, nothingSends, `the end of its span of 4s`)
		requireGaveUp(t, run, line)
		if waited < 4*time.Second {
			t.Fatalf("the give-up %q says it waited less than its Span", line)
		}
	})
	t.Run("Returns", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "raised/returns")
		line, waited := receiveGaveUp(t, run, neverReturns, `the end of its span of 4s`)
		requireGaveUp(t, run, line)
		if waited < 4*time.Second {
			t.Fatalf("the give-up %q says it waited less than its Span", line)
		}
	})
}

// The test binary's deadline less the margin still ends a wait where it comes before the end of
// the span: under a -timeout of 40 s, with DefaultSpan, Eventually gives up 10 s after the binary
// began, Context's deadline is that moment, Remaining is what is left until it, TeardownContext's
// deadline is the deadline less its reserve and TeardownDeadline the deadline plus TeardownGrace;
// under a -timeout of 12 s, whose margin for Receive is a quarter of it, Receive gives up 9 s after.
func TestTheTestBinarysDeadlineEndsAWaitWhereItComesFirst(t *testing.T) {
	t.Parallel()
	t.Run("Eventually", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "deadline/eventually")
		requireGaveUp(t, run, fmt.Sprintf("testwait: %s: gave up waiting for %s 30s before the test binary's deadline", childTest, neverComes))
		requireLasted(t, run, 10*time.Second)
	})
	t.Run("Receive", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "deadline/receive")
		line, _ := receiveGaveUp(t, run, nothingSends, `3s before the test binary's deadline \S+ \(-test\.timeout 12s\)`)
		requireGaveUp(t, run, line)
		requireLasted(t, run, 9*time.Second)
	})
	t.Run("Context, Remaining and the teardown bounds", func(t *testing.T) {
		t.Parallel()
		requirePassed(t, runChild(t, "deadline/bounds"))
	})
}

// Under -timeout 0 the test binary has no deadline, and a wait ends at the end of its span of 2 s:
// Eventually and Receive give up there, Context's deadline, TeardownContext's deadline and
// TeardownDeadline are there, and Remaining is the span.
func TestUnderTimeoutZeroTheSpanAloneEndsAWait(t *testing.T) {
	t.Parallel()
	t.Run("Eventually", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "unbounded/eventually")
		requireGaveUp(t, run, spanGaveUp(neverComes, 2*time.Second))
		requireLasted(t, run, 2*time.Second)
	})
	t.Run("Receive", func(t *testing.T) {
		t.Parallel()
		run := runChild(t, "unbounded/receive")
		line, waited := receiveGaveUp(t, run, nothingSends, `the end of its span of 2s`)
		requireGaveUp(t, run, line)
		if waited < 2*time.Second {
			t.Fatalf("the give-up %q says it waited less than its span", line)
		}
	})
	t.Run("Context, Remaining and the teardown bounds", func(t *testing.T) {
		t.Parallel()
		requirePassed(t, runChild(t, "unbounded/bounds"))
	})
}

// A call that gives two Spans, or a Span not longer than the default span, fails its test at once,
// naming what it gave, though its fact has come.
func TestASecondSpanOrOneNotLongerThanTheDefaultFailsAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("two Spans", func(t *testing.T) {
		t.Parallel()
		requireFailedOnce(t, runChild(t, "spans/two"), "testwait.Eventually: a call gives at most one Span, and this one gave 2: 10m0s, 20m0s")
	})
	t.Run("a Span of the default span", func(t *testing.T) {
		t.Parallel()
		requireFailedOnce(t, runChild(t, "spans/short"), fmt.Sprintf(
			"testwait.Receive: Span %s is not longer than the default span %s; a shorter bound is Bounded's or WithinPolling's", DefaultSpan, DefaultSpan))
	})
	t.Run("a Span of the default span given to Returns", func(t *testing.T) {
		t.Parallel()
		requireFailedOnce(t, runChild(t, "spans/short-returns"), fmt.Sprintf(
			"testwait.Returns: Span %s is not longer than the default span %s; a shorter bound is Bounded's or WithinPolling's", DefaultSpan, DefaultSpan))
	})
}
