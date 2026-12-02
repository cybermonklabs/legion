package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// heldParent is LEGION-208 held for its children on one line: the rig its record stands in and the
// phases its task walks (Walk.Line).
type heldParent struct {
	r    *retroRig
	line []phase.Phase
}

// heldParentOn is LEGION-208 on `implementer reviewer`, whose review passes while heldParentChild
// is in the workflow beneath it, so the pass holds it for its children: from merging on the line of
// the retro beside the merge, and from retro where oldLine marks its run as one whose row of
// run_retros holds retro_beside_merge false (walksTodaysLine).
func heldParentOn(t *testing.T, oldLine bool) heldParent {
	t.Helper()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, key)
	from := phase.Merging
	if oldLine {
		walksTodaysLine(t, r.pool, key, 1)
		from = phase.Retro
	}
	r.walkTo(t, key, phase.Reviewing)
	stepChild(t, r.pool, heldParentChild, phase.Implementing, nil)
	r.at(time.Hour)
	approvesReviewOf(t, r.pool, r.engine, key)
	want := record.Hold{From: from, Reason: record.HoldForChildren}
	if held := issueRecord(t, r.pool, key); held.Phase != phase.Held || held.Hold == nil || *held.Hold != want {
		t.Fatalf("%s after its review stands in %s with hold %+v, want held %+v", key, held.Phase, held.Hold, want)
	}
	return heldParent{r: r, line: readOnlyWalk(t, r.pool, r.engine, key).Line}
}

// issue is LEGION-208 as the rig's store holds it now.
func (h heldParent) issue(t *testing.T) record.Issue {
	t.Helper()
	return *issueRecord(t, h.r.pool, "LEGION-208")
}

// pr is LEGION-208's pull request #42 as the rig's store holds it now.
func (h heldParent) pr(t *testing.T) record.PullRequest {
	t.Helper()
	return recordedPR(t, h.r.pool, "LEGION-208")
}

// errReaderRolledBack ends the transaction of a reader the table runs (rolledBack).
var errReaderRolledBack = errors.New("the reader's transaction is rolled back")

// rolledBack is what read answers of LEGION-208, as the rig's store holds it, in a fact's
// transaction that is then rolled back, so nothing the reader writes stays for the next reader.
func (h heldParent) rolledBack(t *testing.T, read func(ctx context.Context, tx pgx.Tx, issue record.Issue) (any, error)) any {
	t.Helper()
	var got any
	err := store.Transact(t.Context(), h.r.pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx = h.r.engine.OpenFact(ctx)
		issue, err := h.r.engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		if issue == nil {
			return errors.New("LEGION-208 is not recorded")
		}
		if got, err = read(ctx, tx, *issue); err != nil {
			return err
		}
		return errReaderRolledBack
	})
	if !errors.Is(err, errReaderRolledBack) {
		t.Fatalf("the reader's transaction: %v", err)
	}
	return got
}

// outboxReader is what queuedSince reads the outbox through: the pool, or a transaction.
type outboxReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// queuedSince is every row of kind queued on LEGION-208 after mark, decoded as the outbox decodes it.
func queuedSince(ctx context.Context, q outboxReader, kind record.OutboxKind, mark int64) ([]record.OutboxPayload, error) {
	rows, err := q.Query(ctx, `select id, payload from outbox where issue = 'LEGION-208' and kind = $1 and id > $2 order by id`, string(kind), mark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queued []record.OutboxPayload
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: kind, Issue: "LEGION-208", Payload: payload})
		if err != nil {
			return nil, err
		}
		queued = append(queued, decoded)
	}
	return queued, rows.Err()
}

// lastOutboxIDIn is the id of the newest outbox row tx reads, 0 for none.
func lastOutboxIDIn(ctx context.Context, tx pgx.Tx) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, "select coalesce(max(id), 0) from outbox").Scan(&id)
	return id, err
}

// roleMessagesSince is each role message queued on LEGION-208 after mark, as "role: body".
func roleMessagesSince(t *testing.T, pool *pgxpool.Pool, mark int64) []string {
	t.Helper()
	queued, err := queuedSince(t.Context(), pool, record.OutboxKindRoleMessage, mark)
	if err != nil {
		t.Fatalf("read the role messages queued since row %d: %v", mark, err)
	}
	told := []string{}
	for _, payload := range queued {
		message, ok := payload.(record.RoleMessage)
		if !ok {
			t.Fatalf("a role message row decodes as %T", payload)
		}
		told = append(told, message.Role+": "+message.Body)
	}
	return told
}

