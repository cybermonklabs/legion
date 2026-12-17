package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// parkedDecisionSource is the processed-event source of the parked-decision notices the outbox
// writes. Its event id is the dedupe key the undelivered notice went under (record.Notice.
// Published: a re-held copy's is its original row's), so one decision writes one notice however
// many rows and reports carry it, and however often a row whose finish did not commit runs again.
// Nothing downstream can: each relay is a controller row of its own, published under its own
// row's key, so neither the listener's delivery caches nor a host's dedupe
// (dedupeKeyNamesItsEvent, packages/contracts/src/envelope.ts) can tell that two rows relay one
// decision.
const parkedDecisionSource = "parked-decision"

// keptJSON encodes what a start row's task names of what its root keeps, for the delivery to carry
// and the claim store to persist (supervise.Delivery.Kept). A task that names nothing carries
// nothing.
func keptJSON(kept *record.KeptDecisions) ([]byte, error) {
	if kept == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, fmt.Errorf("encode the decisions a start's task names: %w", err)
	}
	return encoded, nil
}

// parkDecision hands the person's spec decision a notice reports to the one rule for a decision
// nobody in its tree hears (record.RelayParkedDecision): the project's controller is told, in a
// parked-decision notice of its own, and the decision is kept for the root's next architect start.
// It runs in a transaction of its own that marks key processed and owns the commit hook the write
// registers (projectRecords, pg.OnCommit), so the notice's lane wakes as it commits. It does
// nothing for a kind that is no spec decision, nor for a changes request the person has since
// replaced with a newer one of the same document (workflow.ChangesSuperseded): the workflow tells
// such a request when it arrives after the newer one — late, or replayed from a message the intake
// gave up on, however late — and kept now it would take the newer decision's place, and its
// claim, under the document's ref. Every outcome logs one line that pairs the
// undelivered row with what became of its decision: sent, kept for a root that waits for its slot,
// not relayed (by no person, on a root that is no parked tree, on a tree that hears it, on a root
// with no record, or replaced since), or handled before under the same key, by an earlier run or
// another row carrying the same notice, whose own line said what became of it. The line is a hook
// of the transaction, so it is logged once the transaction has committed.
//
// A decision that is no longer the person's word is not relayed: the gates of the issue it was
// made on, as the record holds them now, are asked (workflow.NoticeSuperseded), and the
// controller is not told to act on a review the person's own approval took the place of, nor on
// an approval the gate no longer holds. The same read of the gates says whether a newer changes
// request replaced it (workflow.ChangesSuperseded). The relay carries the notice's facts of the
// review (record.RelayParkedDecision), so the publish of a relayed changes request asks again
// of the same decision (controllerNotice).
func (r *outbox) parkDecision(ctx context.Context, issue, root string, notice record.Notice, key string, row int64) error {
	decision, ok := record.SpecDecision(notice.Kind)
	if !ok {
		return nil
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "root", root, "key", key}
	now := r.now().UTC()
	outcome, fresh, recorded, replaced := record.RelayNone, false, false, false
	var superseded *workflow.Supersession
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommit(ctx, func() {
			switch {
			case !fresh:
				r.log.Info("outbox parked decision handled before under this key", args...)
			case !recorded:
				r.log.Info("outbox parked decision not relayed: its root has no record", args...)
			case superseded != nil && superseded.By == nil:
				r.log.Info("outbox parked decision not relayed: the gate no longer holds the approval it reports",
					append(args, "version", notice.Version)...)
			case superseded != nil:
				r.log.Info("outbox parked decision not relayed: the person's approval followed it",
					append(args, "version", notice.Version, "approved", superseded.By.Version)...)
			case replaced:
				r.log.Info("outbox parked decision not relayed: a newer changes request of its document replaced it", append(args, "ref", notice.Ref, "version", notice.Version)...)
			case outcome == record.RelaySent:
				r.log.Info("outbox parked decision sent to the controller", args...)
			case outcome == record.RelayKept:
				r.log.Info("outbox parked decision kept for its root's start, which waits for its slot", args...)
			case outcome == record.RelayNoPerson, outcome == record.RelayNoPersonWaiting:
				r.log.Info("outbox parked decision not relayed: it names no person", append(args, "ref", notice.Ref)...)
			case outcome == record.RelayNotParked:
				r.log.Info("outbox parked decision not relayed: its root is not parked", args...)
			default:
				r.log.Info("outbox parked decision not relayed: its tree hears it", args...)
			}
		})
		marked, err := r.records.MarkProcessed(ctx, tx, parkedDecisionSource, key)
		if err != nil || !marked {
			return err
		}
		fresh = true
		stored, err := r.records.Issue(ctx, tx, root)
		if err != nil || stored == nil {
			return err
		}
		recorded = true
		gates, err := r.records.GatesOf(ctx, tx, issue)
		if err != nil {
			return err
		}
		if superseded = workflow.NoticeSuperseded(gates, r.gatedSteps, issue, notice, decision); superseded != nil {
			return nil
		}
		if decision == record.DecisionDesignChangesRequested {
			if replaced = workflow.ChangesSuperseded(gates, issue, notice); replaced {
				return nil
			}
		}
		// The decision is kept at Dispatch's mark of the review it reports (record.Notice.Review),
		// so a later approval is weighed against it by Dispatch's order and not by this clock;
		// this clock places it only where the notice carries no time of the review (one an
		// earlier release queued, or a Dispatch event that gave none). It is kept with the
		// document reviewed and its version (record.Notice.Artifact and Version), as its relay
		// carries them, so the kept decision and the relay are asked the same question of the
		// same review.
		at := notice.Review.At
		if at.IsZero() {
			at = now
		}
		outcome, err = record.RelayParkedDecision(ctx, tx, r.records, issue, *stored, true,
			record.ParkedDecision{Ref: notice.Ref, Decision: decision, Actor: notice.Actor, At: at, Seq: notice.Review.Seq,
				Artifact: notice.Artifact, Version: notice.Version},
			notice, r.gatedSteps)
		return err
	}); err != nil {
		return fmt.Errorf("send the controller the decision %s carried on %s: %w", key, issue, err)
	}
	return nil
}

