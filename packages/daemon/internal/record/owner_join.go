package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"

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
	AttestationHeads map[string]string `json:"attestationHeads"`
	Basis OwnerJoinBasis `json:"basis"`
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
	var sources, parts, attestations, basis []byte
	err := tx.QueryRow(ctx, `select join_plan_version, join_attempt, join_branch, join_inputs, join_part_heads, join_attestation_heads, join_basis,
		joined_head, join_conflicts, join_done from plan_owner_runs
		where id = $1 and issue = $2 and generation = $3 and task = $4 and attempt = $5 and claim = $6`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, id.attempt, string(id.claim)).
		Scan(&join.PlanVersion, &join.Attempt, &join.Branch, &sources, &parts, &attestations, &basis, &join.Head, &join.Conflicts, &join.Done)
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
	if err := json.Unmarshal(attestations, &join.AttestationHeads); err != nil {
		return OwnerJoin{}, false, fmt.Errorf("decode owner attestation heads: %w", err)
	}
	if err := json.Unmarshal(basis, &join.Basis); err != nil {
		return OwnerJoin{}, false, fmt.Errorf("decode owner join basis: %w", err)
	}
	return join, true, nil
}

// ownerJoinInputs locks the current owner attempt and task rows before reading the selected plan.
func (s *Postgres) ownerJoinInputs(ctx context.Context, tx pgx.Tx, id OwnerRunID, caller claim.Token) (int, map[string]string, map[string]string, bool, error) {
	return s.ownerJoinInputsAt(ctx, tx, id, caller, false)
}

func (s *Postgres) ownerJoinInputsAt(ctx context.Context, tx pgx.Tx, id OwnerRunID, caller claim.Token, reported bool) (int, map[string]string, map[string]string, bool, error) {
	if id.String() == "" || caller == "" || caller != id.claim {
		return 0, nil, nil, false, nil
	}
	var locked string
	err := tx.QueryRow(ctx, `select id::text from plan_owner_runs where id = $1 and issue = $2 and generation = $3
		and task = $4 and attempt = $5 and claim = $6
		and (case when $7 then reported and ended_at is not null else ended_at is null end)
		and not exists (select 1 from plan_owner_runs newer where newer.issue = $2 and newer.generation = $3
			and newer.task = $4 and newer.attempt > $5)
		and not exists (select 1 from issues where key = $2 and generation <> $3) for update`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, id.attempt, string(caller), reported).Scan(&locked)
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
	if len(parts) == 0 {
		return 0, nil, nil, false, nil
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
	for name := range parts {
		inputs, ready := p.JoinInputs(name)
		if !ready {
			return 0, nil, nil, false, nil
		}
		for key, head := range inputs {
			if existing, found := all[key]; !found || existing != head {
				all["input:"+key] = head
			}
		}
	}
	return p.Version.Version, sources, all, true, nil
}

func (s *Postgres) currentOwnerBasis(ctx context.Context, tx pgx.Tx, id OwnerRunID, cfg OwnerJoinConfig) (OwnerJoinBasis, error) {
	p, err := s.Plan(ctx, tx, id.task.issue, id.task.generation)
	if err != nil {
		return OwnerJoinBasis{}, err
	}
	if p == nil {
		return OwnerJoinBasis{}, errors.New("the owner plan is missing")
	}
	return readOwnerBasis(ctx, tx, p, id.task.id, cfg)
}

func (s *Postgres) currentOwnerAttestationHeads(ctx context.Context, tx pgx.Tx, id OwnerRunID) (map[string]string, error) {
	p, err := s.Plan(ctx, tx, id.task.issue, id.task.generation)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errors.New("the owner plan is missing")
	}
	evidence, err := s.Attestations(ctx, tx, id.task.issue, id.task.generation)
	if err != nil {
		return nil, err
	}
	heads := p.NeededAttestationHeads(id.task.id, evidence)
	for key, head := range heads {
		if head == "" {
			return nil, fmt.Errorf("owner attestation %s has no read head", key)
		}
	}
	return heads, nil
}

