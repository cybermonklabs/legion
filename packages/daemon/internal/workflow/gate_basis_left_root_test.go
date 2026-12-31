package workflow

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAPendingBasisOnARootOutOfTheWorkflowEndsWithNobodyToldWhenItsRequestCloses(t *testing.T) {
	t.Parallel()
	pool, _, apply := registeredPending(t)
	leave(t, pool, gatedRoot, phase.Done, "backlog")
	rows, messages := outboxRows(t, pool), messageBodies(t, pool)
	cueThenRead(t, pool, apply, "request-withdrawn", intake.DispatchAskClosed{Key: basisAncestor, Ask: "ask-100", Kind: record.AskApproval,
		Artifact: basisDoc, State: "resolved", Actor: basisPerson, Mark: askSeq(61)},
		closedBy(basisPerson, intake.AncestorRead{Status: record.DoneStatus, HandedOver: true}))

	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; gate.PendingOnBasis() || gate.Basis != nil || record.GateOpen(gate) ||
		gate.ArtifactID != gateDoc || gate.LatestVersion != 4 || gate.RestsOnIssue(basisAncestor) {
		t.Fatalf("the spec step = %#v, want its wait ended: closed at version 4 of the root's own document, with no basis and resting on nothing", gate)
	}
	if got := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(got) != 0 {
		t.Fatalf("basis-ended notices of the root = %#v, want none: its architect is told nothing of a step out of the workflow", got)
	}
	if got := messageBodies(t, pool); !slices.Equal(got, messages) {
		t.Fatalf("Dispatch messages after the close = %q, want %q: nothing is posted on a root out of the workflow", got, messages)
	}
	if got := outboxRows(t, pool); got != rows+1 {
		t.Fatalf("outbox rows after the close = %d, want the %d before it and the close's pending-basis seed: the end of the wait queues nothing", got, rows)
	}
}