// controllerCopySource is the processed-event source of the copies of notices that the outbox
// queues for the controller (handToController). Its event id is the dedupe key the undelivered
// notice went under (record.Notice.Published: a re-held copy's is its original row's), so one
// notice queues one controller row however often its row runs, however many copies carry it and
// at however many of its endings it is handed over. The value is what processed_events holds, so
// it does not follow the constant's name; it is unheardPodNoticeSource's too, and a key is one
// notice's, so a held refresh's copy and a pod notice's message never share one.
const controllerCopySource = "workspace-kept-controller"

// tellsHeldRefresh is whether kind is the telling of a stale-plugin refresh the replacement hold
// has held past its limit (record.RefreshHeldNotice). The hold goes on and the held role's work
// runs, and the telling is the one word of it, so it goes to the controller wherever its delivery
// to its owner ends undelivered or waits on an owner whose claim is suspended (handToController).
func tellsHeldRefresh(kind record.NoticeKind) bool {
	return kind == record.RefreshHeldNotice
}

// handToController hands notice, whose delivery to its owning architect ends undelivered for why,
// or waits on that architect, to the project's controller, where takes says the ending hands a
// notice of its kind over. The controller gets a controller notice of its own with the notice's
// words (record.ControllerNotice, published on the controller's role topic by its own row once
// the registered controller session holds that role live, controllerNotice), queued once under key
// in a transaction that marks key processed, so a row whose finish did not commit runs again and
// queues nothing more. The caller then ends its row, or, for an owner whose claim is suspended,
// leaves it waiting for that owner.
//
// The telling of a held refresh (tellsHeldRefresh) is handed over at every place where its
// delivery ends undelivered: an architect that will not hold its role again, a holder that does
// not take the delivery mode and a forward the listener's grant denies (noticeAnswered), one that
// stopped with its finished tree, found before a publish (deliverNotice) or before a re-hold
// (reholdNotice), no architect found for its issue (deliverNotice), copies spent (reholdNotice)
// and a message the listener refused (finishRefused). It is handed over as well where it waits on
// an owner whose claim is suspended by anyone but the idle release (deliverNotice,
// waitsOnSuspendedOwner), whose resume can be as far off as the hold's end. A notice of the issue's
// pod is no controller's: it is written on the issue (writeUnheardPodNotice). A kind an ending
// does not take is left to that ending, as parkDecision leaves a kind that is no spec decision.
// Every outcome logs one line that pairs the row with what became of its notice once the
// transaction has committed: sent, or, at Debug, handed over before under the same key, which a
// row that waits on a suspended owner meets at each attempt.
func (r *outbox) handToController(ctx context.Context, takes func(record.NoticeKind) bool, issue string, row int64,
	notice record.Notice, key string, architect claim.Token, why string) error {
	if !takes(notice.Kind) {
		return nil
	}
	copied, err := record.NewOutboxRow(issue, record.ControllerNotice(notice), r.now().UTC())
	if err != nil {
		return fmt.Errorf("the controller's copy of the %s notice of %s is a row the outbox refuses: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "architect", architect, "because", why, "key", key}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, controllerCopySource, key)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if !fresh {
				r.log.Debug("outbox notice handed to the controller before under this key", args...)
				return
			}
			r.log.Info("outbox notice sent to the controller: its architect does not hear it", args...)
		})
		if !fresh {
			return nil
		}
		return r.records.Enqueue(ctx, tx, copied)
	}); err != nil {
		return fmt.Errorf("send the controller the %s notice of %s: %w", notice.Kind, issue, err)
	}
	return nil
}

