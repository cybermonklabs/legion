package record

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// OwnerJoinConfig supplies the live defaults when they affect the owner scope.
type OwnerJoinConfig struct {
	DefaultSteps []plan.Step
}

// OwnerJoinBasis is the normalized owner-relevant plan and completion state.
type OwnerJoinBasis struct {
	Tasks []OwnerBasisTask `json:"tasks"`
	Roles []OwnerBasisRole `json:"roles"`
	Runs []OwnerBasisRun `json:"runs"`
	Attestations []OwnerBasisAttestation `json:"attestations"`
	DefaultSteps []plan.Step `json:"defaultSteps"`
}

type OwnerBasisTask struct {
	ID string `json:"id"`
	PartOf string `json:"partOf"`
	Owner string `json:"owner"`
	Text string `json:"text"`
	Needs []string `json:"needs"`
	Attests []string `json:"attests"`
	Merges bool `json:"merges"`
	StepsByDefault bool `json:"stepsByDefault"`
	Steps []OwnerBasisStep `json:"steps"`
}

type OwnerBasisStep struct {
	Role string `json:"role"`
	Type plan.Type `json:"type"`
	AgentKey string `json:"agentKey"`
	Agent claim.Agent `json:"agent"`
}

type OwnerBasisRole struct {
	Name string `json:"name"`
	PlanRole *plan.PlanRole `json:"planRole"`
}

type OwnerBasisRun struct {
	Task string `json:"task"`
	Kind string `json:"kind"`
	Place int `json:"place"`
	Starts int64 `json:"starts"`
	Entry int64 `json:"entry"`
	Run string `json:"run"`
	Claim claim.Token `json:"claim"`
}

type OwnerBasisAttestation struct {
	Task string `json:"task"`
	Attester string `json:"attester"`
	Position int `json:"position"`
	Entry int64 `json:"entry"`
	Attempt int64 `json:"attempt"`
	SourceHead string `json:"sourceHead"`
	ReadHead string `json:"readHead"`
	Verdict string `json:"verdict"`
}

// ownerBasis follows the owner's descendants, inherited owners and executable dependencies.
func ownerBasis(p *StoredPlan, owner string, cfg OwnerJoinConfig) (OwnerJoinBasis, error) {
	byID := make(map[string]PlanTask, len(p.Tasks))
	children := make(map[string][]string)
	for _, task := range p.Tasks {
		byID[task.Task] = task
		if task.PartOf != "" {
			children[task.PartOf] = append(children[task.PartOf], task.Task)
		}
	}
	selected, descended := map[string]bool{}, map[string]bool{}
	var visit func(string, bool) error
	visit = func(id string, descend bool) error {
		task, ok := byID[id]
		if !ok {
			return fmt.Errorf("owner basis names missing task %s", id)
		}
		if !selected[id] {
			selected[id] = true
			if task.PartOf != "" {
				if err := visit(task.PartOf, false); err != nil { return err }
			}
			for _, need := range task.Needs {
				if err := visit(need, true); err != nil { return err }
			}
		}
		if descend && !descended[id] {
			descended[id] = true
			for _, child := range children[id] {
				if err := visit(child, true); err != nil { return err }
			}
		}
		return nil
	}
	if err := visit(owner, true); err != nil {
		return OwnerJoinBasis{}, err
	}
	basis := OwnerJoinBasis{Tasks: []OwnerBasisTask{}, Roles: []OwnerBasisRole{}, Runs: []OwnerBasisRun{}, Attestations: []OwnerBasisAttestation{}}
	roles := map[string]bool{}
	for _, task := range p.Tasks {
		if !selected[task.Task] { continue }
		t := OwnerBasisTask{ID: task.Task, PartOf: task.PartOf, Owner: task.Owner, Text: task.BlockText,
			Needs: append([]string{}, task.Needs...), Attests: slices.Clone(task.Attests), Merges: task.Merges,
			StepsByDefault: task.StepsByDefault, Steps: []OwnerBasisStep{}}
		if task.Owner != "" { roles[task.Owner] = true }
		if task.StepsByDefault { basis.DefaultSteps = append([]plan.Step{}, cfg.DefaultSteps...) }
		for _, step := range p.Steps[task.Task] {
			t.Steps = append(t.Steps, OwnerBasisStep{Role: step.Role, Type: step.Type, AgentKey: step.AgentKey, Agent: step.Agent})
			roles[step.Role] = true
		}
		basis.Tasks = append(basis.Tasks, t)
	}
	names := make([]string, 0, len(roles))
	for name := range roles { names = append(names, name) }
	sort.Strings(names)
	for _, name := range names {
		r := OwnerBasisRole{Name: name}
		for _, role := range p.Roles {
			if role.Role == name {
				definition := role.PlanRole()
				r.PlanRole = &definition
				break
			}
		}
		basis.Roles = append(basis.Roles, r)
	}
	return basis, nil
}

func readOwnerBasis(ctx context.Context, tx pgx.Tx, p *StoredPlan, owner string, cfg OwnerJoinConfig) (OwnerJoinBasis, error) {
	basis, err := ownerBasis(p, owner, cfg)
	if err != nil {
		return OwnerJoinBasis{}, err
	}
	ids := make([]string, 0, len(basis.Tasks))
	for _, task := range basis.Tasks {
		ids = append(ids, task.ID)
	}
	rows, err := tx.Query(ctx, `select distinct on (task, kind, place) task, kind, place, starts, entry, run, claim
		from step_starts where issue = $1 and generation = $2 and task = any($3)
		order by task, kind, place, starts desc`, p.Version.Issue, int64(p.Version.Generation), ids)
	if err != nil {
		return OwnerJoinBasis{}, fmt.Errorf("read owner scope runs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var run OwnerBasisRun
		if err := rows.Scan(&run.Task, &run.Kind, &run.Place, &run.Starts, &run.Entry, &run.Run, &run.Claim); err != nil {
			return OwnerJoinBasis{}, fmt.Errorf("read owner scope run: %w", err)
		}
		basis.Runs = append(basis.Runs, run)
	}
	if err := rows.Err(); err != nil {
		return OwnerJoinBasis{}, fmt.Errorf("read owner scope runs: %w", err)
	}
	rows.Close()
	evidence, err := tx.Query(ctx, `select task, attester, position, entry, attempt, source_head, read_head, verdict
		from task_attestations where issue = $1 and generation = $2 and ((task = any($3) and task <> $4) or attester = any($3))
		order by task, attester, position`, p.Version.Issue, int64(p.Version.Generation), ids, owner)
	if err != nil {
		return OwnerJoinBasis{}, fmt.Errorf("read owner scope attestations: %w", err)
	}
	defer evidence.Close()
	for evidence.Next() {
		var a OwnerBasisAttestation
		if err := evidence.Scan(&a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict); err != nil {
			return OwnerJoinBasis{}, fmt.Errorf("read owner scope attestation: %w", err)
		}
		basis.Attestations = append(basis.Attestations, a)
	}
	if err := evidence.Err(); err != nil {
		return OwnerJoinBasis{}, fmt.Errorf("read owner scope attestations: %w", err)
	}
	return basis, nil
}
