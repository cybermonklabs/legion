package record

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// AttestingStep is plan.StepAttests at the step's stored type: sign-off must not depend on itself.
func AttestingStep(step PlanStep) bool {
	return plan.StepAttests(plan.Step{Role: step.Role, Key: step.AgentKey}, step.Type)
}

// ImplementationInputs resolves needs through tasks that do not implement. Each implementation
// task occurs once, in plan order. An implementing task's own review reads its own diff, not its
// upstream tasks' diffs.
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

// AttestedInputs is the work this step reads: its own implementation, once the task's last step
// of the type implementation (StepOfPlace of the retro) is behind it, or the resolved needs of a
// task with no implementation. A testing or review step before that step, such as a deployment's
// critic before the implementer, reads no implementation of its task yet, whose passed head the
// last implementation step records, so it attests nothing. The immutable run flag is the only
// mode selector.
func (p *StoredPlan) AttestedInputs(task string, position int) []string {
	if p == nil || !p.TaskAttestations {
		return nil
	}
	return p.plannedAttestedInputs(task, position)
}

func (p *StoredPlan) plannedAttestedInputs(task string, position int) []string {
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
	return p.ImplementationInputs(task)
}

// CurrentAttestationPass reports whether a still applies to its input at passedHead.
func (p *StoredPlan) CurrentAttestationPass(a Attestation, passedHead string) bool {
	return core.CurrentAttestationPass(a.Verdict, a.SourceHead, passedHead, a.Task, func() []string {
		return p.plannedAttestedInputs(a.Attester, a.Position)
	})
}

// PlanAttesters is, for each task of p, the steps whose attested inputs hold it (AttestedInputs,
// the engine's own rule, asked of each step of each task), each its task and place, in the plan's
// order of tasks and steps: what Dispatch's check of a pull request requires attested of the task
// (PlanRecordTask.Attesters). Every task of p is a key, so a task no step attests has [] (none
// required), which is every task of a run whose task attestations are off. A nil plan answers nil.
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

// workInputs resolves the direct needs and the implementation inputs behind them.
func (p *StoredPlan) workInputs(task string) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	inputs := make(map[string]string, len(row.Needs))
	for _, id := range slices.Concat(row.Needs, p.ImplementationInputs(task)) {
		need, ok := p.TaskOf(id)
		if !ok || !need.State.StepsPassed() || need.PassedHead == "" {
			return nil, false
		}
		inputs[id] = need.PassedHead
		if slices.Contains(row.Needs, id) && need.JoinedHead != "" && need.JoinedHead != need.PassedHead {
			inputs["work:"+id] = need.JoinedHead
		}
	}
	return inputs, true
}

// GateJoinPrefix reserves the captured inputs of a deficient-read rejoin.
const GateJoinPrefix = "gate-join:"

// GateJoinHead records the task head from which the rejoin was last attempted.
const GateJoinHead = GateJoinPrefix + "@head"

// GateJoinGeneration prevents an earlier generation's snapshot suppressing a fresh rejoin.
const GateJoinGeneration = GateJoinPrefix + "@generation"

// GateJoinGenerationMatches says whether a captured join belongs to generation.
func GateJoinGenerationMatches(joined map[string]string, generation uint64) bool {
	_, capturedGeneration, present := gateSnapshotHeader(joined)
	return present && uint64(capturedGeneration) == generation
}

// GateNeedPrefix identifies the heads the captured join must merge.
const GateNeedPrefix = "gate-need:"

// GateSnapshot is the record's decoded gate rejoin. Compared and Needed are keyed by input.
type GateSnapshot struct {
	Present    bool
	Head       string
	Generation int64
	Compared   map[string]string
	Needed     map[string]string
}

func gateSnapshotHeader(joined map[string]string) (string, int64, bool) {
	head, present := joined[GateJoinHead]
	text, hasGeneration := joined[GateJoinGeneration]
	gen, err := strconv.ParseInt(text, 10, 64)
	if !present || !hasGeneration || err != nil || gen < 0 || strconv.FormatInt(gen, 10) != text {
		return "", 0, false
	}
	// Unknown @ keys are malformed here, including task IDs accepted by older plan readers.
	for key, value := range joined {
		if input, captured := strings.CutPrefix(key, GateJoinPrefix); captured &&
			(input == "" || strings.HasPrefix(input, "@") && key != GateJoinHead && key != GateJoinGeneration) {
			return "", 0, false
		}
		if input, needed := strings.CutPrefix(key, GateNeedPrefix); needed {
			compared, ok := joined[GateJoinPrefix+input]
			if !strings.HasPrefix(input, "attestation:") || !ok || compared != value {
				return "", 0, false
			}
		}
	}
	return head, gen, true
}

