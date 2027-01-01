package legionkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type planTaskTrees struct {
	TextTree       displaymodel.DisplayTree `json:"text_tree,omitempty"`
	RolePromptTree displaymodel.DisplayTree `json:"role_prompt_tree,omitempty"`
}

func (t *planTaskTrees) read(reader *texttrees.Reader, text string, rolePrompt *string) {
	reader.Text(&t.TextTree, text)
	reader.TextOf(&t.RolePromptTree, rolePrompt)
}

// PlanTaskRead is a plan's task with the display trees of its text and of its role's prompt.
type PlanTaskRead struct {
	model.PlanTask
	planTaskTrees
}

// PlanRecordRead is a recorded plan whose tasks carry their display trees.
type PlanRecordRead struct {
	model.PlanRecord
	Tasks []PlanTaskRead `json:"tasks"`
}

// NewPlanRecordRead is record with the display trees of its tasks from reader, or nil for none.
func NewPlanRecordRead(record *model.PlanRecord, reader *texttrees.Reader) *PlanRecordRead {
	if record == nil {
		return nil
	}
	read := &PlanRecordRead{PlanRecord: *record}
	if record.Tasks == nil {
		return read
	}
	read.Tasks = make([]PlanTaskRead, len(record.Tasks))
	for index, task := range record.Tasks {
		read.Tasks[index].PlanTask = task
	}
	read.readTrees(reader)
	return read
}

func (p *PlanRecordRead) readTrees(reader *texttrees.Reader) {
	for index := range p.Tasks {
		task := &p.Tasks[index]
		task.read(reader, task.Text, task.RolePrompt)
	}
}

// AttemptPlanTaskRead is the task an attempt took, with the display trees of its text and of its role's prompt.
type AttemptPlanTaskRead struct {
	report.AttemptPlanTask
	planTaskTrees
}

// ReadTrees takes the display trees of the task's text and of its role's prompt from reader.
func (t *AttemptPlanTaskRead) ReadTrees(reader *texttrees.Reader) {
	t.read(reader, t.Text, t.RolePrompt)
}

// PlanFactsRead is an issue's plan facts whose plans carry the display trees of their tasks.
type PlanFactsRead struct {
	model.PlanFacts
	Plans []PlanRecordRead `json:"plans"`
}

// NewPlanFactsRead is facts with no display tree yet: ReadTrees adds them.
func NewPlanFactsRead(facts model.PlanFacts) *PlanFactsRead {
	read := &PlanFactsRead{PlanFacts: facts, Plans: make([]PlanRecordRead, len(facts.Plans))}
	for index := range facts.Plans {
		read.Plans[index] = *NewPlanRecordRead(&facts.Plans[index], nil)
	}
	return read
}

// ReadTrees takes the display trees of each plan's tasks from reader.
func (f *PlanFactsRead) ReadTrees(reader *texttrees.Reader) {
	for index := range f.Plans {
		f.Plans[index].readTrees(reader)
	}
}
