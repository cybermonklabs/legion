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

	"github.com/sjawhar/legion/daemon/internal/core/workflow/attesttarget"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// AttestingStep excludes the owner's acceptance: sign-off must not depend on itself.
func AttestingStep(step PlanStep) bool {
	return (plan.WaitStep{Step: plan.Step{Role: step.Role, Key: step.AgentKey}, Type: step.Type}).Attests()
}

// ImplementationInputs resolves needs through tasks that do not implement. Each implementation
// task occurs once, in plan order. An implementing task's own review reads its own diff, not its
// upstream tasks' diffs.
func (p *StoredPlan) ImplementationInputs(task string) []string {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil
	}
	return p.implementationInputs(row.Needs)
}

func (p *StoredPlan) implementationInputs(needs []string) []string {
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
	for _, need := range needs {
		visit(need)
	}
	var result []string
	for _, row := range p.Tasks {
		if inputs[row.Task] {
			result = append(result, row.Task)
		}
	}
	return result
}

// AttestationTargets is the work the task's attesting steps read.
func (p *StoredPlan) AttestationTargets(task PlanTask) []string {
	return p.attestationTargets(task, p.Implements(task.Task))
}

func (p *StoredPlan) attestationTargets(task PlanTask, implementing bool) []string {
	if targets := attesttarget.Direct(task.Task, implementing, task.Attests, task.Needs, func(yield func(string) bool) {
		for i := range p.Tasks {
			if !yield(p.Tasks[i].Task) {
				return
			}
		}
	}); targets != nil {
		return targets
	}
	return p.implementationInputs(task.Needs)
}

