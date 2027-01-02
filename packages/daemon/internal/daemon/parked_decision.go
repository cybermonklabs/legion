package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const parkedDecisionSource = "parked-decision"

func (w *workflowRuntime) readFirstRootReview(ctx context.Context, issue intake.DispatchIssue, project string) (*record.ParkedDecision, error) {
	shown, err := w.taskRootIssueAt(ctx, issue.Key, project, issue.Status, issue.Seq)
	if err != nil {
		return nil, err
	}
	if !shown.HandedOver || intake.ParentKey(shown.Parent) != issue.Parent {
		return nil, fmt.Errorf("the label or parent of %s at %d disagrees with its admission read", issue.Key, issue.Seq)
	}
	return w.readPrimaryReviewAt(ctx, shown)
}

func (w *workflowRuntime) readPrimaryReviewAt(ctx context.Context, shown dispatch.Issue) (*record.ParkedDecision, error) {
	key, project, through := shown.Key, shown.Project, shown.LastSeq
	artifact := shown.PrimaryArtifactID
	if artifact == "" {
		return nil, nil
	}
	current, err := w.dispatch.Approval(ctx, artifact)
	if err != nil {
		return nil, fmt.Errorf("read the primary review of %s: %w", key, err)
	}
	if current.Seq > through || current.IssueKey != "" && current.IssueKey != key {
		return nil, fmt.Errorf("the primary review for %s at %d belongs to %s at revision %d", key, through, current.IssueKey, current.Seq)
	}
	if !current.ByPerson() || current.CarriesVersion != nil || current.At.IsZero() || current.Version == nil || *current.Version <= 0 {
		return nil, nil
	}
	var kind record.DecisionKind
	var eventKind intake.DispatchArtifactKind
	switch {
	case current.Stands():
		kind, eventKind = record.DecisionDesignApproved, intake.DispatchArtifactApproved
	case current.State == "changes_requested" && *current.Version == current.LatestVersion:
		kind, eventKind = record.DecisionDesignChangesRequested, intake.DispatchArtifactChangesRequested
	default:
		return nil, nil
	}
	seq := current.Seq
	if seq <= 0 || current.IssueKey == "" {
		events, err := w.dispatch.EventsAfter(ctx, key, 0)
		if err != nil {
			return nil, err
		}
		review, _, err := intake.LatestArtifactReviewThrough(project, key, artifact, events, through)
		if err != nil {
			return nil, err
		}
		if review.Kind != eventKind || review.Actor != current.By || !review.Mark.At.Equal(current.At) ||
			review.Version != *current.Version || review.Carry() || !dispatch.ByPerson(review.Actor, review.ReviewKind) ||
			(seq > 0 && seq != review.Mark.Seq) || review.Mark.Seq <= 0 {
			return nil, fmt.Errorf("the standing primary review of %s does not match the review through revision %d", key, through)
		}
		seq = review.Mark.Seq
	}
	confirmed, err := w.taskRootIssueAt(ctx, key, project, shown.Status, through)
	if err != nil {
		return nil, err
	}
	if confirmed.PrimaryArtifactID != artifact || confirmed.HandedOver != shown.HandedOver || intake.ParentKey(confirmed.Parent) != intake.ParentKey(shown.Parent) {
		return nil, fmt.Errorf("the primary document, label or parent of %s changed while reading its review", key)
	}
	return &record.ParkedDecision{Issue: key, Ref: dispatch.DocumentRef(key, true, ""), Decision: kind,
		Actor: current.By.Name(), At: current.At, Seq: seq, Artifact: artifact, Version: *current.Version}, nil
}

