//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func recordTaskAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	merging, _ := stored.MergingTask()
	task, ok := stored.TaskOf(merging)
	if !ok {
		return fmt.Errorf("the plan of %s at generation %d holds no one task that merges", issue.Key, issue.Generation)
	}
	place, state := record.TaskPlace{}, record.TaskRunning
	switch issue.Phase {
	case phase.Admitted:
		state = record.TaskWaiting
	case phase.Retro:
		place.Kind = record.PlaceRetro
	case phase.Merging:
		place.Kind = record.PlaceMerge
	default:
		steps := stored.Steps[task.Task]
		at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return planwords.RunsAs(step.Role) == issue.Phase })
		if at < 0 {
			return fmt.Errorf("the task %s of %s runs no step as %s", task.Task, issue.Key, issue.Phase)
		}
		place = record.TaskPlace{Kind: record.PlaceStep, Position: steps[at].Position}
	}
	return records.MoveTask(ctx, tx, task.ID, place, state)
}

func seedTransact(ctx context.Context, pool *store.Pool, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.TransactScoped(ctx, pool, "a test's seed", treelock.Exclusive(), write)
}

func seedLineRole(p phase.Phase) claim.Role { return recordtest.LineRole(p) }

func startRoles(ctx context.Context, tx pgx.Tx, records record.Store, engine *workflow.Engine, issue record.Issue, roles []claim.Role) error {
	ctx = engine.OpenFact(ctx)
	for _, role := range roles {
		switch {
		case role == claim.RoleArchitect:
			admitted := issue
			admitted.Phase = phase.Admitted
			if _, err := seedIssueAt(ctx, tx, records, admitted, phase.Admitted); err != nil {
				return err
			}
			if claim.IsTreeRoot(issue.Key, issue.Tree) {
				if err := engine.StartArchitect(ctx, tx, admitted); err != nil {
					return fmt.Errorf("start the architect of %s: %w", issue.Key, err)
				}
			} else if err := engine.StartFirstPhase(ctx, tx, admitted, nil); err != nil {
				return fmt.Errorf("start the first phase of %s, which starts its own architect: %w", issue.Key, err)
			}
			if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
				return err
			}
			if err := recordTaskAt(ctx, tx, records, issue); err != nil {
				return err
			}
		case role == seedLineRole(issue.Phase):
			s, err := engine.PromotedScope(ctx, tx, issue, role)
			if err != nil {
				return fmt.Errorf("read the scope the %s of %s starts on: %w", role, issue.Key, err)
			}
			if _, err := engine.StartPromotedWorker(ctx, tx, s, role, false, nil); err != nil {
				return fmt.Errorf("start the %s of %s: %w", role, issue.Key, err)
			}
		default:
			return fmt.Errorf("the fixture names the %s of %s in %s, which the daemon's start path does not start: it starts a root's "+
				"architect, a child's own architect and a member's phase worker", role, issue.Key, issue.Phase)
		}
	}
	return engine.SettleFact(ctx, tx)
}

func dispatchExchange(client *http.Client, base, method, path string, body any, identify func(*http.Request)) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	identify(request)
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("Dispatch %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read Dispatch's answer to %s %s: %w", method, path, err)
	}
	return response.StatusCode, answer, nil
}
