package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func (w *workflowRuntime) offerClosedChildCheckNotice(ctx context.Context, tx pgx.Tx, issue string, notice record.ClosedChildCheckNotice) error {
	parent, err := w.records.Issue(ctx, tx, notice.Proof.Parent)
	if err != nil || parent == nil || !record.InWorkflow(*parent) {
		return err
	}
	row, err := record.NewOutboxRow(issue, notice, w.clockNow())
	if err != nil {
		return err
	}
	if err := w.records.Enqueue(ctx, tx, row); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { w.wakeOutbox(issue, record.OutboxKindNotice) })
	return nil
}

func (r *outbox) deliverClosedChildCheckNotice(ctx context.Context, row record.OutboxRow, queued record.ClosedChildCheckNotice) error {
	if r.notices == nil || r.supervisor == nil {
		return errors.New("closed-child notice delivery requires an Envoy publisher and claim supervisor")
	}
	if lapsed, err := r.closedChildCopyLapsed(ctx, queued); err != nil || lapsed {
		if lapsed {
			r.dropClosedChildNotice(row, "re-held copy lapsed")
		}
		return err
	}
	close, result, reason, err := r.readClosedChildNoticeProof(ctx, row.Issue, queued.Proof)
	if err != nil {
		return err
	}
	if reason != "" {
		r.dropClosedChildNotice(row, reason)
		return nil
	}
	issue, tree, _, err := r.readNoticeTree(ctx, row, queued.Notice)
	switch {
	case errors.Is(err, errNoticeRowGone):
		return nil
	case errors.Is(err, errNoticeUnroutable):
		r.dropClosedChildNotice(row, "invalid local ancestry")
		return nil
	case err != nil:
		return err
	}
	if !close.Matches(issue, result) {
		r.dropClosedChildNotice(row, "changed local child")
		return nil
	}
	ancestors := closedChildNoticeAncestors(issue, tree)
	if len(ancestors) == 0 {
		r.dropClosedChildNotice(row, "invalid local ancestry")
		return nil
	}

	runs := r.ownerRuns(tree.coming)
	notice, _ := queued.Notice.Published(row.ID)
	if row.FirstPublish == nil {
		active := activeNoticeArchitect(tree.issues, runs)
		owner, err := record.OwningAncestorArchitect(tree.project, tree.issues, issue, active)
		if err != nil {
			return err
		}
		if owner == "" || !active(owner) {
			return fmt.Errorf("%w: closed child %s has no active ancestor architect", errNoticeWaits, issue.Key)
		}
		if err := r.waitForEarlierNotice(row, tree, owner, runs); err != nil {
			return err
		}
		key := record.AfterRefusals(queued.Notice.PublishKey(row), row.Refusals)
		topic := notify.RoleTopicPrefix + string(owner)
		first := record.FirstPublish{Message: noticeSummary(notice.Kind, row.Issue), DedupeKey: key, Topic: topic}
		kept, _, err := r.keepFirstPublish(ctx, row, first, notice, nil)
		if err != nil {
			return err
		}
		row.FirstPublish = &kept
	}
	topic := row.FirstPublish.Topic
	role, isRole := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	owner := claim.Token(role)
	if !isRole || !ancestors[owner] {
		r.dropClosedChildNotice(row, "first destination is no longer an active workflow ancestor")
		return nil
	}
	if err := r.keepClosedChildNotice(ctx, row, queued); err != nil {
		return err
	}
	taken, err := r.publishTo(ctx, row, topic, row.FirstPublish.Message, notice)
	if outcome, over := unreadEnd(taken, err); over {
		r.log.Info("outbox closed-child notice finished with no session told",
			"row", row.ID, "issue", row.Issue, "architect", owner, "outcome", outcome)
		return nil
	}
	if err == nil {
		r.noticePublished(row, queued.Notice, nil, owner)
	}
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	switch {
	case errors.As(err, &refused), errors.As(err, &denied):
		r.dropClosedChildNotice(row, err.Error())
		return nil
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return fmt.Errorf("%w: closed child %s waits for %s: %w", errNoticeWaits, row.Issue, owner, err)
	default:
		return err
	}
}

func (r *outbox) dropClosedChildNotice(row record.OutboxRow, reason string) {
	r.log.Info("outbox closed-child notice finished without publishing", "row", row.ID, "issue", row.Issue, "reason", reason)
}

// publishedClosedChildNotice is what a closed-child check notice's published key keeps
// (store.KeepPublishedNotice): its issue and its outbox payload as the composition offered it, proof
// included and no copy counted.
type publishedClosedChildNotice struct {
	Issue  string          `json:"issue"`
	Notice json.RawMessage `json:"notice"`
}

// keepClosedChildNotice keeps the key the notice goes out under, before each attempt, with the notice
// as it was offered: the publish carries the plain notice alone and the row is gone once published,
// so Envoy's stored notice of the publish is held to what the key keeps (closedChildException).
// Each attempt keeps the same notice, so the key and its notice live 7 days from the latest.
func (r *outbox) keepClosedChildNotice(ctx context.Context, row record.OutboxRow, queued record.ClosedChildCheckNotice) error {
	offered, _ := queued.Notice.Published(row.ID)
	offered.Resends = 0
	encoded, err := record.NewOutboxRow(row.Issue, record.ClosedChildCheckNotice{Notice: offered, Proof: queued.Proof}, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("encode the closed-child check notice of %s to keep with its key: %w", row.Issue, err)
	}
	kept, err := json.Marshal(publishedClosedChildNotice{Issue: row.Issue, Notice: encoded.Payload})
	if err != nil {
		return fmt.Errorf("encode the closed-child check notice of %s to keep with its key: %w", row.Issue, err)
	}
	if err := store.KeepPublishedNotice(ctx, r.pool, row.FirstPublish.DedupeKey, kept); err != nil {
		return fmt.Errorf("keep the key of the closed-child check notice of %s: %w", row.Issue, err)
	}
	return nil
}