// unheardPodNoticeSource is the processed-event source of the messages the outbox writes on an
// issue for a pod notice that no architect will hear (writeUnheardPodNotice). Its event id is the
// dedupe key the undelivered notice went under (record.Notice.Published: a re-held copy's is its
// original row's), so one notice writes one message however often its row runs and however many
// copies carry it. The value is the one the processed events of the controller's copies of such a
// notice carry, so a notice that an earlier release handed to the controller writes no message too.
const unheardPodNoticeSource = "workspace-kept-controller"

// podNotice is whether kind is a notice of an issue's pod that must not finish with nobody told: a
// pod the daemon keeps for its disk (record.WorkspaceKeptNotice), a replacement that still took a
// disk that may hold work (record.WorkspaceTakenNotice), a pod no path can read
// (record.WorkspaceNoReaderNotice), an update round something holds (record.UpdateStalledNotice),
// or a wait on the pod whose round something holds back (record.PodWaitHeldNotice). Each goes to
// the issue's architect alone. Where that architect cannot take it — it will not hold its role
// again, it stopped with its finished tree, it cannot until what the notice reports lifts
// (architectCannotTake), its session refuses the notice's delivery mode, the listener's grant
// denies the forward, or the last copy the re-hold allows was not delivered — the daemon writes its
// words on the issue (writeUnheardPodNotice). Two endings still tell nobody: a row deleted under its
// lease before it ran, and a notice of an issue whose tree has no architect it can reach
// (errNoticeUnroutable), which the daemon logs as an error.
func podNotice(kind record.NoticeKind) bool {
	switch kind {
	case record.WorkspaceKeptNotice, record.WorkspaceTakenNotice, record.WorkspaceNoReaderNotice,
		record.UpdateStalledNotice, record.PodWaitHeldNotice:
		return true
	}
	return false
}

// writeUnheardPodNotice writes a notice of an issue's pod (podNotice) whose owning architect cannot
// take it, for why, as a message on the issue's Dispatch issue, the way the update round writes on
// the issue that its pod went (podWentWithoutItsRound): the outbox's Dispatch message row
// (record.MessagePost) with the notice's words and a person's steps (unheardPodNoticeWords). The
// daemon counts a kept pod told when it queues the notice (store's recordDecline), and keeps the
// pod until a read finds it clean, a workspace-taken notice is the one word of a disk that is gone,
// and the notices of a held round and of a pod no path can read name what only a person can lift,
// so none of them must finish with nobody told; the project's controller is no relay of them. The
// row is queued once under key in a transaction that marks key processed, so a row whose finish did
// not commit runs again and queues nothing more, and copies of one notice write one message. The
// undelivered row then finishes.
//
// It does nothing for a kind that is no pod notice, as parkDecision does nothing for a kind that
// is no spec decision, so every place a notice finishes undelivered because nobody will take it
// calls it, before its own line: an architect that will not hold its role again, whose session
// refuses the delivery mode, or whose forward the listener's grant denies (noticeAnswered); one
// that stopped with its finished tree, found before a publish (deliverNotice) or before a re-hold
// (reholdNotice); one that cannot take it until its cause lifts (deliverNotice); and a notice whose
// copies are spent (reholdNotice). Every outcome logs one line that pairs the undelivered row with
// what became of its notice, written or handled before under the same key, once the transaction
// has committed.
func (r *outbox) writeUnheardPodNotice(ctx context.Context, issue string, row int64, notice record.Notice, key string,
	architect claim.Token, why string) error {
	if !podNotice(notice.Kind) {
		return nil
	}
	message, err := record.NewOutboxRow(issue, record.MessagePost{Body: unheardPodNoticeWords(issue, notice, architect, why)}, r.now().UTC())
	if err != nil {
		return fmt.Errorf("the message of the %s notice of %s is a row the outbox refuses: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "architect", architect, "because", why, "key", key}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, unheardPodNoticeSource, key)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if !fresh {
				r.log.Info("outbox pod notice handled before under this key", args...)
				return
			}
			r.log.Info("outbox pod notice written on its issue: its architect cannot take it", args...)
		})
		if !fresh {
			return nil
		}
		return r.records.Enqueue(ctx, tx, message)
	}); err != nil {
		return fmt.Errorf("write the %s notice of %s on the issue: %w", notice.Kind, issue, err)
	}
	return nil
}

