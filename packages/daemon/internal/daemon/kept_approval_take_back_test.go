package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const withdrawnSentence = "A person approved version 7 of the primary document"

var approvalGivenAt = time.Date(2026, 12, 30, 9, 0, 0, 123456000, time.UTC)

func approvalTakeBacks() []struct {
	name  string
	at    time.Time
	stays bool
} {
	return []struct {
		name  string
		at    time.Time
		stays bool
	}{
		{"the answer that gave it", approvalGivenAt, false},
		{"an answer on the same document at another moment", approvalGivenAt.Add(time.Microsecond), true},
	}
}

func approvalTakeBack(artifact string, at time.Time, seq int64) intake.DispatchAskOpened {
	return intake.DispatchAskOpened{Key: "", Ask: "ask-spec", Kind: record.AskApproval, Artifact: artifact,
		Mark: record.EventMark{Seq: seq, At: approvalGivenAt.Add(time.Hour)}, WithdrawnAnswerAt: &at}
}

func TestACatchUpQueuedBeforeATakeBackDoesNotNameTheApprovalTakenBack(t *testing.T) {
	t.Parallel()
	const ask = "dispatch://LEGION-1/ask/ask-named"
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}
	for _, tc := range approvalTakeBacks() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newCatchUpDelivery(t)
			d.write(t, "keep the approval a person gave at a known moment", func(ctx context.Context, tx pgx.Tx) error {
				if err := d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: pair.Artifact,
					LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7, At: approvalGivenAt}}); err != nil {
					return err
				}
				return d.records.KeepReadmittedApproval(ctx, tx, "LEGION-1", pair)
			})
			keepDecision(t, d.pool, d.records, "LEGION-1", ask, time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			if row, kept := readKeptApproval(t, d.pool, "LEGION-1"); !kept || row.claimedBy == 0 {
				t.Fatalf("the kept approval after the queueing = %+v (kept %t), want its row claimed by the catch-up", row, kept)
			}

			fact := approvalTakeBack(pair.Artifact, tc.at, 30)
			fact.Key = "LEGION-1"
			applyFact(t, d.pool, "dispatch", "take-back", fact, d.runner.engine)
			if _, kept := readKeptApproval(t, d.pool, "LEGION-1"); kept != tc.stays {
				t.Fatalf("after the take-back of %s the approval is owed %t, want %t", tc.name, kept, tc.stays)
			}

			queued, published := d.deliver(t)
			mustName(t, "the queued catch-up", queued.CatchUp.Decided, withdrawnSentence, ask)
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			delivered := published[0].CatchUp
			mustName(t, "the delivered catch-up", delivered.Decided, ask)
			if strings.Contains(delivered.Decided, withdrawnSentence) != tc.stays {
				t.Fatalf("after the take-back of %s the delivered catch-up says %q, want %q said: %t", tc.name, delivered.Decided, withdrawnSentence, tc.stays)
			}
			named := delivered.Kept
			given := pair
			given.AnswerAt = approvalGivenAt
			if named == nil || (named.KeptApproval == given) != tc.stays {
				t.Fatalf("after the take-back of %s the delivered catch-up keeps %+v, want the pair %+v kept: %t", tc.name, named, pair, tc.stays)
			}
		})
	}
}

func TestAHeldStartDoesNotNameAKeptApprovalTakenBackWhileItWaits(t *testing.T) {
	t.Parallel()
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: resumeDocument, Approved: 7, Latest: 8}
	for _, tc := range approvalTakeBacks() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMainPathRig(t, true)
			r.put(r.waitingRoot())
			r.putSpecGate(record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: r.nextSeq(), At: approvalGivenAt}})
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.KeepReadmittedApproval(ctx, tx, r.key, pair)
			}); err != nil {
				t.Fatalf("keep the re-admission's approval: %v", err)
			}
			ref := r.decide(mainPathAsk)
			r.admitPass()
			r.runStarts()
			pending := r.machine().Claim().Pending
			if pending == nil || !strings.Contains(pending.Task, withdrawnSentence) {
				t.Fatalf("the architect's pending task = %#v, want the start's task naming the kept approval", pending)
			}
			if row, kept := readKeptApproval(t, r.pool, r.key); !kept || row.heldByDelivery != pending.ID {
				t.Fatalf("the kept approval while the task waits = %+v (kept %t), want its row held by the delivery %s", row, kept, pending.ID)
			}

			fact := approvalTakeBack(resumeDocument, tc.at, r.nextSeq())
			fact.Key = r.key
			r.apply("take-back", fact)
			if _, kept := readKeptApproval(t, r.pool, r.key); kept != tc.stays {
				t.Fatalf("after the take-back of %s the approval is owed %t, want %t", tc.name, kept, tc.stays)
			}

			r.bringUp()
			task := r.prompted()
			mustName(t, "the held task", task, ref)
			if strings.Contains(task, withdrawnSentence) != tc.stays {
				t.Fatalf("after the take-back of %s the held task says %q, want %q said: %t", tc.name, task, withdrawnSentence, tc.stays)
			}
		})
	}
}
