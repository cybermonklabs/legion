package fit

import (
	"cmp"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// This file writes the forecast of R5 as a document a person reads: plain Markdown, one
// sentence a line, and short words (ASD-STE100).

// Write writes the forecast as a Markdown document: what was forecast, from which windows and
// under which rule; a row for each measure of R4 with the record's value, the forecast's mean
// with its 95% interval, the error, the relative error and the value of the run with the
// window's recorded lengths and outcomes; the five measures with the largest relative errors,
// each with its cause and the assumptions of R3 it puts in doubt; each signal's recorded and
// forecast rate; the conflicts by phase and each read git could not answer; and the
// classifier's agreement with GitHub's own removal reasons.
func (r Result) Write(w io.Writer) error {
	out := &lines{w: w}
	out.line("# The forecast of %s", r.Window)
	out.line("")
	out.line("This document shows how well the rule that %s ran forecasts that window when the window is held out (R5).", r.Window)
	out.line("The window is the project %s, from %s to %s.", r.Project, sim.Moment(r.From), sim.Moment(r.To))
	out.line("Its file has the sha256 `%s`.", r.SHA256)
	out.line("The simulator that made this forecast is at the commit `%s`.", r.Commit)
	out.line("The forecast ran %s.", seedWords(r.Seeds))
	for _, rule := range r.Rules {
		out.line("The %s rule is `%s`.", rule.Kind, rule.Rule)
	}
	for _, settings := range r.Settings {
		out.settings(settings)
	}
	out.line("The forecast also ran the window with its recorded lengths and outcomes, which the last value of each row gives.")
	out.line("A row where that run is near the record and the forecast is not points at the models; a row where both are far from the record points at the rule.")
	out.line("")
	out.line("## R3: conservative recorded slot demand")
	out.line("")
	out.line("Unknown recorded binding state affects %s issue-hours in this window.", sim.Number(r.RecordedR3.UnknownBindingIssueHours))
	if r.RecordedR3.FirstDay != nil {
		out.line("It affects %s issue-hours in the first day.", sim.Number(r.RecordedR3.FirstDay.UnknownBindingIssueHours))
	}
	if r.RecordedR3.Warning != "" {
		out.line("%s", r.RecordedR3.Warning)
	}
	out.line("This is assumption-exposure metadata, not an R4 measurement.")
	out.line("")

	out.line("## The fit")
	out.line("")
	out.line("The models come from these windows, and from no other:")
	out.line("")
	out.line("| window | sha256 | project | from | to |")
	out.line("| --- | --- | --- | --- | --- |")
	for _, each := range r.Manifest.Windows {
		out.line("| %s | `%s` | %s | %s | %s |", each.Name, each.SHA256, each.Project, sim.Moment(each.From), sim.Moment(each.To))
	}
	out.line("")
	out.line("None of them is %s, the window this forecast is of.", r.Window)
	out.line("The models were fitted by the simulator at the commit `%s`.", r.Manifest.Commit)
	out.line("")
	out.line("| model | parameter | value |")
	out.line("| --- | --- | --- |")
	for _, each := range r.Manifest.Parameters {
		out.line("| %s | %s | %s |", each.Model, each.Name, sim.Number(each.Value))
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
		out.line("| %s | %s | %s | %s to %s | %s | %s | %s |", row.Measure, sim.Number(row.Recorded), sim.Number(row.Mean),
			sim.Number(row.Low), sim.Number(row.High), sim.Number(row.Error), sim.Number(row.Relative), sim.Number(row.WithRecorded))
	}
	out.line("")

	out.line("## The five largest errors")
	out.line("")
	out.line("| measure | relative error | cause | assumptions of R3 in doubt |")
	out.line("| --- | --- | --- | --- |")
	for _, miss := range r.Largest {
		out.line("| %s | %s | %s | %s |", miss.Measure, sim.Number(miss.Relative), miss.Cause, numbers(miss.Assumptions))
	}
	out.line("")

	out.line("## The signals")
	out.line("")
	out.line("| signal | unit | recorded | forecast | error |")
	out.line("| --- | --- | --- | --- | --- |")
	for _, rate := range r.Signals {
		out.line("| %s | %s | %s | %s | %s |", rate.Signal, rate.Unit, sim.Number(rate.Recorded), sim.Number(rate.Forecast), sim.Number(rate.Error))
	}
	out.line("")

	out.line("## The conflicts by phase")
	out.line("")
	out.line("The forecast column is the mean over the seeds the forecast ran.")
	out.line("")
	out.line("| phase | recorded | forecast |")
	out.line("| --- | --- | --- |")
	for _, each := range r.Conflicts {
		out.line("| %s | %d | %s |", each.Phase, each.Recorded, sim.Number(each.Forecast))
	}
	out.line("")
	out.line("The forecast's first seed answered %d reads of a merge state the daemon's log holds and %d its reader built.",
		r.ReadsLogged, r.ReadsBuilt)
	out.line("")

	out.line("## The reads git could not answer")
	out.line("")
	out.line("A forecast draws every conflict from the models (R5).")
	out.line("Of the questions the forecast's first seed answered, these are the ones no run of this window can answer from git: the window holds no verdict of git's for them, so every rule, seed and slowdown sends them to the model.")
	out.line("The lacks column is the reason the window's own collection records for the input it lacks for each, and the last column is what that collection says of it.")
	out.line("Where the collection records none, the lacks column gives what the run's reading of the window's verdicts lacked, and the last column is empty: the verdicts the window holds then answer another question than the run asked.")
	out.line("")
	if len(r.Unanswered) == 0 {
		out.line("The forecast's first seed met none: git could answer every question it asked.")
	} else {
		out.line("| repository | pull request | head | base or other head | lacks | what the collection says |")
		out.line("| --- | --- | --- | --- | --- | --- |")
	}
	for _, read := range r.Unanswered {
		against := read.Base
		if read.With != 0 {
			against = fmt.Sprintf("#%d %s", read.With, read.OtherHead)
		}
		out.line("| %s | #%d | %s | %s | %s | %s |", read.Repo, read.PullRequest, read.Head, against,
			cmp.Or(read.Lacks, read.Reason), read.Detail)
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

// settings says where the settings a merge queue ran with came from and from when. A version of
// the ruleset's history is in force from its time on. Settings taken from the branch's rules,
// where GitHub refused that history, stand for the whole window, and the collection read them at
// the time the line gives.
func (l *lines) settings(used sim.QueueSettingsUsed) {
	queue := "The merge queue of " + used.Repo
	if used.Branch != "" {
		queue += " on the branch " + used.Branch
	}
	switch used.Source {
	case string(raw.SettingsHistory):
		l.line("%s ran with the settings of a version of its ruleset's history, in force from %s on.", queue, sim.Moment(used.From))
	case string(raw.SettingsTaken):
		l.line("%s ran with the settings of the branch's rules that the collection read at %s.", queue, sim.Moment(used.ReadAt))
		l.line("GitHub refused the ruleset's history, so the window takes these settings for the whole window.")
	default:
		l.line("%s ran with settings whose source the window gives as %q, in force from %s on.", queue, used.Source, sim.Moment(used.From))
	}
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
