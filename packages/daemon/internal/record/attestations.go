package record

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// AttestingStep excludes the owner's acceptance: sign-off must not depend on itself. It is the
// plan's one rule of a step that attests (plan.AttestingStep), read of a stored step.
func AttestingStep(step PlanStep) bool {
	return plan.AttestingStep(plan.Step{Role: step.Role, Key: step.AgentKey}, step.Type)
}

// NeedsOf is the tasks task needs, as its row stores them (PlanTask.Needs), and none for a task p
// does not hold: with Implements, p as the plan's rule of what a step attests reads it
// (plan.Needing).
func (p *StoredPlan) NeedsOf(task string) []string {
	row, _ := p.TaskOf(task)
	return row.Needs
}

// ImplementationInputs resolves needs through tasks that do not implement
// (plan.ImplementationsReached). Each implementation task occurs once, in plan order. An
// implementing task's own review reads its own diff, not its upstream tasks' diffs.
func (p *StoredPlan) ImplementationInputs(task string) []string {
	if p == nil {
		return nil
	}
	inputs := plan.ImplementationsReached(p, p.NeedsOf(task))
	var result []string
	for _, row := range p.Tasks {
		if inputs[row.Task] {
			result = append(result, row.Task)
		}
	}
	return result
}

// buildsOnImplementations follows R24's builds-on rule through every need, in plan order.
// Stored plans hold no parts: the validator refuses them.
func (p *StoredPlan) buildsOnImplementations(task string) []string {
	if p == nil {
		return nil
	}
	visited := map[string]bool{task: true}
	stack := slices.Clone(p.NeedsOf(task))
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if visited[id] {
			continue
		}
		visited[id] = true
		stack = append(stack, p.NeedsOf(id)...)
	}
	var result []string
	for _, row := range p.Tasks {
		if row.Task != task && visited[row.Task] && p.Implements(row.Task) {
			result = append(result, row.Task)
		}
	}
	return result
}

// AttestedInputs is the work this step reads: its own implementation, or the resolved needs
// of a task with no implementation, as the plan's one rule of what a step attests gives them
// (plan.Attested). The immutable run flag is the only mode selector. A task with no implementation
// whose block names `attests` (PlanTask.Attests) attests those of its resolved needs that the
// tasks it names stand for: a named task that implements stands for itself, and one that does not
// for the implementation inputs its own needs resolve to. The answer keeps the plan's order of its
// resolved needs. A block that names none attests every resolved need. Only what the step attests
// narrows: its joins, its read of each needed head and the co-read of other attesters read the
// whole of ImplementationInputs.
func (p *StoredPlan) AttestedInputs(task string, position int) []string {
	if p == nil || !p.TaskAttestations {
		return nil
	}
	step, ok := StepAt(p.Steps[task], TaskPlace{Kind: PlaceStep, Position: position})
	if !ok || !AttestingStep(step) {
		return nil
	}
	row, _ := p.TaskOf(task)
	attested := plan.Attested(p, task, row.Attests)
	// A task attests itself exactly where it implements: no task that does not implement is among
	// what needs resolve to.
	if attested[task] {
		return []string{task}
	}
	var result []string
	for _, input := range p.Tasks {
		if attested[input.Task] {
			result = append(result, input.Task)
		}
	}
	return result
}

// PassedOwnSteps says whether row, a task of p, passed its own steps, whether or not it is attested
// (R24: a task that needs an implementation task starts when that task passed its own steps, before
// it is attested). Its state says so (TaskState.StepsPassed), or, on a run that selects task
// attestation, it implements and its last step passed while a later commit of its work made the
// pass of one of its steps stale: it stands again at that step, which runs again (RerunsStale), or
// waits at its last step's gate (StepWaitAttestation), where the settle runs that step or passes the
// last step again (workflow's settleAttestations). A task that implements waits at that gate only
// once its last step passed, since no step of it returns an input. Such a task stands at the heads
// its last step passed at (PassedHead, JoinedHead), which a task that needs it joins and reads; it is
// not passed, so it is not done and does not merge before each stale step passed again (workflow's
// attesterCovered reads its state). A task that implements none passes by its state alone: its later
// steps' commits change the work its dependents take (R26).
func (p *StoredPlan) PassedOwnSteps(row PlanTask) bool {
	if row.State.StepsPassed() {
		return true
	}
	if p == nil || !p.TaskAttestations || !p.Implements(row.Task) {
		return false
	}
	last := TaskPlace{Kind: PlaceStep, Position: len(p.Steps[row.Task])}
	return row.RerunsStale || row.State == TaskRunning && row.StepWait == StepWaitAttestation && row.Place == last
}

