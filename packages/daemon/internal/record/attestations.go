package record

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func AttestingStep(step PlanStep) bool {
	return step.Role != "acceptance" && !step.PlanAgent().Owner() && (step.Type == plan.TypeTesting || step.Type == plan.TypeReview)
}

func (p *StoredPlan) ImplementationInputs(task string) []string {
	if p == nil {
		return nil
	}
	seen := map[string]bool{}
	inputs := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		if p.Implements(id) {
			inputs[id] = true
			return
		}
		if row, ok := p.TaskOf(id); ok {
			for _, need := range row.Needs {
				visit(need)
			}
		}
	}
	if row, ok := p.TaskOf(task); ok {
		for _, need := range row.Needs {
			visit(need)
		}
	}
	var result []string
	for _, row := range p.Tasks {
		if inputs[row.Task] {
			result = append(result, row.Task)
		}
	}
	return result
}

func (p *StoredPlan) AttestedInputs(task string, position int) []string {
	if p == nil || !p.TaskAttestations {
		return nil
	}
	return p.stepAttestationInputs(task, position, true)
}

func (p *StoredPlan) plannedAttestedInputs(task string, position int) []string {
	return p.stepAttestationInputs(task, position, false)
}

func (p *StoredPlan) stepAttestationInputs(task string, position int, skipEndedUnmerged bool) []string {
	step, ok := StepAt(p.Steps[task], TaskPlace{Kind: PlaceStep, Position: position})
	if !ok || !AttestingStep(step) {
		return nil
	}
	if p.Implements(task) {
		if last, _ := StepOfPlace(p.Steps[task], TaskPlace{Kind: PlaceRetro}); position < last.Position {
			return nil
		}
		return []string{task}
	}
	inputs := p.ImplementationInputs(task)
	if !skipEndedUnmerged {
		return inputs
	}
	inputs = slices.DeleteFunc(inputs, func(id string) bool {
		input, ok := p.TaskOf(id)
		return ok && input.EndedUnmerged
	})
	if len(inputs) == 0 {
		return nil
	}
	return inputs
}

func (p *StoredPlan) CurrentAttestationPass(a Attestation, passedHead string) bool {
	return core.CurrentAttestationPass(a.Verdict, a.SourceHead, passedHead, a.Task, func() []string {
		return p.plannedAttestedInputs(a.Attester, a.Position)
	})
}

func (p *StoredPlan) PlanAttesters() map[string][]PlanAttester {
	if p == nil {
		return nil
	}
	attesters := make(map[string][]PlanAttester, len(p.Tasks))
	for _, task := range p.Tasks {
		attesters[task.Task] = []PlanAttester{}
	}
	for _, task := range p.Tasks {
		for _, step := range p.Steps[task.Task] {
			for _, id := range p.AttestedInputs(task.Task, step.Position) {
				attesters[id] = append(attesters[id], PlanAttester{Task: task.Task, Place: step.Position})
			}
		}
	}
	return attesters
}

func (p *StoredPlan) RequiresMergedNeed(task, need string) bool {
	if !p.TaskMerges(need) {
		return false
	}
	input, _ := p.TaskOf(need)
	return !input.CarriedUnmerged() && core.RequiresMergedNeed(true, p.Implements(need), p.attestsOtherInputs(task))
}

func (p *StoredPlan) attestsOtherInputs(task string) bool {
	return p.TaskAttestations && !p.Implements(task) && slices.ContainsFunc(p.Steps[task], AttestingStep)
}

func (p *StoredPlan) TaskDelivered(task PlanTask) bool {
	return core.TaskDelivered(p.TaskMerges(task.Task), settledAtMerge(task))
}

func settledAtMerge(task PlanTask) bool {
	return task.State == TaskDone && task.Place.Kind == PlaceMerge
}

func (p *StoredPlan) WaitsForDelivery(task, need string) bool {
	return core.WaitsForDelivery(task, need, func(id string) []string {
		row, _ := p.TaskOf(id)
		return row.Needs
	}, func(id string) bool {
		row, ok := p.TaskOf(id)
		return ok && p.RequiresMergedNeed(id, need) &&
			(slices.Contains(row.Needs, need) || slices.Contains(p.ImplementationInputs(id), need))
	})
}

