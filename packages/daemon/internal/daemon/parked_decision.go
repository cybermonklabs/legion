package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// parkedDecisionSource is the processed-event source of the parked-decision notices the outbox
// writes. Its event id is the key of the row the undelivered notice names (record.OutboxKey, as
// record.Notice.Published gives it: a re-held copy's is its original row's), so one decision writes
// one notice however many rows and reports carry it, and however often a row whose finish did not
// commit runs again. Nothing downstream can: each relay is a controller row of its own, published
// under its own row's key, so neither the listener's delivery caches nor a host's dedupe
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

// keptPodControllerSource is the processed-event source of the copies of workspace-kept and
// workspace-taken notices that the outbox queues for the controller (tellControllerOfKeptPod). Its
// event id is the key of the row the undelivered notice names (record.OutboxKey, as
// record.Notice.Published gives it: a re-held copy's is its original row's), so one notice queues
// one controller row however often its row runs and however many copies carry it.
const keptPodControllerSource = "workspace-kept-controller"

// diskNotice is whether kind is a notice of an issue pod's disk that must not finish with nobody
// told: a pod the daemon keeps for its disk (record.WorkspaceKeptNotice), or a replacement that
// still took a disk that may hold work (record.WorkspaceTakenNotice, R7 of #5285).
// Where its owning architect will not hold its role again, it goes to the controller
// (tellControllerOfKeptPod).
func diskNotice(kind record.NoticeKind) bool {
	return kind == record.WorkspaceKeptNotice || kind == record.WorkspaceTakenNotice
}