// AttestedInputs is the work this step reads: its own implementation, once the task's last step
// of the type implementation (StepOfPlace of the retro) is behind it, or the resolved needs of a
// task with no implementation. A testing or review step before that step, such as a deployment's
// critic before the implementer, reads no implementation of its task yet, whose passed head the
// last implementation step records, so it attests nothing. The immutable run flag is the only
// mode selector. A task carried from an ended change whose work did not merge (EndedUnmerged) is
// no attested input, as no join reads it once its steps passed (JoinInputs): the step attests what
// its task joined, the base where nothing merged. The workflow core's attestedInputs reads the same.
func (p *StoredPlan) AttestedInputs(task string, position int) []string {
	if p == nil || !p.TaskAttestations {
		return nil
	}
	step, ok := StepAt(p.Steps[task], TaskPlace{Kind: PlaceStep, Position: position})
	if !ok || !AttestingStep(step) {
		return nil
	}
	last, implementing := StepOfPlace(p.Steps[task], TaskPlace{Kind: PlaceRetro})
	if implementing && position < last.Position {
		return nil
	}
	row, ok := p.TaskOf(task)
	if !ok {
		return nil
	}
	targets := p.attestationTargets(row, implementing)
	if implementing {
		return targets
	}
	endedUnmerged := func(id string) bool {
		input, ok := p.TaskOf(id)
		return ok && input.EndedUnmerged
	}
	first := slices.IndexFunc(targets, endedUnmerged)
	if first < 0 {
		return targets
	}
	// Explicit targets may share the plan task's slice. Filter into a new slice.
	inputs := append(make([]string, 0, len(targets)-1), targets[:first]...)
	for _, id := range targets[first+1:] {
		if !endedUnmerged(id) {
			inputs = append(inputs, id)
		}
	}
	return inputs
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
// non-implementing needs. Empty heads are not usable join inputs. A need carried from an ended
// change whose work did not merge (CarriedUnmerged) is no input at all: a task that needs it joins
// only what merged, the base where nothing did, as the workflow core's joinInputs reads it.
func (p *StoredPlan) JoinInputs(task string) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	inputs := make(map[string]string, len(row.Needs))
	for _, id := range slices.Concat(row.Needs, p.ImplementationInputs(task)) {
		need, ok := p.TaskOf(id)
		if ok && need.CarriedUnmerged() {
			continue
		}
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

// CarriedUnmerged says whether t, a need, was carried from an ended change whose work did not merge
// (EndedUnmerged) and stands as that change left it, its steps passed: no join reads it. A carried
// task the running change sends back to work loses the mark with that move (MoveTask), so a join
// waits for it to pass as for any need and reads what it passes.
func (t PlanTask) CarriedUnmerged() bool {
	return t.EndedUnmerged && t.State.StepsPassed()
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
			if strings.HasPrefix(key, "attestation:") || strings.HasPrefix(key, headReadPrefix) || strings.HasPrefix(key, readInputsPrefix) {
				delete(inputs, key)
			}
		}
	} else {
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
	ReturnTo        int
}

// NeededAttestationHeads is the second ancestry fence: the needing task's own head must hold
// the heads at which its inputs were attested, not merely their implementation SHAs. Only an
// attester that does not read task counts: task's own step, and a task that needs task directly or
// through another task, read task's head itself, so task's head can never hold theirs.
func (p *StoredPlan) NeededAttestationHeads(task string, evidence []Attestation) map[string]string {
	heads := map[string]string{}
	inputs := p.ImplementationInputs(task)
	for _, a := range evidence {
		if !slices.Contains(inputs, a.Task) || a.Verdict != "pass" || p.reads(a.Attester, task) {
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

// SetPassedHead records the work that an attestation reads. It keeps an
// implementation pass before the phase row is cleared, and at an open merge a
// replacement head takes its place before the stale attesters read it.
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

// PutAttestation writes one attestation into task_attestations, replacing the row of its key only
// with an attempt and entry not below the row's, and queues its write onto Dispatch
// (AttestationRecord) in tx where the row changed, so Dispatch holds what the daemon holds. It
// names the attesting run's step record: a carried run gives a verdict in a generation it did not
// start in, so the run is read in a's generation or the latest earlier one that holds it.
func (s *Postgres) PutAttestation(ctx context.Context, tx pgx.Tx, a Attestation) error {
	if a.SourceHead == "" || a.ReadHead == "" || a.Position < 1 || (a.Verdict != "pass" && a.Verdict != "fail" && a.Verdict != "read") {
		return fmt.Errorf("record attestation of task %s by %s: missing head, step or verdict", a.Task, a.Attester)
	}
	err := tx.QueryRow(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report,
			task_block_id, attester_block_id, step_id, publication_pulls, return_to)
		select $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11, target.block_id, attester.block_id,
			coalesce((select r.record->>'id' from step_starts r
				where r.issue = $1 and r.generation <= $2 and (r.task, r.kind, r.place, r.entry) = ($4,'step',$5,$6)
					and (r.block_id = attester.block_id or r.block_id = '' and r.entry > 0)
					and r.role = step.role and ($12 = '' or r.record->>'id' = $12)
				order by (r.block_id = attester.block_id) desc, r.generation desc, r.starts desc limit 1), ''), '[]'::jsonb, $13
		from (values ($1::text, $2::bigint, $3::text, $4::text, $5::int)) as key(issue, generation, task, attester, position)
		left join plan_tasks target on (target.issue, target.generation, target.task) = (key.issue, key.generation, key.task)
		left join plan_tasks attester on (attester.issue, attester.generation, attester.task) = (key.issue, key.generation, key.attester)
		left join plan_steps step on (step.issue, step.generation, step.task, step.position) = (key.issue, key.generation, key.attester, key.position)
		on conflict (issue, generation, task, attester, position, task_block_id, attester_block_id) do update set entry = excluded.entry,
		attempt = excluded.attempt, source_head = excluded.source_head, read_head = excluded.read_head,
		verdict = excluded.verdict, report = excluded.report, step_id = excluded.step_id, return_to = excluded.return_to,
		publication_pulls = coalesce(task_attestations.publication_pulls, jsonb_build_array(
			jsonb_build_object('repo', '', 'pull_request', 0, 'head', task_attestations.read_head, 'carried', true)))
		where (excluded.attempt, excluded.entry) >= (task_attestations.attempt, task_attestations.entry)
		returning task_block_id, attester_block_id, step_id`,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Report, a.Step, a.ReturnTo).
		Scan(&a.TaskBlockID, &a.AttesterBlockID, &a.Step)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record attestation of task %s by %s step %d: %w", a.Task, a.Attester, a.Position, err)
	}
	noteRecordWrite(ctx)
	_, err = s.queueAttestationRecords(ctx, tx, a, true)
	return err
}

// queueAttestationRecords saves the batch so a resend needs neither today's pull request rows
// nor a guess about what an earlier verdict named.
func (s *Postgres) queueAttestationRecords(ctx context.Context, tx pgx.Tx, a Attestation, refresh bool) (int, error) {
	const key = `issue = $1 and generation = $2 and task = $3 and attester = $4 and position = $5
		and task_block_id = $6 and attester_block_id = $7`
	args := []any{a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.TaskBlockID, a.AttesterBlockID}
	var due time.Time
	var pulls []AttestationPull
	if err := tx.QueryRow(ctx, `select now(), publication_pulls from task_attestations where `+key, args...).Scan(&due, &pulls); err != nil {
		return 0, fmt.Errorf("read the saved attestation publications for task %s of %s: %w", a.Task, a.Issue, err)
	}
	if refresh || len(pulls) == 0 {
		previous := pulls
		if previous == nil {
			// A NULL list predates named publications. Its earlier verdict used the unnamed key.
			previous = []AttestationPull{{Head: a.ReadHead, Carried: true}}
		}
		next, err := attestationPublicationPulls(ctx, tx, a, previous)
		if err != nil {
			return 0, err
		}
		if !slices.Equal(next, pulls) {
			if _, err := tx.Exec(ctx, `update task_attestations set publication_pulls = $8 where `+key, append(args, next)...); err != nil {
				return 0, fmt.Errorf("save the attestation publications for task %s of %s: %w", a.Task, a.Issue, err)
			}
		}
		pulls = next
	}
	return s.enqueueAttestationPublications(ctx, tx, a, due, pulls)
}

func (s *Postgres) enqueueAttestationPublications(ctx context.Context, tx pgx.Tx, a Attestation, due time.Time, pulls []AttestationPull) (int, error) {
	payload := AttestationRecord{
		Generation: a.Generation, Task: a.Task, Attester: a.Attester, Place: a.Position, Step: a.Step, Entry: a.Entry,
		TaskBlockID: a.TaskBlockID, AttesterBlockID: a.AttesterBlockID,
		Attempt: a.Attempt, SourceHead: a.SourceHead, Verdict: a.Verdict, Report: a.Report,
	}
	queued := 0
	for _, pull := range pulls {
		// A pass or a read names only what this run read: a pull request carried from an earlier
		// verdict takes a fail, which revokes its pass, and nothing the run did not give it.
		if pull.Carried && a.Verdict != "fail" {
			continue
		}
		payload.Repo, payload.PullRequest, payload.ReadHead = pull.Repo, pull.Number, pull.Head
		if err := s.enqueueAttestationRecord(ctx, tx, a.Issue, payload, due); err != nil {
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
func attestationPublicationPulls(ctx context.Context, tx pgx.Tx, a Attestation, previous []AttestationPull) ([]AttestationPull, error) {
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
		select attestation_pulls, coalesce(nullif(given_pull_repo, ''), pr_repo) as repo,
			coalesce(nullif(given_pull_number, 0), pr_number) as number
		from step_starts
		where issue = $1 and task = $2 and kind = 'step' and place = $3 and entry = $4
			and generation <= $5 and record->>'id' = nullif($6, '')
	)
	select launched.attestation_pulls, coalesce(launched.repo, ''), coalesce(launched.number, 0),
		coalesce(input.pr_repo, ''), coalesce(input.pr_number, 0)
	from (values (1)) one(n)
	left join launched on true
	left join lateral (
		select pr_repo, pr_number from step_starts
		where $10::boolean and $7 <> $2 and issue = $1 and task = $7 and kind = 'step' and generation <= $5
			and (block_id = $9 or block_id = '' and entry > 0)
			and record->>'type' = 'implementation' and run = 'ended' and end_commit = $8
		order by generation desc, place desc, starts desc limit 1
	) input on true`,
		a.Issue, a.Attester, a.Position, a.Entry, int64(a.Generation), a.Step, a.Task, a.SourceHead, a.TaskBlockID, !haveTarget).
		Scan(&launch, &own.Repo, &own.Number, &ended.Repo, &ended.Number)
	if err != nil {
		return nil, fmt.Errorf("read the launch of attestation step %q for task %s of %s: %w", a.Step, a.Task, a.Issue, err)
	}
	if !haveTarget {
		target.Repo, target.Number = ended.Repo, ended.Number
	}
	pulls := make([]AttestationPull, 0, len(launch)+len(previous)+2)
	add := func(pull AttestationPull, carried bool) {
		pull.Repo, pull.Carried = strings.ToLower(pull.Repo), carried
		if pull.Named() && !slices.ContainsFunc(pulls, func(held AttestationPull) bool {
			return held.Repo == pull.Repo && held.Number == pull.Number
		}) {
			pulls = append(pulls, pull)
		}
	}
	add(target, false)
	add(own, false)
	for _, pull := range launch {
		add(pull, false)
	}
	if len(pulls) == 0 {
		pulls = append(pulls, AttestationPull{Head: a.ReadHead})
	}
	// Every pull request an earlier verdict of this key named stays in the list at the head last
	// published there, so a later fail revokes its pass though this run did not read it; an earlier
	// record that named no pull request is carried as one that names none.
	for _, pull := range previous {
		if pull.Named() {
			add(pull, true)
		} else if !slices.ContainsFunc(pulls, func(held AttestationPull) bool { return !held.Named() }) {
			pulls = append(pulls, AttestationPull{Head: pull.Head, Carried: true})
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

// A legacy local verdict refers to live task rows through foreign keys. Registration deletes
// replaced tasks before inserting new ones, so only surviving tasks can acquire block IDs here.
// A missing step record cannot be recovered from those keys.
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
			a.task_block_id, a.attester_block_id, a.step_id, a.return_to`, issue, int64(generation))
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
		if _, err := s.queueAttestationRecords(ctx, tx, a, false); err != nil {
			return err
		}
	}
	return nil
}

// Both boot replay and rename leave a key alone if its batch is still queued.
const noQueuedAttestationBatchSQL = `not exists (select 1 from outbox o
	where o.kind = '` + string(OutboxKindAttestationRecord) + `' and o.issue = a.issue
		and (o.payload->>'generation')::bigint = a.generation and o.payload->>'task' = a.task
		and o.payload->>'attester' = a.attester and (o.payload->>'place')::int = a.position
		and coalesce(o.payload->>'task_block_id', '') = a.task_block_id
		and coalesce(o.payload->>'attester_block_id', '') = a.attester_block_id)`

// QueueOpenAttestations sends the current verdicts of open issues without rerunning their steps.
// Skip verdicts without a step record and keys with a pending batch. A replay can repair a missing
// Dispatch record without changing a fact Dispatch already holds. The count is of outbox rows.
func (s *Postgres) QueueOpenAttestations(ctx context.Context, tx pgx.Tx, project string) (int, error) {
	rows, err := tx.Query(ctx, `select a.issue, a.generation, a.task, a.attester, a.position, a.entry, a.attempt,
			a.source_head, a.read_head, a.verdict, a.report, a.task_block_id, a.attester_block_id, a.step_id, a.return_to
		from task_attestations a join issues i on i.key = a.issue and i.generation = a.generation`+currentAttestationTasks+`
		where i.project = $1 and i.phase <> 'done' and a.step_id <> ''
			and `+noQueuedAttestationBatchSQL+`
		order by a.issue, a.generation, a.task, a.attester, a.position`, project)
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		var a Attestation
		var generation int64
		fields := [15]any{&a.Issue, &generation}
		err := row.Scan(a.appendScanFields(fields[:2])...)
		a.Generation = uint64(generation)
		return a, err
	})
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	queued := 0
	for _, a := range open {
		rows, err := s.queueAttestationRecords(ctx, tx, a, false)
		if err != nil {
			return 0, err
		}
		queued += rows
	}
	return queued, nil
}

func (s *Postgres) Attestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Attestation, error) {
	rows, err := tx.Query(ctx, `select a.task, a.attester, a.position, a.entry, a.attempt, a.source_head, a.read_head, a.verdict, a.report,
			a.task_block_id, a.attester_block_id, a.step_id, a.return_to from task_attestations a`+currentAttestationTasks+`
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
	var fields [13]any
	err := row.Scan(a.appendScanFields(fields[:0])...)
	return a, err
}

func (a *Attestation) appendScanFields(fields []any) []any {
	return append(fields, &a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict, &a.Report,
		&a.TaskBlockID, &a.AttesterBlockID, &a.Step, &a.ReturnTo)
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