// SplitGateSnapshot separates ordinary coverage from the captured gate rejoin. A malformed
// capture is absent; its reserved markers are not coverage.
func SplitGateSnapshot(joined map[string]string) (map[string]string, GateSnapshot) {
	coverage := make(map[string]string, len(joined))
	head, generation, present := gateSnapshotHeader(joined)
	var snapshot GateSnapshot
	if present {
		snapshot = GateSnapshot{Present: true, Head: head, Generation: generation,
			Compared: map[string]string{}, Needed: map[string]string{}}
	}
	for key, value := range joined {
		switch {
		case key == GateJoinHead || key == GateJoinGeneration:
		case strings.HasPrefix(key, GateJoinPrefix):
			if present {
				snapshot.Compared[strings.TrimPrefix(key, GateJoinPrefix)] = value
			}
		case strings.HasPrefix(key, GateNeedPrefix):
			if present {
				snapshot.Needed[strings.TrimPrefix(key, GateNeedPrefix)] = value
			}
		default:
			coverage[key] = value
		}
	}
	return coverage, snapshot
}

// PutGateSnapshot replaces reserved markers while leaving coverage unchanged.
func PutGateSnapshot(joined map[string]string, snapshot GateSnapshot) map[string]string {
	out := maps.Clone(joined)
	if out == nil {
		out = map[string]string{}
	}
	for key := range out {
		if strings.HasPrefix(key, GateJoinPrefix) || strings.HasPrefix(key, GateNeedPrefix) {
			delete(out, key)
		}
	}
	if snapshot.Present {
		out[GateJoinHead] = snapshot.Head
		out[GateJoinGeneration] = strconv.FormatInt(snapshot.Generation, 10)
		for key, head := range snapshot.Compared {
			out[GateJoinPrefix+key] = head
		}
		for key, head := range snapshot.Needed {
			out[GateNeedPrefix+key] = head
		}
	}
	return out
}

// MoveGateSnapshotHead retains a captured rejoin when its join advances the task's head.
func MoveGateSnapshotHead(joined map[string]string, head string) {
	if _, _, present := gateSnapshotHeader(joined); present {
		joined[GateJoinHead] = head
	}
}

// GateJoinHeads is the immutable attestation work the captured join can merge.
func GateJoinHeads(joined map[string]string) map[string]string {
	if _, _, present := gateSnapshotHeader(joined); !present {
		return nil
	}
	var heads map[string]string
	for key, head := range joined {
		if input, needed := strings.CutPrefix(key, GateNeedPrefix); needed && commitid.Valid(head) {
			if heads == nil {
				heads = make(map[string]string)
			}
			heads[input] = head
		}
	}
	return heads
}

// JoinInputs adds the attestation heads captured for a deficient-read rejoin.
func (p *StoredPlan) JoinInputs(task string) (map[string]string, bool) {
	inputs, ready := p.workInputs(task)
	if !ready {
		return nil, false
	}
	row, _ := p.TaskOf(task)
	if _, _, present := gateSnapshotHeader(row.JoinedInputs); present {
		for key, head := range row.JoinedInputs {
			if input, needed := strings.CutPrefix(key, GateNeedPrefix); needed {
				inputs[input] = head
			}
		}
	}
	return inputs, true
}

// GateJoinSnapshot reads a rejoin's captured inputs and its task head.
func GateJoinSnapshot(joined map[string]string) (map[string]string, string, bool) {
	head, _, present := gateSnapshotHeader(joined)
	if !present {
		return nil, "", false
	}
	inputs := map[string]string{}
	for key, value := range joined {
		if key != GateJoinHead && key != GateJoinGeneration && strings.HasPrefix(key, GateJoinPrefix) {
			inputs[strings.TrimPrefix(key, GateJoinPrefix)] = value
		}
	}
	return inputs, head, true
}

