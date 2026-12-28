package workflow

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAPendingBasisOpensNothingOnARootThatLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	// The rows of a root moved to the backlog are left out: they pass only on the old flow (INFRA-3570).
	approved := dispatch.Approval{IssueKey: basisAncestor, State: "approved", LatestVersion: 4, Version: new(4), At: basisApprovedAt.Add(24 * time.Hour),
		Seq: 60, By: basisPerson}
	for _, place := range []struct {
		name  string
		leave func(t *testing.T, pool *pgxpool.Pool, engine *Engine)
	}{
		{"closed", func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
			closeIssue(t, pool, engine, gatedRoot, "", "done", 20)
		}},
		{"out of the workflow with its step still waiting", func(t *testing.T, pool *pgxpool.Pool, _ *Engine) {
			leave(t, pool, gatedRoot, phase.Done, "backlog")
		}},
	} {
		read := seedRead(approved, ancestorAtWork)
		for _, delivery := range []struct {
			name  string
			facts []intake.Fact
		}{
			{"the approval's live event and the seed's read of it", []intake.Fact{ancestorReview(intake.DispatchArtifactApproved, 4, 60, ""), read}},
			{"the pending-basis seed's read of the approval", []intake.Fact{read}},
		} {
			t.Run(place.name+", "+delivery.name, func(t *testing.T) {
				pool, engine, apply := registeredPending(t)
				place.leave(t, pool, engine)
				messages := messageBodies(t, pool)
				for i, fact := range delivery.facts {
					apply(fmt.Sprintf("ancestor-approved-%d", i), fact)
				}

				if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; record.GateOpen(gate) || gate.Basis != nil || gate.RestsOnIssue(basisAncestor) {
					t.Fatalf("the spec step = %#v, want it closed with no basis, resting on nothing: the root left the workflow before the approval", gate)
				}
				if got := messageBodies(t, pool); !slices.Equal(got, messages) {
					t.Fatalf("Dispatch messages = %q, want %q: nothing is posted on a root out of the workflow", got, messages)
				}
				for _, kind := range []record.NoticeKind{"design-approved", "basis-ended"} {
					if got := noticesOfKind(t, pool, gatedRoot, kind); len(got) != 0 {
						t.Fatalf("%s notices of the root = %#v, want none: its architect is told nothing of a step out of the workflow", kind, got)
					}
				}
				if got := outboxKindCount(t, pool, gatedRoot, record.OutboxKindGateSeed); got != 1 {
					t.Fatalf("gate seeds = %d, want the registration's alone", got)
				}
			})
		}
	}
}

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
