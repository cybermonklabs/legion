package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (s *server) readsNativeTaskWaits(r *http.Request) bool {
	return s.pool != nil && s.contractsFor(r).strip >= entryNumber(nativeTaskWaitReadContract)
}

func (s *server) includeStandingTaskWaits(r *http.Request, ctx context.Context, issues map[string]Issue) {
	if len(issues) == 0 || !s.readsNativeTaskWaits(r) {
		return
	}
	reader, _ := s.dispatch.(dispatch.WorkflowSnapshotReader)
	if err := s.readStandingTaskWaits(ctx, reader, issues); err != nil {
		s.logRequestFailure(r, err, "api: read standing task waits failed")
	}
}

func (s *server) readStandingTaskWaits(ctx context.Context, reader dispatch.WorkflowSnapshotReader, issues map[string]Issue) error {
	keys := make([]string, 0, len(issues))
	for key := range issues {
		keys = append(keys, key)
	}
	keys, err := store.ReadOnly(ctx, s.pool, "read issues with recorded task launch sessions", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select distinct issue from task_agent_launches where issue = any($1) and session <> ''`, keys)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
	if err != nil {
		for key, issue := range issues {
			issue.TaskWaitsUnavailable = true
			issues[key] = issue
		}
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	results := make([]Issue, len(keys))
	var reads errgroup.Group
	reads.SetLimit(8)
	for i, key := range keys {
		reads.Go(func() error {
			issue := issues[key]
			var err error
			if reader == nil {
				err = fmt.Errorf("no Dispatch workflow reader is configured")
			} else {
				var snapshot dispatch.WorkflowSnapshot
				snapshot, err = reader.WorkflowSnapshot(ctx, key)
				if err == nil {
					err = s.addNativeTaskWaits(ctx, &issue, snapshot)
				}
			}
			if err != nil {
				issue.TaskWaitsUnavailable = true
				err = fmt.Errorf("read the task waits of %s: %w", key, err)
			}
			results[i] = issue
			return err
		})
	}
	err = reads.Wait()
	for i, key := range keys {
		issues[key] = results[i]
	}
	return err
}

func (s *server) addNativeTaskWaits(ctx context.Context, issue *Issue, snapshot dispatch.WorkflowSnapshot) error {
	if snapshot.Issue != issue.Key {
		return fmt.Errorf("Dispatch returned another issue's task waits for %s", issue.Key)
	}
	if snapshot.People == nil {
		return fmt.Errorf("Dispatch returned no task wait read for %s", issue.Key)
	}
	ids := make(map[string]bool, len(issue.Waits))
	for _, wait := range issue.Waits {
		ids[wait.ID] = true
	}
	issue.Waits = issue.Waits[:len(issue.Waits):len(issue.Waits)]
	for _, visible := range snapshot.People.Waits {
		wait := visible.TaskWait
		if wait == nil || !visible.Current || ids[wait.ID] {
			continue
		}
		launch, found, err := store.TaskWaitLaunch(ctx, s.pool, issue.Key, wait.Task, wait.Attempt, wait.Launch)
		if err != nil {
			return err
		}
		if !found || launch.Session != wait.Session || launch.Claim == "" {
			continue
		}
		ids[wait.ID] = true
		issue.Waits = append(issue.Waits, &WaitView{ID: wait.ID, Issue: issue.Key, Kind: "task", Claim: launch.Claim,
			Generation: launch.ProcessGeneration, Task: wait.Task, TaskAttempt: wait.Attempt, TaskLaunch: wait.Launch,
			WaitingOn: wait.WaitingOn, WakeAt: wait.WakeAt.UTC(), DeclaredAt: wait.DeclaredAt.UTC()})
	}
	return nil
}