// SetGateJoinSnapshot replaces the captured inputs without changing coverage.
func SetGateJoinSnapshot(joined, inputs map[string]string, head string, generation uint64) map[string]string {
	out := maps.Clone(joined)
	if out == nil {
		out = map[string]string{}
	}
	for key := range out {
		if strings.HasPrefix(key, GateJoinPrefix) || strings.HasPrefix(key, GateNeedPrefix) {
			delete(out, key)
		}
	}
	out[GateJoinHead] = head
	out[GateJoinGeneration] = strconv.FormatUint(generation, 10)
	for key, value := range inputs {
		out[GateJoinPrefix+key] = value
		if strings.HasPrefix(key, "attestation:") {
			out[GateNeedPrefix+key] = value
		}
	}
	return out
}

// CopyGateJoinSnapshot retains the captured inputs when coverage is replaced.
func CopyGateJoinSnapshot(dst, src map[string]string) {
	if _, _, present := gateSnapshotHeader(src); !present {
		return
	}
	for key, value := range src {
		if strings.HasPrefix(key, GateJoinPrefix) || strings.HasPrefix(key, GateNeedPrefix) {
			dst[key] = value
		}
	}
}

// CompletionInputs keeps an implementing task's own work independent of later upstream
// repairs. Its active steps read its joined inputs: the snapshot that started that work, until
// an ancestry read of its passed head replaces them with the inputs that head was found to
// contain. A task that only attests must instead read the latest passed implementation inputs.
func (p *StoredPlan) CompletionInputs(task string, position int) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	var inputs map[string]string
	if p.Implements(task) {
		inputs = maps.Clone(row.JoinedInputs)
		if inputs == nil {
			inputs = map[string]string{}
		}
		for key := range inputs {
			if strings.HasPrefix(key, "attestation:") || strings.HasPrefix(key, headReadPrefix) ||
				strings.HasPrefix(key, readInputsPrefix) || strings.HasPrefix(key, GateJoinPrefix) || strings.HasPrefix(key, GateNeedPrefix) {
				delete(inputs, key)
			}
		}
	} else {
		var ready bool
		inputs, ready = p.workInputs(task)
		if !ready {
			return nil, false
		}
	}
	for _, id := range p.AttestedInputs(task, position) {
		input, _ := p.TaskOf(id)
		if input.PassedHead == "" || id != task && !input.State.StepsPassed() {
			return nil, false
		}
		inputs[id] = input.PassedHead
	}
	return inputs, true
}

const (
	headReadPrefix   = "head:"
	readInputsPrefix = "read:"
)

// HeadReadKey is the key of a task's joined inputs whose value is the head an ancestry read of the
// task's own head covered. Only that read writes it, so where it names the joined head, the joined
// inputs are that read's answer.
func HeadReadKey(task string) string { return headReadPrefix + task }

// ReadInputsKey is the key of a task's joined inputs whose value names, as ReadInputsDigest, the
// inputs that read compared. A read answers for those inputs alone: an input it never compared,
// one a later pass or attestation added, is unanswered rather than missing.
func ReadInputsKey(task string) string { return readInputsPrefix + task }

// ReadComparedKey is the key of a task's joined inputs whose value is the inputs the read named by
// ReadInputsKey compared, as ReadComparedValue encodes them, so the loader can name them whatever
// the inputs are when it loads (ReadCompared). It holds the read's prefix and a dot, which no task's
// slug holds, so it is the read key of no task, and every reader of joined inputs that leaves out
// the read's keys by that prefix (CompletionInputs, and a daemon that reads only the digest) leaves
// it out too.
func ReadComparedKey(task string) string { return readInputsPrefix + task + ".compared" }

// ReadInputsDigest names a read's compared inputs, the expected inputs of its task at its head, so
// the engine that keeps the read's answer and the outbox that makes the read agree on whether a
// standing read answers for the inputs the task needs now.
func ReadInputsDigest(inputs map[string]string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(ReadComparedValue(inputs))))
}

// ReadComparedValue is a read's compared inputs as ReadComparedKey holds them: their JSON, whose
// sha256 is their digest (ReadInputsDigest).
func ReadComparedValue(inputs map[string]string) string {
	// A map of strings always encodes, with its keys sorted, so equal inputs give one value.
	encoded, _ := json.Marshal(inputs)
	return string(encoded)
}

