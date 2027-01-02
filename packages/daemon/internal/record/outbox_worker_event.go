package record

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workerevent"
)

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
		if event.Kind == workerevent.Tick {
			if event.Issue != "" || event.Role != "" || event.Session != "" || event.StateSeq < 0 {
				return errors.New("worker tick names no issue, role or session, and a state sequence of at least 0")
			}
			continue
		}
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

func RememberSendBack(ctx context.Context, tx pgx.Tx, issue Issue, task string, sender claim.Role, from, to phase.Phase, reason string) error {
	if _, err := tx.Exec(ctx, `delete from worker_send_backs where issue = $1 and
		(generation < $2 or generation = $2 and task = $3)`, issue.Key, issue.Generation, task); err != nil {
		return err
	}
	if sender == "" || from == "" || to == "" || reason == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into worker_send_backs
		(issue, generation, task, worker, sender, from_phase, to_phase, reason)
		values ($1, $2, $3, '', $4, $5, $6, $7)`, issue.Key, issue.Generation, task, sender, from, to, reason)
	return err
}

func BindSendBack(ctx context.Context, tx pgx.Tx, issue Issue, task string, role claim.Role, to phase.Phase, entry int64) error {
	_, err := tx.Exec(ctx, `update worker_send_backs set worker = $4, entry = $5
		where issue = $1 and generation = $2 and task = $3 and worker = '' and to_phase = $6`,
		issue.Key, issue.Generation, task, role, entry, to)
	return err
}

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

func BindOwnerSendBack(ctx context.Context, tx pgx.Tx, issue Issue, task string, role claim.Role, run NoticeStep) error {
	if _, err := tx.Exec(ctx, `delete from worker_send_backs where issue = $1 and generation = $2 and task = $3 and worker = $4`,
		issue.Key, issue.Generation, run.Task, role); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update worker_send_backs set task = $3, worker = $4, entry = $5
		where issue = $1 and generation = $2 and task = $6 and worker = '' and to_phase = $7`,
		issue.Key, issue.Generation, run.Task, role, run.Starts, task, phase.Accepting)
	return err
}

func TakeOwnerSendBack(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, run NoticeStep) (workerevent.Event, error) {
	event := workerevent.Event{Kind: workerevent.SendBack, Issue: issue}
	err := tx.QueryRow(ctx, `delete from worker_send_backs b using issues i
		where i.key = $1 and b.issue = i.key and b.generation = i.generation and b.task = $2 and b.worker = $3
		and b.entry = $4 and b.to_phase = $5
		returning b.sender, b.from_phase, b.to_phase, b.reason`, issue, run.Task, role, run.Starts, phase.Accepting).
		Scan(&event.Role, &event.From, &event.To, &event.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return workerevent.Event{}, nil
	}
	return event, err
}