// JoinInputs snapshots both the direct needs and the implementation inputs carried through
// non-implementing needs. Empty heads are not usable join inputs, and nor is a need that has not
// passed its own steps (PassedOwnSteps).
func (p *StoredPlan) JoinInputs(task string) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	inputs := make(map[string]string, len(row.Needs))
	for _, id := range slices.Concat(row.Needs, p.ImplementationInputs(task)) {
		need, ok := p.TaskOf(id)
		if !ok || !p.PassedOwnSteps(need) || need.PassedHead == "" {
			return nil, false
		}
		inputs[id] = need.PassedHead
		if slices.Contains(row.Needs, id) && need.JoinedHead != "" && need.JoinedHead != need.PassedHead {
			inputs["work:"+id] = need.JoinedHead
		}
	}
	return inputs, true
}

// CompletionInputs keeps an implementing task's own work independent of later upstream
// repairs. Its active steps read the input snapshot that started that work. Its own step reads
// that work at the head OwnReadOf selects, and its report names that head (R24): before any
// implementation step, the head branch preparation recorded (JoinedHead); between two of its
// implementation steps, in the step's place, the head of the implementation step before it
// (EarlierHead, over rows, the issue's phases rows as the caller read them); and PassedHead
// otherwise, a run again for a stale pass after the task's last step passed among them. The read
// of an empty selected head is not ready, and no other head stands in for it.
// A task that only attests reads its inputs at the heads its last join read (JoinedInputs), as its
// report is of the head it read (R24): a report of an input that another report returned since, or
// that passed again at a new head, is taken at that read, where a pass covers that read alone
// (workflow's attesterCovered reads it against the input's PassedHead) and the step reads again on
// what changed (workflow's rejoinAttester). It reads them under the keys JoinInputs gives them: each
// input's implementation head, and the work of a need (work:<id>) only where that work stood at
// another head than the need's implementation, so a snapshot that names the work at the
// implementation's own head reads as the one key JoinInputs gives there. Before its first join it
// reads its inputs as they stand (JoinInputs).
func (p *StoredPlan) CompletionInputs(task string, position int, rows []PhaseRow) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	inputs := maps.Clone(row.JoinedInputs)
	if inputs == nil {
		inputs = map[string]string{}
	}
	for key := range inputs {
		if strings.HasPrefix(key, "attestation:") || strings.HasPrefix(key, "head:") {
			delete(inputs, key)
		}
	}
	joined := !p.Implements(task) && len(inputs) > 0
	if joined {
		for key, head := range inputs {
			if id, work := strings.CutPrefix(key, "work:"); work && head == inputs[id] {
				delete(inputs, key)
			}
		}
	}
	if !p.Implements(task) && !joined {
		var ready bool
		if inputs, ready = p.JoinInputs(task); !ready {
			return nil, false
		}
	}
	for _, id := range p.AttestedInputs(task, position) {
		if read := inputs[id]; joined && read != "" {
			continue
		}
		if id == task {
			var head string
			switch read, earlier := p.OwnReadOf(task, position, row.RerunsStale); read {
			case OwnReadPrepared:
				head = row.JoinedHead
			case OwnReadEarlier:
				head = EarlierHead(rows, task, earlier)
			default:
				head = row.PassedHead
			}
			if head == "" {
				return nil, false
			}
			inputs[id] = head
			continue
		}
		input, _ := p.TaskOf(id)
		if input.PassedHead == "" || !p.PassedOwnSteps(input) {
			return nil, false
		}
		inputs[id] = input.PassedHead
	}
	return inputs, true
}

// OwnRead is a head selector: the head at which a step that attests its own task reads that
// task's work (OwnReadOf).
type OwnRead int

