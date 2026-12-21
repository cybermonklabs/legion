package record

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"

	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// WorkerEvent is the payload of a worker lane row and the message it publishes on
// notifications.legion.<token>.worker (legionWorkerMessage in packages/contracts). Project is the
// Dispatch project of its events' issue: the daemon's own, or, for a claim the daemon runs of
// another project's issue, that issue's project (internal/daemon's queueWorkerEvent); the row
// itself stays on the daemon project's lane.
type WorkerEvent struct {
	Project string              `json:"project"`
	Run     string              `json:"run"`
	At      time.Time           `json:"at"`
	Events  []workerevent.Event `json:"events"`
}

func (e WorkerEvent) validate() error {
	if e.Project == "" || e.Run == "" || e.At.IsZero() || len(e.Events) == 0 {
		return errors.New("worker event requires project, run, time and events")
	}
	for _, event := range e.Events {
		if event.Issue == "" || event.Role == "" {
			return errors.New("worker event requires issue and role")
		}
		if event.Kind != workerevent.Notice && event.Kind != workerevent.SendBack && event.Session == "" {
			return errors.New("worker event requires session")
		}
		switch event.Kind {
		case workerevent.Launch:
			if event.Release == "" ||
				(event.Start != workerevent.StartFresh && event.Start != workerevent.StartResume) ||
				(event.Start == workerevent.StartResume) != (event.Resumes != "") {
				return errors.New("worker launch requires its release and a fresh or resumed session")
			}
		case workerevent.Prompt, workerevent.PromptRefused:
			if event.Delivery == "" || event.Send == "" || event.Reason == "" {
				return fmt.Errorf("worker %s requires its delivery, its send and its reason", event.Kind)
			}
		case workerevent.PromptResult:
			if event.Delivery == "" || event.Send == "" || event.Outcome == "" {
				return errors.New("worker prompt result requires its delivery, its send and its outcome")
			}
		case workerevent.PromptConfirmed:
			if event.Delivery == "" || event.Send == "" {
				return errors.New("worker prompt confirmation requires its delivery and its send")
			}
		case workerevent.Release, workerevent.End:
		case workerevent.Notice:
			if event.Notice == "" || event.Reason == "" || !workerTextDigest.MatchString(event.TextSHA256) {
				return errors.New("worker notice requires its kind, reason and text digest")
			}
		case workerevent.SendBack:
			if event.From == "" || event.To == "" || event.Reason == "" || event.Session != "" || !workerTextDigest.MatchString(event.TextSHA256) {
				return errors.New("worker send-back requires its phases, reason and text digest, and names no session")
			}
		default:
			return fmt.Errorf("unknown worker event kind %q", event.Kind)
		}
	}
	return nil
}

var workerTextDigest = regexp.MustCompile(listenerwire.WorkerTextSHA256Pattern)

func (WorkerEvent) OutboxKind() OutboxKind { return OutboxKindWorkerEvent }

// RememberSendBack keeps, in the move's own transaction, a move back of task: the role that sent
// it (sender), its phases and its reason, for the prompt that starts the work again. The start the
// move asks for can come later than the move (a step that waits for its agent or for children),
// and that start's prompt can be composed again before it is sent, so the move waits in
// worker_send_backs until the start binds it (BindSendBack) and its prompt takes it
// (TakeSendBack). A move drops any move kept before it for the task, and every move of an earlier
// generation of the issue; a move no role sent (an empty sender) keeps nothing.
func RememberSendBack(ctx context.Context, tx pgx.Tx, issue Issue, task string, sender claim.Role, from, to phase.Phase, reason string) error {
	if _, err := tx.Exec(ctx, `delete from worker_send_backs where issue = $1 and
		(generation < $2 or generation = $2 and task = $3)`, issue.Key, issue.Generation, task); err != nil {
		return err
	}
	if sender == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into worker_send_backs
		(issue, generation, task, worker, sender, from_phase, to_phase, reason)
		values ($1, $2, $3, '', $4, $5, $6, $7)`, issue.Key, issue.Generation, task, sender, from, to, reason)
	return err
}

// BindSendBack gives the move kept for task (RememberSendBack) to the start that runs it: the
// worker role and the entry the start raised, which the start's delivery carries
// (Delivery.PhaseAssignmentEntry), so only that start's prompt takes it.
func BindSendBack(ctx context.Context, tx pgx.Tx, issue Issue, task string, role claim.Role, to phase.Phase, entry int64) error {
	_, err := tx.Exec(ctx, `update worker_send_backs set worker = $4, entry = $5
		where issue = $1 and generation = $2 and task = $3 and worker = '' and to_phase = $6`,
		issue.Key, issue.Generation, task, role, entry, to)
	return err
}

// TakeSendBack removes the move in the transaction that records its first prompt. A retry of
// the delivery still records its own prompt and result, but does not record a second move.
func TakeSendBack(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, role claim.Role, entry int64) (workerevent.Event, error) {
	event := workerevent.Event{Kind: workerevent.SendBack, Issue: issue}
	err := tx.QueryRow(ctx, `delete from worker_send_backs
		where issue = $1 and generation = $2 and task = $3 and worker = $4 and entry = $5
		returning sender, from_phase, to_phase, reason`, issue, generation, task, role, entry).
		Scan(&event.Role, &event.From, &event.To, &event.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return workerevent.Event{}, nil
	}
	return event, err
}
