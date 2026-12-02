package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
// decides from where a held parent stands, each answering for one parent; the readers that write
// rows of their own that a later reader would read come last.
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
// retro (record.StandsAt). The one difference is the release of the hold (StartHeldRetro): it
// starts the merger and the retro together where the hold is from merging, and the retro alone
// where it is from retro, and the texts that name what the release starts say so.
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
