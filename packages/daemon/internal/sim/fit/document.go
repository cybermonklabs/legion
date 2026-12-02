package fit

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// This file writes the forecast of R5 as a document a person reads: plain Markdown, one
// sentence a line, and short words (ASD-STE100).

// Write writes the forecast as a Markdown document: what was forecast, from which windows and
// under which rule; a row for each measure of R4 with the record's value, the forecast's mean
// with its 95% interval, the error, the relative error and the value of the run with the
// window's recorded lengths and outcomes; the five measures with the largest relative errors,
// each with its cause and the assumptions of R3 it puts in doubt; each signal's recorded and
// forecast rate; the conflicts by phase; and the classifier's agreement with GitHub's own
// removal reasons.
func (r Result) Write(w io.Writer) error {
	out := &lines{w: w}
	out.line("# The forecast of %s", r.Window)
	out.line("")
	out.line("This document shows how well the rule that %s ran forecasts that window when the window is held out (R5).", r.Window)
	out.line("The window is the project %s, from %s to %s.", r.Project, moment(r.From), moment(r.To))
	out.line("Its file has the sha256 `%s`.", r.SHA256)
	out.line("The simulator that made this forecast is at the commit `%s`.", r.Commit)
	out.line("The forecast ran %s.", seedWords(r.Seeds))
	for _, rule := range r.Rules {
		out.line("The %s rule is `%s`.", rule.Kind, rule.Rule)
	}
	for _, settings := range r.Settings {
		out.line("The merge queue of %s ran with the settings from %s, which the window took from the %s.",
			settings.Repo, moment(settings.From), settings.Source)
	}
	if r.RanWithRecorded {
		out.line("The forecast also ran the window with its recorded lengths and outcomes, which the last value of each row gives.")
		out.line("A row where that run is near the record and the forecast is not points at the models; a row where both are far from the record points at the rule.")
	}
	out.line("")

	out.line("## The fit")
	out.line("")
	out.line("The models come from these windows, and from no other:")
	out.line("")
	out.line("| window | sha256 | project | from | to |")
	out.line("| --- | --- | --- | --- | --- |")
	for _, each := range r.Manifest.Windows {
		out.line("| %s | `%s` | %s | %s | %s |", each.Name, each.SHA256, each.Project, moment(each.From), moment(each.To))
	}
	out.line("")
	out.line("None of them is %s, the window this forecast is of.", r.Window)
	out.line("The models were fitted by the simulator at the commit `%s`.", r.Manifest.Commit)
	out.line("")
	out.line("| model | parameter | value |")
	out.line("| --- | --- | --- |")
	for _, each := range r.Manifest.Parameters {
		out.line("| %s | %s | %s |", each.Model, each.Name, number(each.Value))
	}
	out.line("")
	for _, each := range r.Distributions {
		out.line("The forecast made %d draws of %s, from %s.", each.Draws, each.Name, each.From)
	}
	out.line("")

	out.line("## The measures")
	out.line("")
	out.line("Each row is one measure of R4 over the window.")
	out.line("The error is the forecast mean less the recorded value.")
	out.line("The relative error is the error over the recorded value, with a floor of one unit of the measure, so that measures in different units compare.")
	out.line("")
	out.line("| measure | recorded | forecast mean | 95%% interval | error | relative error | recorded lengths |")
	out.line("| --- | --- | --- | --- | --- | --- | --- |")
	for _, row := range r.Rows {
		out.line("| %s | %s | %s | %s | %s | %s | %s |", row.Measure, number(row.Recorded), number(row.Mean),
			row.Interval, number(row.Error), number(row.Relative), number(row.WithRecorded))
	}
	out.line("")

	out.line("## The five largest errors")
	out.line("")
	out.line("| measure | relative error | cause | assumptions of R3 in doubt |")
	out.line("| --- | --- | --- | --- |")
	for _, miss := range r.Largest {
		out.line("| %s | %s | %s | %s |", miss.Measure, number(miss.Relative), miss.Cause, numbers(miss.Assumptions))
	}
	out.line("")

	out.line("## The signals")
	out.line("")
	out.line("| signal | unit | recorded | forecast | error |")
	out.line("| --- | --- | --- | --- | --- |")
	for _, rate := range r.Signals {
		out.line("| %s | %s | %s | %s | %s |", rate.Signal, rate.Unit, number(rate.Recorded), number(rate.Forecast), number(rate.Error))
	}
	out.line("")

	out.line("## The conflicts by phase")
	out.line("")
	out.line("The forecast column is the mean over the seeds the forecast ran.")
	out.line("")
	out.line("| phase | recorded | forecast |")
	out.line("| --- | --- | --- |")
	for _, each := range r.Conflicts {
		out.line("| %s | %d | %s |", each.Phase, each.Recorded, number(each.Forecast))
	}
	out.line("")

	out.line("## The classifier")
	out.line("")
	out.line("The reader gave the cause of %d removals from GitHub's REST facts.", r.Agreement.Removals)
	if r.Agreement.Reasons == 0 {
		out.line("The window holds no reason from GitHub to compare those causes with.")
	} else {
		out.line("GitHub's own reasons cover %d of the removals, and the reader's cause agrees with %d of them.",
			r.Agreement.Reasons, r.Agreement.Agreed)
	}
	return out.err
}

// lines writes one line at a time and keeps the first error.
type lines struct {
	w   io.Writer
	err error
}

// line writes one line of the document.
func (l *lines) line(format string, a ...any) {
	if l.err != nil {
		return
	}
	_, l.err = fmt.Fprintf(l.w, format+"\n", a...)
}

// moment is a moment of the document, written as the record writes one.
func moment(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339)
}

// number is a value as the document writes it: its shortest form that reads back as the same
// number.
func number(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// numbers is a list of whole numbers separated by commas, and "none" for an empty list.
func numbers(each []int) string {
	if len(each) == 0 {
		return "none"
	}
	words := make([]string, len(each))
	for at, number := range each {
		words[at] = strconv.Itoa(number)
	}
	return strings.Join(words, ", ")
}

// seedWords names the seeds a forecast ran, as a range where they run from one to the next.
func seedWords(seeds []uint64) string {
	if len(seeds) == 0 {
		return "no seed"
	}
	run := true
	for at := 1; at < len(seeds); at++ {
		run = run && seeds[at] == seeds[at-1]+1
	}
	if len(seeds) == 1 {
		return fmt.Sprintf("on the one seed %d", seeds[0])
	}
	if run {
		return fmt.Sprintf("on the %d seeds from %d to %d", len(seeds), seeds[0], seeds[len(seeds)-1])
	}
	words := make([]string, len(seeds))
	for at, seed := range seeds {
		words[at] = strconv.FormatUint(seed, 10)
	}
	return "on the seeds " + strings.Join(words, ", ")
}