// unheardPodNoticeWords is the message writeUnheardPodNotice writes on issue: the kind of the
// notice, the architect it was for and why that architect cannot take it, a person's steps, and
// the notice's own words. The notice is written for the architect, so the steps say how a person
// does its acts in the architect's place: a person answers an ask itself, resumes a suspended
// architect, records a confirmation with the operator's command, and asks the controller for a
// replacement, which no operator's command makes. A person reads it on Dispatch, so it follows
// ASD-STE100.
func unheardPodNoticeWords(issue string, notice record.Notice, architect claim.Token, why string) string {
	return fmt.Sprintf("The daemon did not give a %s notice of this issue's pod to the issue's architect %s. "+
		"That architect cannot take it: %s. "+
		"So the daemon writes the notice here, for a person.\n\n"+
		"The notice is written for the architect. Do its steps in the place of the architect:\n"+
		"- Where the notice says to ask a person, you are that person. Decide here.\n"+
		"- If the architect is suspended, resume it: `legion claims resume --claim %s`. It then takes its notices again.\n"+
		"- To record that the workspace of the pod may go, run `legion issue confirm-pod-release %s --pod-uid <uid> --reason '<why>'`. "+
		"Do this only after the work on the pod is safe.\n"+
		"- To have the pod replaced, ask the project's controller for a `replace_pod` of %s.\n"+
		"- Do not delete the pod or its Sandbox.\n\n"+
		"The notice:\n\n%s",
		notice.Kind, architect, why, architect, issue, issue, notice.Reason)
}

// architectCannotTake is why held, the claim of a pod notice's owning architect as this daemon
// supervises it, cannot take notice, a notice of issue's pod, until what the notice reports lifts,
// and "" where it can or where notice is no pod notice (podNotice). Two cases make it so, each only
// for a claim of the notice's own pod (held.Issue is issue), which the owner walk names for a tree
// root's own notices:
//
//   - its launch waits on the pod's update round (supervise.Claim.AwaitsPod), which only that
//     round's replacement lets into a pod, and where the notice names its pod (an update-stalled
//     notice's record.UpdateStalled.Pod), that pod. A round that kept the pod made no replacement,
//     and no later round opens over it while the keep stands (podHolds.keptForWaitingLaunch);
//   - a suspension that holds (the operator's or the controller's) is over it: that suspension holds
//     every update round of the pod (heldClaims) and keeps the pod from the idle release, so it is
//     itself one of the holds the notice reports, and the architect takes no notice until a resume.
//     A suspension held for the end of a turn is no such case: the architect still holds its role
//     in that turn.
//
// The row would wait for a session that cannot come, so its words go on the issue instead
// (writeUnheardPodNotice, deliverNotice). The zero view, of a claim this daemon supervises none of,
// is of no pod.
func architectCannotTake(held supervise.ClaimView, issue string, notice record.Notice) string {
	if !podNotice(notice.Kind) || held.Issue != issue {
		return ""
	}
	if pod := podOf(held.AwaitsPod); pod != "" && (notice.Update == nil || notice.Update.Pod == "" || notice.Update.Pod == pod) {
		return fmt.Sprintf("its own launch waits for the update round of the pod %s, and only that round lets it start", pod)
	}
	if held.State == supervise.StateSuspended && held.Holder().Holds() {
		return fmt.Sprintf("the %s suspended it, and that suspension holds the update rounds of the pod", held.Holder())
	}
	return ""
}