// ReadCompared is the inputs the read of task's own head that joined holds compared, known only
// where their digest is the read's (ReadInputsKey). A read with compared inputs beside its digest
// names them (ReadComparedKey). A digest-only read, whose answer holds the inputs the read found
// beside its own head and the digest, excludes own-head, read and gate snapshot keys. If the
// remaining inputs match the digest, the read found every input it compared and those are
// exactly the inputs it compared. A set whose digest differs names none.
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
		if !strings.HasPrefix(key, headReadPrefix) && !strings.HasPrefix(key, readInputsPrefix) &&
			!strings.HasPrefix(key, GateJoinPrefix) && !strings.HasPrefix(key, GateNeedPrefix) {
			found[key] = head
		}
	}
	if ReadInputsDigest(found) == digest {
		return found, true
	}
	return nil, false
}

// ReadAnswered is the joined inputs the engine writes for the answer of task's own-head read: the
// answer's inputs, with beside them the digest of the inputs the read compared (ReadInputsKey) and
// those inputs themselves (ReadComparedKey). The Lean copy's answeredTask (Fact.lean) writes the same
// keys, which leancopy's TestReadAnswerAgreesWithTheCopy checks.
func ReadAnswered(answer map[string]string, task string, compared map[string]string) map[string]string {
	joined := make(map[string]string, len(answer)+2)
	maps.Copy(joined, answer)
	joined[ReadInputsKey(task)] = ReadInputsDigest(compared)
	joined[ReadComparedKey(task)] = ReadComparedValue(compared)
	return joined
}

// ReadInputs is what an ancestry read of task's own head compares with it: its current work
// inputs and the heads at which its inputs were attested (NeededAttestationHeads). It is not
// ready while an input is running.
func (p *StoredPlan) ReadInputs(task string, evidence []Attestation) (map[string]string, bool) {
	inputs, ready := p.workInputs(task)
	if !ready {
		return nil, false
	}
	maps.Copy(inputs, p.NeededAttestationHeads(task, evidence))
	return inputs, true
}

