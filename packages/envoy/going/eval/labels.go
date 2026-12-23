package eval

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// The two labels an answer takes.
const (
	LabelPass = "pass"
	LabelFail = "fail"
)

// Labels is labels.json: who labelled, and each labelled answer. Each label is given to the answer
// as the person reads it in the bar: rendered by chips.RenderAnswer against the seed's store, as it
// stands before any task - the first link to each issue as its chip, a later link to that issue and
// a link to another item with words of its own as those words - which is also what the judge reads
// it as. Every label of the file was given on that rendering.
type Labels struct {
	Labellers []Labeller       `json:"labellers"`
	Answers   []LabelledAnswer `json:"answers"`
}

// Labeller is one agent that labelled: its name, its model and the model's family.
type Labeller struct {
	Name   string `json:"name"`
	Model  string `json:"model"`
	Family string `json:"family"`
}

// LabelledAnswer is one answer of an answer task, its label and how the label was reached. The
// label is given to the answer as the person reads it, rendered by chips.RenderAnswer against the
// seed's store.
type LabelledAnswer struct {
	Task       string  `json:"task"`
	Answer     string  `json:"answer"`
	Labels     []Label `json:"labels"`
	Label      string  `json:"label"`
	Discussion string  `json:"discussion,omitempty"`
}

// Label is one labeller's label of an answer.
type Label struct {
	By    string `json:"by"`
	Label string `json:"label"`
	Why   string `json:"why"`
}

// LoadLabels reads labels.json from fsys (Files, for the committed labels) and refuses a file that
// is not the calibration R13 asks for: other than JudgeCalibrationAnswers answers, two labellers
// of one model family, an answer to no answer task of tasks, a label other than pass and fail, an
// answer each labeller did not label, or two own labels that differ with no discussion.
func LoadLabels(fsys fs.FS, tasks []Task) (*Labels, error) {
	var labels Labels
	if err := decodeFile(fsys, "labels.json", &labels); err != nil {
		return nil, err
	}
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if len(labels.Answers) != JudgeCalibrationAnswers {
		fail("it holds %d answers; the judge is calibrated on %d", len(labels.Answers), JudgeCalibrationAnswers)
	}
	if len(labels.Labellers) != 2 || strings.EqualFold(labels.Labellers[0].Family, labels.Labellers[1].Family) {
		fail("the answers are labelled by two agents of different model families, and these are %v", labels.Labellers)
	}
	names := make([]string, len(labels.Labellers))
	for i, l := range labels.Labellers {
		names[i] = l.Name
	}
	for i, answer := range labels.Answers {
		task := slices.IndexFunc(tasks, func(t Task) bool { return t.ID == answer.Task })
		switch {
		case task < 0:
			fail("answer %d answers %q, which is no task", i+1, answer.Task)
		case tasks[task].Kind.Changes():
			fail("answer %d answers %s, a task the judge does not grade", i+1, answer.Task)
		}
		if answer.Label != LabelPass && answer.Label != LabelFail {
			fail("answer %d is labelled %q, not pass or fail", i+1, answer.Label)
		}
		var by []string
		alike := true
		for _, l := range answer.Labels {
			by = append(by, l.By)
			if l.Label != LabelPass && l.Label != LabelFail {
				fail("answer %d is labelled %q by %s, not pass or fail", i+1, l.Label, l.By)
			}
			alike = alike && l.Label == answer.Label
		}
		slices.Sort(by)
		if sorted := slices.Sorted(slices.Values(names)); !slices.Equal(by, sorted) {
			fail("answer %d is labelled by %v, not once by each of %v", i+1, by, sorted)
		}
		if !alike && strings.TrimSpace(answer.Discussion) == "" {
			fail("answer %d's labels differ, and no discussion says how %s was agreed", i+1, answer.Label)
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("eval: labels.json: %s", strings.Join(problems, "; "))
	}
	return &labels, nil
}
