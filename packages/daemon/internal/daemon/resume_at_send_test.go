package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// resumeDocument is the primary document in the earlier-release approval fixtures.
const resumeDocument = "artifact-451"

// putSpecGate writes the root's spec gate as the record holds it.
func (r *mainPathRig) putSpecGate(gate record.DesignGate) {
	r.t.Helper()
	gate.Issue, gate.Step, gate.ArtifactID = r.key, record.DesignStepSpec, resumeDocument
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.records.PutGate(ctx, tx, gate) }); err != nil {
		r.t.Fatalf("register the spec gate: %v", err)
	}
}

// waitOn puts the root in awaiting_person on waiting, its architect live and recorded.
func (r *mainPathRig) waitOn(waiting record.Awaiting) {
	r.t.Helper()
	root := r.waitingRoot()
	root.Status, root.Phase, root.Awaiting = "in_progress", phase.AwaitingPerson, &waiting
	r.put(root)
	r.launchArchitect()
	r.recordClaim()
}

// resumed is the architect start row the resume of the root queued, which must be the newest
// architect start of the root, and the wait it carries.
func (r *mainPathRig) resumed() (int64, record.SuperviseRequest) {
	r.t.Helper()
	if got := r.issue(); got.Phase != phase.Admitted || got.Awaiting != nil {
		r.t.Fatalf("the root after the answer = %+v, want it resumed at admitted", got)
	}
	var row record.OutboxRow
	if err := r.pool.QueryRow(r.ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id desc limit 1`, r.key).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		r.t.Fatalf("read the resume's start row: %v", err)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		r.t.Fatalf("decode the resume's start row: %v", err)
	}
	return row.ID, payload.(record.SuperviseRequest)
}

// runStart runs the one architect start row id as the supervise lane runs it.
func (r *mainPathRig) runStart(id int64) {
	r.t.Helper()
	var row record.OutboxRow
	if err := r.pool.QueryRow(r.ctx, `select id, kind, issue, payload from outbox where id = $1`, id).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		r.t.Fatalf("read start row %d: %v", id, err)
	}
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	if err := r.runner.execute(r.ctx, row); err != nil {
		r.t.Fatalf("run start row %d: %v", row.ID, err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	}); err != nil {
		r.t.Fatalf("finish start row %d: %v", row.ID, err)
	}
	r.waitMachine()
}

// prompted is the one prompt the architect was sent.
func (r *mainPathRig) prompted() string {
	r.t.Helper()
	prompts := r.prompts()
	if len(prompts) != 1 {
		r.t.Fatalf("the architect was prompted %d times (%+v), want the one resume", len(prompts), prompts)
	}
	return prompts[0].Message
}

func mustName(t *testing.T, what, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Fatalf("%s %q, want it to name %q", what, text, w)
		}
	}
}

func mustNotName(t *testing.T, what, text string, not ...string) {
	t.Helper()
	for _, n := range not {
		if strings.Contains(text, n) {
			t.Fatalf("%s %q, want no %q", what, text, n)
		}
	}
}

func TestAnOrdinaryResumeReadsTheQuestionsStillOpenAtDelivery(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("later question closed: %t", closed), func(t *testing.T) {
			r := newMainPathRig(t, true)
			r.waitOn(record.Awaiting{Ask: mainPathAsk, Since: record.EventMark{Seq: 10}})
			r.apply("answered:"+mainPathAsk, intake.DispatchAskClosed{
				Key: r.key, Ask: mainPathAsk, Kind: record.AskQuestion, State: "answered",
				Actor: alice, Mark: record.EventMark{Seq: r.nextSeq()},
			})
			id, start := r.resumed()
			if start.Awaiting == nil || start.Task != "" || start.Awaiting.AnsweredBy != record.AnsweredByAsk {
				t.Fatalf("the queued resume = %+v, want the answered wait and no precomposed text", start)
			}
			const stale, current = "stale-question", "current-question"
			staleSeq, currentSeq := r.nextSeq(), r.nextSeq()
			later := record.RootAsk{Issue: r.key, Ask: current, Kind: record.AskQuestion, ByTree: true,
				Open: !closed, Seq: currentSeq, WaitingOn: "human", WaitingOnSeq: currentSeq}
			if closed {
				later.Seq = r.nextSeq()
				later.ClosedSeq, later.ClosedBy = later.Seq, record.ClosedByPerson
			}
			// Refresh only the mirror, so this still exercises the same queued resume.
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, ask := range []record.RootAsk{
					{Issue: r.key, Ask: stale, Kind: record.AskQuestion, ByTree: true, Seq: staleSeq, ClosedSeq: staleSeq, ClosedBy: record.ClosedByPerson},
					later,
				} {
					if err := r.records.PutRootAsk(ctx, tx, ask); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("refresh the question mirror after the resume was queued: %v", err)
			}
			r.runStart(id)
			task := r.prompted()
			mustName(t, "the resume task", task, "A person answered your ask "+mainPathAsk)
			mustNotName(t, "the resume task", task, stale)
			if closed {
				mustNotName(t, "the resume task", task, current)
			} else {
				mustName(t, "the resume task", task, "Still with the person: ask "+current)
			}
			held := r.machine().Claim().Pending
			if held == nil || len(held.Resume) == 0 || held.Task == "" || !strings.Contains(task, held.Task) {
				t.Fatalf("the delivery after send = %+v, want the recorded wait and the delivered text", held)
			}
		})
	}
}

// The kept-approval sentence a start names (workflow.KeptDecisionsTask: approved at 2, now at 3,
// request approval of 3) is asked again where the held task is sent: once the gate records the
// person's approval of version 3, the record no longer supports it, and the task is sent with the
// person's other decision and without it. With the gate as the re-admission left it, the sentence
// is sent.
func TestAKeptApprovalALaterApprovalSupersededIsDroppedFromTheHeldTask(t *testing.T) {
	t.Parallel()
	const sentence = "A person approved version 2 of the primary document"
	for _, approved := range []bool{true, false} {
		t.Run(fmt.Sprintf("approved since %t", approved), func(t *testing.T) {
			r := newMainPathRig(t, true)
			r.put(r.waitingRoot())
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.KeepReadmittedApproval(ctx, tx, r.key, record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 3})
			}); err != nil {
				t.Fatalf("keep the re-admission's approval: %v", err)
			}
			ref := r.decide(mainPathAsk)
			r.admitPass()
			r.runStarts()
			if pending := r.machine().Claim().Pending; pending == nil || !strings.Contains(pending.Task, sentence) {
				t.Fatalf("the architect's pending task = %#v, want the start's task naming the kept approval", pending)
			}
			gate := record.DesignGate{LatestVersion: 3, ApprovedVersion: new(2)}
			if approved {
				gate.ApprovedVersion, gate.ApprovedMark = new(3), record.EventMark{Seq: r.nextSeq()}
			}
			r.putSpecGate(gate)
			r.bringUp()
			task := r.prompted()
			mustName(t, "the held task", task, ref)
			if strings.Contains(task, sentence) == approved {
				t.Fatalf("the held task %q names %q = %t, want %t", task, sentence, approved, !approved)
			}
		})
	}
}

// An earlier release kept an approval and a document version. Sending a held task
// describes that receipt with the highest recorded draft version, without calling it approved.
// If nothing changed, the held task is sent verbatim.
func TestAHeldTaskNamesTheKeptApprovalAtTheGatesLatestVersionWhenItIsSent(t *testing.T) {
	t.Parallel()
	const sentence = "A person approved version 7 of the primary document"
	asks := func(version int) string {
		return fmt.Sprintf("version %d", version)
	}
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("version 9 written since %t", moved), func(t *testing.T) {
			r := newMainPathRig(t, true)
			r.put(r.waitingRoot())
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.KeepReadmittedApproval(ctx, tx, r.key,
					record.KeptApproval{Step: record.DesignStepSpec, Artifact: resumeDocument, Approved: 7, Latest: 8})
			}); err != nil {
				t.Fatalf("keep the re-admission's approval: %v", err)
			}
			ref := r.decide(mainPathAsk)
			gate := record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: r.nextSeq()},
				Verdict: &record.GateVerdict{Version: 8, Current: false}}
			r.putSpecGate(gate)
			r.admitPass()
			r.runStarts()
			pending := r.machine().Claim().Pending
			if pending == nil || !strings.Contains(pending.Task, sentence) || !strings.Contains(pending.Task, asks(8)) {
				t.Fatalf("the architect's pending task = %#v, want approval of 7 and recorded version 8", pending)
			}
			// specGate is the root's spec gate as the record holds it.
			specGate := func() record.DesignGate {
				t.Helper()
				var gates map[record.DesignStep]record.DesignGate
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					gates, err = r.records.GatesOf(ctx, tx, r.key)
					return err
				}); err != nil {
					t.Fatalf("read the gate of %s: %v", r.key, err)
				}
				return gates[record.DesignStepSpec]
			}
			if written := specGate(); written.Verdict == nil || record.GateOpen(written) || written.LatestVersion != 8 {
				t.Fatalf("the gate the start was written at = %#v, want it in hash mode at version 8, closed", written)
			}
			held := pending.Task
			if moved {
				gate.LatestVersion = 9
				r.putSpecGate(gate)
				if closed := specGate(); record.GateOpen(closed) || !record.DigestOwed(closed) {
					t.Fatalf("the gate after version 9 = %#v, want it closed on the approval of 7 while version 9 owes its digest", closed)
				}
			}
			r.bringUp()
			task := r.prompted()
			mustName(t, "the held task", task, ref, sentence)
			if !moved {
				if task != held {
					t.Fatalf("the held task was sent as %q, want it as it was held, %q", task, held)
				}
				return
			}
			mustName(t, "the held task", task, asks(9))
			mustNotName(t, "the held task", task, asks(8))
		})
	}
}

// keptApprovalRow is the approval a root's re-admission kept as its readmitted_approvals row
// holds it: the pair, the outbox row that claims it, and the claim and the delivery that hold it,
// each zero where none does.
type keptApprovalRow struct {
	approved, latest            int
	claimedBy                   int64
	heldByClaim, heldByDelivery string
}

// readKeptApproval reads the approval root keeps (keptApprovalRow), and whether it keeps one.
func readKeptApproval(t *testing.T, pool *store.Pool, root string) (keptApprovalRow, bool) {
	t.Helper()
	var row keptApprovalRow
	err := pool.QueryRow(context.Background(), `select approved_version, latest_version, coalesce(claimed_by, 0),
		coalesce(held_by_claim, ''), coalesce(held_by_delivery, '') from readmitted_approvals where issue = $1`, root).Scan(
		&row.approved, &row.latest, &row.claimedBy, &row.heldByClaim, &row.heldByDelivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptApprovalRow{}, false
	}
	if err != nil {
		t.Fatalf("read the approval kept for %s: %v", root, err)
	}
	return row, true
}

// A retained approval is still named and consumed even if an older release left behind
// a gate that was told open before it recorded the latest draft.
func TestAHeldTaskConfirmsTheKeptApprovalDespiteAnUnsettledLegacyGate(t *testing.T) {
	t.Parallel()
	const sentence = "A person approved version 7 of the primary document"
	const latest = "version 9"
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: resumeDocument, Approved: 7, Latest: 8}
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.KeepReadmittedApproval(ctx, tx, r.key, pair)
	}); err != nil {
		t.Fatalf("keep the earlier release's approval: %v", err)
	}
	ref := r.decide(mainPathAsk)
	r.admitPass()
	r.runStarts()
	pending := r.machine().Claim().Pending
	if pending == nil || !strings.Contains(pending.Task, sentence) || !strings.Contains(pending.Task, "version 8") {
		t.Fatalf("the architect's pending task = %#v, want approval of 7 and recorded version 8", pending)
	}
	if row, kept := readKeptApproval(t, r.pool, r.key); !kept || row.heldByClaim != string(r.token) || row.heldByDelivery != pending.ID {
		t.Fatalf("the kept approval while the task waits = %+v (kept %t), want it held by delivery %s", row, kept, pending.ID)
	}
	r.putSpecGate(record.DesignGate{
		LatestVersion: 9, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: r.nextSeq()},
		Verdict: &record.GateVerdict{Version: 8, Current: true}, ToldOpen: new(true),
	})
	r.bringUp()
	task := r.prompted()
	mustName(t, "the held task", task, ref, sentence, latest)
	mustNotName(t, "the held task", task, "approved version 9", "design gate is open")
	r.takeTheTask()
	if left := keptDecisions(t, r.pool, r.records, r.key); len(left) != 0 {
		t.Fatalf("kept decisions after confirmation = %s, want none", keptRefs(left))
	}
	if row, kept := readKeptApproval(t, r.pool, r.key); kept {
		t.Fatalf("kept approval after confirmation = %+v, want none", row)
	}
}

// A held task a daemon of an earlier release queued carries no resume mark
// (supervise.Delivery.Resume): it is sent as the text it holds, whatever the gate says now.
func TestAHeldTaskWithNoResumeMarkIsSentAsItsText(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	root := r.waitingRoot()
	root.Status = "in_progress"
	r.put(root)
	r.putSpecGate(record.DesignGate{LatestVersion: 13, ApprovedVersion: new(13), ApprovedMark: record.EventMark{Seq: 20}})
	r.launchArchitect()
	const text = "Your primary document is not approved at version 13. Continue."
	if err := r.machine().Handle(r.ctx, supervise.RequestDeliver{Claim: r.token, Task: text, Generation: 1, ID: "outbox:7", Row: 7}); err != nil {
		t.Fatalf("queue the earlier release's task: %v", err)
	}
	r.waitMachine()
	if got := r.prompted(); got != text {
		t.Fatalf("the earlier release's held task was sent as %q, want its own text %q", got, text)
	}
	var marked bool
	if err := r.pool.QueryRow(context.Background(), `select resume is not null from pending_task_deliveries where claim_token = $1`, string(r.token)).Scan(&marked); err != nil || marked {
		t.Fatalf("the stored delivery carries a resume mark = %t (%v), want none", marked, err)
	}
}