func (p *StoredPlan) WaitsAtMergeGate(task PlanTask) bool {
	return task.State == TaskRunning && p.atMergeGate(task) && p.TaskMerges(task.Task)
}

func (p *StoredPlan) atMergeGate(task PlanTask) bool {
	return task.StepWait == StepWaitAttestation && task.Place.Kind == PlaceStep &&
		task.Place.Position == len(p.Steps[task.Task])
}

func (p *StoredPlan) ReadyToAttest(need PlanTask) bool {
	return p.taskInputFacts(need).ReadyToAttest()
}

func (p *StoredPlan) taskInputFacts(need PlanTask) core.TaskInput {
	return core.TaskInput{
		PassedHead: need.PassedHead, JoinedHead: need.JoinedHead,
		Merges:         p.TaskMerges(need.Task),
		SettledAtMerge: settledAtMerge(need),
		Running:        need.State == TaskRunning,
		StepsPassed:    need.State.StepsPassed(),
		AtMergeGate:    p.atMergeGate(need),
		AtRetroOrMerge: need.Place.Kind == PlaceRetro || need.Place.Kind == PlaceMerge,
	}
}

func (p *StoredPlan) JoinInputs(task string) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	return p.joinInputs(row)
}

func (p *StoredPlan) joinInputs(row PlanTask) (map[string]string, bool) {
	inputs := make(map[string]string, len(row.Needs))
	skip := func(id string) bool {
		need, ok := p.TaskOf(id)
		return ok && need.CarriedUnmerged()
	}
	direct := slices.DeleteFunc(slices.Clone(row.Needs), skip)
	inherited := slices.DeleteFunc(p.ImplementationInputs(row.Task), skip)
	ready := core.ResolveJoinInputs(direct, inherited, p.attestsOtherInputs(row.Task),
		func(id string) (core.TaskInput, bool) {
			need, ok := p.TaskOf(id)
			if !ok {
				return core.TaskInput{}, false
			}
			facts := p.taskInputFacts(need)
			facts.Implements = p.Implements(id)
			return facts, true
		},
		func(key string) string { return row.JoinedInputs[key] },
		func(key, head string) { inputs[key] = head })
	if !ready {
		return nil, false
	}
	return inputs, true
}

func (t PlanTask) CarriedUnmerged() bool {
	return t.EndedUnmerged && t.State.StepsPassed()
}

func (p *StoredPlan) CompletionInputs(task string, position int) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	var inputs map[string]string
	if p.Implements(task) {
		inputs = make(map[string]string, len(row.JoinedInputs))
		for key, head := range row.JoinedInputs {
			if core.CompletionRevisionKey(key) {
				inputs[key] = head
			}
		}
	} else {
		var ready bool
		inputs, ready = p.joinInputs(row)
		if !ready {
			return nil, false
		}
	}
	for _, id := range p.AttestedInputs(task, position) {
		input, _ := p.TaskOf(id)
		head, ready := p.taskInputFacts(input).AttestedRevision(id == task)
		if !ready {
			return nil, false
		}
		inputs[id] = head
	}
	return inputs, true
}

const (
	headReadPrefix   = "head:"
	readInputsPrefix = "read:"
)

func HeadReadKey(task string) string { return headReadPrefix + task }

func ReadInputsKey(task string) string { return readInputsPrefix + task }

func ReadComparedKey(task string) string { return readInputsPrefix + task + ".compared" }

func ReadInputsDigest(inputs map[string]string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(ReadComparedValue(inputs))))
}

func ReadComparedValue(inputs map[string]string) string {
	encoded, _ := json.Marshal(inputs)
	return string(encoded)
}

func ReadCompared(joined map[string]string, task string) (map[string]string, bool) {
	digest, ok := joined[ReadInputsKey(task)]
	if !ok {
		return nil, false
	}
	if value, ok := joined[ReadComparedKey(task)]; ok {
		var inputs map[string]string
		if err := json.Unmarshal([]byte(value), &inputs); err == nil && ReadInputsDigest(inputs) == digest {
			return inputs, true
		}
	}
	found := make(map[string]string, len(joined))
	for key, head := range joined {
		if !strings.HasPrefix(key, headReadPrefix) && !strings.HasPrefix(key, readInputsPrefix) {
			found[key] = head
		}
	}
	if ReadInputsDigest(found) == digest {
		return found, true
	}
	return nil, false
}