func (w *workflowRuntime) taskGrantPrimaryReview(ctx context.Context, reservation record.SlotReservation, revision, personResume int64) (*record.ParkedDecision, error) {
	key := reservation.Issue
	ref := dispatch.DocumentRef(key, true, "")
	type owedReview struct {
		artifact string
		after    int64
	}
	owed, err := store.ReadOnly(ctx, w.pool, "read the review a reserved root still owes", func(ctx context.Context, tx pgx.Tx) (owedReview, error) {
		root, err := w.records.Issue(ctx, tx, key)
		if err != nil || root == nil || root.Tree != key || root.Project != reservation.Project || root.StoppedBy != "" ||
			root.LastDispatchSeq > revision || (root.Status != "todo" && root.Status != "in_progress") {
			return owedReview{}, err
		}
		decisions, err := w.records.ParkedDecisions(ctx, tx, key)
		if err != nil {
			return owedReview{}, err
		}
		for _, kept := range decisions {
			if kept.Issue != key || kept.Ref != ref {
				continue
			}
			if kept.Artifact != "" && kept.Seq > 0 && kept.Seq < reservation.Revision &&
				kept.ClaimedBy == 0 && kept.HeldBy.Claim == "" &&
				(kept.Decision == record.DecisionDesignApproved || kept.Decision == record.DecisionDesignChangesRequested) {
				return owedReview{artifact: kept.Artifact, after: kept.Seq}, nil
			}
			return owedReview{}, nil
		}
		if resumed := root.Readmitted(); personResume <= 0 || resumed == nil || resumed.Seq != personResume {
			return owedReview{}, nil
		}
		gates, err := w.records.GatesOf(ctx, tx, key)
		if err != nil || len(gates) != 0 {
			return owedReview{}, err
		}
		return owedReview{after: personResume}, nil
	})
	if err != nil || owed.after == 0 {
		return nil, err
	}
	shown, err := w.taskRootIssueAt(ctx, key, reservation.Project, "in_progress", revision)
	if err != nil {
		return nil, err
	}
	if !shown.HandedOver || owed.artifact != "" && shown.PrimaryArtifactID != owed.artifact {
		return nil, nil
	}
	review, err := w.readPrimaryReviewAt(ctx, shown)
	if err != nil || review == nil || review.Seq <= owed.after {
		return nil, err
	}
	if review.Seq > reservation.Revision {
		return nil, fmt.Errorf("the primary review of %s at %d follows the reserved admission revision %d", key, review.Seq, reservation.Revision)
	}
	return review, nil
}

func (w *workflowRuntime) prepareLabelStoppedReview(ctx context.Context, fact intake.DispatchArtifact) (intake.DispatchArtifact, error) {
	decision := fact.DirectReviewDecision()
	reader, ok := w.dispatch.(dispatch.WorkflowSnapshotReader)
	if !ok || w.pool == nil || w.records == nil || decision == "" {
		return fact, nil
	}
	root, err := w.recordOf(ctx, fact.Key)
	if err != nil || root == nil || root.Key != root.Tree || root.StoppedBy != root.Key ||
		root.StopSeq <= 0 || root.StopSeq >= fact.Mark.Seq {
		return fact, err
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, root.Key)
	if dispatch.NoRouteAtV2(err) {
		return fact, nil
	}
	if err != nil {
		return fact, fmt.Errorf("read the workflow holding %s at review %d: %w", root.Key, fact.Mark.Seq, err)
	}
	if snapshot.Issue != root.Key || snapshot.Project != root.Project || snapshot.Revision < fact.Mark.Seq {
		return fact, fmt.Errorf("the workflow of %s does not confirm %s in %s at review %d", snapshot.Issue, root.Key, root.Project, fact.Mark.Seq)
	}
	lifecycle := snapshot.Lifecycle
	if !snapshot.Open || lifecycle == nil || lifecycle.Holding == nil || lifecycle.Holding.By != root.Key ||
		lifecycle.HoldSeq != root.StopSeq || lifecycle.Last == nil || lifecycle.Last.Seq != root.StopSeq ||
		lifecycle.Last.By != root.Key || lifecycle.Last.Cause != "label_removed" {
		return fact, nil
	}
	shown, err := w.taskRootIssueAt(ctx, root.Key, root.Project, snapshot.Status, snapshot.Revision)
	if err != nil {
		return fact, err
	}
	if shown.HandedOver != snapshot.Labeled {
		return fact, fmt.Errorf("the workflow and issue reads disagree about the Legion label of %s at revision %d", root.Key, snapshot.Revision)
	}
	if shown.PrimaryArtifactID != fact.ArtifactID {
		return fact, nil
	}
	current, err := w.readPrimaryReviewAt(ctx, shown)
	if err != nil {
		return fact, err
	}
	if primaryReviewMatches(current, fact, decision) {
		fact.LabelStopSeq = root.StopSeq
	}
	return fact, nil
}

