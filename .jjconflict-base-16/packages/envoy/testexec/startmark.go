package testexec

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const clockTick = 10 * time.Millisecond

func MarkStart(to string) string {
	return `read -r up </proc/uptime; read -r stat </proc/self/stat; printf '%s\n%s\n' "$up" "$stat" >` + to
}

func MarkNow(to string) string {
	return `read -r up </proc/uptime; printf '%s\n' "$up" >` + to
}

func ReadNowMark(path string) (time.Duration, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	at, err := uptimeOf(strings.TrimSuffix(string(raw), "\n"))
	if err != nil {
		return 0, fmt.Errorf("the mark %s: %w", path, err)
	}
	return at, nil
}

type startMark struct{ Started, Reached time.Duration }

func readStartMark(path string) (startMark, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return startMark{}, err
	}
	up, stat, ok := strings.Cut(strings.TrimSuffix(string(raw), "\n"), "\n")
	if !ok {
		return startMark{}, fmt.Errorf("the start mark %s holds no stat line: %q", path, raw)
	}
	mark, err := parseStartMark(up, stat)
	if err != nil {
		return startMark{}, fmt.Errorf("the start mark %s: %w", path, err)
	}
	return mark, nil
}

func parseStartMark(uptime, stat string) (startMark, error) {
	reached, err := uptimeOf(uptime)
	if err != nil {
		return startMark{}, err
	}
	started, err := starttimeOf(stat)
	if err != nil {
		return startMark{}, err
	}
	return startMark{Started: started, Reached: reached}, nil
}

func starttimeOf(stat string) (time.Duration, error) {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, fmt.Errorf("no stat line: %q", stat)
	}
	const starttime = 22 - 3
	fields := strings.Fields(stat[end+1:])
	if len(fields) <= starttime {
		return 0, fmt.Errorf("no starttime: %q", stat)
	}
	ticks, err := strconv.ParseInt(fields[starttime], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("starttime %q: %w", fields[starttime], err)
	}
	return time.Duration(ticks) * clockTick, nil
}

func uptimeOf(line string) (time.Duration, error) {
	seconds, _, _ := strings.Cut(strings.TrimSpace(line), " ")
	value, err := strconv.ParseFloat(seconds, 64)
	if err != nil {
		return 0, fmt.Errorf("read the uptime %q: %w", line, err)
	}
	return time.Duration(math.Round(value*float64(time.Second/clockTick))) * clockTick, nil
}

func SinceBoot(t testing.TB) time.Duration {
	t.Helper()
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		t.Fatalf("read the time since boot: %v", err)
	}
	now, err := uptimeOf(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return now
}

const clockSlack = 2 * clockTick

func checkStarted(started, called time.Duration) error {
	if started >= called-clockSlack {
		return nil
	}
	return fmt.Errorf("the kernel made it %s before the call, which no start can be: this machine's /proc/uptime and its processes' start times are not one clock", called-started)
}

func StartedAfter(t testing.TB, path string, called time.Duration) time.Duration {
	t.Helper()
	mark, err := readStartMark(path)
	if err != nil {
		t.Fatalf("read the command's start mark: %v", err)
	}
	if err := checkStarted(mark.Started, called); err != nil {
		t.Fatalf("the command's start mark says %v, so this row cannot read when the command started", err)
	}
	return mark.Started - called
}
