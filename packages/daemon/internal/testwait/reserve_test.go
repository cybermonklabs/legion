package testwait

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	shared "github.com/cybermonklabs/legion/packages/envoy/testwait"
)

type namedDeadline struct {
	*testing.T
	deadline time.Time
}

func (n namedDeadline) Deadline() (time.Time, bool) { return n.deadline, true }

type flagOnly struct{ testing.TB }

//nolint:paralleltest // it sets the -test.timeout flag of the whole process.
func TestAWaitKeepsAQuarterOfAShortBinaryBudgetUpToThirtySeconds(t *testing.T) {
	for _, row := range []struct {
		timeout, reserve time.Duration
	}{
		{timeout: 58 * time.Second, reserve: 14500 * time.Millisecond},
		{timeout: 119 * time.Second, reserve: 29750 * time.Millisecond},
		{timeout: 120 * time.Second, reserve: 30 * time.Second},
		{timeout: 200 * time.Second, reserve: 30 * time.Second},
		{timeout: 0, reserve: 30 * time.Second},
		{timeout: -time.Second, reserve: 30 * time.Second},
	} {
		t.Run("timeout "+row.timeout.String(), func(t *testing.T) {
			setTimeoutFlag(t, row.timeout)
			deadline := time.Now().Add(2 * time.Minute)
			end, ok := Context(namedDeadline{t, deadline}).Deadline()
			if got := deadline.Sub(end); !ok || got != row.reserve {
				t.Errorf("under -test.timeout %s, Context ends %s before its test's own deadline, want %s", row.timeout, got, row.reserve)
			}
			binary, bounded := shared.AlarmDeadline()
			if !bounded && row.timeout > 0 {
				binary, bounded = started.Add(row.timeout), true
			}
			before := time.Now()
			end, ok = Context(flagOnly{t}).Deadline()
			after := time.Now()
			switch {
			case !ok:
				t.Errorf("under -test.timeout %s, Context of a test with no deadline of its own has no end", row.timeout)
			case bounded && binary.Add(-row.reserve).Before(before.Add(DefaultSpan)):
				if got := binary.Sub(end); got != row.reserve {
					t.Errorf("under -test.timeout %s, Context of a test with no deadline of its own ends %s before the binary's deadline, want %s", row.timeout, got, row.reserve)
				}
			case end.Before(before.Add(DefaultSpan)) || end.After(after.Add(DefaultSpan)):
				t.Errorf("under -test.timeout %s, Context of a test with no deadline of its own ends %s after its start, want its default span %s", row.timeout, end.Sub(before), DefaultSpan)
			}
		})
	}
}

//nolint:paralleltest // it sets the -test.timeout flag of the whole process.
func TestAPollUnderAShortBinaryBudgetSeesAConditionThatHoldsBeforeItsReserve(t *testing.T) {
	setTimeoutFlag(t, 40*time.Second)
	t.Run("Eventually", func(t *testing.T) {
		began := time.Now()
		Eventually(namedDeadline{t, began.Add(20 * time.Second)}, "300 ms to pass", func() bool {
			return time.Since(began) > 300*time.Millisecond
		})
	})
	t.Run("Until", func(t *testing.T) {
		began := time.Now()
		got := Until(namedDeadline{t, began.Add(20 * time.Second)}, "300 ms to pass", func() (time.Duration, bool) {
			passed := time.Since(began)
			return passed, passed > 300*time.Millisecond
		})
		if got <= 300*time.Millisecond {
			t.Errorf("Until returned %s, a reading whose condition did not hold", got)
		}
	})
}

//nolint:paralleltest // it sets the -test.timeout flag of the whole process.
func TestAnOwnSpanStillEndsAWaitBeforeItsTestsReserve(t *testing.T) {
	setTimeoutFlag(t, 200*time.Second)
	deadline := time.Now().Add(10 * time.Minute)
	for _, row := range []struct {
		name    string
		spans   []Span
		bySpan  time.Duration
		reserve time.Duration
	}{
		{name: "the default span", bySpan: DefaultSpan},
		{name: "a longer span that ends first", spans: []Span{Span(9 * time.Minute)}, bySpan: 9 * time.Minute},
		{name: "a longer span that ends after the reserve", spans: []Span{Span(9*time.Minute + 45*time.Second)}, reserve: 30 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := time.Now()
			end, ok := Context(namedDeadline{t, deadline}, row.spans...).Deadline()
			after := time.Now()
			switch {
			case !ok:
				t.Errorf("Context has no deadline")
			case row.bySpan > 0 && (end.Before(before.Add(row.bySpan)) || end.After(after.Add(row.bySpan))):
				t.Errorf("Context ends %s after its start, want its span of %s", end.Sub(before), row.bySpan)
			case row.reserve > 0 && deadline.Sub(end) != row.reserve:
				t.Errorf("Context ends %s before its test's deadline, want %s", deadline.Sub(end), row.reserve)
			}
		})
	}
}

