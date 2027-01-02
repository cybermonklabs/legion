package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	personWaitPrefix = "person/"
	// personWaitWritten marks each word of an ended wait that the daemon queued, so that it queues it once.
	personWaitWritten = "person-wait-reconciliation"
)

type personWait struct {
	dispatch.WorkflowWait
	kind   string
	source int64
}

func personWaits(snapshot dispatch.WorkflowSnapshot, now time.Time) []personWait {
	if snapshot.People == nil || len(snapshot.People.Waits) == 0 {
		return nil
	}
	asks := make(map[string]dispatch.WorkflowAsk, len(snapshot.People.Asks))
	for _, ask := range snapshot.People.Asks {
		asks[ask.ID] = ask
	}
	var result []personWait
	for _, w := range snapshot.People.Waits {
		ask, ok := asks[w.AskID]
		if !ok || !w.Current || w.ID == "" || w.AskID == "" || w.AskRevision <= 0 || ask.Revision != w.AskRevision ||
			w.Link != "dispatch://"+snapshot.Issue+"/ask/"+w.AskID || ask.Link != w.Link ||
			w.TaskWait != nil || w.TaskKey != nil || w.Attempt != nil || w.AcknowledgedEventID != nil ||
			w.Declared == nil || w.Declared.EventID <= 0 || w.Declared.Actor.Kind != "session" || w.Declared.Actor.ID == "" {
			continue
		}
		p := personWait{WorkflowWait: w}
		switch {
		case w.Answered != nil:
			if w.Answered.EventID <= 0 || w.Answered.Sequence <= w.AskRevision || w.Answered.Actor.Kind != "user" || w.Answered.Actor.ID == "" {
				continue
			}
			p.kind, p.source = "answer", w.Answered.EventID
		case w.Deadline != nil && !w.Deadline.After(now):
			p.kind, p.source = "deadline", w.Declared.EventID
		case ask.State != "open" || ask.WaitingOn != "human":
			continue
		}
		result = append(result, p)
	}
	return result
}

func awaitingIssueAnswer(snapshot dispatch.WorkflowSnapshot, now time.Time) bool {
	waits := personWaits(snapshot, now)
	for _, p := range waits {
		if p.source != 0 {
			return false
		}
	}
	return len(waits) != 0
}

func (p personWait) deliveryID() string {
	return fmt.Sprintf("%s%s/%d/%s/%d", personWaitPrefix, p.ID, p.Declared.EventID, p.kind, p.source)
}

func (w *workflowRuntime) reconcilePersonWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open || snapshot.Project != w.dispatchProject || dispatch.Parked(snapshot.Status) {
		return nil
	}
	now := w.clockNow()
	waits := personWaits(snapshot, now)
	if len(waits) == 0 {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, snapshot.Issue)
		if err != nil || issue == nil || issue.StoppedBy != "" || !record.InWorkflow(*issue) {
			return err
		}
		// The read after the lift of a person's stop queues the word of a wait that ended under it (readIssueAgain).
		project, err := claim.ProjectToken(snapshot.Project)
		if err != nil {
			return err
		}
		architect, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
		if err != nil {
			return err
		}
		stopped, err := store.ClaimStopHolds(ctx, tx, architect)
		if err != nil {
			return err
		}
		var admitted bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue=$1)`, issue.Tree).Scan(&admitted); err != nil || !admitted {
			return err
		}
		for _, p := range waits {
			var payload record.OutboxPayload
			at, source, identity := now, personWaitWritten, p.deliveryID()
			if p.source == 0 {
				if p.Deadline == nil {
					continue
				}
				at, source, identity = *p.Deadline, "person-wait-deadline", p.ID
				payload = record.WaitDue{ID: p.ID, DeclarationEvent: p.Declared.EventID}
			} else if stopped {
				continue
			} else {
				text := fmt.Sprintf("Your wait %s on %s revision %d ended by %s. Read the ask. "+
					"Call legion acknowledge_wait with wait_id=%s and %s_event_id=%d. Continue the work.",
					p.ID, p.Link, p.AskRevision, p.kind, p.ID, p.kind, p.source)
				payload = record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
					Generation: issue.GenerationOf("start", claim.RoleArchitect), WaitID: identity, Task: text}
			}
			fresh, err := w.records.MarkProcessed(ctx, tx, source, issue.Key+"/"+identity)
			if err != nil {
				return err
			}
			if !fresh {
				continue
			}
			row, err := record.NewOutboxRow(issue.Key, payload, at)
			if err != nil {
				return err
			}
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	})
}

// readIssueAgain asks for a read of the issue after the stop of its architect was lifted: that read queues the word of a
// wait that ended under the stop.
func (w *workflowRuntime) readIssueAgain(issue string) {
	if w.taskIssues != nil {
		w.taskIssues.wakeLifecycleIssue(context.Background(), issue)
	}
}

// carriesPersonWait says whether start is the word of a wait on a person that ended. Such a start lifts no stop.
func carriesPersonWait(start record.SuperviseRequest) bool {
	return start.Role == claim.RoleArchitect && strings.HasPrefix(start.WaitID, personWaitPrefix)
}

func currentPersonWaits(ctx context.Context, client any, issue string, now time.Time) ([]personWait, error) {
	reader, ok := client.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
	})
	if !ok {
		return nil, fmt.Errorf("cannot read person waits for %s from Dispatch", issue)
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, issue)
	if dispatch.Missing(err) {
		return nil, nil
	}
	if err != nil || snapshot.Issue != issue || !snapshot.Open || dispatch.Parked(snapshot.Status) {
		return nil, err
	}
	return personWaits(snapshot, now), nil
}

func currentPersonDelivery(ctx context.Context, client any, issue, id string, now time.Time) (bool, error) {
	waits, err := currentPersonWaits(ctx, client, issue, now)
	for _, p := range waits {
		if p.source != 0 && p.deliveryID() == id {
			return true, nil
		}
	}
	return false, err
}

func (r *outbox) validatePersonWaitDue(ctx context.Context, issue string, due record.WaitDue) (outboxkit.Verdict, error) {
	waits, err := currentPersonWaits(ctx, r.dispatch, issue, r.now())
	if err != nil {
		return outboxkit.Verdict{}, err
	}
	for _, p := range waits {
		if p.ID != due.ID || p.Declared.EventID != due.DeclarationEvent || p.Deadline == nil {
			continue
		}
		if p.source == 0 {
			return outboxkit.Verdict{}, wait.Until(*p.Deadline, "the person wait deadline has not arrived")
		}
		if r.readAffectedIssue == nil {
			return outboxkit.Verdict{}, fmt.Errorf("cannot reconcile the person wait %s of %s", due.ID, issue)
		}
		return outboxkit.Verdict{}, nil
	}
	return outboxkit.Verdict{Drop: "no current person wait matches the deadline"}, nil
}
