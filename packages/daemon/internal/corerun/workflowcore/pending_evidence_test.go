package workflowcore_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The evidence a tester's report on a serial record keeps pending (verdict "") is saved and loads
// back as the step left it, so State.Evidence after a reload equals State.Evidence before. The
// decision of the check states then writes each pass or fail onto those same rows: the store holds
// one row of each key, with the decided verdict. The report's save queues the write onto Dispatch
// of its decided rows alone, the decision's save queues the row it filled once, and a later save
// that changes no row queues nothing more, since saveEvidence writes only a row that changed.
func TestPendingEvidenceLoadsBackAndItsDecisionUpdatesItsRows(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	pending := []workflow.Attestation{
		{Task: "default", Attester: "default", Position: 3, Entry: 1, SourceHead: "h1", ReadHead: "h3", Report: "rec-test"},
		{Task: "default", Attester: "default", Position: 4, Entry: 1, SourceHead: "h1", ReadHead: "h4", Verdict: workflow.VerdictRead, Report: "rec-review"},
	}
	// queued is each attestation_record row of the issue as its place and verdict, in the order
	// queued.
	queued := func() []string {
		t.Helper()
		var rows []string
		for _, a := range payloads[record.AttestationRecord](r, record.OutboxKindAttestationRecord) {
			rows = append(rows, fmt.Sprintf("%d %s", a.Place, a.Verdict))
		}
		return rows
	}
	r.carry("report", func(s *workflow.State) { s.Evidence = append(s.Evidence, pending...) })
	if got := queued(); !slices.Equal(got, []string{"4 read"}) {
		t.Fatalf("the report's save queued the attestation rows %q, want the reviewer's read alone: a pending row is not queued", got)
	}
	before := r.load(workflow.Event{}).Evidence
	if !reflect.DeepEqual(before, pending) {
		t.Fatalf("the evidence loads back as %+v, want %+v as the step left it", before, pending)
	}
	if again := r.load(workflow.Event{}).Evidence; !reflect.DeepEqual(again, before) {
		t.Fatalf("a second load reads the evidence %+v, want %+v", again, before)
	}

	decided := []workflow.Attestation{pending[0], pending[1]}
	decided[0].Verdict = workflow.VerdictFail
	r.carry("states", func(s *workflow.State) { s.Evidence = []workflow.Attestation{decided[0], decided[1]} })
	if got := r.load(workflow.Event{}).Evidence; !reflect.DeepEqual(got, decided) {
		t.Fatalf("the evidence after the decision loads as %+v, want %+v", got, decided)
	}
	want := []string{"4 read", "3 fail"}
	if got := queued(); !slices.Equal(got, want) {
		t.Fatalf("the decision's save left the attestation rows %q queued, want %q: the filled row once, the unchanged read not again", got, want)
	}
	r.carry("unchanged", nil)
	if got := queued(); !slices.Equal(got, want) {
		t.Fatalf("a save that changes no row left the attestation rows %q queued, want still %q", got, want)
	}
	if n := r.count(`select count(*) from task_attestations where issue = $1 and position = 3`, issueKey); n != 1 {
		t.Fatalf("the store holds %d rows of the tester's evidence, want its one row updated", n)
	}
	if n := r.count(`select count(*) from task_attestations where issue = $1 and verdict = ''`, issueKey); n != 0 {
		t.Fatalf("the store still holds %d pending rows after the decision, want none", n)
	}
}