func ReadAnswered(answer map[string]string, task string, compared map[string]string) map[string]string {
	joined := make(map[string]string, len(answer)+2)
	maps.Copy(joined, answer)
	joined[ReadInputsKey(task)] = ReadInputsDigest(compared)
	joined[ReadComparedKey(task)] = ReadComparedValue(compared)
	return joined
}

func (p *StoredPlan) ReadInputs(task string, evidence []Attestation) (map[string]string, bool) {
	inputs, ready := p.JoinInputs(task)
	if !ready {
		return nil, false
	}
	maps.Copy(inputs, p.NeededAttestationHeads(task, evidence))
	return inputs, true
}

func (p *StoredPlan) ReadStands(task PlanTask, evidence []Attestation) bool {
	inputs, ready := p.ReadInputs(task.Task, evidence)
	return ready && task.JoinedHead != "" && task.JoinedInputs[HeadReadKey(task.Task)] == task.JoinedHead &&
		task.JoinedInputs[ReadInputsKey(task.Task)] == ReadInputsDigest(inputs)
}

type Attestation struct {
	Issue           string
	Generation      uint64
	Task            string
	Attester        string
	TaskBlockID     string
	AttesterBlockID string
	Step            string
	Position        int
	Entry           int64
	Attempt         int
	SourceHead      string
	ReadHead        string
	Verdict         string
	Report          string
}

func (p *StoredPlan) NeededAttestationHeads(task string, evidence []Attestation) map[string]string {
	heads := map[string]string{}
	inputs := p.ImplementationInputs(task)
	for _, a := range evidence {
		if !slices.Contains(inputs, a.Task) || p.reads(a.Attester, task) {
			continue
		}
		input, ok := p.TaskOf(a.Task)
		if !ok || input.CarriedUnmerged() || p.RequiresMergedNeed(task, a.Task) || !p.CurrentAttestationPass(a, input.PassedHead) {
			continue
		}
		heads[fmt.Sprintf("attestation:%s:%s:%d", a.Task, a.Attester, a.Position)] = a.ReadHead
	}
	return heads
}

