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

// stepsPrinted is what `dispatch steps` printed of an issue in no experiment's group, which every
// issue these proofs read is: its header's counts and one line per run, with no `Experiment …` line.
type stepsPrinted struct {
	steps, tasks int
	lines        []stepLine
}

// stepLine is one run as `dispatch steps` prints it: `<task> <step> <kind> <role> <type|->
// attempt <a> <agent|-> <model|-> <started_at|-> <ended_at|running> <result|running> set
// <set model|-> answered <answers>`. The model is the one that answered last, and the answers
// are `running`, `unknown`, `none`, or each model that answered as `<model>=<calls>(<share>%)`.
// The role profile of its agent's launch, the commits of the run and the check a fix fixes may
// follow (runLine); it holds the 16 words and the profile, "" where the line names none.
type stepLine struct {
	text                                 string
	task, kind, role, typ                string
	step, attempt                        int
	agent, model, started, ended, result string
	setModel, answered                   string
	profile                              string
}

// parseSteps reads the output of `dispatch steps --issue key` for an issue in no experiment's
// group. That is the header `<key>: <n> steps in <m> tasks`, then exactly n lines of runs
// (runFields). An `Experiment <experiment>: variant <variant>.` line between them is no run.
// The line of a task of the issue's plan, `task <task> needs <needs>: …` with its needs as
// `[a,b]`, `[]` or `-`, which comes before that task's runs, is no run and is passed over.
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

// variantPlace answers nil where line stands in printed, the stdout of `dispatch steps --issue
// key`, where the command prints the variant of the issue: right after the header and before the
// first run. It checks that place alone. The rest of the answer, with the line taken out, must read
// as parseSteps reads the command, with at least one run. It answers where the line stands
// otherwise.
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

// holdsTen says whether printed is the walk's read: exactly the ten runs of stepRecordsTen, under
// the header `10 steps in 1 tasks`.
func holdsTen(printed stepsPrinted) error {
	if err := holdsLines(printed.lines, stepRecordsTen, true); err != nil {
		return err
	}
	if printed.steps != len(stepRecordsTen) || printed.tasks != 1 {
		return fmt.Errorf("the header says %d steps in %d tasks, want %d steps in 1 tasks", printed.steps, printed.tasks, len(stepRecordsTen))
	}
	return nil
}

// holdsLines says whether lines hold each run of want, of the task default, ended (its end a
// moment, printedMoment) with its result, with an agent, and each of kind step with the model that
// answered it last. Each holds the set model and the answers the walk's stand-ins leave it
// (printedModels), and the role profile its agent's launch ran (printedProfiles). With exact, they
// hold no other run. The error names the first run that is missing or wrong as lineName spells it.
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

// stepRecordsProfile is the role catalog every new launch records, with no project setting.
const stepRecordsProfile = "rebuilt"

// printedProfiles is each profile `dispatch steps` may print for w (stepLine.profile, "" for none):
// that of its agent's launch, stepRecordsProfile. The merge's merger can still be starting when
// GitHub's merge ends the run, before the write that records its launch adds the launch's row, and
// a run no launch row stands for names none, so its line may print none.
func printedProfiles(w stepWant) []string {
	if w.kind == "merge" {
		return []string{"", stepRecordsProfile}
	}
	return []string{stepRecordsProfile}
}

// printedMoment is whether s, a column of `dispatch steps`, is a moment as Dispatch writes one
// (RFC 3339): an end is one, and `running`, which steps.ts prints for a run that has not ended, or
// any other text, is none.
func printedMoment(s string) bool {
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

// findLine is the line of w's kind, step and attempt, the zero line when lines hold none.
func findLine(lines []stepLine, w stepWant) stepLine {
	for _, line := range lines {
		if line.kind == w.kind && line.step == w.step && line.attempt == w.attempt {
			return line
		}
	}
	return stepLine{}
}

// printedType is w's type as the command prints it: `-` for the retro and the merge, which have
// none.
func printedType(w stepWant) string {
	if w.typ == "" {
		return "-"
	}
	return w.typ
}

// printedModels is what `dispatch steps` must print of w's set model and of the models that
// answered it, as the walk's stand-ins leave them. Each agent of the walk answers once in each of
// its runs, on the one model its role was set to (stepRecordsModel). So a step or the retro prints
// that model as its set model and its one call on it. The merger the merge launches never
// registers, so no read of its calls is answered. The merge then prints no set model, and that its
// counts are not known.
func printedModels(w stepWant) (setModel, answered string) {
	if w.kind == "merge" {
		return "-", "unknown"
	}
	return stepRecordsModel, stepRecordsModel + "=1(100%)"
}

// lineName spells w as the command prints its leading fields, then its result: `4 step reviewer
// review attempt 1 … failed`.
func lineName(w stepWant) string {
	return fmt.Sprintf("%d %s %s %s attempt %d … %s", w.step, w.kind, w.role, printedType(w), w.attempt, w.result)
}

// holdsRebuiltProfileRun reads the one planning run made by current rebuilt-only launches.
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