func TestBoundedKeepsItsCallersSpare(t *testing.T) {
	t.Parallel()
	if got := Bounded(t, time.Second, time.Second); got != time.Second {
		t.Errorf("Bounded(1s, spare 1s) = %s, want its own 1s", got)
	}
	deadline, limited := t.Deadline()
	before := time.Now()
	got := Bounded(t, 100*time.Hour, 3*time.Second)
	after := time.Now()
	if !limited {
		if got != 100*time.Hour {
			t.Errorf("Bounded(100h, spare 3s) with no binary deadline = %s, want its own 100h", got)
		}
		return
	}
	if got > deadline.Sub(before)-3*time.Second || got < deadline.Sub(after)-3*time.Second {
		t.Errorf("Bounded(100h, spare 3s) = %s, want 3s short of the %s left before the binary's deadline", got, deadline.Sub(before))
	}
}

func TestAReadyValueIsReceivedAfterItsEndHasPassed(t *testing.T) {
	t.Parallel()
	ready := make(chan int, 1)
	ready <- 7
	if got, _, ok := receive(time.Now().Add(-time.Second), ready); !ok || got != 7 {
		t.Errorf("receive of a ready value after its end = %d, %t; want 7, true", got, ok)
	}
	if _, gaveUp, ok := receive(time.Now().Add(-time.Second), make(chan int)); ok || gaveUp.IsZero() {
		t.Errorf("receive of nothing after its end = %t, gave up at %s; want false at a recorded time", ok, gaveUp)
	}
}

const reserveCopy = "LEGION_TESTWAIT_RESERVE_COPY"

var copyReserve = regexp.MustCompile(`(?m)^remaining reserve (\S+) (\S+)$`)

func TestRemainingUnderAShortBinaryBudgetKeepsAQuarterOfIt(t *testing.T) {
	t.Parallel()
	if os.Getenv(reserveCopy) != "" {
		deadline, limited := t.Deadline()
		if !limited {
			t.Fatal("the copy runs with no binary deadline")
		}
		before := time.Now()
		left := Remaining(t)
		after := time.Now()
		_, _ = fmt.Printf("remaining reserve %s %s\n", deadline.Sub(after.Add(left)), deadline.Sub(before.Add(left)))
		return
	}
	const timeout = 8 * time.Second
	out, err := runCopy(t, "^TestRemainingUnderAShortBinaryBudgetKeepsAQuarterOfIt$", timeout)
	if err != nil {
		t.Fatalf("the copy under -test.timeout %s failed: %v\n%s", timeout, err, out)
	}
	match := copyReserve.FindStringSubmatch(out)
	if match == nil {
		t.Fatalf("the copy under -test.timeout %s printed no reserve:\n%s", timeout, out)
	}
	least, err := time.ParseDuration(match[1])
	if err != nil {
		t.Fatal(err)
	}
	most, err := time.ParseDuration(match[2])
	if err != nil {
		t.Fatal(err)
	}
	if want := timeout / 4; want < least || want > most {
		t.Errorf("under -test.timeout %s, Remaining leaves between %s and %s before the binary's deadline, want %s", timeout, least, most, want)
	}
}

func runCopy(t *testing.T, test string, timeout time.Duration) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(Context(t), os.Args[0], "-test.run="+test, "-test.timeout="+timeout.String())
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		switch {
		case name == "XML_OUTPUT_FILE", strings.HasPrefix(name, "TEST_"), strings.HasPrefix(name, "TESTBRIDGE_"),
			strings.HasPrefix(name, "GO_TEST_"), strings.HasPrefix(name, "LEGION_GO_"), strings.HasPrefix(name, "LEGION_DEADLINE_"):
			continue
		}
		cmd.Env = append(cmd.Env, variable)
	}
	cmd.Env = append(cmd.Env, reserveCopy+"=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func setTimeoutFlag(t *testing.T, timeout time.Duration) {
	t.Helper()
	given := flag.Lookup("test.timeout").Value.String()
	t.Cleanup(func() {
		if err := flag.Set("test.timeout", given); err != nil {
			t.Error(err)
		}
	})
	if err := flag.Set("test.timeout", timeout.String()); err != nil {
		t.Fatal(err)
	}
}
