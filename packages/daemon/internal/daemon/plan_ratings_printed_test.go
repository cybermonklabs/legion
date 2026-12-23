//go:build e2e

// The parse of what `dispatch plans --project <PROJECT>` prints, and the check of the read
// script's PASS line, which the live proof's driver (plan_ratings_live_test.go) judges the real
// command's output with.
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/steprecord"
)

func readScriptPassed(out string, line planLine) bool {
	return strings.Contains(out, fmt.Sprintf("PASS: %s: plan %s, ratings %s, time ", line.issue, line.plan, line.printedRatings))
}

func defaultPlanPrinted() string {
	return fmt.Sprintf("default (1 tasks: %s)", strings.Join(ownerStepsDefault, " "))
}

type planLine struct {
	text, issue, closed, plan, printedRatings, time string
	ratings                                         []printedRating
	failed                                          int
	counts                                          setModelCounts
}

type setModelCounts struct{ on, off, unknown string }

// String is the counts as `dispatch plans` prints them.
func (c setModelCounts) String() string {
	return fmt.Sprintf("on set model %s off %s unknown %s", c.on, c.off, c.unknown)
}

type printedRating struct {
	rating int
	reason string
}

var (
	planHeaderPattern        = regexp.MustCompile(`^(\S+): (\d+) finished issues$`)
	planDefaultHeaderPattern = regexp.MustCompile(`^(\S+): (\d+) of \d+ finished issues with a plan or a rating; \d+ finished in all; --since <RFC 3339 time> prints every finished issue closed since then$`)
)

var planLinePattern = regexp.MustCompile(`^(\S+) closed (\S+) plan (none|(?:default|owner) \(\d+ tasks: [^)]*\)) ratings (none|.*) time (-|\d+h\d+m) failed steps (\d+) on set model (-|\d+) off (-|\d+) unknown (-|\d+)(?: fixes \d+)?(?: variant [a-z0-9-]+/[a-z0-9-]+)?$`)

func parsePlans(project, out string) ([]planLine, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	header := planHeaderPattern.FindStringSubmatch(lines[0])
	if header == nil {
		header = planDefaultHeaderPattern.FindStringSubmatch(lines[0])
	}
	if header == nil || header[1] != project {
		return nil, fmt.Errorf("the first line %q is no header `%s: <n> finished issues` or `%s: <n> of <m> finished issues with a plan or a rating; …`", lines[0], project, project)
	}
	count, err := strconv.Atoi(header[2])
	if err != nil {
		return nil, fmt.Errorf("the header %q: %v", lines[0], err)
	}
	var parsed []planLine
	for _, text := range lines[1:] {
		match := planLinePattern.FindStringSubmatch(text)
		if match == nil {
			return nil, fmt.Errorf("the line %q is no finished issue", text)
		}
		ratings, err := parseRatings(match[4])
		if err != nil {
			return nil, fmt.Errorf("the line %q: %v", text, err)
		}
		failed, err := strconv.Atoi(match[6])
		if err != nil {
			return nil, fmt.Errorf("the line %q: failed steps %v", text, err)
		}
		parsed = append(parsed, planLine{text: text, issue: match[1], closed: match[2], plan: match[3], printedRatings: match[4], ratings: ratings, time: match[5], failed: failed,
			counts: setModelCounts{on: match[7], off: match[8], unknown: match[9]}})
	}
	if len(parsed) != count {
		return nil, fmt.Errorf("the header says %d finished issues and %d lines follow it", count, len(parsed))
	}
	return parsed, nil
}

var ratingHeadPattern = regexp.MustCompile(fmt.Sprintf(`^([1-9][0-9]*)/%d "`, steprecord.RatingMost))

