package capacity

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// CronTimes is each calendar moment in [from, end) at which GitHub starts a run of a schedule's
// cron string: GitHub's POSIX cron syntax of five fields — minute, hour, day of the month, month,
// day of the week (0 or 7 is Sunday) — each `*`, a value, a range `a-b`, a step `*/n` or `a-b/n`,
// or a comma list of those, read in UTC, as GitHub reads every schedule. Where both the day of the
// month and the day of the week are restricted, a day matching either matches, as cron's rule is.
// A string of another shape is refused, naming it, never read as no moment at all.
func CronTimes(cron string, from, end time.Time) ([]time.Time, error) {
	fields := strings.Fields(cron)
	if len(fields) != 5 {
		return nil, fmt.Errorf("the cron string %q has %d fields, not five", cron, len(fields))
	}
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	var sets [5]map[int]bool
	var any [5]bool
	for i, field := range fields {
		set, all, err := cronField(field, bounds[i][0], bounds[i][1])
		if err != nil {
			return nil, fmt.Errorf("the cron string %q: field %d: %w", cron, i+1, err)
		}
		sets[i], any[i] = set, all
	}
	if sets[4][7] {
		sets[4][0] = true
	}
	var out []time.Time
	start := from.UTC().Truncate(time.Minute)
	if start.Before(from) {
		start = start.Add(time.Minute)
	}
	for at := start; at.Before(end); at = at.Add(time.Minute) {
		if !sets[0][at.Minute()] || !sets[1][at.Hour()] || !sets[3][int(at.Month())] {
			continue
		}
		dom, dow := sets[2][at.Day()], sets[4][int(at.Weekday())]
		day := dom && dow
		if !any[2] && !any[4] {
			day = dom || dow
		}
		if day {
			out = append(out, at)
		}
	}
	return out, nil
}

// cronField is the set of values one cron field names between low and high, and whether it is
// unrestricted (`*`).
func cronField(field string, low, high int) (map[int]bool, bool, error) {
	set := map[int]bool{}
	for _, part := range strings.Split(field, ",") {
		rangePart, stepPart, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			n, err := strconv.Atoi(stepPart)
			if err != nil || n < 1 {
				return nil, false, fmt.Errorf("%q has no step of one or more", part)
			}
			step = n
		}
		from, to := low, high
		switch {
		case rangePart == "*":
		case strings.Contains(rangePart, "-"):
			a, b, _ := strings.Cut(rangePart, "-")
			x, errA := strconv.Atoi(a)
			y, errB := strconv.Atoi(b)
			if errA != nil || errB != nil || x > y {
				return nil, false, fmt.Errorf("%q is no range", part)
			}
			from, to = x, y
		default:
			x, err := strconv.Atoi(rangePart)
			if err != nil {
				return nil, false, fmt.Errorf("%q is no value", part)
			}
			from, to = x, x
			if stepped {
				to = high
			}
		}
		if from < low || to > high {
			return nil, false, fmt.Errorf("%q falls outside %d-%d", part, low, high)
		}
		for v := from; v <= to; v += step {
			set[v] = true
		}
	}
	return set, field == "*", nil
}