const (
	// OwnReadPassed selects the task's PassedHead.
	OwnReadPassed OwnRead = iota
	// OwnReadPrepared selects the task's JoinedHead as branch preparation recorded it.
	OwnReadPrepared
	// OwnReadEarlier selects the commit of the implementation step before the step (EarlierHead).
	OwnReadEarlier
)

// OwnReadOf is the one order in which the step at position of task selects the head of task's own
// work it reads (R24): a run again for a stale pass (rerun, PlanTask.RerunsStale) reads PassedHead;
// in its place, a step before any implementation step (BeforeImplementation) reads the prepared
// head, a step between two (EarlierImplementation) the head of the implementation step before it,
// which it returns for EarlierHead, and any other step PassedHead. CompletionInputs and workflow's
// sourceHead pass the task's mark; workflow's readsEarlierHead passes false, as a pass that a run in
// the step's place gave may name an earlier head whatever the mark says now.
func (p *StoredPlan) OwnReadOf(task string, position int, rerun bool) (OwnRead, PlanStep) {
	if rerun {
		return OwnReadPassed, PlanStep{}
	}
	if p.BeforeImplementation(task, position) {
		return OwnReadPrepared, PlanStep{}
	}
	if earlier, ok := p.EarlierImplementation(task, position); ok {
		return OwnReadEarlier, earlier
	}
	return OwnReadPassed, PlanStep{}
}

// BeforeImplementation says that this attesting step reads its own task before any
// implementation step of that task. Its read in its place is the head branch preparation
// recorded, not the report's; a run again, once implementation passed, reads PassedHead
// (OwnReadOf).
func (p *StoredPlan) BeforeImplementation(task string, position int) bool {
	if p == nil {
		return false
	}
	steps := p.Steps[task]
	step, ok := StepAt(steps, TaskPlace{Kind: PlaceStep, Position: position})
	if !ok || !AttestingStep(step) {
		return false
	}
	for _, own := range steps {
		if own.Type == plan.TypeImplementation {
			return position < own.Position
		}
	}
	return false
}

// EarlierImplementation must agree with workflow.Walk.returnTarget for a step between
// implementation steps: the attester must read the head of the step its failure returns to.
func (p *StoredPlan) EarlierImplementation(task string, position int) (PlanStep, bool) {
	if p == nil {
		return PlanStep{}, false
	}
	steps := p.Steps[task]
	last, ok := StepOfPlace(steps, TaskPlace{Kind: PlaceRetro})
	if !ok || position >= last.Position {
		return PlanStep{}, false
	}
	for i := position - 2; i >= 0; i-- {
		if steps[i].Type == plan.TypeImplementation {
			return steps[i], true
		}
	}
	return PlanStep{}, false
}

// EarlierHead is the commit that earlier, the implementation step of task that OwnReadOf selected
// for a step between two of task's implementation steps, reported at its pass: its own row among
// rows, the issue's phases rows, keeps it (PhaseRow.HandoffCommit of StepRowOf) until that step runs
// again and its entry clears it. It is "" where that row holds none, as for a step of the type
// implementation that passes with no commit, and where rows hold no row of that step. The task's
// next implementation commit makes a pass of that head stale (R24).
func EarlierHead(rows []PhaseRow, task string, earlier PlanStep) string {
	reported, found := StepRowOf(rows, PlaceRole(PlaceStep, earlier), task, earlier.Position)
	if found != RowOfTheStep {
		return ""
	}
	return reported.HandoffCommit
}

// Attestation is the independent evidence of one step about one implementation input. "read"
// is a reviewer's completed read, not an approval. Only the round's approval changes it to pass.
// A new entry or join attempt supersedes that step's earlier report, not another input's report.
type Attestation struct {
	Issue      string
	Generation uint64
	Task       string
	Attester   string
	Position   int
	Entry      int64
	Attempt    int
	SourceHead string
	ReadHead   string
	Verdict    string
	Report     string
}

