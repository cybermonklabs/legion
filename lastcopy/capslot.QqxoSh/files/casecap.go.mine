package bzltestutil

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

type caseClock struct {
	since   time.Time
	elapsed time.Duration
	paused  bool
	running map[string]int
	blocked bool
	mark    time.Time
	wait    time.Duration
}

func (clock *caseClock) advance(now time.Time) {
	if clock.blocked {
		clock.wait += now.Sub(clock.mark)
	}
	clock.mark = now
}

func (clock *caseClock) allWaiting() bool {
	if clock.paused {
		return false
	}
	waiting := false
	for name, open := range clock.running {
		if open > 0 {
			waiting = true
			continue
		}
		descendantWaits := false
		for other, otherOpen := range clock.running {
			if otherOpen > 0 && strings.HasPrefix(other, name+"/") {
				descendantWaits = true
				break
			}
		}
		if !descendantWaits {
			return false
		}
	}
	return waiting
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

func (c *caseCap) fault(format string, args ...any) {
	if c.err == nil {
		c.err = fmt.Errorf(format, args...)
	}
}

func (c *caseCap) observe(action, name string) {
	if name == "" || strings.HasPrefix(name, "Benchmark") {
		return
	}
	switch action {
	case "run", "pause", "cont", "pass", "skip", "fail":
	default:
		return
	}
	top, _, descendant := strings.Cut(name, "/")
	clock := c.active[top]
	if descendant {
		if clock == nil || clock.paused {
			return
		}
		if clock.running[name] > 0 {
			c.fault("framed %s for %s while it waits for a slot", action, name)
		}
		clock.advance(c.now())
		if action == "run" || action == "cont" {
			clock.running[name] = 0
		} else {
			delete(clock.running, name)
		}
		clock.blocked = clock.allWaiting()
		return
	}
	if (action == "run") == (clock != nil) || (clock != nil && (action == "cont") != clock.paused) {
		c.fault("unexpected framed %s for %s", action, name)
		return
	}
	c.ended = false
	now := c.now()
	if action == "run" {
		clock = &caseClock{running: make(map[string]int)}
		c.active[name] = clock
	}
	clock.advance(now)
	if action != "run" && action != "cont" {
		for test, open := range clock.running {
			if open > 0 {
				c.fault("framed %s for %s while %s waits for a slot", action, name, test)
			}
		}
	}
	switch action {
	case "run", "cont":
		clock.since = now
		clock.paused = false
		clock.running[name] = 0
	case "pause":
		clock.elapsed += now.Sub(clock.since)
		clock.paused = true
		delete(clock.running, name)
	default:
		delete(c.active, name)
		c.completed++
		record := struct {
			Case    string  `json:"case"`
			Status  string  `json:"status"`
			Seconds float64 `json:"seconds"`
			Wait    float64 `json:"wait,omitempty"`
		}{name, action, (clock.elapsed + now.Sub(clock.since)).Seconds(), clock.wait.Seconds()}
		if c.err == nil {
			c.err = c.out.Encode(record)
		}
	}
	clock.blocked = clock.allWaiting()
}

var (
	slotWait = []byte("=== WAIT  ")
	slotWake = []byte("=== WAKE  ")
)

func (c *caseCap) slot(line []byte) bool {
	name, begin := bytes.CutPrefix(line, slotWait)
	if !begin {
		var end bool
		if name, end = bytes.CutPrefix(line, slotWake); !end {
			return false
		}
	}
	test := string(name)
	top, _, _ := strings.Cut(test, "/")
	clock := c.active[top]
	open, running := 0, false
	if clock != nil && !clock.paused {
		open, running = clock.running[test]
	}
	if !running || (!begin && open == 0) {
		c.fault("unexpected framed %s", strings.TrimSpace(string(line)))
		return true
	}
	clock.advance(c.now())
	if begin {
		open++
	} else {
		open--
	}
	clock.running[test] = open
	clock.blocked = clock.allWaiting()
	return true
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

// Set the testing flag before user TestMain, and reserve it even when TestMain parses flags.
func ForceCaseFraming() {
	if os.Getenv("LEGION_GO_CASE_FRAME") != "1" {
		return
	}
	os.Unsetenv("LEGION_GO_CASE_FRAME")
	f := flag.Lookup("test.v")
	if err := f.Value.Set("test2json"); err != nil {
		panic(err)
	}
	f.Value = framedVerbosity{f.Value}
}