// settleKept settles what an architect start row's task named of what its tree is owed, once the
// row has run and whatever its generation or phase made of it. Two things say the task reached
// the claim: gave, which the run that handed it to the claim knows, and the claim's own record of
// every start row whose task it queued (supervise.Claim.DeliveredRows), which outlives the
// delivery and answers for a later run of the same row. Either way this row has nothing left to
// settle: the claim's write of that delivery took the rows the row claimed and holds them, and
// the write that records the delivery's confirmation tells them — or, if the delivery was retired
// first, left them KEPT for the next start or catch-up of each one's own tree to name.
//
// A row neither says reached no claim — an earlier generation, a phase left, a lingering tree, a
// claim that never took the task — and hands what it claimed over
// (workflow.Engine.HandOverKept), so no release leaves a decision unclaimed while the tree it is
// owed to has an architect to tell.
//
// Every supervise row is settled after its work (the outbox's execute), and the one step that
// names decisions inside a start's own run — the ClaimReady a start applies when it finds the root
// architect already running — settles first, so the catch-up that fact writes never names a
// decision the start's task carries. A failure returns an error, so the row retries: a retried
// start queues its task no second time (the claim holds the row), so it settles the same way
// again, and a settlement that committed finds nothing left to do.
func (r *outbox) settleKept(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, gave bool) error {
	if payload.Kept == nil {
		return nil
	}
	root := payload.Tree
	token, err := claim.NewToken(r.project, root, claim.RoleArchitect)
	if err != nil {
		return fmt.Errorf("derive the architect of %s: %w", root, err)
	}
	held := r.supervisedClaim(token).Claim
	if gave || slices.Contains(held.DeliveredRows, row.ID) {
		return nil
	}
	r.log.Info("outbox start finished without giving its claim the task; the decisions it named are handed over", "row", row.ID,
		"root", root, "generation", payload.Generation, "launch", held.Generation)
	return r.handOverKept(ctx, root, row.ID)
}

// handOverKept hands the decisions outbox row claims to a fresh catch-up of the architect of each
// tree they are owed to now, and leaves KEPT what is owed to a tree with no architect to tell
// (workflow.Engine.HandOverKept). root names the row's own tree in the error the settlement reports.
func (r *outbox) handOverKept(ctx context.Context, root string, row int64) error {
	return r.writeSettlement(ctx, root, row, func(ctx context.Context, tx pgx.Tx) error {
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.HandOverKept(ctx, tx, row, r.now().UTC())
	})
}

// workflowEngine is the workflow engine attach set, which a hand-over of what a tree keeps writes
// its catch-up through, and which tells the owner its owed acceptance after it
// (workflow.Engine.CatchUpTheTreesOwed). An outbox with none refuses the hand-over, since the
// catch-up would go out without the telling the ready's rule owes.
func (r *outbox) workflowEngine() (*workflow.Engine, error) {
	if r.engine == nil {
		return nil, errors.New("the outbox holds no workflow engine, so it writes no hand-over's catch-up")
	}
	return r.engine, nil
}

// writeSettlement runs one settlement of what outbox row named of what root keeps
// (settleUnderFacts): a hand-over reads the root and writes the catch-up a ready would write, so a
// queued catch-up's lane wakes as it commits. Its failure names the row and the root.
func (r *outbox) writeSettlement(ctx context.Context, root string, row int64, write func(context.Context, pgx.Tx) error) error {
	if err := r.settleUnderFacts(ctx, write); err != nil {
		return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row, root, err)
	}
	return nil
}

// settleUnderFacts runs write in a transaction of its own that serializes with every fact
// (intake.SerializeFacts) and owns the commit hooks its writes register (projectRecords,
// pg.OnCommit), so the lane of each row its writes queue wakes as it commits. Every settlement
// the outbox writes under the fact lock runs here: a hand-over of what a root keeps
// (writeSettlement), and the settlement of the news a tree is owed (settleNews). The caller names
// what was settled in the error.
func (r *outbox) settleUnderFacts(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the settlement with every fact: %w", err)
		}
		return write(ctx, tx)
	}); err != nil {
		return err
	}
	return nil
}