// tellControllerOfKeptPod hands a notice of an issue pod's disk (diskNotice) whose owning
// architect will not hold its role again, for why, to the project's controller (the Legion
// reviewer's point 1 on R6 of #5285). The daemon counts a kept pod told when it
// queues the notice (store's recordDecline), and keeps the pod until a read finds it clean, and a
// workspace-taken notice is the one word of a disk that is gone, so neither must finish with
// nobody told: the controller gets a controller notice of its own with the notice's words
// (record.ControllerNotice, published on the controller's role topic by its own row once the
// registered controller session holds that role live, controllerNotice), queued once under key in
// a transaction that marks key processed, so a row whose finish did not commit runs again and
// queues nothing more. The undelivered row then finishes.
//
// It does nothing for a kind that is no disk notice, as parkDecision does nothing for a kind that
// is no spec decision, so every place a notice finishes undelivered because nobody will hold its
// architect's role calls both, before its own line: an architect that will not hold its role
// again (noticeAnswered), and one that stopped with its finished tree, found before a publish
// (deliverNotice, the Legion reviewer's point 3 on R6's review fixes) or before a re-hold
// (reholdNotice). Every outcome logs one line that pairs the undelivered row with what became of
// its notice, sent or handed over before under the same key, once the transaction has committed.
func (r *outbox) tellControllerOfKeptPod(ctx context.Context, issue string, row int64, notice record.Notice, key string,
	architect claim.Token, why string) error {
	if !diskNotice(notice.Kind) {
		return nil
	}
	copied, err := record.NewOutboxRow(issue, record.ControllerNotice(notice), r.now().UTC())
	if err != nil {
		return fmt.Errorf("the controller's copy of the %s notice of %s is a row the outbox refuses: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "architect", architect, "because", why, "key", key}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, keptPodControllerSource, key)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if !fresh {
				r.log.Info("outbox disk notice handed to the controller before under this key", args...)
				return
			}
			r.log.Info("outbox disk notice sent to the controller: no architect will hear it", args...)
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

// unheardTellingSource is the processed-event source of the message and the alert the outbox
// writes for a telling of a held refresh that its owning architect does not take
// (writeUnheardTelling). Its event id is the dedupe key the telling went under
// (record.Notice.Published: a re-held copy's is its original row's), so one telling writes one
// message and one alert however often its row runs, however many copies carry it and at however
// many of its endings it meets. The value is what processed_events holds.
const unheardTellingSource = "refresh-held-unheard"

// writeUnheardTelling writes notice, the telling of a held stale-plugin refresh
// (record.RefreshHeldNotice) that its owning architect does not take, for why, for the operator who
// runs the daemon: on the held role's issue as the outbox's Dispatch message row
// (record.MessagePost), as the update round writes on an issue (podWentWithoutItsRound), and as one
// refresh-held-alert, which the alert route delivers (controllerNotice) and no controller reads.
// Both carry the same words (unheardTellingWords): the telling whole, that the architect did not
// take it and why, and the operator's commands that end the hold of the held claim
// (heldOperatorActs); the alert names the hold's start beside them. The two rows and the mark of key
// are one transaction, so a row whose finish did not commit runs again and writes nothing more, and
// the copies of one telling write one message and one alert. Neither row waits for the other, and
// the caller's row waits for neither: it ends, or, for an owner whose claim is suspended, keeps
// waiting for that owner. A notice of any other kind writes nothing, as parkDecision does nothing
// for a kind that is no spec decision, so every place where a notice's delivery ends undelivered,
// or waits on a suspended owner, calls it.
//
// The held claim is the one the telling names (record.Notice.Claim), else the role's own on issue;
// its commands name no stop where it is a tree's root architect (heldIsRoot). Every outcome logs
// one line once the transaction has committed: written, or, at Debug, written before under the same
// key, which a row that waits on a suspended owner meets at each attempt.
func (r *outbox) writeUnheardTelling(ctx context.Context, issue string, row int64, notice record.Notice, key string,
	architect claim.Token, why string) error {
	if notice.Kind != record.RefreshHeldNotice {
		return nil
	}
	held, _, err := claim.ResolveSlot(r.project, issue, notice.Role, notice.Claim)
	if err != nil {
		return fmt.Errorf("the held claim of the %s notice of %s: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "issue", issue, "role", notice.Role, "claim", held, "architect", architect, "because", why, "key", key}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, unheardTellingSource, key)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if !fresh {
				r.log.Debug("outbox refresh-held telling written on its issue before under this key", args...)
				return
			}
			r.log.Info("outbox refresh-held telling written on its issue and sent to the alert route: its architect did not take it", args...)
		})
		if !fresh {
			return nil
		}
		root, err := r.heldIsRoot(ctx, tx, held, notice.Role, issue)
		if err != nil {
			return err
		}
		words := unheardTellingWords(notice.Reason, architect, why, heldOperatorActs(held, root))
		now := r.now().UTC()
		for _, payload := range []record.OutboxPayload{record.MessagePost{Body: words}, record.ControllerNotice{Kind: record.RefreshHeldAlertNotice,
			Role: notice.Role, Claim: notice.Claim, Reason: words, HeldSince: notice.HeldSince}} {
			written, err := record.NewOutboxRow(issue, payload, now)
			if err != nil {
				return fmt.Errorf("the %s row of the telling is one the outbox refuses: %w", payload.OutboxKind(), err)
			}
			if err := r.records.Enqueue(ctx, tx, written); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("write the %s notice of %s on the issue and alert it: %w", notice.Kind, issue, err)
	}
	return nil
}

// heldIsRoot is whether held, the claim a telling of a held refresh on issue names for role, is a
// tree's root architect, whose stop the daemon refuses, so the telling's commands name no stop. It
// is read from that claim as this daemon supervises it, as the stop's refusal reads it, so a root
// the operator spawned on an issue no record holds is one too, and only for a claim the daemon does
// not supervise from the record of issue, read through tx.
func (r *outbox) heldIsRoot(ctx context.Context, tx pgx.Tx, held claim.Token, role claim.Role, issue string) (bool, error) {
	if view := r.supervisedClaim(held); view.State != "" {
		return claim.IsTreeArchitect(view.Role, view.Issue, view.Tree), nil
	}
	recorded, err := r.records.Issue(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return recorded != nil && claim.IsTreeArchitect(role, issue, recorded.Tree), nil
}

// unheardTellingWords is the message and the alert of a telling of a held refresh that its owning
// architect, architect ("" where the delivery found none), did not take for why: the telling's
// reason whole, a sentence that the architect did not take
// it and why, and the operator's commands that end the hold (acts), since the reader of both runs
// the daemon. Every part has a bound (heldTelling.reason, and why is one of the endings' own
// sentences), so the message stays within Dispatch's block and body bounds.
func unheardTellingWords(reason string, architect claim.Token, why string, acts []string) string {
	took := "No architect that owns this issue took this notice."
	if architect != "" {
		took = "The architect that owns this issue (" + string(architect) + ") did not take this notice."
	}
	return reason + "\n\n" + took + " Reason: " + why + ".\n\n" +
		"The operator of the daemon can end the hold. Do one of these:\n\n- " + strings.Join(acts, "\n- ")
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
	view, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return err
	}
	held := view.Claim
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

// settleUnderFacts runs write in a transaction of its own under the project barrier held exclusive,
// as every fact runs (store.TransactScoped), and owns the commit hooks its writes register (projectRecords,
// pg.OnCommit), so the lane of each row its writes queue wakes as it commits. Every settlement
// the outbox writes under the fact lock runs here: a hand-over of what a root keeps
// (writeSettlement), and the settlement of the news a tree is owed (settleNews). The caller names
// what was settled in the error.
func (r *outbox) settleUnderFacts(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
	if err := store.TransactScoped(ctx, r.pool, "write a settlement", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
// it named and the next start or catch-up would tell it a second time. The mark goes under the key
// of the telling's row (record.OutboxKey, as record.Notice.Published gives it), which a re-held
// copy shares with the row it copies, since one key is one telling however many rows publish it.
// A start needs none: its claim records the row with the delivery (supervise.Claim.DeliveredRows).
// It marks the telling alone: whether a text published under the key withheld the kept approval
// was marked before that publish (withheldKept).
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
// cannot wait for the answer: each re-held copy under the same key writes the text again from the
// gates as they stand then (a row's later attempts send the text of its first, firstPublish), and
// the listener answers a repeat from the forward it stored for the first publish that reached it (a
// repeat of the key and its bytes, packages/envoy/internal/bus, MsgIDKey, or, for a listener whose
// release predates that digest, of the key alone), so a text the architect read can be an earlier
// row's than the one the daemon saw answered — one an older listener answered `receipt_timeout`
// after it forwarded it — and the answer to the publish whose text it read can be lost. Written
// before the first publish of each row, the mark stands for every text that withheld the approval,
// whatever answer came back. A key already told (record.KeptToldSource) is marked no more: every
// publish up to that telling was made while the key was not told, so the mark already stands for
// each of them that withheld the approval; a later publish under the key that the listener takes
// for a repeat is answered from the forward it stored, or dropped by a session that holds a forward
// under it, and the settle after the telling may have forgotten the approval's row already. Where a
// text that withheld the approval never reached the session and a later copy's named it, the
// approval is told a second time. One case loses it: a listener of a release before the confirmed
// publish route can answer a publish 200 and report later, on its role lane, that its forward
// failed (rehold). Where that 200 was for a text that named the approval, its telling marked the
// key told and its settle forgot the approval's row; the copy rehold queues under the same key is
// then the text the architect reads, and where the copy's text withholds the approval, no mark can
// keep a row that is already gone, and no later start or ready names that approval. A failure
// returns an error before anything is published, so the row retries.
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
// may be one the architect read, since the listener answers a repeat from the first forward it
// stored (withheldKept says what a repeat is), and nothing has ended that row: no later decision
// superseded the approval, and the gate did not stand open on it. So the rest of what the row named
// is forgotten, and the claim the row still holds then, which is that approval's, is released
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
	// the row's issue here is that root; the key is that of the row its publish names, a re-held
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
