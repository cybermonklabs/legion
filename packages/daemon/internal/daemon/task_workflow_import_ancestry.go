package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type retainedAncestryArchive struct {
	Reads []struct {
		ID      int64             `json:"id"`
		Issue   string            `json:"issue"`
		Kind    record.OutboxKind `json:"kind"`
		Payload json.RawMessage   `json:"payload"`
	} `json:"outbox"`
	Tasks []struct {
		ID           string            `json:"task"`
		Generation   uint64            `json:"generation"`
		BlockID      string            `json:"block_id"`
		Needs        []string          `json:"needs"`
		Merges       bool              `json:"merges"`
		DoesNotMerge bool              `json:"does_not_merge"`
		State        record.TaskState  `json:"state"`
		Kind         string            `json:"running_kind"`
		Position     int               `json:"position"`
		JoinAttempt  int               `json:"join_attempt"`
		StepWait     record.StepWait   `json:"step_wait"`
		PassedHead   string            `json:"passed_head"`
		JoinedHead   string            `json:"joined_head"`
		JoinedInputs map[string]string `json:"joined_inputs"`
	} `json:"tasks"`
	Steps []struct {
		Task       string        `json:"task"`
		Generation uint64        `json:"generation"`
		Position   int           `json:"position"`
		Role       string        `json:"role"`
		Type       stepplan.Type `json:"type"`
		AgentKey   string        `json:"agent_key"`
	} `json:"steps"`
	Attestations []struct {
		Generation      uint64 `json:"generation"`
		Task            string `json:"task"`
		TaskBlockID     string `json:"task_block_id"`
		Attester        string `json:"attester"`
		AttesterBlockID string `json:"attester_block_id"`
		Position        int    `json:"position"`
		Entry           int64  `json:"entry"`
		Step            string `json:"step_id"`
		Verdict         string `json:"verdict"`
		SourceHead      string `json:"source_head"`
		ReadHead        string `json:"read_head"`
	} `json:"attestations"`
}

func (a retainedAncestryArchive) plan(generation uint64) (*record.StoredPlan, []record.Attestation) {
	// Only tasks and attestations the queued comparison could read belong to this projection.
	stored := &record.StoredPlan{Steps: make(map[string][]record.PlanStep), TaskAttestations: true}
	for _, t := range a.Tasks {
		if t.Generation == generation {
			stored.Tasks = append(stored.Tasks, record.PlanTask{Task: t.ID, BlockID: t.BlockID, Needs: t.Needs,
				Merges: t.Merges, DoesNotMerge: t.DoesNotMerge, State: t.State, Place: record.TaskPlace{Kind: t.Kind, Position: t.Position},
				JoinAttempt: t.JoinAttempt, StepWait: t.StepWait, PassedHead: t.PassedHead, JoinedHead: t.JoinedHead, JoinedInputs: t.JoinedInputs})
		}
	}
	for _, s := range a.Steps {
		if s.Generation == generation {
			stored.Steps[s.Task] = append(stored.Steps[s.Task], record.PlanStep{Task: s.Task, Position: s.Position, Role: s.Role, Type: s.Type, AgentKey: s.AgentKey})
		}
	}
	var evidence []record.Attestation
	for _, r := range a.Attestations {
		task, taskFound := stored.TaskOf(r.Task)
		attester, attesterFound := stored.TaskOf(r.Attester)
		if r.Generation == generation && taskFound && attesterFound && task.BlockID == r.TaskBlockID && attester.BlockID == r.AttesterBlockID {
			evidence = append(evidence, record.Attestation{Task: r.Task, Attester: r.Attester, Position: r.Position, Entry: r.Entry,
				Step: r.Step, Verdict: r.Verdict, SourceHead: r.SourceHead, ReadHead: r.ReadHead})
		}
	}
	return stored, evidence
}

func (r *outbox) keepTaskImportAncestry(ctx context.Context, issue string, stage store.TaskWorkflowImportStage, source legacyTaskWorkflow, input *dispatch.TaskWorkflowImport) error {
	var archive retainedAncestryArchive
	if err := json.Unmarshal(stage.Legacy, &archive); err != nil {
		return fmt.Errorf("read retained ancestry of %s: %w", issue, err)
	}
	var stored *record.StoredPlan
	var evidence []record.Attestation
	for _, row := range archive.Reads {
		if row.Kind != record.OutboxKindTaskAttestationRead {
			continue
		}
		if row.Issue != issue {
			return fmt.Errorf("retained ancestry read %d of %s names issue %s", row.ID, issue, row.Issue)
		}
		var read record.TaskAttestationRead
		if err := json.Unmarshal(row.Payload, &read); err != nil {
			return fmt.Errorf("decode retained ancestry read %d of %s: %w", row.ID, issue, err)
		}
		if read.Generation != uint64(stage.Generation) {
			continue
		}
		if stored == nil {
			stored, evidence = archive.plan(uint64(stage.Generation))
		}
		task, found := stored.TaskOf(read.Task)
		if !found || task.JoinAttempt != read.Attempt || task.Place.Position != read.AttestationPosition ||
			!(task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation) {
			continue
		}
		if err := r.keepTaskImportRead(ctx, issue, source, input, stored, evidence, task, read); err != nil {
			return fmt.Errorf("resolve retained ancestry read %d of %s: %w", row.ID, issue, err)
		}
	}
	return nil
}