// toldKept records that a catch-up published under key told the architect the decisions it named,
// in a transaction of its own and before anything forgets them (settleTold). The forget can fail —
// a database error, or the daemon dying between the publish and its commit — and this mark is then
// the only thing that says the architect was told: without it the row's ending would release what
// it named and the next start or catch-up would tell it a second time. The mark goes under the
// telling's dedupe key, which a re-held copy shares with the row it copies
// (record.Notice.Published), since one key is one telling however many rows publish it. A start
// needs none: its claim records the row with the delivery (supervise.Claim.DeliveredRows). It marks
// the telling alone: whether a text published under the key withheld the kept approval was marked
// before that publish (withheldKept).
func (r *outbox) toldKept(ctx context.Context, root, key string) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.MarkProcessed(ctx, tx, record.KeptToldSource, key)
		return err
	}); err != nil {
		return fmt.Errorf("record that the catch-up of %s told the decisions it named: %w", root, err)
	}
	return nil
}

// withheldKept records, before a catch-up publishes under key, that the text of that publish
// leaves out the kept approval its row claims because the told standing alone withholds it
// (readNoticeTree, workflow.KeptApprovalWithheld): it marks key under
// record.KeptApprovalWithheldSource in a transaction of its own, which commits before the publish,
// so the settle of every row of that key leaves the approval's row KEPT (settleTold). The mark
// cannot wait for the answer: each attempt of the row, and each re-held copy under the same key,
// writes the text again from the gates as they stand then, and the listener answers a repeat of a
// key from the forward it stored for the first attempt that reached it, so the text the architect
// read can be an earlier attempt's than the one the daemon saw answered — an attempt whose answer
// was lost, or one an older listener answered `receipt_timeout` after it forwarded it. Written
// before each publish, the mark stands for every attempt that withheld the approval, whatever
// answer came back. A key already told (record.KeptToldSource) is marked no more: every attempt up
// to that telling was published while the key was not told, so the mark already stands for each
// of them that withheld the approval; a later publish under the key is answered from the forward
// the listener stored, or dropped by a session that holds a forward under it, and the settle after
// the telling may have forgotten the approval's row already. Where an attempt that withheld the
// approval never reached the session and a later one named it, the approval is told a second
// time. One case loses it: a listener of a release before the confirmed publish route can answer
// a publish 200 and report later, on its role lane, that its forward failed (rehold). Where that
// 200 was for a text that named the approval, its telling marked the key told and its settle
// forgot the approval's row; the copy rehold queues under the same key is then the text the
// architect reads, and where the copy's text withholds the approval, no mark can keep a row that
// is already gone, and no later start or ready names that approval. A failure returns an error
// before anything is published, so the row retries.
func (r *outbox) withheldKept(ctx context.Context, root, key string) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || told {
			return err
		}
		_, err = r.records.MarkProcessed(ctx, tx, record.KeptApprovalWithheldSource, key)
		return err
	}); err != nil {
		return fmt.Errorf("record that the catch-up of %s withholds the kept approval it claims: %w", root, err)
	}
	return nil
}

