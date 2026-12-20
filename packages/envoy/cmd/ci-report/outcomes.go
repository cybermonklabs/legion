package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specreport"
)

// listedOutcome is one line of an outcomes file, `<check id>=<step outcome>`: the check's id, the
// outcome GitHub gave the job's step that ran it, and the line's text.
type listedOutcome struct {
	check, outcome, text string
}

// loadOutcomes reads the outcomes file at path: one `<check id>=<step outcome>` for each check,
// cut at the first "=", with white space around either part passed over, and empty lines passed
// over. A line with no "=" or no id, and an id listed twice, whose outcome would then be two, are
// errors that name the line, so a file that is not one list of outcomes writes nothing.
func loadOutcomes(path string) ([]listedOutcome, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var listed []listedOutcome
	first := map[string]int{}
	for at, text := range strings.Split(string(content), "\n") {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		id, outcome, found := strings.Cut(text, "=")
		id, outcome = strings.TrimSpace(id), strings.TrimSpace(outcome)
		if !found || id == "" {
			return nil, fmt.Errorf("%s:%d: %q is no line <check id>=<step outcome>", path, at+1, text)
		}
		if line, again := first[id]; again {
			return nil, fmt.Errorf("%s:%d: check %s is listed again, after line %d, so its outcome is not one", path, at+1, id, line)
		}
		first[id] = at + 1
		listed = append(listed, listedOutcome{check: id, outcome: outcome, text: text})
	}
	return listed, nil
}

// verdictOf is the verdict R4 gives a check whose step ended with outcome, classed by the one
// table of conclusions (cievidence.Conclusion.Class): success gives pass, cancelled and skipped
// give could_not_run, and failure and every outcome GitHub does not document for a step give
// fail. GitHub documents four step outcomes, so neutral, pending, waiting and the empty text,
// which the table classes otherwise, give fail here.
func verdictOf(outcome string) string {
	conclusion := cievidence.Conclusion(outcome)
	switch {
	case conclusion.Class() == cievidence.ClassPass:
		return "pass"
	case conclusion.Class() == cievidence.ClassCancelled || conclusion.RanNothing():
		return "could_not_run"
	default:
		return "fail"
	}
}

// planOutcomes is what the reporter does for an outcomes file: for each program check of tree
// whose test part names job, in the tree's order, the verdict its listed outcome gives
// (verdictOf), with the check's line of the file as what it observed, or, where the file lists no
// outcome of it, no call; then, in the file's order, no call for each listed id that is no check
// of job, with why. It answers the plan and how many of its checks name job, which come first.
func planOutcomes(tree specgraph.Tree, job string, listed []listedOutcome) ([]specreport.Planned, int) {
	byID := make(map[string]listedOutcome, len(listed))
	for _, l := range listed {
		byID[l.check] = l
	}
	var planned []specreport.Planned
	for _, check := range tree.Checks {
		if check.Procedure != specgraph.ProcedureProgram || check.Test == nil || check.Test.Job != job {
			continue
		}
		p := specreport.Planned{Check: check.ID, Test: check.Test.Selector}
		if l, ok := byID[check.ID]; ok {
			p.Outcome, p.Observed = verdictOf(l.outcome), l.text
			if p.Outcome == "could_not_run" {
				p.Why = fmt.Sprintf("the job's step of this check ended %q, which is neither success nor failure", l.outcome)
			}
			delete(byID, check.ID)
		} else {
			p.Outcome, p.Why = specreport.OutcomeAbsent, "the outcomes file lists no outcome of this check"
		}
		planned = append(planned, p)
	}
	named := len(planned)
	for _, l := range listed {
		if _, left := byID[l.check]; !left {
			continue
		}
		p := specreport.Planned{Check: l.check, Outcome: specreport.OutcomeAbsent}
		check, ok := tree.CheckByID(l.check)
		switch {
		case !ok:
			p.Why = "the outcomes file lists it, and the spec files hold no check of that id, so no result is written"
		case check.Procedure != specgraph.ProcedureProgram || check.Test == nil:
			p.Why = "the outcomes file lists it, and it is no program check with a test part, so no job writes its result"
		default:
			p.Test = check.Test.Selector
			p.Why = fmt.Sprintf("the outcomes file lists it, and its test part names the job %q, not %q, so this job writes no result of it", check.Test.Job, job)
		}
		planned = append(planned, p)
	}
	return planned, named
}