func (p *StoredPlan) reads(from, to string) bool {
	seen := map[string]bool{}
	var visit func(string) bool
	visit = func(id string) bool {
		if id == to {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		row, ok := p.TaskOf(id)
		return ok && slices.ContainsFunc(row.Needs, visit)
	}
	return visit(from)
}

func (s *Postgres) SetPassedHead(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string) error {
	if head == "" {
		return fmt.Errorf("record the passed head of task %s of %s: no commit", task, issue)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set passed_head = $4 where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task, head)
	if err != nil {
		return fmt.Errorf("record the passed head of task %s of %s: %w", task, issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the passed head of task %s of %s: the plan holds no such task", task, issue)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) SetJoinedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, inputs map[string]string) error {
	if inputs == nil {
		inputs = map[string]string{}
	}
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set joined_head = $4, joined_inputs = $5 where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task, head, encoded)
	if err != nil {
		return fmt.Errorf("record the joined heads of task %s of %s: %w", task, issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the joined heads of task %s of %s: the plan holds no such task", task, issue)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) AddSharedReturnReport(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, place int64, report string, version int, body string) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into shared_return_reports (issue, generation, task, rework_head, place, report, version, body)
		values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict do nothing`,
		issue, int64(generation), task, head, place, report, version, storetext.Text(body))
	if err != nil {
		return false, fmt.Errorf("keep shared return report for task %s of %s: %w", task, issue, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) SharedReturnReports(ctx context.Context, tx pgx.Tx, run StepRef, head string) ([]string, error) {
	rows, err := tx.Query(ctx, `select body from shared_return_reports
		where issue = $1 and generation = $2 and task = $3 and rework_head = $4 and place = $5 order by ordinal`,
		run.Issue(), int64(run.Generation()), run.Task().String(), head, int64(run.Position()))
	if err != nil {
		return nil, fmt.Errorf("read shared return reports for %s: %w", run.describe(), err)
	}
	result, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read shared return reports for %s: %w", run.describe(), err)
	}
	return result, nil
}

func (s *Postgres) PutAttestation(ctx context.Context, tx pgx.Tx, a Attestation) error {
	if a.SourceHead == "" || a.ReadHead == "" || a.Position < 1 || (a.Verdict != "pass" && a.Verdict != "fail" && a.Verdict != "read") {
		return fmt.Errorf("record attestation of task %s by %s: missing head, step or verdict", a.Task, a.Attester)
	}
	err := tx.QueryRow(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report,
			task_block_id, attester_block_id, step_id)
		select $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11, target.block_id, attester.block_id,
			coalesce((select r.record->>'id' from retained_runs r
				where r.issue = $1 and r.generation <= $2 and (r.task, r.kind, r.place, r.entry) = ($4,'step',$5,$6)
					and (r.block_id = attester.block_id or r.block_id = '' and r.entry > 0)
					and r.role = step.role and ($12 = '' or r.record->>'id' = $12)
				order by (r.block_id = attester.block_id) desc, r.generation desc, r.starts desc limit 1), '')
		from (values ($1::text, $2::bigint, $3::text, $4::text, $5::int)) as key(issue, generation, task, attester, position)
		left join plan_tasks target on (target.issue, target.generation, target.task) = (key.issue, key.generation, key.task)
		left join plan_tasks attester on (attester.issue, attester.generation, attester.task) = (key.issue, key.generation, key.attester)
		left join retained_roles step on (step.issue, step.generation, step.task, step.position) = (key.issue, key.generation, key.attester, key.position)
		on conflict (issue, generation, task, attester, position, task_block_id, attester_block_id) do update set entry = excluded.entry,
		attempt = excluded.attempt, source_head = excluded.source_head, read_head = excluded.read_head,
		verdict = excluded.verdict, report = excluded.report, step_id = excluded.step_id
		where (excluded.attempt, excluded.entry) >= (task_attestations.attempt, task_attestations.entry)
		returning task_block_id, attester_block_id, step_id`,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Report, a.Step).
		Scan(&a.TaskBlockID, &a.AttesterBlockID, &a.Step)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record attestation of task %s by %s step %d: %w", a.Task, a.Attester, a.Position, err)
	}
	noteRecordWrite(ctx)
	return s.queueAttestationRecord(ctx, tx, a)
}

func (s *Postgres) queueAttestationRecord(ctx context.Context, tx pgx.Tx, a Attestation) error {
	var due time.Time
	err := tx.QueryRow(ctx, `select now()`).Scan(&due)
	if err != nil {
		return fmt.Errorf("read the queue time of the attestation of %s: %w", a.Issue, err)
	}
	payload := AttestationRecord{
		Generation: a.Generation, Task: a.Task, Attester: a.Attester, Place: a.Position, Step: a.Step, Entry: a.Entry,
		TaskBlockID: a.TaskBlockID, AttesterBlockID: a.AttesterBlockID,
		Attempt: a.Attempt, SourceHead: a.SourceHead, ReadHead: a.ReadHead, Verdict: a.Verdict, Report: a.Report,
	}
	row, err := NewOutboxRow(a.Issue, payload, due.UTC())
	if err != nil {
		return fmt.Errorf("queue the attestation of task %s by %s step %d of %s: %w", a.Task, a.Attester, a.Position, a.Issue, err)
	}
	return s.Enqueue(ctx, tx, row)
}

const currentAttestationTasks = `
	join plan_tasks target on target.issue = a.issue and target.generation = a.generation
		and target.task = a.task and target.block_id = a.task_block_id
	join plan_tasks attester on attester.issue = a.issue and attester.generation = a.generation
		and attester.task = a.attester and attester.block_id = a.attester_block_id`

func (s *Postgres) bindLegacyAttestationBlocks(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	rows, err := tx.Query(ctx, `update task_attestations a
		set task_block_id = target.block_id, attester_block_id = attester.block_id
		from plan_tasks target, plan_tasks attester
		where a.issue = $1 and a.generation = $2
			and (target.issue, target.generation, target.task) = (a.issue, a.generation, a.task)
			and (attester.issue, attester.generation, attester.task) = (a.issue, a.generation, a.attester)
			and a.task_block_id in ('', target.block_id) and a.attester_block_id in ('', attester.block_id)
			and (a.task_block_id, a.attester_block_id) <> (target.block_id, attester.block_id)
		returning a.task, a.attester, a.position, a.entry, a.attempt, a.source_head, a.read_head, a.verdict, a.report,
			a.task_block_id, a.attester_block_id, a.step_id`, issue, int64(generation))
	if err != nil {
		return fmt.Errorf("bind the plan's legacy attestations: %w", err)
	}
	defer rows.Close()
	var publish []Attestation
	for rows.Next() {
		a, err := scanAttestation(rows, issue, generation)
		if err != nil {
			return fmt.Errorf("bind the plan's legacy attestations: %w", err)
		}
		if a.Step != "" {
			publish = append(publish, a)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("bind the plan's legacy attestations: %w", err)
	}
	rows.Close()
	for _, a := range publish {
		if err := s.queueAttestationRecord(ctx, tx, a); err != nil {
			return err
		}
	}
	return nil
}

func (s *Postgres) QueueOpenAttestations(ctx context.Context, tx pgx.Tx, project string) (int, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `select a.issue, a.generation, a.task, a.attester, a.position, a.entry, a.attempt,
			a.source_head, a.read_head, a.verdict, a.report, a.task_block_id, a.attester_block_id, a.step_id
		from task_attestations a join issues i on i.key = a.issue and i.generation = a.generation`+currentAttestationTasks+`
		where i.project = $1 and i.phase <> 'done' and a.step_id <> ''
			and not exists (select 1 from outbox o where o.kind = $2 and o.issue = a.issue
				and (o.payload->>'generation')::bigint = a.generation and o.payload->>'task' = a.task
				and o.payload->>'attester' = a.attester and (o.payload->>'place')::int = a.position
				and coalesce(o.payload->>'task_block_id', '') = a.task_block_id
				and coalesce(o.payload->>'attester_block_id', '') = a.attester_block_id)
		order by a.issue, a.generation, a.task, a.attester, a.position`, project, string(OutboxKindAttestationRecord))
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		var a Attestation
		var generation int64
		fields := [14]any{&a.Issue, &generation}
		err := row.Scan(a.appendScanFields(fields[:2])...)
		a.Generation = uint64(generation)
		return a, err
	})
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	for _, a := range open {
		if err := s.queueAttestationRecord(ctx, tx, a); err != nil {
			return 0, err
		}
	}
	return len(open), nil
}