// settleTold tells what outbox row's catch-up named of what its tree is owed, once the row has run
// and told it (toldKept), however that run ended: the publish that told it, a newer catch-up that
// superseded the row since, a holder that refused it, a grant that denied it, or an architect that
// will not hold its role again. The telling is held to the one validity rule
// (record.Store.ForgetKeptDecisions): a row whose issue has left this tree since the catch-up was
// composed is not deleted but left KEPT, for the tree it stands in now to name. Only a row that
// told nothing is left to settle another way — the hand-over of a superseded catch-up
// (supersededKept), and otherwise the architect's next ready, which names every unclaimed decision.
// A failure returns an error, so the row retries and tells again; a telling of what is already gone
// deletes nothing.
//
// One row it does not forget: the kept approval, where the key is marked as withholding it by the
// told standing alone (record.KeptApprovalWithheldSource, which the delivery writes before a
// publish whose own read withholds it, withheldKept, workflow.KeptApprovalWithheld). Such a text
// may be the one the architect read, since the listener answers a repeat of a key from the first
// forward it stored, and nothing has ended that row: no later decision superseded the approval,
// and the gate did not stand open on it. So the rest of what the row named is forgotten, and the
// claim the row still holds then, which is that approval's, is released
// (record.Store.ReleaseKeptClaims): the approval is KEPT at once for the next start or ready to
// name, as a compose in that window leaves it (workflow.ParkedDecisionTask). What this leaves to
// a second telling, and the one case in which it loses the approval, is withheldKept's. The
// mark is read, not the gates: the mark is the answer of the read that wrote each text that
// withheld the approval, and the owed digest can settle the step before this runs, after which the
// gates of an approval such a text withheld read as those of one it named. An approval a text left
// out for any other reason is forgotten with the rest, as it always was: it no longer stands, or
// the gate stood open on it, and either ends its row.
func (r *outbox) settleTold(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if payload.CatchUp == nil || payload.CatchUp.Kept == nil {
		return nil
	}
	// A catch-up is enqueued on the issue whose architect it tells (workflow.QueueCatchUp): a
	// root's for its tree, a child's for its own subtree. Only a root's carries kept decisions, so
	// the row's issue here is that root; the key is the one its publish went out under, a re-held
	// copy's being the row it copies (record.Notice.Published).
	root := row.Issue
	_, key := payload.Published(row.ID)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || !told {
			return err
		}
		tree, err := r.treeOfIssue(ctx, tx, root)
		if err != nil {
			return err
		}
		named := *payload.CatchUp.Kept
		withheld, err := r.records.Processed(ctx, tx, record.KeptApprovalWithheldSource, key)
		if err != nil {
			return err
		}
		if withheld {
			named.KeptApproval = record.KeptApproval{}
		}
		if err := r.records.ForgetKeptDecisions(ctx, tx, tree, named, row.ID); err != nil || !withheld {
			return err
		}
		_, err = r.records.ReleaseKeptClaims(ctx, tx, row.ID)
		return err
	}); err != nil {
		return fmt.Errorf("tell the decisions the catch-up of %s named: %w", root, err)
	}
	return nil
}

// treeOfIssue is the tree issue stands in now, which is the tree a row of that issue tells for: a
// root the record no longer holds, or one that is its own tree, answers itself.
func (r *outbox) treeOfIssue(ctx context.Context, tx pgx.Tx, issue string) (string, error) {
	stored, err := r.records.Issue(ctx, tx, issue)
	if err != nil || stored == nil {
		return issue, err
	}
	return stored.Tree, nil
}

// supersededKept hands what outbox row's catch-up named over to a fresh catch-up once a newer one
// has superseded it, so that it will never publish: the newer catch-up was composed from what
// nothing claimed and left this row's decisions out (workflow.Engine.HandOverKept). Only a
// catch-up that names kept decisions comes here (record.CatchUp.Kept). A row that published before
// — its telling failed, or the daemon died between the two — told what it named and hands nothing
// over: settleTold tells it when the row finishes here.
func (r *outbox) supersededKept(ctx context.Context, root string, row int64, key string) error {
	return r.writeSettlement(ctx, root, row, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || told {
			return err
		}
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.HandOverKept(ctx, tx, row, r.now().UTC())
	})
}

// spentKept hands over what a catch-up named once its re-holds are spent (noticeReholdDelays):
// no copy is queued to carry its claims on, and the architect it went to still holds its launch,
// so nothing else would name those decisions until that architect's next launch. claims is the
// row still running that claims them (the receipt timeout the notice executor answers), whose
// claims go to a fresh catch-up of the launch the architect stands at
// (workflow.Engine.HandOverKept); 0 is an earlier listener's report after the row finished and its
// deletion released them, and then a fresh catch-up names what the tree is owed and nothing
// claims, when there is any. A telling one of the catch-up's rows already made hands nothing over:
// settleTold tells it.
func (r *outbox) spentKept(ctx context.Context, root string, claims int64, key string) error {
	return r.writeSettlement(ctx, root, claims, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || told {
			return err
		}
		if claims != 0 {
			engine, err := r.workflowEngine()
			if err != nil {
				return err
			}
			return engine.HandOverKept(ctx, tx, claims, r.now().UTC())
		}
		tree, err := r.treeOfIssue(ctx, tx, root)
		if err != nil {
			return err
		}
		decisions, approval, err := r.records.UnclaimedKept(ctx, tx, tree)
		if err != nil || len(decisions) == 0 && approval.Approved == 0 {
			return err
		}
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.CatchUpTheTreesOwed(ctx, tx, []string{tree}, r.now().UTC())
	})
}
