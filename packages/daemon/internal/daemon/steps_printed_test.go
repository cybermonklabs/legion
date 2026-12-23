//go:build e2e

// The reads the live proofs make of what `dispatch steps --issue <KEY>` prints (step-records.sh,
// owner-steps.sh and experiment.sh run their drivers, built with -tags e2e).
package daemon

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type stepsPrinted struct {
	steps, tasks int
	lines        []stepLine
}

type stepLine struct {
	text                                 string
	task, kind, role, typ                string
	step, attempt                        int
	agent, model, started, ended, result string
	setModel, answered                   string
	profile                              string
}

func parseSteps(key, out string) (stepsPrinted, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var printed stepsPrinted
	header := strings.TrimPrefix(lines[0], key+": ")
	if header == lines[0] {
		return printed, fmt.Errorf("the first line %q is no header of %s", lines[0], key)
	}
	if _, err := fmt.Sscanf(header, "%d steps in %d tasks", &printed.steps, &printed.tasks); err != nil {
		return printed, fmt.Errorf("the header %q: %v", lines[0], err)
	}
	for _, text := range lines[1:] {
		if fields := strings.Fields(text); len(fields) > 2 && fields[0] == "task" && fields[2] == "needs" {
			continue
		}
		fields, profile, ok := runFields(text)
		if !ok {
			return printed, fmt.Errorf("the line %q is no run", text)
		}
		step, err := strconv.Atoi(fields[1])
		if err != nil {
			return printed, fmt.Errorf("the line %q: step %v", text, err)
		}
		attempt, err := strconv.Atoi(fields[6])
		if err != nil {
			return printed, fmt.Errorf("the line %q: attempt %v", text, err)
		}
		printed.lines = append(printed.lines, stepLine{
			text: text, task: fields[0], step: step, kind: fields[2], role: fields[3], typ: fields[4], attempt: attempt,
			agent: fields[7], model: fields[8], started: fields[9], ended: fields[10], result: fields[11],
			setModel: fields[13], answered: fields[15], profile: profile,
		})
	}
	if len(printed.lines) != printed.steps {
		return printed, fmt.Errorf("the header says %d steps and %d lines follow it", printed.steps, len(printed.lines))
	}
	return printed, nil
}

func variantPlace(key, line, printed string) error {
	lines := strings.Split(strings.TrimRight(printed, "\n"), "\n")
	if at := slices.Index(lines, line); at != 1 {
		if at < 1 {
			return fmt.Errorf("no line below the header is %q", line)
		}
		return fmt.Errorf("it is line %d of %d, after %q; want it right after the header and before the first run", at+1, len(lines), lines[at-1])
	}
	rest, err := parseSteps(key, strings.Join(slices.Delete(slices.Clone(lines), 1, 2), "\n"))
	if err != nil {
		return err
	}
	if rest.steps == 0 {
		return fmt.Errorf("the header of %s says 0 steps, so no run follows the line", key)
	}
	return nil
}

func holdsTen(printed stepsPrinted) error {
	if err := holdsLines(printed.lines, stepRecordsTen, true); err != nil {
		return err
	}
	if printed.steps != len(stepRecordsTen) || printed.tasks != 1 {
		return fmt.Errorf("the header says %d steps in %d tasks, want %d steps in 1 tasks", printed.steps, printed.tasks, len(stepRecordsTen))
	}
	return nil
}

func holdsLines(lines []stepLine, want []stepWant, exact bool) error {
	for _, w := range want {
		got, name, typ := findLine(lines, w), lineName(w), printedType(w)
		setModel, answered := printedModels(w)
		switch {
		case got.text == "":
			return fmt.Errorf("no line of %s", name)
		case got.task != "default" || got.role != w.role || got.typ != typ || got.agent == "-":
			return fmt.Errorf("%s prints %q: want task default, role %s, type %s and an agent", name, got.text, w.role, typ)
		case got.started == "-" || !printedMoment(got.ended) || got.result != w.result:
			return fmt.Errorf("%s prints %q: want a start, an end and result %s", name, got.text, w.result)
		case w.kind == "step" && got.model != stepRecordsModel:
			return fmt.Errorf("%s prints %q: want the model %s", name, got.text, stepRecordsModel)
		case got.setModel != setModel || got.answered != answered:
			return fmt.Errorf("%s prints %q: want set %s answered %s", name, got.text, setModel, answered)
		case !slices.Contains(printedProfiles(w), got.profile):
			return fmt.Errorf("%s prints %q: want profile %s, the profile of its agent's launch", name, got.text, stepRecordsProfile)
		}
	}
	if exact && len(lines) != len(want) {
		return fmt.Errorf("%d lines of runs, want %d", len(lines), len(want))
	}
	return nil
}

const stepRecordsProfile = "rebuilt"

func printedProfiles(w stepWant) []string {
	if w.kind == "merge" {
		return []string{"", stepRecordsProfile}
	}
	return []string{stepRecordsProfile}
}

func printedMoment(s string) bool {
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

func findLine(lines []stepLine, w stepWant) stepLine {
	for _, line := range lines {
		if line.kind == w.kind && line.step == w.step && line.attempt == w.attempt {
			return line
		}
	}
	return stepLine{}
}

func printedType(w stepWant) string {
	if w.typ == "" {
		return "-"
	}
	return w.typ
}

func printedModels(w stepWant) (setModel, answered string) {
	if w.kind == "merge" {
		return "-", "unknown"
	}
	return stepRecordsModel, stepRecordsModel + "=1(100%)"
}

func lineName(w stepWant) string {
	return fmt.Sprintf("%d %s %s %s attempt %d … %s", w.step, w.kind, w.role, printedType(w), w.attempt, w.result)
}

func holdsRebuiltProfileRun(lines []stepLine) error {
	var runs []stepLine
	for _, line := range lines {
		if line.kind == "step" && line.step == 1 {
			runs = append(runs, line)
		}
	}
	if len(runs) != 1 {
		return fmt.Errorf("planning has %d runs, want one rebuilt run", len(runs))
	}
	got := runs[0]
	if got.task != "default" || got.role != "planner" || got.attempt != 1 || got.profile != "rebuilt" ||
		got.result != "passed" || !printedMoment(got.ended) || got.answered != stepRecordsModel+"=3(100%)" {
		return fmt.Errorf("planning prints %q: want one passed rebuilt run with three answers", got.text)
	}
	return nil
}
