package workflow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	SubOwner = "sub-owner"

	NoticePartsDone = "parts-done"
	ToldPartsDone   = "sub-owner-parts-done"
	KeptPartsReport = "sub-owner-parts-report"
)

// PartsRead ties the ancestry read to the part heads and bound reports that it compared.
type PartsRead struct {
	Head    string
	Inputs  []PartInput
	Bound   []BoundPart
	Missing []string
}

type PartInput struct {
	Task string
	Repo string
	Head string
}

type BoundPart struct {
	Task           string
	Child          string
	ReportRevision int64
}

func (p PartInput) input() Input {
	if p.Repo == "" {
		return Input{Key: p.Task, Head: p.Head}
	}
	return Input{Key: "sub-workflow:" + p.Task + ":" + p.Repo, Head: p.Head}
}

func subOwnerTask(t Task) bool {
	return len(t.Line) != 0 && t.Line[0].Role == SubOwner
}

// partsOf reads every descendant's readiness, but only direct part sinks supply heads: a nested
// group's own report already proves its descendants, and a sink includes the siblings it needs.
func partsOf(tasks []Task, group string) (parts []Task, read PartsRead, ready bool) {
	ready = true
	for _, part := range tasks {
		if part.PartOf == "" || !partOf(tasks, part, group) {
			continue
		}
		parts = append(parts, part)
		ready = ready && inputDone(part)
		if part.Bound.Child != "" {
			read.Bound = append(read.Bound, part.Bound)
		}
		if part.PartOf != group || slices.ContainsFunc(tasks, func(other Task) bool {
			return other.PartOf == group && slices.Contains(other.Needs, part.ID)
		}) {
			continue
		}
		if part.Bound.Child != "" {
			for _, head := range part.BoundHeads {
				read.Inputs = append(read.Inputs, PartInput{Task: part.ID, Repo: head.Key, Head: head.Head})
			}
		} else if part.PassedHead != "" {
			read.Inputs = append(read.Inputs, PartInput{Task: part.ID, Head: part.PassedHead})
		}
	}
	return parts, read, ready
}

func partOf(tasks []Task, part Task, group string) bool {
	for range len(tasks) {
		if part.PartOf == group {
			return true
		}
		p, ok := taskOf(tasks, part.PartOf)
		if !ok || p.PartOf == "" {
			return false
		}
		part = p
	}
	return false
}

// PartsForTask is the precheck and the fact's common read of a group's parts. An ancestry read
// may run only once all parts are done, and it must prove precisely these inputs at its head.
func PartsForTask(tasks []Task, group string) (PartsRead, *Refusal) {
	parts, read, ready := partsOf(tasks, group)
	if len(parts) == 0 {
		return PartsRead{}, &Refusal{Status: 409, Code: "TASK_HAS_NO_PARTS", Words: fmt.Sprintf("task %s has no parts in the selected plan; register its parts before reporting", group)}
	}
	if !ready {
		var waiting []string
		for _, part := range parts {
			if !inputDone(part) {
				waiting = append(waiting, part.ID)
			}
		}
		return PartsRead{}, &Refusal{Status: 409, Code: "PARTS_NOT_DONE", Words: fmt.Sprintf("task %s still waits for parts %s; report after they finish", group, strings.Join(waiting, ", "))}
	}
	return read, nil
}

func checkPartsReport(s State, t Task, r Report) *Refusal {
	read, refusal := PartsForTask(s.Tasks, t.ID)
	if refusal != nil {
		return refusal
	}
	if r.Parts == nil || r.Commit == "" || r.Parts.Head != r.Commit {
		return &Refusal{Status: 409, Code: "PARTS_NOT_JOINED", Words: fmt.Sprintf("task %s must report a commit checked to contain its part heads", t.ID)}
	}
	if !slices.Equal(read.Inputs, r.Parts.Inputs) || !slices.Equal(read.Bound, r.Parts.Bound) {
		return &Refusal{Status: 409, Code: "REPORT_STALE", Words: fmt.Sprintf("the parts of task %s changed during the read; report again against their current heads", t.ID)}
	}
	if len(r.Parts.Missing) > 0 {
		return &Refusal{Status: 409, Code: "PARTS_NOT_JOINED", Words: fmt.Sprintf("the commit of task %s lacks parts %s; join their work or add a part that needs them and resolves the conflicts, then report again", t.ID, strings.Join(r.Parts.Missing, ", "))}
	}
	return nil
}

