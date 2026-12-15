package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// OwnerJoin is a join of the completed parts of one owner attempt. SourceHeads are the sinks
// to merge; PartHeads also contains every other required part head to check as an ancestor.
type OwnerJoin struct {
	OwnerRunID string `json:"ownerRunId"`
	Issue string `json:"issue"`
	Generation uint64 `json:"generation"`
	Task string `json:"task"`
	PlanVersion int `json:"planVersion"`
	Attempt int64 `json:"attempt"`
	Branch string `json:"branch"`
	SourceHeads map[string]string `json:"sourceHeads"`
	PartHeads map[string]string `json:"partHeads"`
	Head string `json:"head,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
	Done bool `json:"done,omitempty"`
}

// OwnerJoinOfRun returns the latest join recorded for the named attempt, including a pending join.
func (s *Postgres) OwnerJoinOfRun(ctx context.Context, tx pgx.Tx, id OwnerRunID) (OwnerJoin, bool, error) {
	if id.String() == "" {
		return OwnerJoin{}, false, nil
	}
	join := OwnerJoin{OwnerRunID: id.String(), Issue: id.task.issue, Generation: id.task.generation, Task: id.task.id}
	var sources, parts []byte
	err := tx.QueryRow(ctx, `select join_plan_version, join_attempt, join_branch, join_inputs, join_part_heads,
		joined_head, join_conflicts, join_done from plan_owner_runs
		where id = $1 and issue = $2 and generation = $3 and task = $4 and attempt = $5 and claim = $6`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, id.attempt, string(id.claim)).
		Scan(&join.PlanVersion, &join.Attempt, &join.Branch, &sources, &parts, &join.Head, &join.Conflicts, &join.Done)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnerJoin{}, false, nil
	}
	if err != nil {
		return OwnerJoin{}, false, fmt.Errorf("read owner join: %w", err)
	}
	if join.Attempt == 0 {
		return OwnerJoin{}, false, nil
	}
	if err := json.Unmarshal(sources, &join.SourceHeads); err != nil {
		return OwnerJoin{}, false, fmt.Errorf("decode owner join sources: %w", err)
	}
	if err := json.Unmarshal(parts, &join.PartHeads); err != nil {
		return OwnerJoin{}, false, fmt.Errorf("decode owner join parts: %w", err)
	}
	return join, true, nil
}

// ownerJoinInputs locks the current owner attempt and task rows before reading the selected plan.
func (s *Postgres) ownerJoinInputs(ctx context.Context, tx pgx.Tx, id OwnerRunID, caller claim.Token) (int, map[string]string, map[string]string, bool, error) {
	if id.String() == "" || caller == "" || caller != id.claim {
		return 0, nil, nil, false, nil
	}
	var locked string
	err := tx.QueryRow(ctx, `select id::text from plan_owner_runs where id = $1 and issue = $2 and generation = $3
		and task = $4 and attempt = $5 and claim = $6 and ended_at is null
		and not exists (select 1 from issues where key = $2 and generation <> $3) for update`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, id.attempt, string(caller)).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil, false, nil
	}
	if err != nil {
		return 0, nil, nil, false, fmt.Errorf("lock owner run: %w", err)
	}
	if _, err := tx.Exec(ctx, `select task from plan_tasks where issue = $1 and generation = $2 order by task for update`,
		id.task.issue, int64(id.task.generation)); err != nil {
		return 0, nil, nil, false, fmt.Errorf("lock owner join tasks: %w", err)
	}
	p, err := s.Plan(ctx, tx, id.task.issue, id.task.generation)
	if err != nil {
		return 0, nil, nil, false, err
	}
	if p == nil {
		return 0, nil, nil, false, nil
	}
	parts := make(map[string]PlanTask)
	for _, task := range p.Tasks {
		if task.PartOf == id.task.id {
			if task.State != TaskDone || task.PassedHead == "" {
				return 0, nil, nil, false, nil
			}
			parts[task.Task] = task
		}
	}
	// A direct part ceases to be a sink when another part transitively needs it.
	needed := make(map[string]bool)
	for name, part := range parts {
		seen := map[string]bool{name: true}
		var visit func(string)
		visit = func(id string) {
			if seen[id] {
				return
			}
			seen[id] = true
			if _, ok := parts[id]; ok {
				needed[id] = true
			}
			if task, ok := p.TaskOf(id); ok {
				for _, need := range task.Needs {
					visit(need)
				}
			}
		}
		for _, need := range part.Needs {
			visit(need)
		}
	}
	sources, all := map[string]string{}, map[string]string{}
	for name, part := range parts {
		all[name] = part.PassedHead
		if part.JoinedHead != "" && part.JoinedHead != part.PassedHead {
			all["work:"+name] = part.JoinedHead
		}
		if !needed[name] {
			sources[name] = part.PassedHead
			if part.JoinedHead != "" && part.JoinedHead != part.PassedHead {
				sources["work:"+name] = part.JoinedHead
			}
		}
	}
	return p.Version.Version, sources, all, true, nil
}

// BeginOwnerJoin records one pending join; an identical reconciliation makes no new attempt.
func (s *Postgres) BeginOwnerJoin(ctx context.Context, tx pgx.Tx, id OwnerRunID, caller claim.Token, branch string) (OwnerJoin, bool, error) {
	if branch == "" {
		return OwnerJoin{}, false, errors.New("begin owner join: branch is required")
	}
	version, sources, parts, ready, err := s.ownerJoinInputs(ctx, tx, id, caller)
	if err != nil || !ready {
		return OwnerJoin{}, false, err
	}
	previous, found, err := s.OwnerJoinOfRun(ctx, tx, id)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	if found && previous.PlanVersion == version && previous.Branch == branch && maps.Equal(previous.SourceHeads, sources) && maps.Equal(previous.PartHeads, parts) {
		return previous, false, nil
	}
	sourceJSON, err := json.Marshal(sources)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	partsJSON, err := json.Marshal(parts)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	_, err = tx.Exec(ctx, `update plan_owner_runs set join_plan_version = $2, join_attempt = join_attempt + 1,
		join_branch = $3, join_inputs = $4, join_part_heads = $5, join_done = false, join_conflicts = '{}', joined_head = '' where id = $1`,
		id.nonce.String(), version, branch, sourceJSON, partsJSON)
	if err != nil {
		return OwnerJoin{}, false, fmt.Errorf("begin owner join: %w", err)
	}
	join, _, err := s.OwnerJoinOfRun(ctx, tx, id)
	noteRecordWrite(ctx)
	return join, true, err
}

// ApplyOwnerJoin applies only the result of the still-current pending snapshot.
func (s *Postgres) ApplyOwnerJoin(ctx context.Context, tx pgx.Tx, result OwnerJoin) (bool, error) {
	id, err := ParseOwnerRunID(result.OwnerRunID)
	if err != nil {
		return false, err
	}
	if result.Issue != id.task.issue || result.Generation != id.task.generation || result.Task != id.task.id ||
		(result.Head == "" && len(result.Conflicts) == 0) || (result.Head != "" && len(result.Conflicts) != 0) {
		return false, nil
	}
	version, sources, parts, ready, err := s.ownerJoinInputs(ctx, tx, id, id.claim)
	if err != nil || !ready {
		return false, err
	}
	current, found, err := s.OwnerJoinOfRun(ctx, tx, id)
	if err != nil || !found || current.Done || current.Attempt != result.Attempt || current.PlanVersion != result.PlanVersion ||
		current.Branch != result.Branch || version != result.PlanVersion || !maps.Equal(sources, result.SourceHeads) ||
		!maps.Equal(parts, result.PartHeads) || !maps.Equal(current.SourceHeads, result.SourceHeads) || !maps.Equal(current.PartHeads, result.PartHeads) {
		return false, err
	}
	conflicts := result.Conflicts
	if conflicts == nil {
		conflicts = []string{}
	}
	tag, err := tx.Exec(ctx, `update plan_owner_runs set join_done = true, join_conflicts = $2, joined_head = $3
		where id = $1 and ended_at is null and join_attempt = $4 and not join_done`, id.nonce.String(), conflicts, result.Head, result.Attempt)
	if err != nil {
		return false, fmt.Errorf("apply owner join: %w", err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}