// closedChildCopyLapsed reports whether queued is a copy queued more than 72 hours ago
// (store.PublishedControllerNoticeRetention). This release queues no
// copy of a closed-child check notice, so queued is a copy that an earlier release left in the outbox,
// with its mark, reholdMark of the count it copies from, written in the transaction that queued it and
// never deleted: a copy with no mark is lapsed too. Delivery drops a lapsed copy before any
// read or route, so a copy that can never reach its architect (Dispatch never answers, no ancestor
// architect runs, no holder answers) ends within its 72 hours and one retry's wait, at most 64 s
// (fault.Backoff), and the way back of 20261228153522 waits out every copy on time alone.
func (r *outbox) closedChildCopyLapsed(ctx context.Context, queued record.ClosedChildCheckNotice) (bool, error) {
	if queued.ResendOf == 0 {
		return false, nil
	}
	mark := reholdMark(record.OutboxKey(queued.ResendOf), queued.Resends-1)
	kept, err := store.ProcessedWithin(ctx, r.pool, reholdMarks, mark, store.PublishedControllerNoticeRetention)
	if err != nil {
		return false, fmt.Errorf("read when the copy of closed-child notice row %d was queued: %w", queued.ResendOf, err)
	}
	return !kept, nil
}

func (r *outbox) readClosedChildNoticeProof(ctx context.Context, child string, proof record.ClosedChildNoticeProof) (*intake.TaskChildClose, intake.DispatchResultChanged, string, error) {
	var result intake.DispatchResultChanged
	snapshots, ok := r.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		return nil, result, "", errors.New("closed-child notice delivery requires Dispatch workflow reads")
	}
	snapshot, err := snapshots.WorkflowSnapshot(ctx, child)
	if dispatch.Missing(err) {
		return nil, result, "missing Dispatch child", nil
	}
	if err != nil {
		return nil, result, "", err
	}
	binding := dispatch.WorkflowTaskReference{Issue: proof.Parent, TaskKey: proof.ParentTask}
	if snapshot.Issue != child || snapshot.Project != r.dispatchProject || snapshot.Open || snapshot.Status != record.DoneStatus ||
		snapshot.Revision < proof.ResultSeq || snapshot.Parent == nil || *snapshot.Parent != binding || snapshot.People == nil {
		return nil, result, "changed Dispatch child", nil
	}
	source := snapshot.People.Status.Changed
	if source == nil || source.EventID != proof.CloseEvent || source.Sequence != proof.CloseSeq {
		return nil, result, "changed Dispatch close", nil
	}
	local, err := r.recordedIssue(ctx, child)
	if err != nil {
		return nil, result, "", err
	}
	if local == nil || local.Parent == nil || *local.Parent != proof.Parent || local.Tree != proof.Tree || local.Generation != proof.Generation {
		return nil, result, "changed local child", nil
	}
	fact, err := intake.ReadTaskIssueFact(ctx, r.dispatch.IssueEvent, intake.IssueHint{
		Issue: child, Revision: proof.ResultSeq, Event: proof.ResultEvent, Kind: "result.recorded",
	})
	if err != nil {
		return nil, result, "", err
	}
	result, ok = fact.(intake.DispatchResultChanged)
	if !ok || result.ResultID != proof.ResultID {
		return nil, result, "changed result", nil
	}
	close, err := intake.ReadTaskChildClose(ctx, r.dispatch.IssueEvent, snapshot, *local, result)
	if err != nil {
		return nil, result, "", err
	}
	if close == nil {
		return nil, result, "unverified Dispatch close or result", nil
	}
	retracted, err := close.ReadRetraction(ctx, r.dispatch.EventsPage)
	if err != nil {
		return nil, result, "", err
	}
	if retracted.Event != 0 {
		return nil, result, "result retracted", nil
	}
	parent, err := snapshots.WorkflowSnapshot(ctx, proof.Parent)
	if dispatch.Missing(err) {
		return nil, result, "missing Dispatch parent", nil
	}
	if err != nil {
		return nil, result, "", err
	}
	slot, task, found := outsideTaskSlot(parent, proof.ParentTask)
	if parent.Issue != proof.Parent || parent.Project != snapshot.Project || !parent.Open || !found || slot.Cancelled ||
		task.ChildIssue != child || slot.Child == nil || slot.Child.Issue != child || slot.Child.Open || slot.Child.Status != record.DoneStatus {
		return nil, result, "changed Dispatch parent task", nil
	}
	return close, result, "", nil
}

func closedChildNoticeAncestors(child record.Issue, tree treeSnapshot) map[claim.Token]bool {
	ancestors := map[claim.Token]bool{}
	seen := map[string]bool{child.Key: true}
	for current := child; current.Parent != nil; {
		key := *current.Parent
		parent, found := tree.issues[key]
		if !found || seen[key] || parent.Key != key || parent.Tree != child.Tree || parent.Project != child.Project {
			return nil
		}
		token, err := claim.NewToken(tree.project, key, claim.RoleArchitect)
		if err != nil {
			return nil
		}
		seen[key] = true
		ancestors[token] = record.InWorkflow(parent)
		if key == child.Tree {
			if parent.Parent != nil || parent.Lingers() {
				return nil
			}
			return ancestors
		}
		current = parent
	}
	return nil
}