// BeginOwnerJoin records one pending join; an identical reconciliation makes no new attempt.
func (s *Postgres) BeginOwnerJoin(ctx context.Context, tx pgx.Tx, id OwnerRunID, caller claim.Token, branch string, cfg OwnerJoinConfig) (OwnerJoin, bool, error) {
	if branch == "" {
		return OwnerJoin{}, false, errors.New("begin owner join: branch is required")
	}
	version, sources, parts, ready, err := s.ownerJoinInputs(ctx, tx, id, caller)
	if err != nil || !ready {
		return OwnerJoin{}, false, err
	}
	basis, err := s.currentOwnerBasis(ctx, tx, id, cfg)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	attestations, err := s.currentOwnerAttestationHeads(ctx, tx, id)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	previous, found, err := s.OwnerJoinOfRun(ctx, tx, id)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	var oldPrefix string
	if err := tx.QueryRow(ctx, `select join_prefix from plan_owner_runs where id = $1`, id.nonce.String()).Scan(&oldPrefix); err != nil {
		return OwnerJoin{}, false, fmt.Errorf("read owner join prefix: %w", err)
	}
	if found && oldPrefix == branch && reflect.DeepEqual(previous.Basis, basis) &&
		maps.Equal(previous.SourceHeads, sources) && maps.Equal(previous.PartHeads, parts) && maps.Equal(previous.AttestationHeads, attestations) {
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
	basisJSON, err := json.Marshal(basis)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	attestationsJSON, err := json.Marshal(attestations)
	if err != nil {
		return OwnerJoin{}, false, err
	}
	output := fmt.Sprintf("%s.ownerjoin-%s-%d", branch, id.nonce.String(), previous.Attempt+1)
	tag, err := tx.Exec(ctx, `insert into plan_branches (issue, generation, branch, one_task)
		values ($1, $2, $3, false) on conflict do nothing`, id.task.issue, int64(id.task.generation), output)
	if err != nil {
		return OwnerJoin{}, false, fmt.Errorf("reserve owner join branch: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return OwnerJoin{}, false, fmt.Errorf("owner join branch %s is already reserved", output)
	}
	_, err = tx.Exec(ctx, `update plan_owner_runs set join_plan_version = $2, join_attempt = join_attempt + 1,
		join_branch = $3, join_prefix = $4, join_inputs = $5, join_part_heads = $6, join_attestation_heads = $7, join_basis = $8,
		join_done = false, join_conflicts = '{}', joined_head = '' where id = $1`,
		id.nonce.String(), version, output, branch, sourceJSON, partsJSON, attestationsJSON, basisJSON)
	if err != nil {
		return OwnerJoin{}, false, fmt.Errorf("begin owner join: %w", err)
	}
	join, _, err := s.OwnerJoinOfRun(ctx, tx, id)
	noteRecordWrite(ctx)
	return join, true, err
}

// OwnerJoinCurrent fences a pending execution against its current run and inputs.
func (s *Postgres) OwnerJoinCurrent(ctx context.Context, tx pgx.Tx, snapshot OwnerJoin, cfg OwnerJoinConfig) (bool, error) {
	id, err := ParseOwnerRunID(snapshot.OwnerRunID)
	if err != nil {
		return false, err
	}
	if snapshot.Issue != id.task.issue || snapshot.Generation != id.task.generation || snapshot.Task != id.task.id {
		return false, nil
	}
	_, sources, parts, ready, err := s.ownerJoinInputs(ctx, tx, id, id.claim)
	if err != nil || !ready {
		return false, err
	}
	basis, err := s.currentOwnerBasis(ctx, tx, id, cfg)
	if err != nil {
		return false, err
	}
	attestations, err := s.currentOwnerAttestationHeads(ctx, tx, id)
	if err != nil {
		return false, err
	}
	current, found, err := s.OwnerJoinOfRun(ctx, tx, id)
	if err != nil || !found {
		return false, err
	}
	return !current.Done && current.Attempt == snapshot.Attempt && current.PlanVersion == snapshot.PlanVersion &&
		current.Branch == snapshot.Branch && reflect.DeepEqual(current.Basis, snapshot.Basis) && reflect.DeepEqual(basis, snapshot.Basis) &&
		maps.Equal(current.SourceHeads, snapshot.SourceHeads) && maps.Equal(current.PartHeads, snapshot.PartHeads) &&
		maps.Equal(current.AttestationHeads, snapshot.AttestationHeads) && maps.Equal(attestations, snapshot.AttestationHeads) &&
		maps.Equal(sources, snapshot.SourceHeads) && maps.Equal(parts, snapshot.PartHeads), nil
}

// ApplyOwnerJoin applies only the result of the still-current pending snapshot.
func (s *Postgres) ApplyOwnerJoin(ctx context.Context, tx pgx.Tx, result OwnerJoin, cfg OwnerJoinConfig) (bool, error) {
	id, err := ParseOwnerRunID(result.OwnerRunID)
	if err != nil {
		return false, err
	}
	if result.Issue != id.task.issue || result.Generation != id.task.generation || result.Task != id.task.id ||
		(result.Head == "" && len(result.Conflicts) == 0) || (result.Head != "" && len(result.Conflicts) != 0) {
		return false, nil
	}
	current, err := s.OwnerJoinCurrent(ctx, tx, result, cfg)
	if err != nil || !current {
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

// OwnerMergeCurrent fences post-report preparation to the reported attempt and its current join.
func (s *Postgres) OwnerMergeCurrent(ctx context.Context, tx pgx.Tx, preparation OwnerMergePrepare, cfg OwnerJoinConfig) (bool, error) {
	snapshot := preparation.Join
	id, err := ParseOwnerRunID(snapshot.OwnerRunID)
	if err != nil {
		return false, err
	}
	if snapshot.Issue != id.task.issue || snapshot.Generation != id.task.generation || snapshot.Task != id.task.id {
		return false, nil
	}
	_, sources, parts, ready, err := s.ownerJoinInputsAt(ctx, tx, id, id.claim, true)
	if err != nil || !ready {
		return false, err
	}
	basis, err := s.currentOwnerBasis(ctx, tx, id, cfg)
	if err != nil {
		return false, err
	}
	attestations, err := s.currentOwnerAttestationHeads(ctx, tx, id)
	if err != nil {
		return false, err
	}
	run, found, err := s.LatestOwnerRunOfTask(ctx, tx, id.task)
	if err != nil || !found {
		return false, err
	}
	if run.ID != id || !run.Reported || run.Report.JoinAttempt != snapshot.Attempt || run.Report.Head != snapshot.Head {
		return false, nil
	}
	current, found, err := s.OwnerJoinOfRun(ctx, tx, id)
	if err != nil || !found {
		return false, err
	}
	if !current.Done || len(current.Conflicts) != 0 || current.Head == "" ||
		current.Head != snapshot.Head || current.Attempt != snapshot.Attempt ||
		current.PlanVersion != snapshot.PlanVersion || current.Branch != snapshot.Branch ||
		!reflect.DeepEqual(current.Basis, snapshot.Basis) || !reflect.DeepEqual(basis, snapshot.Basis) ||
		!maps.Equal(current.SourceHeads, snapshot.SourceHeads) || !maps.Equal(current.PartHeads, snapshot.PartHeads) ||
		!maps.Equal(current.AttestationHeads, snapshot.AttestationHeads) || !maps.Equal(attestations, snapshot.AttestationHeads) ||
		!maps.Equal(sources, snapshot.SourceHeads) || !maps.Equal(parts, snapshot.PartHeads) {
		return false, nil
	}
	issue, err := s.Issue(ctx, tx, id.task.issue)
	if err != nil || issue == nil {
		return false, err
	}
	plan, err := s.Plan(ctx, tx, id.task.issue, id.task.generation)
	if err != nil || plan == nil {
		return false, err
	}
	task, found := plan.TaskOf(id.task.id)
	if !found || preparation.Branch != snapshot.Branch {
		return false, nil
	}
	base, err := plan.BaseOf(*issue, task.Task)
	if err != nil {
		return false, err
	}
	return preparation.Base == base, nil
}

// OwnerMergePrepare names the join a reported owner carries into merge preparation. The concrete
// payload type is declared with the other outbox effects.

// BindOwnerMergeBranch records the accepted prepared head and binds the unique join branch to the
// owner task, before any pull request is queued. It refuses to replace a branch that already holds
// an issued pull request, and is idempotent for the same prepared head.
func (s *Postgres) BindOwnerMergeBranch(ctx context.Context, tx pgx.Tx, preparation OwnerMergePrepare, preparedHead string, cfg OwnerJoinConfig) (bool, error) {
	if preparedHead == "" || preparedHead != preparation.Join.Head {
		return false, nil
	}
	current, err := s.OwnerMergeCurrent(ctx, tx, preparation, cfg)
	if err != nil || !current {
		return false, err
	}
	id, err := ParseOwnerRunID(preparation.Join.OwnerRunID)
	if err != nil {
		return false, err
	}
	var branch string
	if err := tx.QueryRow(ctx, `select branch from plan_tasks where issue = $1 and generation = $2 and task = $3 for update`,
		id.task.issue, int64(id.task.generation), id.task.id).Scan(&branch); err != nil {
		return false, fmt.Errorf("lock owner task branch: %w", err)
	}
	if branch != "" && branch != preparation.Branch {
		var issued bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from pull_requests where issue = $1 and branch = $2)`,
			id.task.issue, PlanTask{Branch: branch}.BranchOf(id.task.issue)).Scan(&issued); err != nil {
			return false, fmt.Errorf("read owner task pull request: %w", err)
		}
		if issued {
			return false, nil
		}
	}
	if branch != preparation.Branch {
		if _, err := tx.Exec(ctx, `insert into plan_branches (issue, generation, branch, one_task)
			values ($1, $2, $3, false) on conflict do nothing`, id.task.issue, int64(id.task.generation), preparation.Branch); err != nil {
			return false, fmt.Errorf("record owner merge branch: %w", err)
		}
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set branch = $4 where issue = $1 and generation = $2 and task = $3`,
		id.task.issue, int64(id.task.generation), id.task.id, preparation.Branch)
	if err != nil {
		return false, fmt.Errorf("bind owner merge branch: %w", err)
	}
	if _, err := tx.Exec(ctx, `update plan_owner_runs set prepared_head = $5
		where id = $1 and issue = $2 and generation = $3 and task = $4`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, preparedHead); err != nil {
		return false, fmt.Errorf("record owner prepared head: %w", err)
	}
	noteRowsWritten(ctx, tag)
	return true, nil
}

// OwnerPullRequestCurrent fences the pull-request effect to the bound branch and prepared head,
// so an early webhook or a replaced attempt cannot open or apply a stale pull request.
func (s *Postgres) OwnerPullRequestCurrent(ctx context.Context, tx pgx.Tx, request OwnerPullRequestOpen, cfg OwnerJoinConfig) (bool, error) {
	id, err := ParseOwnerRunID(request.Prepare.Join.OwnerRunID)
	if err != nil {
		return false, err
	}
	current, err := s.OwnerMergeCurrent(ctx, tx, request.Prepare, cfg)
	if err != nil || !current {
		return false, err
	}
	var branch, head string
	if err := tx.QueryRow(ctx, `select t.branch, r.prepared_head from plan_tasks t
		join plan_owner_runs r on r.issue = t.issue and r.generation = t.generation and r.task = t.task and r.attempt = $4
		where t.issue = $1 and t.generation = $2 and t.task = $3`,
		id.task.issue, int64(id.task.generation), id.task.id, id.attempt).Scan(&branch, &head); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("read owner pull request binding: %w", err)
	}
	return branch == request.Prepare.Branch && head == request.Head && request.Head == request.Prepare.Join.Head, nil
}