// mergeForwardRowsSince is each merge-forward message queued on LEGION-208 after mark in tx, as
// "role step".
func mergeForwardRowsSince(ctx context.Context, tx pgx.Tx, mark int64) ([]string, error) {
	queued, err := queuedSince(ctx, tx, record.OutboxKindMergeForward, mark)
	if err != nil {
		return nil, err
	}
	rows := []string{}
	for _, payload := range queued {
		message, ok := payload.(record.MergeForwardMessage)
		if !ok {
			return nil, fmt.Errorf("a merge-forward row decodes as %T", payload)
		}
		rows = append(rows, fmt.Sprintf("%s %s", message.Role, message.Step))
	}
	return rows, nil
}

// noticesSince is each notice queued on LEGION-208 after mark in tx, as "kind role phase: reason".
func noticesSince(ctx context.Context, tx pgx.Tx, mark int64) ([]string, error) {
	queued, err := queuedSince(ctx, tx, record.OutboxKindNotice, mark)
	if err != nil {
		return nil, err
	}
	notices := []string{}
	for _, payload := range queued {
		notice, ok := payload.(record.Notice)
		if !ok {
			return nil, fmt.Errorf("a notice row decodes as %T", payload)
		}
		notices = append(notices, fmt.Sprintf("%s %s %s: %s", notice.Kind, notice.Role, notice.Phase, notice.Reason))
	}
	return notices, nil
}

// heldChildParent is the parent heldChildOn holds for its children: a child of LEGION-208.
const heldChildParent = "LEGION-209"

// heldChildOn is heldChildParent held for its children on one line, in a rig of its own, as
// heldParentOn holds LEGION-208, but as a child of the root LEGION-208: on `implementer reviewer`,
// its review passes while LEGION-210 is in the workflow beneath it, so the pass holds it from
// merging on the line of the retro beside the merge, and from retro where oldLine marks its run as
// one whose row of run_retros holds retro_beside_merge false. It is where the writes of a held
// parent that is a child run: a person's todo, which re-enters it, and a person's backlog or done,
// which is its leave.
func heldChildOn(t *testing.T, oldLine bool) *retroRig {
	t.Helper()
	const key, generation = heldChildParent, 3
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, key, "LEGION-208", phase.Admitted, 43)
	seedStepsPlan(t, r.pool, key, generation, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, key)
	from := phase.Merging
	if oldLine {
		walksTodaysLine(t, r.pool, key, generation)
		from = phase.Retro
	}
	r.walkTo(t, key, phase.Reviewing)
	r.member(t, "LEGION-210", key, phase.Implementing, 0)
	r.at(time.Hour)
	approvesReviewOf(t, r.pool, r.engine, key)
	want := record.Hold{From: from, Reason: record.HoldForChildren}
	if held := issueRecord(t, r.pool, key); held.Phase != phase.Held || held.Hold == nil || *held.Hold != want {
		t.Fatalf("%s after its review stands in %s with hold %+v, want held %+v", key, held.Phase, held.Hold, want)
	}
	return r
}

// onOldLine says whether h's parent walks the line of a run whose run_retros row holds
// retro_beside_merge false, whose retro is a phase of its line (Walk.Line), so a row can hold a
// parent of its own on the same line (heldChildOn).
func (h heldParent) onOldLine() bool {
	return slices.Contains(h.line, phase.Retro)
}

// rigWrite is one write a row of the table makes in a fact's transaction (retroRig.written).
type rigWrite func(ctx context.Context, tx pgx.Tx) (intake.Result, error)

// applying is the write of fact as the engine applies it (Engine.Apply), its request judged on the
// record as the fact reads it (requestRefusal).
func (r *retroRig) applying(fact intake.Fact) rigWrite {
	return func(ctx context.Context, tx pgx.Tx) (intake.Result, error) { return r.engine.Apply(ctx, tx, fact) }
}

// written is what writes, made in order, each in a fact of its own that settles once it is made
// (Engine.SettleFact), leave of key in r's store, in one transaction that is then rolled back, so
// nothing they write stays for the next row: the refusal code of each; where key then stands
// (record.StandsAt), in which phase, held for which reason, at which generation and status, and
// the status Dispatch shows it in; and each outbox row they queued, of any issue (comparedRow). The
// rows' texts are no part of it: the text that names what a held parent waits before names the
// phase its hold is from (intake.HeldParentWaitsBefore), which is the one difference of the lines.
func (r *retroRig) written(t *testing.T, key string, writes ...rigWrite) string {
	t.Helper()
	var got string
	err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		mark, err := lastOutboxIDIn(ctx, tx)
		if err != nil {
			return err
		}
		refused := []string{}
		for _, write := range writes {
			fact := r.engine.OpenFact(ctx)
			result, err := write(fact, tx)
			if err != nil {
				return err
			}
			if err := r.engine.SettleFact(fact, tx); err != nil {
				return err
			}
			refused = append(refused, refusalCode(result))
		}
		after, err := r.engine.store.Issue(ctx, tx, key)
		if err != nil || after == nil {
			return fmt.Errorf("read %s after the writes: %+v, %w", key, after, err)
		}
		hold := "none"
		if after.Hold != nil {
			hold = fmt.Sprintf("%q", after.Hold.Reason)
		}
		queued, err := queuedRowsSince(ctx, tx, mark)
		if err != nil {
			return err
		}
		got = fmt.Sprintf("refused %q; %s, stands at %s, hold %s, generation %d, status %s, Dispatch shows %q; queued %v", refused,
			after.Phase, record.StandsAt(*after), hold, after.Generation, after.Status, after.DispatchStatus, queued)
		return errReaderRolledBack
	})
	if !errors.Is(err, errReaderRolledBack) {
		t.Fatalf("the writes' transaction: %v", err)
	}
	return got
}

