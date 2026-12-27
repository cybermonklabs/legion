package record

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// AttestingStep excludes the owner's acceptance: sign-off must not depend on itself.
func AttestingStep(step PlanStep) bool {
	return step.Role != "acceptance" && !step.PlanAgent().Owner() && (step.Type == plan.TypeTesting || step.Type == plan.TypeReview)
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
	if row, ok := p.TaskOf(task); ok && !row.PullRequest.IsZero() {
		return []string{task}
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

// JoinInputs snapshots both the direct needs and the implementation inputs carried through
// non-implementing needs. Empty heads are not usable join inputs.
func (p *StoredPlan) JoinInputs(task string) (map[string]string, bool) {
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

// CompletionInputs keeps an implementing task's own work independent of later upstream
// repairs. Its active steps read its joined inputs: the snapshot that started that work, until
// an ancestry read of its passed head replaces them with the inputs that head was found to
// contain. A task that only attests must instead read the latest passed implementation inputs.
// An existing pull request's needs order its start but contribute no commits to its work.
func (p *StoredPlan) CompletionInputs(task string, position int) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	var inputs map[string]string
	switch {
	case !row.PullRequest.IsZero():
	case p.Implements(task):
		inputs = maps.Clone(row.JoinedInputs)
		if inputs == nil {
			inputs = map[string]string{}
		}
		for key := range inputs {
			if strings.HasPrefix(key, "attestation:") || strings.HasPrefix(key, headReadPrefix) || strings.HasPrefix(key, readInputsPrefix) {
				delete(inputs, key)
			}
		}
	default:
		var ready bool
		inputs, ready = p.JoinInputs(task)
		if !ready {
			return nil, false
		}
	}
	for _, id := range p.AttestedInputs(task, position) {
		input, _ := p.TaskOf(id)
		if input.PassedHead == "" || id != task && !input.State.StepsPassed() {
			return nil, false
		}
		if inputs == nil {
			inputs = make(map[string]string, 1)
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
// beside its own head and the digest, names the joined inputs without the keys of the own-head and
// read prefixes, where their digest is the read's: for a read that found every input it compared,
// those are exactly the inputs compared, and a set whose digest differs names none.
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

// ReadInputs is what an ancestry read of task's own head compares with it: the inputs its join
// takes now and the heads at which its inputs were attested (NeededAttestationHeads). It is not
// ready while an input is running.
func (p *StoredPlan) ReadInputs(task string, evidence []Attestation) (map[string]string, bool) {
	inputs, ready := p.JoinInputs(task)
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

// NeededAttestationHeads is the second ancestry fence: the needing task's own head must hold
// the heads at which its inputs were attested, not merely their implementation SHAs.
// Only steps that attest the input in the current plan and do not read task count. A task's
// own steps and steps of tasks that need it read its head, so it cannot hold their heads.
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

// PutAttestation stores the verdict and queues its publications in the same transaction.
// Entry orders verdicts but does not identify the reporting run, which can predate
// the current generation. A standing step used for delivery is not evidence.
func (s *Postgres) PutAttestation(ctx context.Context, tx pgx.Tx, a Attestation) error {
	if a.SourceHead == "" || a.ReadHead == "" || a.Position < 1 || (a.Verdict != "pass" && a.Verdict != "fail" && a.Verdict != "read") {
		return fmt.Errorf("record attestation of task %s by %s: missing head, step or verdict", a.Task, a.Attester)
	}
	var due time.Time
	var previous []attestationPublicationEntry
	err := tx.QueryRow(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report,
			task_block_id, attester_block_id, step_id, publication_pulls)
		select $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11, target.block_id, attester.block_id,
			coalesce((select r.record->>'id' from step_starts r
				where r.issue = $1 and r.generation <= $2 and (r.task, r.kind, r.place) = ($4,'step',$5)
					and (r.block_id = attester.block_id or r.block_id = '' and r.entry > 0)
					and r.role = step.role and r.record->>'id' = nullif($12, '')
				order by (r.block_id = attester.block_id) desc, r.generation desc, r.starts desc limit 1), ''), '[]'::jsonb
		from (values ($1::text, $2::bigint, $3::text, $4::text, $5::int)) as key(issue, generation, task, attester, position)
		left join plan_tasks target on (target.issue, target.generation, target.task) = (key.issue, key.generation, key.task)
		left join plan_tasks attester on (attester.issue, attester.generation, attester.task) = (key.issue, key.generation, key.attester)
		left join plan_steps step on (step.issue, step.generation, step.task, step.position) = (key.issue, key.generation, key.attester, key.position)
		on conflict (issue, generation, task, attester, position, task_block_id, attester_block_id) do update set entry = excluded.entry,
		attempt = excluded.attempt, source_head = excluded.source_head, read_head = excluded.read_head,
		verdict = excluded.verdict, report = excluded.report, step_id = excluded.step_id,
		publication_pulls = coalesce(task_attestations.publication_pulls, jsonb_build_array(
			jsonb_build_object('repo', '', 'pull_request', 0, 'head', task_attestations.read_head, 'carried', true)))
		where (excluded.attempt, excluded.entry) >= (task_attestations.attempt, task_attestations.entry)
		returning task_block_id, attester_block_id, step_id, now(), publication_pulls`,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Report, a.Step).
		Scan(&a.TaskBlockID, &a.AttesterBlockID, &a.Step, &due, &previous)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record attestation of task %s by %s step %d: %w", a.Task, a.Attester, a.Position, err)
	}
	noteRecordWrite(ctx)
	_, err = s.queueAttestationRecords(ctx, tx, &a, due, previous)
	return err
}

const attestationKeySQL = `issue = $1 and generation = $2 and task = $3 and attester = $4 and position = $5
	and task_block_id = $6 and attester_block_id = $7`

func saveAttestationPublications(ctx context.Context, tx pgx.Tx, a *Attestation, pulls []attestationPublicationEntry) error {
	if _, err := tx.Exec(ctx, `update task_attestations set publication_pulls = $8 where `+attestationKeySQL,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.TaskBlockID, a.AttesterBlockID, pulls); err != nil {
		return fmt.Errorf("save the attestation publications for task %s of %s: %w", a.Task, a.Issue, err)
	}
	return nil
}

// The standing run can supply the step ID Dispatch requires, but proves nothing about
// what an unidentified reporting run read. Keep that ID only in the saved wire payload.
func standingAttestationStep(ctx context.Context, tx pgx.Tx, a *Attestation) (string, error) {
	var step string
	err := tx.QueryRow(ctx, `select coalesce((select r.record->>'id'
		from step_starts r join plan_steps step
			on (step.issue, step.generation, step.task, step.position) = ($1, $2, $3, $4)
		where (r.issue, r.task, r.kind, r.place, r.role, r.entry) = ($1, $3, 'step', $4, step.role, $5)
			and r.generation <= $2 and (r.block_id = $6 or r.block_id = '' and r.entry > 0)
		order by (r.block_id = $6) desc, r.generation desc, r.starts desc limit 1), '')`,
		a.Issue, int64(a.Generation), a.Attester, a.Position, a.Entry, a.AttesterBlockID).Scan(&step)
	if err != nil {
		return "", fmt.Errorf("read the standing step of attester %s of %s: %w", a.Attester, a.Issue, err)
	}
	return step, nil
}

func warnUnnamedAttestation(ctx context.Context, a *Attestation) {
	slog.WarnContext(ctx, "attestation not sent to Dispatch because no step was found",
		"issue", a.Issue, "generation", a.Generation, "task", a.Task, "task_block_id", a.TaskBlockID,
		"attester", a.Attester, "attester_block_id", a.AttesterBlockID, "place", a.Position, "verdict", a.Verdict)
}

// Save exactly what this verdict queues so replays need not infer what it read.
func (s *Postgres) queueAttestationRecords(ctx context.Context, tx pgx.Tx, a *Attestation, due time.Time, previous []attestationPublicationEntry) (int, error) {
	wireStep := a.Step
	if wireStep == "" {
		var err error
		wireStep, err = standingAttestationStep(ctx, tx, a)
		if err != nil {
			return 0, err
		}
		if wireStep == "" {
			warnUnnamedAttestation(ctx, a)
			return 0, nil
		}
	}
	saved := previous
	if previous == nil {
		// A NULL list predates named publications. Its earlier verdict used the unnamed key.
		previous = []attestationPublicationEntry{{AttestationPull: AttestationPull{Head: a.ReadHead}, Carried: true}}
	}
	pulls, err := attestationPublicationPulls(ctx, tx, a, previous)
	if err != nil {
		return 0, err
	}
	for i := range pulls {
		if a.publishesPull(pulls[i].Carried) {
			p := a.publication(pulls[i].Head)
			p.Step = wireStep
			pulls[i].LastPublication = p
		}
	}
	if !slices.Equal(saved, pulls) {
		if err := saveAttestationPublications(ctx, tx, a, pulls); err != nil {
			return 0, err
		}
	}
	return s.enqueueAttestationPublications(ctx, tx, a, due, pulls)
}

// attestationPublicationEntry is a pull request in task_attestations.publication_pulls.
// Carried marks one only an earlier verdict named. LastPublication holds its last queued verdict.
type attestationPublicationEntry struct {
	AttestationPull
	Carried         bool                   `json:"carried,omitempty"`
	LastPublication attestationPublication `json:"last_publication,omitzero"`
}

// attestationPublication keeps what changes between writes to one pull request. Generation and
// block IDs identify the scope in which the record was sent.
type attestationPublication struct {
	Generation      uint64 `json:"generation"`
	TaskBlockID     string `json:"task_block_id,omitempty"`
	AttesterBlockID string `json:"attester_block_id,omitempty"`
	Step            string `json:"step"`
	Entry           int64  `json:"entry"`
	Attempt         int    `json:"attempt"`
	SourceHead      string `json:"source_head"`
	ReadHead        string `json:"read_head"`
	Verdict         string `json:"verdict"`
	Report          string `json:"report,omitempty"`
}

func (a *Attestation) publication(head string) attestationPublication {
	return attestationPublication{
		Generation: a.Generation, TaskBlockID: a.TaskBlockID, AttesterBlockID: a.AttesterBlockID,
		Step: a.Step, Entry: a.Entry, Attempt: a.Attempt, SourceHead: a.SourceHead, ReadHead: head,
		Verdict: a.Verdict, Report: a.Report,
	}
}

func (p *attestationPublication) matches(a *Attestation) bool {
	return p.Generation == a.Generation && p.TaskBlockID == a.TaskBlockID && p.AttesterBlockID == a.AttesterBlockID
}

func (p *attestationPublication) record(a *Attestation, pull AttestationPull) AttestationRecord {
	return AttestationRecord{
		Generation: p.Generation, Task: a.Task, Attester: a.Attester, Place: a.Position,
		TaskBlockID: p.TaskBlockID, AttesterBlockID: p.AttesterBlockID, Repo: pull.Repo, PullRequest: pull.Number,
		Step: p.Step, Entry: p.Entry, Attempt: p.Attempt, SourceHead: p.SourceHead, ReadHead: p.ReadHead,
		Verdict: p.Verdict, Report: p.Report,
	}
}

// A pass or read names only what the current run read. A failure also revokes earlier passes.
func (a *Attestation) publishesPull(carried bool) bool {
	return !carried || a.Verdict == "fail"
}

func (s *Postgres) enqueueAttestationPublications(ctx context.Context, tx pgx.Tx, a *Attestation, due time.Time, pulls []attestationPublicationEntry) (int, error) {
	queued := 0
	for i := range pulls {
		pull := &pulls[i]
		if !a.publishesPull(pull.Carried) {
			continue
		}
		if err := s.enqueueAttestationRecord(ctx, tx, a.Issue, pull.LastPublication.record(a, pull.AttestationPull), due); err != nil {
			return 0, err
		}
		queued++
	}
	return queued, nil
}

// The attester's verdict proves its own read head and the input's passed head. A current input
// pull request at that verified head takes precedence, including when the core took the head from
// the pull request rather than an implementation report. Otherwise use the implementation's
// end-run pull request: unlike the attester's launch selection, the implementation can open or
// replace its pull request after it starts. Other pull requests keep their recorded heads.
func attestationPublicationPulls(ctx context.Context, tx pgx.Tx, a *Attestation, previous []attestationPublicationEntry) ([]attestationPublicationEntry, error) {
	var launch []AttestationPull
	own, target := AttestationPull{Head: a.ReadHead}, AttestationPull{Head: a.SourceHead}
	if a.Task != a.Attester {
		current, err := pullRequestOfTask(ctx, tx, TaskID{issue: a.Issue, generation: a.Generation, id: a.Task}, "attestation input")
		if err != nil {
			return nil, err
		}
		if current != nil && current.HeadSHA == a.SourceHead {
			target.Repo, target.Number = strings.ToLower(current.Repo), current.Number
		}
	}
	haveTarget := target.Named()
	var ended AttestationPull
	err := tx.QueryRow(ctx, `with launched as (
		select r.attestation_pulls, coalesce(nullif(r.given_pull_repo, ''), r.pr_repo) as repo,
			coalesce(nullif(r.given_pull_number, 0), r.pr_number) as number
		from step_starts r join plan_steps step
			on (step.issue, step.generation, step.task, step.position) = ($1, $2, $4, $5)
		where (r.issue, r.task, r.kind, r.place, r.role) = ($1, $4, 'step', $5, step.role)
			and r.generation <= $2 and (r.block_id = $10 or r.block_id = '' and r.entry > 0)
			and r.record->>'id' = nullif($6, '')
		order by (r.block_id = $10) desc, r.generation desc, r.starts desc limit 1
	)
	select launched.attestation_pulls, coalesce(launched.repo, ''), coalesce(launched.number, 0),
		coalesce(input.pr_repo, ''), coalesce(input.pr_number, 0)
	from (values (1)) one(n)
	left join launched on true
	left join lateral (
		select pr_repo, pr_number from step_starts
		where $9::boolean and $3 <> $4 and issue = $1 and task = $3 and kind = 'step' and generation <= $2
			and (block_id = $8 or block_id = '' and entry > 0)
			and record->>'type' = 'implementation' and run = 'ended' and end_commit = $7
		order by generation desc, place desc, starts desc limit 1
	) input on true`,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Step, a.SourceHead, a.TaskBlockID, !haveTarget, a.AttesterBlockID).
		Scan(&launch, &own.Repo, &own.Number, &ended.Repo, &ended.Number)
	if err != nil {
		return nil, fmt.Errorf("read the launch of attestation step %q for task %s of %s: %w", a.Step, a.Task, a.Issue, err)
	}
	if a.Step == "" {
		current, err := pullRequestOfTask(ctx, tx, TaskID{issue: a.Issue, generation: a.Generation, id: a.Attester}, "attester")
		if err != nil {
			return nil, err
		}
		if current != nil {
			own.Repo, own.Number = current.Repo, current.Number
		}
	}
	if !haveTarget {
		target.Repo, target.Number = ended.Repo, ended.Number
	}
	pulls := make([]attestationPublicationEntry, 0, len(launch)+len(previous)+2)
	add := func(pull AttestationPull, previous *attestationPublicationEntry) {
		pull.Repo = strings.ToLower(pull.Repo)
		if !pull.Named() {
			return
		}
		for i := range pulls {
			if pulls[i].Repo == pull.Repo && pulls[i].Number == pull.Number {
				return
			}
		}
		entry := attestationPublicationEntry{AttestationPull: pull}
		if previous != nil {
			entry.Carried, entry.LastPublication = true, previous.LastPublication
		}
		pulls = append(pulls, entry)
	}
	add(target, nil)
	add(own, nil)
	for _, pull := range launch {
		add(pull, nil)
	}
	unnamed := len(pulls) == 0
	if unnamed {
		pulls = append(pulls, attestationPublicationEntry{AttestationPull: AttestationPull{Head: a.ReadHead}})
	}
	// Every pull request an earlier verdict of this key named stays in the list at the head last
	// published there, so a later fail revokes its pass though this run did not read it; an earlier
	// record that named no pull request is carried as one that names none.
	for i := range previous {
		pull := &previous[i]
		if pull.Named() {
			add(pull.AttestationPull, pull)
		} else if !unnamed {
			pulls = append(pulls, attestationPublicationEntry{
				AttestationPull: AttestationPull{Head: pull.Head},
				Carried:         true,
				LastPublication: pull.LastPublication,
			})
			unnamed = true
		}
	}
	return pulls, nil
}

func (s *Postgres) enqueueAttestationRecord(ctx context.Context, tx pgx.Tx, issue string, payload AttestationRecord, due time.Time) error {
	row, err := NewOutboxRow(issue, payload, due.UTC())
	if err != nil {
		return fmt.Errorf("queue the attestation of task %s by %s step %d of %s: %w", payload.Task, payload.Attester, payload.Place, issue, err)
	}
	return s.Enqueue(ctx, tx, row)
}

const currentAttestationTasks = `
	join plan_tasks target on (target.issue, target.generation, target.task, target.block_id) =
		(a.issue, a.generation, a.task, a.task_block_id)
	join plan_tasks attester on (attester.issue, attester.generation, attester.task, attester.block_id) =
		(a.issue, a.generation, a.attester, a.attester_block_id)`

const attestationReplayFields = `a.issue, a.generation, a.task, a.attester, a.position, a.entry, a.attempt,
	a.source_head, a.read_head, a.verdict, a.report, a.task_block_id, a.attester_block_id, a.step_id, now()`

type attestationReplay struct {
	Attestation
	due   time.Time
	pulls []attestationPublicationEntry
}

// Replay the saved payloads, not the row's current verdict. A re-key of the task blocks or
// generation also changes the key in those payloads, so later boot or rename replays agree.
// A rename or boot can give this helper only the pull requests with no pending write.
func (s *Postgres) replayAttestationRows(ctx context.Context, tx pgx.Tx, rows pgx.Rows, rekey bool) (int, error) {
	batches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (attestationReplay, error) {
		var batch attestationReplay
		var generation int64
		fields := [16]any{&batch.Issue, &generation}
		err := row.Scan(append(batch.appendScanFields(fields[:2]), &batch.due, &batch.pulls)...)
		batch.Generation = uint64(generation)
		return batch, err
	})
	if err != nil {
		return 0, err
	}
	queued := 0
	for i := range batches {
		batch := &batches[i]
		a := &batch.Attestation
		if batch.pulls == nil {
			// Only a pre-publication-list verdict can lack this list. Its reporting step,
			// if known, still supplies the launch it read.
			if a.Step != "" {
				n, err := s.queueAttestationRecords(ctx, tx, a, batch.due, nil)
				if err != nil {
					return 0, err
				}
				queued += n
			}
			continue
		}
		changed := false
		for j := range batch.pulls {
			pull := &batch.pulls[j]
			published := &pull.LastPublication
			if published.Step == "" {
				continue
			}
			if !published.matches(a) {
				if !rekey {
					continue
				}
				published.Generation, published.TaskBlockID, published.AttesterBlockID = a.Generation, a.TaskBlockID, a.AttesterBlockID
				changed = true
			}
			if err := s.enqueueAttestationRecord(ctx, tx, a.Issue, published.record(a, pull.AttestationPull), batch.due); err != nil {
				return 0, err
			}
			queued++
		}
		if changed {
			if err := saveAttestationPublications(ctx, tx, a, batch.pulls); err != nil {
				return 0, err
			}
		}
	}
	return queued, nil
}

func (s *Postgres) replayCarriedAttestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	rows, err := tx.Query(ctx, `select `+attestationReplayFields+`, a.publication_pulls
		from task_attestations a `+currentAttestationTasks+`
		where a.issue = $1 and a.generation = $2 order by a.task, a.attester, a.position`, issue, int64(generation))
	if err != nil {
		return err
	}
	_, err = s.replayAttestationRows(ctx, tx, rows, true)
	return err
}

// A legacy local verdict refers to live task rows through foreign keys. Registration deletes
// replaced tasks before inserting new ones, so only surviving tasks can acquire block IDs here.
func (s *Postgres) bindLegacyAttestationBlocks(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	rows, err := tx.Query(ctx, `update task_attestations a
		set task_block_id = target.block_id, attester_block_id = attester.block_id
		from plan_tasks target, plan_tasks attester
		where a.issue = $1 and a.generation = $2
			and (target.issue, target.generation, target.task) = (a.issue, a.generation, a.task)
			and (attester.issue, attester.generation, attester.task) = (a.issue, a.generation, a.attester)
			and a.task_block_id in ('', target.block_id) and a.attester_block_id in ('', attester.block_id)
			and (a.task_block_id, a.attester_block_id) <> (target.block_id, attester.block_id)
		returning `+attestationReplayFields+`, a.publication_pulls`, issue, int64(generation))
	if err != nil {
		return fmt.Errorf("bind the plan's legacy attestations: %w", err)
	}
	if _, err := s.replayAttestationRows(ctx, tx, rows, true); err != nil {
		return fmt.Errorf("bind the plan's legacy attestations: %w", err)
	}
	return nil
}

// Match the attestation key before narrowing to a particular pull request.
const queuedAttestationKeySQL = `o.kind = '` + string(OutboxKindAttestationRecord) + `' and o.issue = a.issue
		and (o.payload->>'generation')::bigint = a.generation and o.payload->>'task' = a.task
		and o.payload->>'attester' = a.attester and (o.payload->>'place')::int = a.position
		and coalesce(o.payload->>'task_block_id', '') = a.task_block_id
		and coalesce(o.payload->>'attester_block_id', '') = a.attester_block_id`

const noQueuedAttestationBatchSQL = `not exists (select 1 from outbox o where ` + queuedAttestationKeySQL + `)`

// The pull is a JSON entry, using zero and empty string for the older unnamed publication key.
const noQueuedAttestationPullSQL = `not exists (select 1 from outbox o where ` + queuedAttestationKeySQL + `
	and lower(coalesce(o.payload->>'repo', '')) = lower(pull->>'repo')
	and coalesce((o.payload->>'pull_request')::integer, 0) = (pull->>'pull_request')::integer)`

// QueueOpenAttestations repairs missing Dispatch writes for open issues without rerunning steps.
// Replay each pull request's last publication unless its key is still queued. The outbox orders
// pending writes before later ones, and Dispatch does not append history for an identical replay.
// Older local verdicts can have no saved publication list, including after rollback. Rebuild
// those writes from the known reporting step instead of waiting for another run.
func (s *Postgres) QueueOpenAttestations(ctx context.Context, tx pgx.Tx, project string) (int, error) {
	rows, err := tx.Query(ctx, `select `+attestationReplayFields+`,
		case when a.publication_pulls is not null then coalesce((
			select jsonb_agg(pull order by ord)
			from jsonb_array_elements(a.publication_pulls) with ordinality as entry(pull, ord)
			where pull->'last_publication'->>'step' <> '' and `+noQueuedAttestationPullSQL+`
		), '[]'::jsonb) end
		from task_attestations a join issues i on i.key = a.issue and i.generation = a.generation`+currentAttestationTasks+`
		where i.project = $1 and i.phase <> 'done'
			and (a.publication_pulls is not null or (a.step_id <> '' and `+noQueuedAttestationBatchSQL+`))
		order by a.issue, a.generation, a.task, a.attester, a.position`, project)
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	queued, err := s.replayAttestationRows(ctx, tx, rows, false)
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	return queued, nil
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