func parseRatings(text string) ([]printedRating, error) {
	if text == "none" {
		return nil, nil
	}
	var ratings []printedRating
	for rest := text; ; {
		head := ratingHeadPattern.FindStringSubmatch(rest)
		if head == nil {
			return nil, fmt.Errorf("the ratings %q: %q is no `<n>/%d \"<reason>\"` rating", text, rest, steprecord.RatingMost)
		}
		rating, err := strconv.Atoi(head[1])
		if err != nil || rating < steprecord.RatingLeast || rating > steprecord.RatingMost {
			return nil, fmt.Errorf("the ratings %q: %s is no rating of the scale %d to %d", text, head[1], steprecord.RatingLeast, steprecord.RatingMost)
		}
		opened := len(head[0]) - 1
		decoder := json.NewDecoder(strings.NewReader(rest[opened:]))
		var reason string
		if err := decoder.Decode(&reason); err != nil {
			return nil, fmt.Errorf("the ratings %q: the reason after %q: %v", text, rest[:opened], err)
		}
		ratings = append(ratings, printedRating{rating: rating, reason: reason})
		rest = rest[opened+int(decoder.InputOffset()):]
		if rest == "" {
			return ratings, nil
		}
		if !strings.HasPrefix(rest, ", ") {
			return nil, fmt.Errorf("the ratings %q: %q follows a rating, want `, ` or the end", text, rest)
		}
		rest = rest[2:]
	}
}

func failedStepsPrinted(issue string, got, want int) string {
	return fmt.Sprintf("%s prints failed steps %d, want %d", issue, got, want)
}

func standInCounts(read stepRecordsRead) setModelCounts {
	on, unknown := 0, 0
	for _, step := range read.records() {
		switch {
		case step.Agent == "":
		case step.Kind == "merge":
			unknown++
		default:
			on++
		}
	}
	return setModelCounts{on: strconv.Itoa(on), off: "0", unknown: strconv.Itoa(unknown)}
}

func plansPrintedHold(project, out string, want []ratedWant) ([]planLine, error) {
	lines, err := parsePlans(project, out)
	if err != nil {
		return nil, err
	}
	if len(lines) != len(want) {
		return nil, fmt.Errorf("`dispatch plans` lists %d finished issues, want %d", len(lines), len(want))
	}
	var before time.Time
	for _, line := range lines {
		closed, err := time.Parse(time.RFC3339Nano, line.closed)
		if err != nil {
			return nil, fmt.Errorf("%s prints the close %q: %v", line.issue, line.closed, err)
		}
		if !before.IsZero() && closed.After(before) {
			return nil, fmt.Errorf("%s closed at %s is printed after an issue closed at %s, want the newest close first", line.issue, closed, before)
		}
		before = closed
	}
	for place, w := range want {
		plan := defaultPlanPrinted()
		if w.unplanned {
			plan = "none"
		}
		got := lines[place]
		if got.issue != w.key {
			return nil, fmt.Errorf("`dispatch plans` prints %s in place %d, want %s: want's order is newest close first", got.issue, place+1, w.key)
		}
		started, ended := w.steps.span()
		minutes := int64(ended.Sub(started) / time.Minute)
		spent := fmt.Sprintf("%dh%dm", minutes/60, minutes%60)
		counts := standInCounts(w.steps)
		switch {
		case got.plan != plan:
			return nil, fmt.Errorf("%s prints plan %s, want plan %s", w.key, got.plan, plan)
		case w.rating == nil && len(got.ratings) != 0:
			return nil, fmt.Errorf("%s prints the ratings %+v, want none", w.key, got.ratings)
		case w.rating != nil && (len(got.ratings) != 1 || got.ratings[0] != printedRating{rating: w.rating.Rating, reason: w.rating.Reason}):
			return nil, fmt.Errorf("%s prints the ratings %+v, want the one rating %d/%d %q", w.key, got.ratings, w.rating.Rating, steprecord.RatingMost, w.rating.Reason)
		case got.time != spent:
			return nil, fmt.Errorf("%s prints time %s, want %s, from %s to %s", w.key, got.time, spent, started, ended)
		case got.failed != w.failed:
			return nil, errors.New(failedStepsPrinted(w.key, got.failed, w.failed))
		case got.counts != counts:
			return nil, fmt.Errorf("%s prints %s, want %s", w.key, got.counts, counts)
		}
	}
	return lines, nil
}