// queuedRowsSince is each outbox row queued after mark in tx, of any issue, oldest first, as
// comparedRow names it.
func queuedRowsSince(ctx context.Context, tx pgx.Tx, mark int64) ([]string, error) {
	rows, err := tx.Query(ctx, `select id, issue, kind, payload from outbox where id > $1 order by id`, mark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	queued := []string{}
	for rows.Next() {
		var row record.OutboxRow
		var kind string
		if err := rows.Scan(&row.ID, &row.Issue, &kind, &row.Payload); err != nil {
			return nil, err
		}
		row.Kind = record.OutboxKind(kind)
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return nil, err
		}
		queued = append(queued, comparedRow(row.Issue, payload))
	}
	return queued, rows.Err()
}

// comparedRow is one outbox row of issue as the rows of two writes are compared (retroRig.written):
// its issue and kind, then, for a notice, its kind, role and phase; for a supervise row, its op,
// role, phase and the run of the retro it starts; for a Dispatch status, the status it writes; for
// a step record, its place and role and whether it ends the step, with how; for a role message, its
// role; and for a merge-forward message, its role and step.
func comparedRow(issue string, payload record.OutboxPayload) string {
	row := fmt.Sprintf("%s %s", issue, payload.OutboxKind())
	switch p := payload.(type) {
	case record.Notice:
		return fmt.Sprintf("%s %s %s %s", row, p.Kind, p.Role, p.Phase)
	case record.SuperviseRequest:
		return fmt.Sprintf("%s %s %s %s retro run %d", row, p.Op, p.Role, p.Phase, p.RetroRun)
	case record.StatusWrite:
		return fmt.Sprintf("%s %s", row, p.Status)
	case record.StepRecord:
		ended := "starts"
		if p.EndedAt != nil && p.Result != nil {
			ended = "ends " + *p.Result
		}
		return fmt.Sprintf("%s %s %d %s %s", row, p.Kind, p.Step, p.Role, ended)
	case record.RoleMessage:
		return fmt.Sprintf("%s to %s", row, p.Role)
	case record.MergeForwardMessage:
		return fmt.Sprintf("%s %s %s", row, p.Role, p.Step)
	}
	return row
}

// laterPlan is version 3 of the owner's plan of LEGION-208's run at generation, the version after
// the one seedStepsPlan seeds, giving task, as register_plan's route records it (planGiven).
func laterPlan(t *testing.T, generation uint64, task plan.Task) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: "LEGION-208", Generation: generation, GivenBy: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)),
		Plan: plan.Plan{ArtifactID: "plan-artifact", Version: 3, Tasks: []plan.Task{task}}}
}

// heldParentAsks are the three kinds of merge-forward ask the record can hold of #42's head while
// LEGION-208 is held for its children: the merger's, made in merging; the implementer's, made in
// implementing; and the implementer's, made in a later phase.
var heldParentAsks = []record.MergeForward{
	{Head: "head", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging, Why: record.ConflictMergeNext},
	{Head: "head", Base: "main", Role: claim.RoleImplementer, Phase: phase.Implementing, Why: record.ConflictRequiresCurrent},
	{Head: "head", Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing, Why: record.ConflictCheckNotGreen},
}

// withAsk is pr holding ask as its record's merge forward.
func withAsk(pr record.PullRequest, ask record.MergeForward) record.PullRequest {
	pr.MergeForward = &ask
	return pr
}

// heldParentReader is one reader that decides from the phase where an issue stands, or from the
// phase a hold is from: where it is, and its answer for a held parent (answer).
type heldParentReader struct {
	reader string
	answer func(t *testing.T, h heldParent) any
}