func (s *Postgres) Attestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Attestation, error) {
	rows, err := tx.Query(ctx, `select a.task, a.attester, a.position, a.entry, a.attempt, a.source_head, a.read_head, a.verdict, a.report,
			a.task_block_id, a.attester_block_id, a.step_id from task_attestations a`+currentAttestationTasks+`
		where a.issue = $1 and a.generation = $2 order by a.task, a.attester, a.position`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read attestations of %s run %d: %w", issue, generation, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		return scanAttestation(row, issue, generation)
	})
}

func scanAttestation(row pgx.CollectableRow, issue string, generation uint64) (Attestation, error) {
	a := Attestation{Issue: issue, Generation: generation}
	var fields [12]any
	err := row.Scan(a.appendScanFields(fields[:0])...)
	return a, err
}

func (a *Attestation) appendScanFields(fields []any) []any {
	return append(fields, &a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict, &a.Report,
		&a.TaskBlockID, &a.AttesterBlockID, &a.Step)
}

func (s *Postgres) TaskAttestationReadQueued(ctx context.Context, tx pgx.Tx, issue string, read TaskAttestationRead) (bool, error) {
	var queued bool
	err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'task_attestation_read'
		and (payload->>'generation')::bigint = $2
		and payload->>'task' = $3 and (payload->>'attempt')::int = $4
		and (payload->>'attestationPosition')::int = $5 and coalesce((payload->>'attestationEntry')::bigint, 0) = $6)`,
		issue, int64(read.Generation), read.Task, read.Attempt, read.AttestationPosition, read.AttestationEntry).Scan(&queued)
	if err != nil {
		return false, fmt.Errorf("read whether the attestation read of task %s of %s is queued: %w", read.Task, issue, err)
	}
	return queued, nil
}
