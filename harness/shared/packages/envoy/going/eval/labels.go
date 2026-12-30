package eval

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

const (
	LabelPass = "pass"
	LabelFail = "fail"
)

type Labels struct {
	Labellers []Labeller       `json:"labellers"`
	Answers   []LabelledAnswer `json:"answers"`
}

type Labeller struct {
	Name   string `json:"name"`
	Model  string `json:"model"`
	Family string `json:"family"`
}

type LabelledAnswer struct {
	Task       string  `json:"task"`
	Answer     string  `json:"answer"`
	Labels     []Label `json:"labels"`
	Label      string  `json:"label"`
	Discussion string  `json:"discussion,omitempty"`
}

type Label struct {
	By    string `json:"by"`
	Label string `json:"label"`
	Why   string `json:"why"`
}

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