func (st *stepping) keepPartsReport(ti int, r Report) {
	t := st.s.Tasks[ti]
	parts, _, _ := partsOf(st.s.Tasks, t.ID)
	st.s.Told = putTold(st.s.Told, Told{Kind: KeptPartsReport, Key: partsReportVisit(st.s, t) + partFence(parts)})
	t.PassedHeadOnMain = t.PassedHeadOnMain && t.PassedHead == r.Commit
	t.PassedHead, t.JoinedHead = r.Commit, r.Commit
	for _, in := range r.Parts.Inputs {
		t.JoinedInputs = putInput(t.JoinedInputs, in.input())
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

func partVisit(s State, group Task) string {
	return fmt.Sprintf("%s:%d:%s:%d:", s.Issue, s.Generation, group.ID, group.Pass)
}

// A later step's return can raise Pass without replacing the stand-in's report. The
// completed row and its run identify the report; re-entering the stand-in clears the row.
func partsReportVisit(s State, group Task) string {
	row := rowAt(s.Rows, group.ID, 1, SubOwner)
	if row.Completed == 0 {
		return ""
	}
	run, _ := entryRun(s.Runs, group.ID, 1, SubOwner)
	return fmt.Sprintf("%s:%d:%s:%d:%d:%q:%q:", s.Issue, s.Generation, group.ID, run.Entry, row.Completed, row.Commit, row.Record)
}

// Heads alone do not detect a returned part that passes at the same commit.
func partFence(parts []Task) string {
	var key strings.Builder
	for _, part := range parts {
		fmt.Fprintf(&key, "%q:%d:%q:%q:%d;", part.ID, part.Pass, part.PassedHead, part.Bound.Child, part.Bound.ReportRevision)
	}
	return key.String()
}

func (st *stepping) settleParts() {
	if st.s.Lingers || st.s.OutOfWorkflow || aTaskVerifies(st.s.Tasks) {
		return
	}
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		if !subOwnerTask(t) || t.At == 0 {
			continue
		}
		parts, read, ready := partsOf(st.s.Tasks, t.ID)
		fence := partFence(parts)
		if report := partsReportVisit(st.s, t); report != "" && slices.ContainsFunc(st.s.Told, func(m Told) bool {
			return m.Kind == KeptPartsReport && strings.HasPrefix(m.Key, report)
		}) {
			if (!ready || !slices.Contains(st.s.Told, Told{Kind: KeptPartsReport, Key: report + fence})) && !onMain(t) {
				st.returnSubOwner(ti)
			}
			continue
		}
		if t.State != TaskRunning || t.At != 1 || t.Wait != "" || !ready || len(parts) == 0 {
			continue
		}
		mark := Told{Kind: ToldPartsDone, Key: partVisit(st.s, t) + fence}
		if slices.Contains(st.s.Told, mark) {
			continue
		}
		st.s.Told = putTold(st.s.Told, mark)
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: ownerOfTask(st.s, t), Kind: NoticePartsDone,
			Task: t.ID, Place: t.At, Role: SubOwner, Phase: StepPhase, Why: partsDoneWords(t, parts, read)}})
	}
}

func (st *stepping) returnSubOwner(ti int) {
	t := st.s.Tasks[ti]
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID }, core.EntrySuperseded)
	t.At, t.State, t.Wait, t.Pass = 1, TaskRunning, "", t.Pass+1
	t.PassedHeadOnMain = false
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.s.MovedAt = st.at
	st.enter(t, true, Handoff{}, "A part of this task returned. Join the current parts and report again.", Notice{})
}

func partsDoneWords(group Task, parts []Task, read PartsRead) string {
	var body strings.Builder
	fmt.Fprintf(&body, "Task: %s\nBranch: %s\n", group.ID, group.Branch)
	for _, in := range read.Inputs {
		part, _ := taskOf(parts, in.Task)
		if in.Repo != "" {
			fmt.Fprintf(&body, "Part %s: sub-workflow %s %s@%s\n", in.Task, part.Bound.Child, in.Repo, in.Head)
		} else {
			fmt.Fprintf(&body, "Part %s: %s @ %s\n", in.Task, part.Branch, in.Head)
		}
	}
	body.WriteString("Join these heads into your task branch.")
	if Merges(group) {
		body.WriteString(" Open the task's pull request.")
	}
	body.WriteString(" Report the joined commit with handoff_complete.")
	return body.String()
}

func ownerOfTask(s State, t Task) string {
	if t.OwnerClaim != "" {
		return t.OwnerClaim
	}
	return s.Owner
}