func (w *workflowRuntime) waitingPrimaryReviewIssue(ctx context.Context, fact intake.DispatchArtifact) (*dispatch.Issue, error) {
	decision := fact.DirectReviewDecision()
	if w.pool == nil || w.records == nil || decision == "" {
		return nil, nil
	}
	ref := dispatch.DocumentRef(fact.Key, true, "")
	kept, err := store.ReadOnly(ctx, w.pool, "read whether this root still owes a primary review", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		local, err := w.records.Issue(ctx, tx, fact.Key)
		if err != nil || local == nil || local.Tree != local.Key || local.Status != "todo" || local.StoppedBy != "" {
			return false, err
		}
		decisions, err := w.records.ParkedDecisions(ctx, tx, local.Key)
		return slices.ContainsFunc(decisions, func(kept record.ParkedDecision) bool {
			return kept.Issue == local.Key && kept.Ref == ref && kept.Artifact == fact.ArtifactID &&
				kept.Seq > 0 && kept.Seq < fact.Mark.Seq &&
				(kept.Decision == record.DecisionDesignApproved || kept.Decision == record.DecisionDesignChangesRequested)
		}), err
	})
	if err != nil || !kept {
		return nil, err
	}
	shown, err := w.dispatch.IssueRow(ctx, fact.Key)
	if err != nil {
		return nil, err
	}
	if shown.Key != fact.Key || shown.Project != claim.ProjectOfKey(fact.Key) || shown.LastSeq < fact.Mark.Seq {
		return nil, fmt.Errorf("the issue read does not confirm %s at review %d", fact.Key, fact.Mark.Seq)
	}
	if shown.Status != "todo" || !shown.HandedOver || shown.PrimaryArtifactID != fact.ArtifactID {
		return nil, nil
	}
	current, err := w.readPrimaryReviewAt(ctx, shown)
	if err != nil || !primaryReviewMatches(current, fact, decision) {
		return nil, err
	}
	return &shown, nil
}

func primaryReviewMatches(current *record.ParkedDecision, fact intake.DispatchArtifact, decision record.DecisionKind) bool {
	return current != nil && current.Decision == decision && current.Seq == fact.Mark.Seq && current.Actor == fact.Actor.Name() &&
		current.At.Equal(fact.Mark.At) && current.Version == fact.Version
}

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
			case outcome == record.RelayKeptParked:
				r.log.Info("outbox parked decision kept for its tree's next start", args...)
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
		at := notice.Review.At
		if at.IsZero() {
			at = now
		}
		outcome, err = record.RelayParkedDecision(ctx, tx, r.records, issue, *stored, true,
			record.ParkedDecision{Ref: notice.Ref, Decision: decision, Actor: notice.Actor, At: at, Seq: notice.Review.Seq,
				Artifact: notice.Artifact, Version: notice.Version},
			r.gatedSteps)
		return err
	}); err != nil {
		return fmt.Errorf("keep the decision %s carried on %s: %w", key, issue, err)
	}
	return nil
}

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

func (r *outbox) handOverKept(ctx context.Context, root string, row int64) error {
	return r.writeSettlement(ctx, root, row, func(ctx context.Context, tx pgx.Tx) error {
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.HandOverKept(ctx, tx, row, r.now().UTC())
	})
}

func (r *outbox) workflowEngine() (*workflow.Engine, error) {
	if r.engine == nil {
		return nil, errors.New("the outbox holds no workflow engine, so it writes no hand-over's catch-up")
	}
	return r.engine, nil
}

func (r *outbox) writeSettlement(ctx context.Context, root string, row int64, write func(context.Context, pgx.Tx) error) error {
	if err := store.TransactKept(ctx, r.pool, "write a settlement", write); err != nil {
		return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row, root, err)
	}
	return nil
}

func (r *outbox) toldKept(ctx context.Context, root, key string) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.MarkKeptTold(ctx, tx, r.records, key)
	}); err != nil {
		return fmt.Errorf("record that the catch-up of %s told the decisions it named: %w", root, err)
	}
	return nil
}

