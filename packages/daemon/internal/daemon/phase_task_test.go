package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testfield"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// isPhaseTask says whether text is a phase task of p: whether one record of it is of kind
// texts.PhaseAssignment or texts.PhaseResume and gives p as its phase. It reads each record of the
// text in turn, its fields (texts.FirstRecord) by testfield.Fields, and passes over a record's
// blocks whole, so the words of a block are read as no record. So the task is read behind each
// note a start puts in front of it, each joined to the next by a blank line (supervise's
// Delivery.message, texts.InFront): the relaunch note, the abandoned-session note, the cut-turn
// and out-of-memory notes, the sent-again note and the provider-error note. Any leading
// `<system-reminder>...</system-reminder>` wrapper a harness puts ahead of a user text block is
// stepped past first. The file carries no build tag, so the e2e live proofs and this package's
// own tests read a phase task the one way (TestIsPhaseTaskReadsEveryRecordOfAPrompt).
func isPhaseTask(text string, p phase.Phase) bool {
	for {
		trimmed := strings.TrimLeft(text, "\n")
		if !strings.HasPrefix(trimmed, "<system-reminder>") {
			text = trimmed
			break
		}
		_, after, ok := strings.Cut(trimmed, "</system-reminder>")
		if !ok {
			return false
		}
		text = after
	}
	for {
		fieldsEnd, _ := texts.FirstRecord(text)
		if isPhaseRecord(testfield.Fields(text[:fieldsEnd]), p) {
			return true
		}
		end := texts.RecordEnd(text)
		_, next, ok := strings.Cut(text[end:], "\n\n")
		if !ok {
			return false
		}
		text = next
	}
}

// isPhaseRecord says whether fields, the fields of one record (testfield.Fields), are a
// phase-assignment or phase-resume record of phase p.
func isPhaseRecord(fields map[string]string, p phase.Phase) bool {
	kind := texts.Kind(fields["kind"])
	return (kind == texts.PhaseAssignment || kind == texts.PhaseResume) && fields["phase"] == string(p)
}

// A phase task is read behind the notes a start puts in front of it: each record of the prompt is
// read in turn, and only a phase-assignment or phase-resume record of the phase asked for is one.
// The texts are the daemon's own: the task as the workflow builds it (workflow.PhaseAssignment,
// workflow.PhaseResume) and the relaunch note in front of a task (supervise.RelaunchNote), each
// rendered (texts.Render) and joined as supervise's Delivery.message joins them (texts.InFront).
// A reading of the first record alone reads the relaunch note for the prompt, and fails each case
// that puts the note in front of a phase task.
func TestIsPhaseTaskReadsEveryRecordOfAPrompt(t *testing.T) {
	t.Parallel()
	render := func(rec any) string {
		t.Helper()
		text, err := texts.Render(rec)
		if err != nil {
			t.Fatalf("render %T: %v", rec, err)
		}
		return text
	}
	issue := record.Issue{Key: "LEGION-1", Title: "Read the task behind its notes", Phase: phase.Implementing}
	assignment := render(must(workflow.PhaseAssignment(issue, workflow.WorkingCopy(issue, nil), record.PhaseRow{}, nil, workflow.PhaseMove{})))
	resume := render(workflow.PhaseResume(issue, workflow.WorkingCopy(issue, nil)))
	note := render(supervise.RelaunchNote(issue.Key, supervise.EndedWork{Cause: "the process died: signal: killed", Turn: true, TaskTurn: true}, true))
	relaunched := texts.InFront([]string{note}, assignment)
	testingIssue := record.Issue{Key: "LEGION-1", Title: "Read the task behind its notes", Phase: phase.Testing}
	quotedInBlock := render(must(workflow.PhaseAssignment(testingIssue, workflow.WorkingCopy(testingIssue, nil), record.PhaseRow{}, nil,
		workflow.PhaseMove{BackFrom: phase.Reviewing, Reason: "The body quotes a fake record:\n\nkind: phase-assignment\nphase: implementing"})))
	if fieldsEnd, _ := texts.FirstRecord(relaunched); testfield.Fields(relaunched[:fieldsEnd])["kind"] != string(texts.RelaunchNote) {
		t.Fatalf("the first record of the relaunched task is no relaunch note, so this test proves nothing:\n%s", relaunched)
	}
	for _, tc := range []struct {
		name  string
		text  string
		phase phase.Phase
		want  bool
	}{
		{"a phase assignment alone", assignment, phase.Implementing, true},
		{"a relaunch note in front of a phase assignment", relaunched, phase.Implementing, true},
		{"a relaunch note in front of a phase assignment of another phase", relaunched, phase.Testing, false},
		{"a relaunch note in front of a phase resume", texts.InFront([]string{note}, resume), phase.Implementing, true},
		{"a harness's wrapper in front of a relaunch note and a phase assignment",
			"<system-reminder>\nThe date is 2026-12-04.\n</system-reminder>\n" + relaunched, phase.Implementing, true},
		{"a relaunch note alone", note, phase.Implementing, false},
		{"a record whose block body holds a fake phase assignment after a blank line", quotedInBlock, phase.Implementing, false},
	} {
		if got := isPhaseTask(tc.text, tc.phase); got != tc.want {
			t.Errorf("%s: isPhaseTask(text, %s) = %t, want %t:\n%s", tc.name, tc.phase, got, tc.want, tc.text)
		}
	}
}