// heldParentReaders is every reader of the inventory of dispatch://INFRA-6539's round 4 that
// decides from where a held parent stands, each answering for one parent, and every write of its
// round 5 that can move such a parent, each answering what it leaves of it (retroRig.written); the
// readers that write rows of their own that a later reader would read come last.
func heldParentReaders() []heldParentReader {
	const key = "LEGION-208"
	roles := []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger}
	steps := []record.MergeForwardStep{record.MergeForwardAsk, record.MergeForwardHold, record.MergeForwardLanded, record.MergeForwardReview, record.MergeForwardWithdrawn}
	return []heldParentReader{
		{"record/project.go StandsAt", func(t *testing.T, h heldParent) any {
			return record.StandsAt(h.issue(t))
		}},
		{"phase.RoleFor of record.StandsAt: tellConfirmedConflict, tellChecks, leftItsPhase, claimFailed, restartPhase, Stranded, admit's stalled report, api's restartWorkedPhase", func(t *testing.T, h heldParent) any {
			return RoleFor(record.StandsAt(h.issue(t)))
		}},
		{"record/project.go StandsIn of merging: ConflictNeedsMerge, mergeForwardOnEntry, leftMergeForwardAt, tellChecks, awaitsMerge", func(t *testing.T, h heldParent) any {
			return record.StandsIn(h.issue(t), phase.Merging)
		}},
		{"workflow/linger.go awaitsMerge and waitsToCloseOnMerge", func(t *testing.T, h heldParent) any {
			issue := h.issue(t)
			return [2]bool{awaitsMerge(issue), waitsToCloseOnMerge(issue)}
		}},
		{"record/run_retro.go RetroTaskHolds: the daemon outbox's retroHolds, the daemon's retroAfterCloseHolds, retroTaskWaits", func(t *testing.T, h heldParent) any {
			return record.RetroTaskHolds(h.issue(t), 1)
		}},
		{"record/project.go Accepted", func(t *testing.T, h heldParent) any {
			return record.Accepted(h.issue(t))
		}},
		{"record/project.go KeepsSlot, NeedsSlot and InSlotlessPhase, and children_first.go OpenChildHolds of StandsAt", func(t *testing.T, h heldParent) any {
			issue := h.issue(t)
			return [4]bool{record.KeepsSlot(issue), record.NeedsSlot(issue, issue, true), record.InSlotlessPhase(issue), record.OpenChildHolds(record.StandsAt(issue))}
		}},
		{"classify ConflictNeedsMerge, MergeComesNext, MergeForwardStands and ConflictDefersForRound on the issue's own line", func(t *testing.T, h heldParent) any {
			issue, pr := h.issue(t), h.pr(t)
			pr.ConflictingHead = pr.HeadSHA
			rules := &record.BaseRules{Required: []string{"ci"}, Strict: true}
			return fmt.Sprintf("needs %q, comes next %t, stands %t, defers %t", classify.ConflictNeedsMerge(issue, h.line, &pr, nil, rules, nil),
				classify.MergeComesNext(issue, h.line), classify.MergeForwardStands(issue, h.line), classify.ConflictDefersForRound(issue))
		}},
		{"record MergeForwardAsker, and MergeForwardWorker of each step, at StandsAt", func(t *testing.T, h heldParent) any {
			at := record.StandsAt(h.issue(t))
			workers := []string{string(record.MergeForwardAsker(at))}
			for _, step := range steps {
				worker, reaches := record.MergeForwardWorker(step, at)
				workers = append(workers, fmt.Sprintf("%s %s %t", step, worker, reaches))
			}
			return workers
		}},
		{"record OwedMergeForward, MergeForwardOwedAt and MergeForwardHolds at StandsAt, and workflow's heldWorker, for each kind of ask", func(t *testing.T, h heldParent) any {
			issue, pr := h.issue(t), h.pr(t)
			at := record.StandsAt(issue)
			var answers []string
			for _, ask := range heldParentAsks {
				asked := withAsk(pr, ask)
				_, owed := record.OwedMergeForward(asked, at)
				worker, held := heldWorker(issue, asked)
				answer := fmt.Sprintf("%s ask of %s: owed %t, owed at %t, held worker %q %t, holds", ask.Role, ask.Phase, owed, record.MergeForwardOwedAt(ask, at), worker, held)
				for _, role := range roles {
					answer += fmt.Sprintf(" %s %t", role, record.MergeForwardHolds(&asked, at, role))
				}
				answers = append(answers, answer)
			}
			return answers
		}},
		{"workflow leftMergeForwardAt, the daemon's merge-forward fence (MergeForwardAt), for each role, step and kind of ask", func(t *testing.T, h heldParent) any {
			issue, pr := h.issue(t), h.pr(t)
			var answers []string
			for _, ask := range heldParentAsks {
				asked := withAsk(pr, ask)
				for _, role := range roles {
					for _, step := range steps {
						answers = append(answers, fmt.Sprintf("%s ask of %s, %s %s: %q", ask.Role, ask.Phase, role, step, leftMergeForwardAt(issue, false, &asked, role, step, ask.Head)))
					}
				}
			}
			return answers
		}},
		{"workflow conflictNoticeOwed and the phase of the conflict notice (conflictNoticePayload), with no ask and with each kind of ask", func(t *testing.T, h heldParent) any {
			issue, pr := h.issue(t), h.pr(t)
			pr.ConflictingHead = pr.HeadSHA
			answers := []string{fmt.Sprintf("no ask: owed %t, phase %s", conflictNoticeOwed(issue, &pr), conflictNoticePayload(issue, &pr).Phase)}
			for _, ask := range heldParentAsks {
				asked := withAsk(pr, ask)
				answers = append(answers, fmt.Sprintf("%s ask of %s: owed %t", ask.Role, ask.Phase, conflictNoticeOwed(issue, &asked)))
			}
			return answers
		}},
		{"workflow HeldNotice: admit's startMidPhaseMembers", func(t *testing.T, h heldParent) any {
			return HeldNotice(h.issue(t))
		}},
		{"workflow StoppedStepRole (the daemon outbox's start fence), planHold and stopRefusal", func(t *testing.T, h heldParent) any {
			issue := h.issue(t)
			return fmt.Sprintf("stopped step %q, plan holds %t, stop refused %v", StoppedStepRole(issue), planHold(issue, true), stopRefusal(issue, "default"))
		}},
		{"workflow OpenPhaseRole of the issue's phase and idlePhaseOpen: workflow's idle, wake, silence and effects, admit's phaseWorker, the daemon's idle, wake, pause, podkeep and phaseRole, store's release_cancel", func(t *testing.T, h heldParent) any {
			issue := h.issue(t)
			answers := []string{string(OpenPhaseRole(issue.Phase))}
			for _, role := range roles {
				view := pods.IdleView{Issue: key, Phase: issue.Phase, Generation: issue.Generation}
				answers = append(answers, fmt.Sprintf("%s %t", role, idlePhaseOpen(view, pods.IdleClaim{Role: role, ServingGeneration: issue.Generation})))
			}
			return answers
		}},
		{"record MergeForwardHolds and MergedInMerging at the issue's phase: api's owedBy", func(t *testing.T, h heldParent) any {
			issue, pr := h.issue(t), h.pr(t)
			var answers []string
			for _, ask := range heldParentAsks {
				asked := withAsk(pr, ask)
				for _, role := range roles {
					answers = append(answers, fmt.Sprintf("%s ask of %s, %s: %t", ask.Role, ask.Phase, role, record.MergeForwardHolds(&asked, issue.Phase, role)))
				}
			}
			return append(answers, fmt.Sprintf("merged in merging %t", record.MergedInMerging(&pr, issue.Phase)))
		}},
		{"workflow leftItsPhase of each role's completion: pastReportOf", func(t *testing.T, h heldParent) any {
			return h.rolledBack(t, func(ctx context.Context, tx pgx.Tx, issue record.Issue) (any, error) {
				var answers []string
				for _, role := range roles {
					left, err := h.r.engine.leftItsPhase(ctx, tx, issue, role, claim.Token(treeRoleToken(t, key, role)))
					if err != nil {
						return nil, err
					}
					answers = append(answers, fmt.Sprintf("%s %t", role, left))
				}
				return answers, nil
			})
		}},
		{"workflow restartPhase and retryOrEscalate: the refusal of the operator's restart of each role and of the architect's retry", func(t *testing.T, h heldParent) any {
			return h.rolledBack(t, func(ctx context.Context, tx pgx.Tx, issue record.Issue) (any, error) {
				var answers []string
				for _, role := range roles {
					result, err := h.r.engine.restartPhase(ctx, tx, intake.RestartPhase{Issue: key, Role: role})
					if err != nil {
						return nil, err
					}
					answers = append(answers, fmt.Sprintf("restart of the %s: %q", role, refusalCode(result)))
				}
				result, err := h.r.engine.retryOrEscalate(ctx, tx, intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision})
				if err != nil {
					return nil, err
				}
				return append(answers, fmt.Sprintf("the architect's retry: %q", refusalCode(result))), nil
			})
		}},
		{"workflow claimFailed: the notices of the failure of each worker's claim", func(t *testing.T, h heldParent) any {
			return h.rolledBack(t, func(ctx context.Context, tx pgx.Tx, issue record.Issue) (any, error) {
				answers := map[claim.Role][]string{}
				for _, role := range roles {
					mark, err := lastOutboxIDIn(ctx, tx)
					if err != nil {
						return nil, err
					}
					if _, err := h.r.engine.claimFailed(ctx, tx, intake.ClaimFailed{Issue: key, Role: role, Reason: "the process exited"}); err != nil {
						return nil, err
					}
					if answers[role], err = noticesSince(ctx, tx, mark); err != nil {
						return nil, err
					}
				}
				return answers, nil
			})
		}},
		{"workflow askAgain (askAgainAtLaunch, askMergerAtEntry), MergeForwardAskEnded, owedAskClause, MergeForwardAt and holdSentWorker of the merger, for each kind of ask", func(t *testing.T, h heldParent) any {
			var answers []string
			for _, ask := range heldParentAsks {
				answers = append(answers, h.rolledBack(t, func(ctx context.Context, tx pgx.Tx, issue record.Issue) (any, error) {
					pr, err := h.r.engine.store.PullRequest(ctx, tx, key)
					if err != nil || pr == nil {
						return nil, fmt.Errorf("read #42: %+v, %w", pr, err)
					}
					if err := h.r.engine.store.PutPullRequest(ctx, tx, withAsk(*pr, ask)); err != nil {
						return nil, err
					}
					mark, err := lastOutboxIDIn(ctx, tx)
					if err != nil {
						return nil, err
					}
					role := ask.Asked()
					again, err := askAgain(ctx, h.r.engine.store, tx, issue, role, 7, h.r.engine.now())
					if err != nil {
						return nil, err
					}
					ended, err := MergeForwardAskEnded(ctx, h.r.engine.store, tx, key, record.MergeForwardMessage{Role: role, Step: record.MergeForwardAsk,
						Head: ask.Head, Base: ask.Base, Phase: ask.Phase, PullRequest: 42, Why: ask.Why}, false, 0, 8, h.r.engine.now())
					if err != nil {
						return nil, err
					}
					clause, err := h.r.engine.owedAskClause(ctx, tx, issue, role)
					if err != nil {
						return nil, err
					}
					_, _, fence, err := MergeForwardAt(ctx, h.r.engine.store, tx, key, role, record.MergeForwardAsk, ask.Head)
					if err != nil {
						return nil, err
					}
					if err := h.r.engine.holdSentWorker(ctx, tx, issue, claim.RoleMerger); err != nil {
						return nil, err
					}
					rows, err := mergeForwardRowsSince(ctx, tx, mark)
					if err != nil {
						return nil, err
					}
					return fmt.Sprintf("%s ask of %s: asked again %t, asked at the row's end %t, clause %q, fence %q, rows %v",
						role, ask.Phase, again != nil, ended, clause, fence, rows), nil
				}).(string))
			}
			return answers
		}},
		{"workflow taskStopped and stopTask: the owner's stop_task of the held parent, the hold it writes, where the stopped parent then stands, and what it tells", func(t *testing.T, h heldParent) any {
			return h.rolledBack(t, func(ctx context.Context, tx pgx.Tx, issue record.Issue) (any, error) {
				mark, err := lastOutboxIDIn(ctx, tx)
				if err != nil {
					return nil, err
				}
				result, err := h.r.engine.taskStopped(ctx, tx, intake.TaskStopped{Issue: key, Task: "a",
					By: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), Generation: issue.Generation})
				if err != nil {
					return nil, err
				}
				stopped, err := h.r.engine.store.Issue(ctx, tx, key)
				if err != nil || stopped == nil {
					return nil, fmt.Errorf("read %s after the stop: %+v, %w", key, stopped, err)
				}
				notices, err := noticesSince(ctx, tx, mark)
				if err != nil {
					return nil, err
				}
				return fmt.Sprintf("refused %q; %s held %+v, stands at %s, stands in merging %t, retro task holds %t, stopped step %q; notices %v",
					refusalCode(result), stopped.Phase, *stopped.Hold, record.StandsAt(*stopped), record.StandsIn(*stopped, phase.Merging),
					record.RetroTaskHolds(*stopped, 1), StoppedStepRole(*stopped), notices), nil
			})
		}},
		{"workflow retryOrEscalate: the architect's retry of the hold and its escalation, and where each leaves the held parent", func(t *testing.T, h heldParent) any {
			by, generation := claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), h.issue(t).Generation
			var answers []string
			for _, decision := range []intake.RetryOrEscalateDecision{intake.RetryDecision, intake.EscalateDecision} {
				answers = append(answers, fmt.Sprintf("%s: %s", decision, h.r.written(t, key, h.r.applying(intake.RetryOrEscalate{Issue: key,
					Decision: decision, Reason: "the runner is back", By: by, Generation: generation}))))
			}
			return answers
		}},
		{"workflow restartPhase: the operator's restart of each role, which api's restartWorkedPhase applies, and where it leaves the held parent", func(t *testing.T, h heldParent) any {
			var answers []string
			for _, role := range roles {
				answers = append(answers, fmt.Sprintf("the %s: %s", role, h.r.written(t, key, h.r.applying(intake.RestartPhase{Issue: key, Role: role}))))
			}
			return answers
		}},
		{"workflow backward: each requester's move back of the held parent (request_backward_move) to each phase before the merge of either line, and where it leaves it", func(t *testing.T, h heldParent) any {
			by, generation := claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), h.issue(t).Generation
			var answers []string
			for _, requester := range append([]claim.Role{claim.RoleArchitect}, roles...) {
				for _, to := range []phase.Phase{phase.Planning, phase.Implementing, phase.Reviewing, phase.Retro} {
					move := intake.BackwardMove{Issue: key, Requester: requester, To: to, Reason: "the head drops the migration"}
					if requester == claim.RoleArchitect {
						move.By, move.Generation = by, generation
					}
					answers = append(answers, fmt.Sprintf("the %s's to %s: %s", requester, to, h.r.written(t, key, h.r.applying(move))))
				}
			}
			return answers
		}},
		{"workflow transition: a failed step's move of the held parent, the tester's fail and a review's request for changes, whose task stops where no earlier step takes its work back (stopUnreturned)", func(t *testing.T, h heldParent) any {
			var answers []string
			for _, trigger := range []TriggerKind{TriggerTesterFailed, TriggerReviewRejected} {
				answers = append(answers, fmt.Sprintf("%s: %s", trigger, h.r.written(t, key, func(ctx context.Context, tx pgx.Tx) (intake.Result, error) {
					issue, err := h.r.engine.store.Issue(ctx, tx, key)
					if err != nil || issue == nil {
						return intake.Result{}, fmt.Errorf("read %s: %+v, %w", key, issue, err)
					}
					pr, err := h.r.engine.store.PullRequest(ctx, tx, key)
					if err != nil {
						return intake.Result{}, err
					}
					return intake.Result{}, h.r.engine.transition(ctx, tx, *issue, trigger, "", record.PhaseRow{}, pr, "the head drops the migration")
				})))
			}
			return answers
		}},
		{"workflow dispatchIssue and releaseHeldRoot: a person's todo on the held root", func(t *testing.T, h heldParent) any {
			return h.r.written(t, key, h.r.applying(h.r.moved(t, key, "todo", "")))
		}},
		{"workflow dispatchIssue, leave and beginLinger: a person's backlog and done on the held root", func(t *testing.T, h heldParent) any {
			var answers []string
			for _, status := range []string{"backlog", "done"} {
				answers = append(answers, status+": "+h.r.written(t, key, h.r.applying(h.r.moved(t, key, status, ""))))
			}
			return answers
		}},
		{"workflow dispatchIssue and ReenterChild: a person's todo on a held parent that is a child (heldChildOn)", func(t *testing.T, h heldParent) any {
			c := heldChildOn(t, h.onOldLine())
			return c.written(t, heldChildParent, c.applying(c.moved(t, heldChildParent, "todo", "")))
		}},
		{"workflow dispatchIssue and leave: a person's backlog and done on a held parent that is a child (heldChildOn)", func(t *testing.T, h heldParent) any {
			c := heldChildOn(t, h.onOldLine())
			var answers []string
			for _, status := range []string{"backlog", "done"} {
				answers = append(answers, status+": "+c.written(t, heldChildParent, c.applying(c.moved(t, heldChildParent, status, ""))))
			}
			return answers
		}},
		{"workflow planGiven and afterVersion: a later version of the plan that changes only the text of the held parent's running task, and one that changes its steps", func(t *testing.T, h heldParent) any {
			generation := h.issue(t).Generation
			return []string{
				h.r.written(t, key, h.r.applying(laterPlan(t, generation, givenTask(t, "Build the widget and its tests.", "implementer", "reviewer")))),
				h.r.written(t, key, h.r.applying(laterPlan(t, generation, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer")))),
			}
		}},
		{"workflow restartTask: the owner's stop of the held parent, then a person's todo on the stopped root (releaseHeldRoot) or a later version of the plan that changes the stopped task (afterVersion)", func(t *testing.T, h heldParent) any {
			issue := h.issue(t)
			stop := h.r.applying(ownersStop(t, issue, "a"))
			return []string{
				h.r.written(t, key, stop, h.r.applying(h.r.moved(t, key, "todo", ""))),
				h.r.written(t, key, stop, h.r.applying(laterPlan(t, issue.Generation, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer")))),
			}
		}},
		{"workflow merged and closeMerged: GitHub's merge of the held parent's pull request, and of the pull request of the parent its owner then stopped", func(t *testing.T, h heldParent) any {
			merged := h.r.applying(intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
			return []string{
				h.r.written(t, key, merged),
				h.r.written(t, key, h.r.applying(ownersStop(t, h.issue(t), "a")), merged),
			}
		}},
		{"workflow tellChecks: the roles a settlement of the head's checks tells", func(t *testing.T, h heldParent) any {
			mark := h.r.mark(t)
			applyRefusingNothing(t, h.r.pool, h.r.engine, settledAt("head", 1, "unit"))
			return roleMessagesSince(t, h.r.pool, mark)
		}},
		{"workflow tellConfirmedConflict: the recipient of the conflict notice of two conflicting reads, and ConflictNoticeAt, the daemon's conflict-notice fence", func(t *testing.T, h heldParent) any {
			mark := h.r.mark(t)
			read := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: "head",
				Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, HeadChecks: record.HeadChecksConcluded}
			for i, at := range []time.Duration{3 * time.Hour, 3*time.Hour + conflictConfirmWait + time.Second} {
				h.r.at(at)
				if result := h.r.apply(fmt.Sprintf("conflicting-read-%d", i+1), read); result.Refusal != nil {
					t.Fatalf("conflicting read %d was refused: %+v", i+1, result.Refusal)
				}
			}
			answers := roleMessagesSince(t, h.r.pool, mark)
			queued, err := queuedSince(t.Context(), h.r.pool, record.OutboxKindRoleMessage, mark)
			if err != nil {
				t.Fatal(err)
			}
			for _, payload := range queued {
				message := payload.(record.RoleMessage)
				if message.Conflict == nil {
					continue
				}
				answers = append(answers, fmt.Sprintf("the fence delivers it: %t", h.rolledBack(t, func(ctx context.Context, tx pgx.Tx, _ record.Issue) (any, error) {
					issue, _, err := ConflictNoticeAt(ctx, h.r.engine.store, tx, key, *message.Conflict, claim.Token(message.Role))
					return issue != nil, err
				})))
			}
			return answers
		}},
	}
}

// A parent held from merging for its children, on the line of the retro beside the merge, is read
// by every reader that decides from where an issue stands, or from the phase a hold is from, as a
// parent held from retro for its children is on the line of a run whose row of run_retros holds
// retro_beside_merge false: each reader gives the two the same answer, since both stand at their
// retro (record.StandsAt), and each write that can move such a parent while its hold stands leaves
// it where the same write leaves the other. The one difference is the release of the hold
// (StartHeldRetro): it starts the merger and the retro together where the hold is from merging,
// and the retro alone where it is from retro, and the texts that name what the release starts say
// so.
func TestAParentHeldForItsChildrenIsReadAsOnTheOldLine(t *testing.T) {
	t.Parallel()
	newLine, oldLine := heldParentOn(t, false), heldParentOn(t, true)
	for _, row := range heldParentReaders() {
		t.Run(row.reader, func(t *testing.T) {
			if n, o := row.answer(t, newLine), row.answer(t, oldLine); !reflect.DeepEqual(n, o) {
				t.Errorf("held from merging for its children it answers\n%+v\nand held from retro for its children\n%+v\nwant the same answer", n, o)
			}
		})
	}

	t.Run("the release of the hold, the one difference", func(t *testing.T) {
		const key = "LEGION-208"
		if got := intake.HeldParentWaitsBefore(record.PlacedAt(newLine.issue(t))); got != "its merge and its retro" {
			t.Errorf("the parent held from merging waits before %q, want its merge and its retro", got)
		}
		if got := intake.HeldParentWaitsBefore(record.PlacedAt(oldLine.issue(t))); got != "its retro" {
			t.Errorf("the parent held from retro waits before %q, want its retro", got)
		}
		newMark, oldMark := newLine.r.mark(t), oldLine.r.mark(t)
		childLeavesDone(t, newLine.r.pool, newLine.r.engine)
		childLeavesDone(t, oldLine.r.pool, oldLine.r.engine)

		issueStandsIn(t, newLine.r.pool, key, phase.Merging)
		released := supervisesSince(t, newLine.r.pool, key, newMark)
		if mergers := phaseStartsOf(released, phase.Merging); len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
			t.Errorf("the release of the parent held from merging starts the merges %+v, want the merger's one", mergers)
		}
		if retros := retroStartsOf(released); len(retros) != 1 || retros[0].Role != claim.RoleImplementer || retros[0].RetroRun != 1 {
			t.Errorf("the release of the parent held from merging starts the retros %+v, want the implementer's one, of run 1, beside the merger", retros)
		}

		issueStandsIn(t, oldLine.r.pool, key, phase.Retro)
		released = supervisesSince(t, oldLine.r.pool, key, oldMark)
		if retros := phaseStartsOf(released, phase.Retro); len(retros) != 1 || retros[0].Role != claim.RoleImplementer {
			t.Errorf("the release of the parent held from retro starts the retros %+v, want the implementer's one", retros)
		}
		if mergers := phaseStartsOf(released, phase.Merging); len(mergers) != 0 {
			t.Errorf("the release of the parent held from retro starts the merges %+v, want none before its retro ends", mergers)
		}
	})
}
