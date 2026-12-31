package record

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// TaskWorker is a session that an open task launch names, with the approved design versions it took.
// Versions is nil where none were recorded.
type TaskWorker struct {
	claim.TaskLaunch
	claim.TaskLaunchProof
	Claim    claim.Token
	Role     claim.Role
	Session  string
	Versions map[DesignStep]int
}

// WorkerNews is the approved design that a task worker did not take. Untold says why it is told none of it now.
type WorkerNews struct {
	TaskWorker
	Items  []NewsItem
	Untold UntoldReason
}

func taskWorkers(ctx context.Context, tx pgx.Tx, where string, arg any) ([]TaskWorker, error) {
	rows, err := tx.Query(ctx, `select l.issue, l.task_key, l.attempt::text, l.launch, l.team_run::text, l.binding_id::text,
			l.claim_token, c.role, l.session, l.design_versions
		from task_agent_launches l join claims c on c.token = l.claim_token
		where l.ended_at is null and l.session <> '' and `+where+` order by l.issue, l.task_key, l.attempt, l.launch`, arg)
	if err != nil {
		return nil, fmt.Errorf("read the sessions that hold tasks: %w", err)
	}
	workers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskWorker, error) {
		var w TaskWorker
		var versions []byte
		if err := row.Scan(&w.Issue, &w.Task, &w.Attempt, &w.Launch, &w.TeamRun, &w.BindingID,
			&w.Claim, &w.Role, &w.Session, &versions); err != nil {
			return TaskWorker{}, err
		}
		if versions != nil {
			if err := json.Unmarshal(versions, &w.Versions); err != nil {
				return TaskWorker{}, fmt.Errorf("decode the design versions launch %d of %s's %s took: %w", w.Launch, w.Issue, w.Task, err)
			}
		}
		return w, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the sessions that hold tasks: %w", err)
	}
	return workers, nil
}

func issueTaskWorkers(ctx context.Context, tx pgx.Tx, issues []string) ([]TaskWorker, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	return taskWorkers(ctx, tx, `l.issue = any($1)`, issues)
}

// ClaimTaskWorkers reads the open task launches of one claim that have a session.
func ClaimTaskWorkers(ctx context.Context, tx pgx.Tx, token claim.Token) ([]TaskWorker, error) {
	return taskWorkers(ctx, tx, `l.claim_token = $1`, string(token))
}

// TellTaskWorker records that the worker's session took each item.
func TellTaskWorker(ctx context.Context, tx pgx.Tx, worker TaskWorker, items []NewsItem, at time.Time) error {
	took := make(map[DesignStep]int, len(items))
	for _, item := range items {
		took[item.Step] = item.To
	}
	encoded, err := json.Marshal(took)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update task_agent_launches set design_versions = coalesce(design_versions, '{}'::jsonb) || $2::jsonb,
		design_versions_at = $3 where binding_id = $1::uuid`, worker.BindingID, string(encoded), at); err != nil {
		return fmt.Errorf("record the design versions launch %d of %s's %s took: %w", worker.Launch, worker.Issue, worker.Task, err)
	}
	return nil
}

func workerNews(facts NewsFacts, steps []DesignStep, heldBack bool) []WorkerNews {
	var news []WorkerNews
	for _, worker := range facts.Workers {
		at := slices.IndexFunc(facts.Members, func(member Issue) bool { return member.Key == worker.Issue })
		if at < 0 {
			continue
		}
		member := facts.Members[at]
		if worker.Role == claim.RoleArchitect && claim.IsTreeRoot(member.Key, member.Tree) {
			continue
		}
		owed := WorkerNews{TaskWorker: worker}
		for _, item := range owedItems(steps, facts.Gates, DesignTold{Versions: worker.Versions}) {
			if !stepConcerns(item.Step, member.Key, member.Tree) {
				continue
			}
			if item.From == nil {
				item.From = new(0)
			}
			owed.Items = append(owed.Items, item)
		}
		if len(owed.Items) == 0 {
			continue
		}
		switch {
		case worker.Versions == nil:
			owed.Untold = UntoldUnrecorded
		case facts.Merged[member.Key]:
			owed.Untold = UntoldMerged
		case member.Phase == phase.Done:
			owed.Untold = UntoldDone
		case !InWorkflow(member):
			owed.Untold = UntoldOutOfWorkflow
		case heldBack:
			owed.Untold = UntoldHeldBack
		}
		news = append(news, owed)
	}
	return news
}