func (r *outbox) settleTold(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if !payload.NamesKept() {
		return nil
	}
	root := row.Issue
	_, key := payload.Published(row.ID)
	return r.writeSettlement(ctx, root, row.ID, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || !told {
			return err
		}
		if unread, err := r.records.Processed(ctx, tx, record.KeptUnreadSource, key); err != nil || unread {
			return err
		}
		stored, err := r.records.Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		withheld, err := r.records.Processed(ctx, tx, record.KeptApprovalWithheldSource, key)
		if err != nil {
			return err
		}
		tree, named, earlierRun := root, *payload.CatchUp.Kept, false
		if stored != nil {
			tree, earlierRun = stored.Tree, payload.CatchUp.Generation < stored.TreeRun()
			withheld = withheld || !claim.IsTreeRoot(stored.Key, stored.Tree)
		}
		approval := named.KeptApproval
		if withheld || earlierRun {
			named.KeptApproval = record.KeptApproval{}
		}
		forgotten, err := r.records.ForgetKeptDecisions(ctx, tx, tree, named, row.ID)
		if err != nil {
			return err
		}
		if earlierRun && !withheld && approval.Approved > 0 {
			claimed, err := r.records.ForgetClaimedApproval(ctx, tx, root, approval, row.ID)
			if err != nil {
				return err
			}
			if claimed {
				forgotten.KeptApproval = approval
			}
		}
		if err := record.MarkKeptForgotten(ctx, tx, r.records, root, key, payload.CatchUp.Generation, forgotten); err != nil || !withheld {
			return err
		}
		_, err = r.records.ReleaseKeptClaims(ctx, tx, row.ID)
		return err
	})
}

func (r *outbox) handOverUntold(ctx context.Context, root string, row int64, key string) error {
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

func (r *outbox) endedUnread(ctx context.Context, row record.OutboxRow, notice record.Notice) (bool, error) {
	if notice.CatchUp.Kept == nil {
		return false, nil
	}
	_, key := notice.Published(row.ID)
	return store.ReadOnly(ctx, r.pool, "read whether a catch-up ended unread", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, record.KeptUnreadSource, key)
	})
}

func (r *outbox) unreadKept(ctx context.Context, reported reportedNotice, reason string) error {
	source, _, _, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("owe again what the catch-up of %s named: its key %q names no outbox row", reported.issue, reported.key)
	}
	key := record.OutboxKey(source)
	return r.writeSettlement(ctx, reported.issue, source, func(ctx context.Context, tx pgx.Tx) error {
		first, err := r.records.MarkProcessed(ctx, tx, record.KeptUnreadSource, key)
		if err != nil {
			return err
		}
		if err := r.records.ReleaseNoticeClaims(ctx, tx, reported.issue, source, *reported.notice.CatchUp.Kept); err != nil {
			return err
		}
		var forgotten record.KeptDecisions
		if first {
			if forgotten, err = r.forgottenFor(ctx, tx, reported.issue, key, *reported.notice.CatchUp); err != nil {
				return err
			}
		}
		return r.returnUnread(ctx, tx, reported.issue, reported.notice, forgotten, reason != listenerwire.ReasonRecipientRefused)
	})
}

func (r *outbox) forgottenFor(ctx context.Context, tx pgx.Tx, issue, key string, catchUp record.CatchUp) (record.KeptDecisions, error) {
	forgotten, unrecorded, err := record.KeptForgotten(ctx, tx, r.records, issue, key, catchUp)
	if err == nil && unrecorded {
		pg.OnCommit(ctx, func() {
			r.log.Warn("a catch-up ended unread, and no record says what the daemon forgot for it: all that it told is owed again",
				"issue", issue, "key", key, "decisions", len(forgotten.Decisions), "approval", forgotten.Approved)
		})
	}
	return forgotten, err
}

func (r *outbox) returnUnread(ctx context.Context, tx pgx.Tx, issue string, notice record.Notice, forgotten record.KeptDecisions, catchUp bool) error {
	engine, err := r.workflowEngine()
	if err != nil {
		return err
	}
	return engine.ReturnUnreadKept(ctx, tx, issue, *notice.CatchUp.Kept, forgotten, catchUp, r.now().UTC())
}