// ReadStands is whether an ancestry read of task's own current head stands for the inputs task
// needs now: the read covered the joined head (HeadReadKey), and compared ReadInputs as they are
// (ReadInputsKey). Only that read says which inputs the head contains: a pass carries its join's
// inputs to its new head unread, and a merge at that head proves where the branch stood, not what
// it holds. An input added after the read, by a later pass of an input or a later attestation, is
// one it never compared.
func (p *StoredPlan) ReadStands(task PlanTask, evidence []Attestation) bool {
	inputs, ready := p.ReadInputs(task.Task, evidence)
	return ready && task.JoinedHead != "" && task.JoinedInputs[HeadReadKey(task.Task)] == task.JoinedHead &&
		task.JoinedInputs[ReadInputsKey(task.Task)] == ReadInputsDigest(inputs)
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

// NeededAttestationHeads is the heads at which task's inputs were attested, beside their
// implementation SHAs: the heads a read of task's own head compares besides its join's inputs
// (ReadInputs). The workflow core holds a task that implements or merges to them (core/workflow
// containsAttestationHeads); a task that does neither is not held to them, as the first task that
// implements or merges after it is held to each of them. Only steps that attest the input in the
// current plan and do not read task count: task's own steps and steps of tasks that need task
// directly or through another task read its head, so its head can never hold theirs.
func (p *StoredPlan) NeededAttestationHeads(task string, evidence []Attestation) map[string]string {
	heads := map[string]string{}
	inputs := p.ImplementationInputs(task)
	for _, a := range evidence {
		if !slices.Contains(inputs, a.Task) || p.reads(a.Attester, task) {
			continue
		}
		input, ok := p.TaskOf(a.Task)
		if !ok || !p.CurrentAttestationPass(a, input.PassedHead) {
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

// PutAttestation writes one attestation into task_attestations, replacing the row of its key only
// with an attempt and entry not below the row's, and queues its write onto Dispatch
// (AttestationRecord) in tx where the row changed, so Dispatch holds what the daemon holds.
func (s *Postgres) PutAttestation(ctx context.Context, tx pgx.Tx, a Attestation) error {
	if a.SourceHead == "" || a.ReadHead == "" || a.Position < 1 || (a.Verdict != "pass" && a.Verdict != "fail" && a.Verdict != "read") {
		return fmt.Errorf("record attestation of task %s by %s: missing head, step or verdict", a.Task, a.Attester)
	}
	tag, err := tx.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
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
	if tag.RowsAffected() == 0 {
		return nil
	}
	return s.queueAttestationRecord(ctx, tx, a)
}

// queueAttestationRecord queues the write of attestation a onto Dispatch in tx (AttestationRecord),
// due at tx's own time, naming the attesting run's step record: the run of a's attester at its
// place whose start raised a's entry, the record its start kept (step_starts.record), of a's
// generation or the latest earlier one that holds such a run. A carried attestation (CarryPlan) is
// of a generation its run was not started in, so the earlier generations are read too, the latest
// first; entry numbers count per issue and role, so the run of another role at the same place in
// another generation could hold the same entry, and the latest generation's run wins over it. A
// row for which no such run is found names no step ("") and is queued all the same: its
// publication ends it with the line that says Dispatch does not hold that attestation
// (internal/daemon's publishAttestationRecord), rather than the attester's completion failing on
// a record of history.
func (s *Postgres) queueAttestationRecord(ctx context.Context, tx pgx.Tx, a Attestation) error {
	var due time.Time
	var step string
	err := tx.QueryRow(ctx, `select now(), coalesce((select record->>'id' from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4 and entry = $5 and generation <= $6
		order by generation desc, starts desc limit 1), '')`, a.Issue, a.Attester, PlaceStep, a.Position, a.Entry, int64(a.Generation)).Scan(&due, &step)
	if err != nil {
		return fmt.Errorf("read the run of the attestation of task %s by %s step %d of %s: %w", a.Task, a.Attester, a.Position, a.Issue, err)
	}
	payload := AttestationRecord{
		Generation: a.Generation, Task: a.Task, Attester: a.Attester, Place: a.Position, Step: step, Entry: a.Entry,
		Attempt: a.Attempt, SourceHead: a.SourceHead, ReadHead: a.ReadHead, Verdict: a.Verdict, Report: a.Report,
	}
	row, err := NewOutboxRow(a.Issue, payload, due.UTC())
	if err != nil {
		return fmt.Errorf("queue the attestation of task %s by %s step %d of %s: %w", a.Task, a.Attester, a.Position, a.Issue, err)
	}
	return s.Enqueue(ctx, tx, row)
}

// QueueOpenAttestations queues the write onto Dispatch (queueAttestationRecord) of each attestation
// an open issue of project holds at its current generation, an issue whose phase is not done, that
// no queued attestation_record row of the same key already writes, and answers how many it queued.
// The boot runs it (workflowRuntime.openUncountedRuns): an earlier release wrote task_attestations
// and queued no record, and this release queues one only on a change of a row (PutAttestation) or
// a carry (CarryPlan), so without it such an attestation would reach Dispatch only when its step
// ran again. A key whose row is still queued gets nothing more: that row goes out before any later
// one of the key (outboxInOrder). A key whose rows have gone is queued again at each boot, which
// Dispatch takes as the fact it holds and appends nothing for.
func (s *Postgres) QueueOpenAttestations(ctx context.Context, tx pgx.Tx, project string) (int, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `select a.issue, a.generation, a.task, a.attester, a.position, a.entry, a.attempt,
			a.source_head, a.read_head, a.verdict, a.report
		from task_attestations a join issues i on i.key = a.issue and i.generation = a.generation
		where i.project = $1 and i.phase <> 'done'
			and not exists (select 1 from outbox o where o.kind = $2 and o.issue = a.issue
				and (o.payload->>'generation')::bigint = a.generation and o.payload->>'task' = a.task
				and o.payload->>'attester' = a.attester and (o.payload->>'place')::int = a.position)
		order by a.issue, a.generation, a.task, a.attester, a.position`, project, string(OutboxKindAttestationRecord))
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		var a Attestation
		var generation int64
		err := row.Scan(&a.Issue, &generation, &a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict, &a.Report)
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