func (r *outbox) keepTaskImportRead(ctx context.Context, issue string, source legacyTaskWorkflow, input *dispatch.TaskWorkflowImport,
	stored *record.StoredPlan, evidence []record.Attestation, task record.PlanTask, read record.TaskAttestationRead,
) error {
	var run *store.LegacyTaskRun
	for i := range source.Runs {
		candidate := &source.Runs[i]
		if candidate.Generation == int64(read.Generation) && candidate.Task == task.Task && candidate.Kind == task.Place.Kind &&
			candidate.Place == task.Place.Position && candidate.Starts > 0 && (run == nil || candidate.Starts > run.Starts) {
			run = candidate
		}
	}
	if run == nil || run.Entry == 0 || read.AttestationEntry == 0 {
		return fmt.Errorf("task %s has no exact reported run for its retained read", task.Task)
	}
	if run.Entry != read.AttestationEntry {
		return nil
	}
	attempt := findImportAttempt(input.Attempts, run.ID(issue))
	if attempt == nil || !attempt.Current || !importedReportAt(issue, source, attempt, task.JoinedHead) {
		return fmt.Errorf("task %s has no current imported report at its held head %s", task.Task, task.JoinedHead)
	}
	if input.Plan == nil {
		return fmt.Errorf("task %s has no imported plan", task.Task)
	}
	index := slices.IndexFunc(input.Plan.Tasks, func(t dispatch.TaskImportPlanTask) bool { return t.ID == attempt.Task })
	if index < 0 {
		return fmt.Errorf("attempt %s has no imported task %s", attempt.ID, attempt.Task)
	}
	heads, ready := stored.ReadInputs(task.Task, evidence)
	if !ready {
		return fmt.Errorf("not all source heads of task %s were retained for this read", task.Task)
	}
	if len(heads) == 0 {
		return nil
	}
	converted := slices.Clone(attempt.Inputs)
	for _, key := range slices.Sorted(maps.Keys(heads)) {
		sourceAttempt, err := ancestrySourceAttempt(issue, source, input.Attempts, evidence, key, heads[key])
		if err != nil {
			return err
		}
		if sourceAttempt.ID == attempt.ID {
			return fmt.Errorf("retained input %s names its own attempt %s", key, attempt.ID)
		}
		old := slices.IndexFunc(converted, func(edge dispatch.WorkflowInput) bool {
			previous := findImportAttempt(input.Attempts, edge.Attempt)
			return previous != nil && previous.Task == sourceAttempt.Task
		})
		if old >= 0 {
			if converted[old].Attempt != sourceAttempt.ID {
				return fmt.Errorf("retained input %s would replace imported attempt %s with %s", key, converted[old].Attempt, sourceAttempt.ID)
			}
			continue
		}
		converted = append(converted, dispatch.WorkflowInput{Attempt: sourceAttempt.ID, Attests: slices.Contains(input.Plan.Tasks[index].Attests, sourceAttempt.Task)})
	}
	if r == nil {
		return fmt.Errorf("repository reader is unavailable for task %s", task.Task)
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, err := r.branchClient(ctx, record.Issue{Key: issue, Repo: source.Issue.Repo})
	if err != nil {
		return err
	}
	covered, err := compareTaskAncestry(ctx, github, task.Task, task.JoinedHead, heads)
	if err != nil {
		return err
	}
	if len(covered) != len(heads) {
		return fmt.Errorf("task %s's reported head %s does not contain every retained input: %s", task.Task, task.JoinedHead, inputsNotContained(heads, covered))
	}
	attempt.Inputs = converted
	return nil
}

func ancestrySourceAttempt(issue string, source legacyTaskWorkflow, attempts []dispatch.TaskImportAttempt, evidence []record.Attestation,
	key, head string,
) (*dispatch.TaskImportAttempt, error) {
	legacyTask := strings.TrimPrefix(key, "work:")
	var checked *record.Attestation
	if strings.HasPrefix(key, "attestation:") {
		i := slices.IndexFunc(evidence, func(a record.Attestation) bool {
			return a.Verdict == "pass" && a.ReadHead == head && fmt.Sprintf("attestation:%s:%s:%d", a.Task, a.Attester, a.Position) == key
		})
		if i < 0 {
			return nil, fmt.Errorf("retained input %s has no original attestation at %s", key, head)
		}
		checked = &evidence[i]
		legacyTask = checked.Attester
	}
	var match *dispatch.TaskImportAttempt
	for _, run := range source.Runs {
		if run.Task != legacyTask || run.Kind != record.PlaceStep ||
			checked != nil && (run.Place != checked.Position || run.Entry != checked.Entry || checked.Step != "" && run.ID(issue) != checked.Step) {
			continue
		}
		candidate := findImportAttempt(attempts, run.ID(issue))
		if candidate == nil || !importedReportAt(issue, source, candidate, head) {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("retained input %s at %s names more than one imported attempt", key, head)
		}
		match = candidate
	}
	if match == nil {
		return nil, fmt.Errorf("retained input %s at %s has no exact imported attempt report", key, head)
	}
	return match, nil
}

func importedReportAt(issue string, source legacyTaskWorkflow, attempt *dispatch.TaskImportAttempt, head string) bool {
	receipt := attempt.Report
	return receipt != nil && commitid.Valid(head) && receipt.Commit == head &&
		slices.ContainsFunc(attempt.Launches, func(l dispatch.TaskImportLaunch) bool {
			return receipt.ForLaunch(issue, attempt.ID, l.Number, l.Session) && l.Placement != nil && l.Placement.Repository != "" &&
				(strings.EqualFold(l.Placement.Repository, source.Issue.Repo) || strings.EqualFold(l.Placement.Repository, source.Issue.GitHubRepo))
		})
}
