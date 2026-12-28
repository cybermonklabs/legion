package bzltestutil

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	reportResolution      = .01
	frameLatencyAllowance = .05
)

type caseSpan struct {
	start, end time.Time
}

type caseTest struct {
	since              time.Time
	beforePause        time.Duration
	paused             bool
	parallelDescendant bool
}

type caseBudget struct {
	span  caseSpan
	limit time.Duration
}

type caseClock struct {
	root               caseTest
	beforePause        caseSpan
	subtests           map[string]caseTest
	spans              []caseSpan
	budgets            []caseBudget
	lastSubEnd         time.Time
	parallelDescendant bool
}

func (clock *caseClock) addSpan(span caseSpan) {
	if span.start.Before(span.end) {
		clock.spans = append(clock.spans, span)
	}
}

func (clock *caseClock) total(now time.Time, seconds float64) time.Duration {
	start := clock.root.since
	beforePause := clock.beforePause.end.Sub(clock.beforePause.start)
	if clock.subtests == nil {
		return beforePause + now.Sub(start)
	}
	clock.addSpan(clock.beforePause)
	end := now
	if clock.parallelDescendant && clock.lastSubEnd.After(start) && seconds >= 0 {
		tail := now.Sub(clock.lastSubEnd)
		bound := max(0, seconds+reportResolution-beforePause.Seconds()-tail.Seconds()) + frameLatencyAllowance
		if bound < now.Sub(start).Seconds() {
			end = start.Add(time.Duration(math.Round(bound * float64(time.Second))))
		}
		clock.addSpan(caseSpan{clock.lastSubEnd, now})
	}
	clock.addSpan(caseSpan{start, end})
	return clock.elapsed()
}

func (clock *caseClock) resumeDescendant(top, name string) {
	clock.parallelDescendant = true
	for at := strings.LastIndexByte(name, '/'); at > len(top); at = strings.LastIndexByte(name[:at], '/') {
		prefix := name[:at]
		if test, ok := clock.subtests[prefix]; ok {
			test.parallelDescendant = true
			clock.subtests[prefix] = test
		}
	}
}

func (clock *caseClock) addDescendant(test caseTest, now time.Time, seconds float64) {
	span := caseSpan{test.since, now}
	if test.parallelDescendant && seconds >= 0 {
		bound := max(0, seconds+reportResolution-test.beforePause.Seconds()) + frameLatencyAllowance
		if bound < now.Sub(test.since).Seconds() {
			limit := time.Duration(math.Round(bound * float64(time.Second)))
			clock.budgets = append(clock.budgets, caseBudget{span, limit})
			return
		}
	}
	clock.addSpan(span)
}

func mergeCaseSpans(spans []caseSpan) ([]caseSpan, time.Duration) {
	slices.SortFunc(spans, func(a, b caseSpan) int { return a.start.Compare(b.start) })
	merged := spans[:0]
	var total time.Duration
	for _, span := range spans {
		if len(merged) == 0 || span.start.After(merged[len(merged)-1].end) {
			merged = append(merged, span)
			total += span.end.Sub(span.start)
		} else if last := &merged[len(merged)-1]; span.end.After(last.end) {
			total += span.end.Sub(last.end)
			last.end = span.end
		}
	}
	return merged, total
}

func uncoveredCaseTime(spans []caseSpan, window caseSpan) time.Duration {
	remaining := window.end.Sub(window.start)
	i := sort.Search(len(spans), func(i int) bool { return spans[i].end.After(window.start) })
	for ; i < len(spans) && spans[i].start.Before(window.end); i++ {
		start, end := spans[i].start, spans[i].end
		if start.Before(window.start) {
			start = window.start
		}
		if end.After(window.end) {
			end = window.end
		}
		remaining -= end.Sub(start)
	}
	return remaining
}

func (clock *caseClock) elapsed() time.Duration {
	known, total := mergeCaseSpans(clock.spans)
	if len(clock.budgets) == 0 {
		return total
	}
	estimate := total
	for _, budget := range clock.budgets {
		estimate += min(budget.limit, uncoveredCaseTime(known, budget.span))
	}
	if estimate == total {
		return total
	}
	envelope := known
	for _, budget := range clock.budgets {
		envelope = append(envelope, budget.span)
	}
	_, full := mergeCaseSpans(envelope)
	return min(estimate, full)
}

type caseCap struct {
	out        *json.Encoder
	now        func() time.Time
	active     map[string]*caseClock
	ended      bool
	failed     bool
	completed  int
	allowEmpty bool
	err        error
}

func newCaseCap(out io.Writer, allowEmpty bool) *caseCap {
	return &caseCap{
		out:        json.NewEncoder(out),
		now:        time.Now,
		active:     make(map[string]*caseClock),
		allowEmpty: allowEmpty,
	}
}