// NeededAttestationHeads is the second ancestry fence: the needing task's own head must hold
// the heads at which every implementing task it builds on was attested, not merely their
// implementation SHAs. Only an attester that does not read task counts: task's own step, and a
// task that needs task directly or through another task, read task's head itself, so task's head
// can never hold theirs.
// Two tasks that implement nothing and independently attest the same input do not take each
// other's read heads: that would create reciprocal ancestry obligations. Such a task takes
// another attesting task's head only when it needs that task, directly or through other tasks.
// An implementing dependent still takes every required attestation head beside its own work.
func (p *StoredPlan) NeededAttestationHeads(task string, evidence []Attestation) map[string]string {
	heads := map[string]string{}
	inputs := p.buildsOnImplementations(task)
	for _, a := range evidence {
		if !slices.Contains(inputs, a.Task) || a.Verdict != "pass" || p.reads(a.Attester, task) {
			continue
		}
		if !p.Implements(task) && !p.Implements(a.Attester) && !p.reads(task, a.Attester) {
			continue
		}
		input, ok := p.TaskOf(a.Task)
		if !ok || input.PassedHead != a.SourceHead {
			continue
		}
		heads[fmt.Sprintf("attestation:%s:%s:%d", a.Task, a.Attester, a.Position)] = a.ReadHead
	}
	return heads
}

// reads is whether task from reads the head of task to: from is to, or from needs to directly or
// through another task.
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

// SetPassedHead records the implementation pass before a phase-row clear can erase its SHA.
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

// SetJoinedHeads records a trusted join or coverage at the frozen last-own-pass head, never request metadata.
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

// MarkRerunsStale marks task as standing at an attesting step that runs again once
// its last step passed, for a stale pass or an own failure with no earlier
// implementation step. Its move put it at that step; a task at no step is refused.
// The next move (MoveTask) or stop (StopTask) ends the mark.
func (s *Postgres) MarkRerunsStale(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set reruns_stale = true
		where issue = $1 and generation = $2 and task = $3 and running_kind = 'step'`, issue, int64(generation), task)
	if err != nil {
		return fmt.Errorf("mark the stale rerun of task %s of %s: %w", task, issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark the stale rerun of task %s of %s: the plan holds no such task at a step", task, issue)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) PutAttestation(ctx context.Context, tx pgx.Tx, a Attestation) error {
	if a.SourceHead == "" || a.ReadHead == "" || a.Position < 1 || (a.Verdict != "pass" && a.Verdict != "fail" && a.Verdict != "read") {
		return fmt.Errorf("record attestation of task %s by %s: missing head, step or verdict", a.Task, a.Attester)
	}
	_, err := tx.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		on conflict (issue, generation, task, attester, position) do update set entry = excluded.entry,
		attempt = excluded.attempt, source_head = excluded.source_head, read_head = excluded.read_head,
		verdict = excluded.verdict, report = excluded.report
		where (excluded.attempt, excluded.entry) >= (task_attestations.attempt, task_attestations.entry)`,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Report)
	if err != nil {
		return fmt.Errorf("record attestation of task %s by %s step %d: %w", a.Task, a.Attester, a.Position, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) Attestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Attestation, error) {
	rows, err := tx.Query(ctx, `select task, attester, position, entry, attempt, source_head, read_head, verdict, report
		from task_attestations where issue = $1 and generation = $2 order by task, attester, position`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read attestations of %s run %d: %w", issue, generation, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		a := Attestation{Issue: issue, Generation: generation}
		err := row.Scan(&a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict, &a.Report)
		return a, err
	})
}

func (s *Postgres) TaskAttestationReadQueued(ctx context.Context, tx pgx.Tx, issue string, read TaskBranch) (bool, error) {
	var queued bool
	err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'task_branch'
		and payload->>'readAttestations' = 'true' and (payload->>'generation')::bigint = $2
		and payload->>'task' = $3 and (payload->>'attempt')::int = $4
		and (payload->>'attestationPosition')::int = $5 and coalesce((payload->>'attestationEntry')::bigint, 0) = $6)`,
		issue, int64(read.Generation), read.Task, read.Attempt, read.AttestationPosition, read.AttestationEntry).Scan(&queued)
	if err != nil {
		return false, fmt.Errorf("read whether the attestation read of task %s of %s is queued: %w", read.Task, issue, err)
	}
	return queued, nil
}
