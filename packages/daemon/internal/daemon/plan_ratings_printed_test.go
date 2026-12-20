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

// ownerStepsDefault is the default steps of a project that names none as the run's plan record
// names them on Dispatch, one word for each serial step (plan.Words, record.PlanRecordTask).
// It is typed here rather than read from the production list, so a change of that list fails the
// tests that read them.
var ownerStepsDefault = []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}

// readScriptPassed is whether out, the output of plan-ratings-read.sh for line's issue, holds its
// PASS line naming the issue's plan and ratings as `dispatch plans` printed them, which is how the
// script prints them: no encoding of the driver's own stands between the two.
func readScriptPassed(out string, line planLine) bool {
	return strings.Contains(out, fmt.Sprintf("PASS: %s: plan %s, ratings %s, time ", line.issue, line.plan, line.printedRatings))
}

// defaultPlanPrinted is the default plan as `dispatch plans` prints it: its source, its one task
// and that task's steps, the project's default steps of a project that names none
// (ownerStepsDefault).
func defaultPlanPrinted() string {
	return fmt.Sprintf("default (1 tasks: %s)", strings.Join(ownerStepsDefault, " "))
}

// planLine is one finished issue as `dispatch plans` prints it: `<ISSUE> closed <closed_at> plan
// <plan> ratings <ratings> time <time> failed steps <n> on set model <on> off <off> unknown
// <unknown> fixes <n>` (envoy-client's plans.ts), the line of an issue in no experiment's group,
// which every issue read here and in the live proof is; the command leaves ` fixes <n>` out where
// the Dispatch that answered sends no count of fixes, and the line of an issue of a group adds
// ` variant <experiment>/<variant>` at its end. printedRatings is the ratings' text as printed,
// and ratings is that text read.
type planLine struct {
	text, issue, closed, plan, printedRatings, time string
	ratings                                         []printedRating
	failed                                          int
	counts                                          setModelCounts
}

// setModelCounts is an issue's step records that name an agent, as `dispatch plans` prints them.
// They are counted against the model each one's role was set to: on it alone, off it, and unknown.
// Each is `-` where the Dispatch that answered counts none.
type setModelCounts struct{ on, off, unknown string }

// String is the counts as `dispatch plans` prints them.
func (c setModelCounts) String() string {
	return fmt.Sprintf("on set model %s off %s unknown %s", c.on, c.off, c.unknown)
}

// printedRating is one rating as `dispatch plans` prints it: `<rating>/<most> <reason as JSON>`,
// most the top of the daemon's scale (steprecord.RatingMost), the contract's LEGION_PLAN_RATING_MOST,
// which plans.ts prints each rating out of.
type printedRating struct {
	rating int
	reason string
}

// planHeaderPattern reads the header of a read with `--since`, `<project>: <n> finished issues`,
// with nothing after it, anchored as plan-ratings-read.sh's awk anchors it.
// planDefaultHeaderPattern reads the header of the driver's own read with no `--since`, which lists
// the newest finished issues with a plan or a rating and counts them and every finished issue,
// with nothing after it; the script never reads that header, since it always reads with
// `--since`. n is the count of lines that follow.
var (
	planHeaderPattern        = regexp.MustCompile(`^(\S+): (\d+) finished issues$`)
	planDefaultHeaderPattern = regexp.MustCompile(`^(\S+): (\d+) of \d+ finished issues with a plan or a rating; \d+ finished in all; --since <RFC 3339 time> prints every finished issue closed since then$`)
)

// planLinePattern reads one finished issue's line, as plan-ratings-read.sh's awk anchors it: it
// ends in its three counts, then its count of fixes where the line holds one, then its variant
// where it names one. The ratings are read apart (parseRatings), and no check of the driver reads
// the count of fixes or the variant.
var planLinePattern = regexp.MustCompile(`^(\S+) closed (\S+) plan (none|(?:default|owner) \(\d+ tasks: [^)]*\)) ratings (none|.*) time (-|\d+h\d+m) failed steps (\d+) on set model (-|\d+) off (-|\d+) unknown (-|\d+)(?: fixes \d+)?(?: variant [a-z0-9-]+/[a-z0-9-]+)?$`)

// parsePlans reads the output of `dispatch plans --project project`: either header, then exactly n
// lines of issues.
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

// ratingHeadPattern reads the head of one printed rating, `<rating>/<most> "`: a whole number, then
// the top of the daemon's scale, then the quotation mark that opens the reason.
var ratingHeadPattern = regexp.MustCompile(fmt.Sprintf(`^([1-9][0-9]*)/%d "`, steprecord.RatingMost))

// parseRatings reads the ratings of one line: `none`, or each rating as `<n>/<most> `, n on the
// daemon's scale (steprecord.RatingLeast to steprecord.RatingMost), and one JSON string, separated
// by `, ` outside those strings.
func parseRatings(text string) ([]printedRating, error) {
	if text == "none" {
		return nil, nil
	}
	var ratings []printedRating
	for rest := text; ; {
		// The reason is a JSON string, as plans.ts prints it: a `null` in its place, which Decode
		// would take as an empty reason, is no rating, and neither is a space before the string,
		// which Decode would skip (plan-ratings-read.sh's ratingsOf refuses both).
		head := ratingHeadPattern.FindStringSubmatch(rest)
		if head == nil {
			return nil, fmt.Errorf("the ratings %q: %q is no `<n>/%d \"<reason>\"` rating", text, rest, steprecord.RatingMost)
		}
		rating, err := strconv.Atoi(head[1])
		if err != nil || rating < steprecord.RatingLeast || rating > steprecord.RatingMost {
			return nil, fmt.Errorf("the ratings %q: %s is no rating of the scale %d to %d", text, head[1], steprecord.RatingLeast, steprecord.RatingMost)
		}
		// The reason's JSON string starts at its opening quotation mark, the head's last byte.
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

// failedStepsPrinted is how plansPrintedHold names an issue whose printed count of failed steps is
// got, not want.
func failedStepsPrinted(issue string, got, want int) string {
	return fmt.Sprintf("%s prints failed steps %d, want %d", issue, got, want)
}

// standInCounts is how `dispatch plans` must count read's records against their set model, as the
// walk's stand-ins leave them. A record that names no agent is in no count. Each agent of the walk
// answers only on the one model its role was set to, so each record of it is on that model. The
// merger the merge launches never registers, so the merge's counts are unknown (printedModels).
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

// plansPrintedHold says whether out, the output of `dispatch plans --project project`, lists exactly
// the issues of want, in want's order, which is newest close first. Each has the default plan, or
// `none` for an unplanned one, and its rating with its reason (or none). Each has its time, the
// hours and minutes from the earliest start to the latest end of its records. Each has its count of
// failed steps, and its records counted against their set model (standInCounts). It answers the
// lines it held, so the line in each place is the issue of want's in that place. Else it answers an
// error naming the first issue that is missing or wrong.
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