func (c *caseCap) observe(action, name string, seconds float64) {
	top, _, subtest := strings.Cut(name, "/")
	if top == "" || strings.HasPrefix(top, "Benchmark") {
		return
	}
	switch action {
	case "run", "pause", "cont", "pass", "skip", "fail":
	default:
		return
	}
	clock := c.active[top]
	var test caseTest
	var active bool
	if clock != nil {
		if subtest {
			test, active = clock.subtests[name]
		} else {
			test, active = clock.root, true
		}
	}
	terminal := action == "pass" || action == "skip" || action == "fail"
	if (subtest && clock == nil) || (action == "run") == active ||
		(active && (action == "cont") != test.paused) ||
		(terminal && !subtest && len(clock.subtests) != 0) {
		if c.err == nil {
			c.err = fmt.Errorf("unexpected framed %s for %s", action, name)
		}
		return
	}
	c.ended = false
	now := c.now()
	switch action {
	case "run":
		if !subtest {
			c.active[top] = &caseClock{root: caseTest{since: now}}
			return
		}
		test.since = now
		if clock.subtests == nil {
			clock.subtests = make(map[string]caseTest)
		}
	case "cont":
		test.since = now
		if subtest {
			clock.resumeDescendant(top, name)
		}
		test.paused = false
	case "pause":
		span := caseSpan{test.since, now}
		test.paused = true
		if subtest {
			test.beforePause = now.Sub(test.since)
			clock.addSpan(span)
		} else {
			clock.beforePause = span
		}
	default:
		if subtest {
			clock.lastSubEnd = now
			clock.addDescendant(test, now, seconds)
			delete(clock.subtests, name)
			return
		}
		delete(c.active, top)
		c.completed++
		elapsed := clock.total(now, seconds)
		record := struct {
			Case    string  `json:"case"`
			Status  string  `json:"status"`
			Seconds float64 `json:"seconds"`
		}{name, action, elapsed.Seconds()}
		if c.err == nil {
			c.err = c.out.Encode(record)
		}
		return
	}
	if subtest {
		clock.subtests[name] = test
	} else {
		clock.root = test
	}
}

func (c *caseCap) unfinished() error {
	if len(c.active) == 0 {
		return nil
	}
	names := make([]string, 0, len(c.active))
	for name := range c.active {
		names = append(names, name)
	}
	sort.Strings(names)
	return fmt.Errorf("unfinished Go cases: %s", strings.Join(names, ", "))
}

func (c *caseCap) end(status string) {
	if err := c.unfinished(); err != nil && c.err == nil {
		c.err = err
	}
	c.ended = true
	c.failed = c.failed || status != "PASS"
}

func (c *caseCap) finish(passed bool) error {
	if err := c.unfinished(); err != nil {
		return err
	}
	if c.err != nil {
		return c.err
	}
	if !passed {
		return nil
	}
	if c.failed {
		return fmt.Errorf("a framed package FAIL from Go testing.M.Run, but the test binary exited 0")
	}
	if !c.ended {
		return fmt.Errorf("no framed package PASS from Go testing.M.Run")
	}
	if c.completed == 0 && !c.allowEmpty {
		return fmt.Errorf("Go testing.M.Run passed without running any case")
	}
	return c.out.Encode(struct {
		Complete bool `json:"complete"`
	}{true})
}

// Read flag boundaries without calling user flag setters in the supervising process.
func caseOptions(args []string, tests, unsharded int) (list, allowEmpty bool) {
	testing.Init()
	var listPattern, run, skip, fuzz string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			break
		}
		key, value, explicit := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		f := flag.Lookup(key)
		if f == nil {
			break
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !explicit && (!ok || !b.IsBoolFlag()) {
			if len(args) == 0 {
				break
			}
			value, args = args[0], args[1:]
		}
		switch key {
		case "test.list":
			listPattern = value
		case "test.run":
			run = value
		case "test.skip":
			skip = value
		case "test.fuzz":
			fuzz = value
		}
	}
	total, _ := strconv.Atoi(os.Getenv("TEST_TOTAL_SHARDS"))
	index, err := strconv.Atoi(os.Getenv("TEST_SHARD_INDEX"))
	emptyShard := err == nil && total > 1 && index >= tests && index < total
	return listPattern != "", (unsharded == 0 && (tests == 0 || emptyShard)) ||
		run != "" || skip != "" || fuzz != "" || os.Getenv("TESTBRIDGE_TEST_ONLY") != ""
}

type framedVerbosity struct{ flag.Value }

func (framedVerbosity) Set(string) error { return nil }
func (framedVerbosity) IsBoolFlag() bool { return true }

const caseFrameEnv = "GO_TEST_CASE_FRAME"

// Set the testing flag before user TestMain, and reserve it even when TestMain parses flags.
func ForceCaseFraming() {
	if os.Getenv(caseFrameEnv) != "1" {
		return
	}
	os.Unsetenv(caseFrameEnv)
	f := flag.Lookup("test.v")
	if err := f.Value.Set("test2json"); err != nil {
		panic(err)
	}
	f.Value = framedVerbosity{f.Value}
}

func EndCaseFraming() {
	os.Unsetenv(caseFrameEnv)
}
